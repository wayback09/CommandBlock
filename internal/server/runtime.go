package server

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"

	"dev.servebuilder.app/internal/applog"
	"dev.servebuilder.app/internal/netx"
)

type JavaRuntime struct {
	JavaPath string
	HomeDir  string
	Major    int
	Managed  bool
}

type Runtime struct {
	Root         string
	Client       *http.Client
	AdoptiumBase string
	GitHubBase   string // where the same files are when Adoptium's own service is down
	GOOS         string
	GOARCH       string
	RunCommand   func(ctx context.Context, name string, args ...string) ([]byte, error)
}

func NewRuntime(root string, client *http.Client) *Runtime {
	if client == nil {
		client = HTTPClient()
	}
	return &Runtime{
		Root:         root,
		Client:       client,
		AdoptiumBase: "https://api.adoptium.net/v3",
		GitHubBase:   "https://github.com",
		GOOS:         runtime.GOOS,
		GOARCH:       runtime.GOARCH,
		RunCommand: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			return RunLogged(exec.CommandContext(ctx, name, args...))
		},
	}
}

func (r *Runtime) run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if r.RunCommand != nil {
		return r.RunCommand(ctx, name, args...)
	}
	return RunLogged(exec.CommandContext(ctx, name, args...))
}

func javaBinaryName(goos string) string {
	if goos == "windows" {
		return "java.exe"
	}
	return "java"
}

func (r *Runtime) managedDirs(kind string, major int) (string, string) {
	home := filepath.Join(r.Root, kind, strconv.Itoa(major))
	return home, filepath.Join(home, "bin", javaBinaryName(r.GOOS))
}

func (r *Runtime) findManaged(kind string, major int) (JavaRuntime, bool) {
	home, javaPath := r.managedDirs(kind, major)
	info, err := os.Stat(javaPath)
	if err != nil || info.IsDir() {
		return JavaRuntime{}, false
	}
	return JavaRuntime{JavaPath: javaPath, HomeDir: home, Major: major, Managed: true}, true
}

var javaVersionRe = regexp.MustCompile(`version "([^"]+)"`)
var anyVersionRe = regexp.MustCompile(`(\d+)(?:\.(\d+))?(?:\.(\d+))?`)

func parseJavaMajor(output string) int {
	m := javaVersionRe.FindStringSubmatch(output)
	if len(m) < 2 {
		m = anyVersionRe.FindStringSubmatch(output)
		if len(m) < 2 {
			return 0
		}
	}
	parts := strings.Split(m[1], ".")
	if len(parts) == 0 {
		return 0
	}
	first, _ := strconv.Atoi(parts[0])
	if first == 1 && len(parts) > 1 {
		second, _ := strconv.Atoi(parts[1])
		return second
	}
	return first
}

func (r *Runtime) probeJava(ctx context.Context, javaPath string, home string) (JavaRuntime, bool) {
	out, err := r.run(ctx, javaPath, "-version")
	if err != nil && len(out) == 0 {
		return JavaRuntime{}, false
	}
	major := parseJavaMajor(string(out))
	if major == 0 {
		return JavaRuntime{}, false
	}
	return JavaRuntime{JavaPath: javaPath, HomeDir: home, Major: major, Managed: false}, true
}

func (r *Runtime) findSystem(ctx context.Context, major int) (JavaRuntime, bool) {
	type candidate struct{ java, home string }
	var cands []candidate
	if jh := os.Getenv("JAVA_HOME"); jh != "" {
		cands = append(cands, candidate{filepath.Join(jh, "bin", javaBinaryName(r.GOOS)), jh})
	}
	if p, err := exec.LookPath("java"); err == nil {
		home := ""
		if abs, err := filepath.Abs(p); err == nil {
			home = filepath.Dir(filepath.Dir(abs))
		}
		cands = append(cands, candidate{p, home})
	}
	for _, c := range cands {
		if jr, ok := r.probeJava(ctx, c.java, c.home); ok && jr.Major == major {
			return jr, true
		}
	}
	return JavaRuntime{}, false
}

// EnsureJava finds or downloads a Java that can run servers. The runtime alone is
// about a quarter of the size of the full kit.
func (r *Runtime) EnsureJava(ctx context.Context, major int, emit func(Progress)) (JavaRuntime, error) {
	if jr, ok := r.findManaged("jdk", major); ok {
		return jr, nil
	}
	if jr, ok := r.findSystem(ctx, major); ok {
		return jr, nil
	}
	return r.ensureManaged(ctx, "jre", major, emit)
}

// EnsureJDK finds or downloads a Java that can also compile plugins and mods.
func (r *Runtime) EnsureJDK(ctx context.Context, major int, emit func(Progress)) (JavaRuntime, error) {
	if jr, ok := r.findSystem(ctx, major); ok {
		compiler := "javac"
		if r.GOOS == "windows" {
			compiler = "javac.exe"
		}
		if _, err := os.Stat(filepath.Join(jr.HomeDir, "bin", compiler)); err == nil {
			return jr, nil
		}
	}
	return r.ensureManaged(ctx, "jdk", major, emit)
}

func (r *Runtime) ensureManaged(ctx context.Context, kind string, major int, emit func(Progress)) (JavaRuntime, error) {
	if emit == nil {
		emit = func(Progress) {}
	}
	if jr, ok := r.findManaged(kind, major); ok {
		return jr, nil
	}
	emit(Progress{Stage: "java", Message: fmt.Sprintf("Downloading Java %d…", major)})
	jr, err := r.downloadManaged(ctx, kind, major, emit)
	if err != nil {
		return JavaRuntime{}, fmt.Errorf("Java %d is needed but could not be prepared: %w", major, err)
	}
	return jr, nil
}

type adoptiumBinary struct {
	Architecture string `json:"architecture"`
	ImageType    string `json:"image_type"`
	OS           string `json:"os"`
	Package      struct {
		Checksum string `json:"checksum"`
		Link     string `json:"link"`
		Name     string `json:"name"`
		Size     int64  `json:"size"`
	} `json:"package"`
}

type adoptiumRelease struct {
	Binaries []adoptiumBinary `json:"binaries"`
}

func adoptiumOS(goos string) string {
	switch goos {
	case "darwin":
		return "mac"
	case "windows":
		return "windows"
	default:
		return "linux"
	}
}

func adoptiumArch(goarch string) string {
	switch goarch {
	case "amd64":
		return "x64"
	case "arm64":
		return "aarch64"
	case "386":
		return "x86"
	case "arm":
		return "arm"
	}
	return ""
}

// javaPackage is one Java download.
type javaPackage struct{ name, link, sum string }

func (r *Runtime) findPackage(ctx context.Context, kind string, major int) (javaPackage, error) {
	arch, osName := adoptiumArch(r.GOARCH), adoptiumOS(r.GOOS)
	if arch == "" {
		return javaPackage{}, fmt.Errorf("unsupported architecture %s", r.GOARCH)
	}
	pkg, err := r.adoptiumPackage(ctx, kind, major, osName, arch)
	if err == nil || ctx.Err() != nil || netx.Offline(err) {
		return pkg, err
	}
	backup, backupErr := r.gitHubPackage(ctx, kind, major, osName, arch)
	if backupErr != nil {
		applog.Info("java", "backup source failed", "err", backupErr)
		return javaPackage{}, err
	}
	applog.Info("java", "using the backup source", "err", err)
	return backup, nil
}

func (r *Runtime) adoptiumPackage(ctx context.Context, kind string, major int, osName, arch string) (javaPackage, error) {
	u := fmt.Sprintf("%s/assets/feature_releases/%d/ga?architecture=%s&image_type=%s&os=%s&vendor=eclipse&page_size=5&page=0",
		strings.TrimRight(r.AdoptiumBase, "/"), major, arch, kind, osName)
	var releases []adoptiumRelease
	if err := GetJSON(ctx, r.Client, u, &releases); err != nil {
		return javaPackage{}, err
	}
	for _, rel := range releases {
		for _, b := range rel.Binaries {
			if strings.EqualFold(b.OS, osName) && strings.EqualFold(b.Architecture, arch) &&
				strings.EqualFold(b.ImageType, kind) && b.Package.Link != "" {
				name := b.Package.Name
				if name == "" {
					name = path.Base(b.Package.Link)
				}
				return javaPackage{name, b.Package.Link, b.Package.Checksum}, nil
			}
		}
	}
	return javaPackage{}, fmt.Errorf("no Java %d build found for %s/%s", major, osName, arch)
}

// gitHubPackage finds the newest release on Adoptium's GitHub pages. Those need
// no API, which would limit how often one address may ask.
func (r *Runtime) gitHubPackage(ctx context.Context, kind string, major int, osName, arch string) (javaPackage, error) {
	repo := fmt.Sprintf("%s/adoptium/temurin%d-binaries/releases", strings.TrimRight(r.GitHubBase, "/"), major)
	_, final, err := getText(ctx, r.Client, repo+"/latest")
	if err != nil {
		return javaPackage{}, err
	}
	tag := path.Base(final.Path)
	version := temurinVersion(tag)
	if version == "" {
		return javaPackage{}, fmt.Errorf("unexpected Java release %q", tag)
	}
	ext := "tar.gz"
	if osName == "windows" {
		ext = "zip"
	}
	name := fmt.Sprintf("OpenJDK%dU-%s_%s_%s_hotspot_%s.%s", major, kind, arch, osName, version, ext)
	link := repo + "/download/" + url.PathEscape(tag) + "/" + name
	text, _, err := getText(ctx, r.Client, link+".sha256.txt")
	if err != nil {
		return javaPackage{}, err
	}
	sum, _, _ := strings.Cut(strings.TrimSpace(text), " ")
	if len(sum) != 64 {
		return javaPackage{}, fmt.Errorf("no checksum for %s", name)
	}
	return javaPackage{name, link, sum}, nil
}

// temurinVersion turns a release tag into the version in its file names:
// jdk-25.0.5+2 into 25.0.5_2, and jdk8u514-b01 into 8u514b01.
func temurinVersion(tag string) string {
	if v, ok := strings.CutPrefix(tag, "jdk-"); ok {
		return strings.ReplaceAll(v, "+", "_")
	}
	if v, ok := strings.CutPrefix(tag, "jdk8u"); ok {
		return "8u" + strings.ReplaceAll(v, "-", "")
	}
	return ""
}

// getText reads a small page, and returns the address it ended up at.
func getText(ctx context.Context, client *http.Client, link string) (string, *url.URL, error) {
	req, err := newRequest(ctx, link)
	if err != nil {
		return "", nil, err
	}
	resp, err := netx.Get(client, req)
	if err != nil {
		return "", nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", nil, fmt.Errorf("GET %s: HTTP %d", link, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	return string(body), resp.Request.URL, err
}

func (r *Runtime) downloadManaged(ctx context.Context, kind string, major int, emit func(Progress)) (JavaRuntime, error) {
	pkg, err := r.findPackage(ctx, kind, major)
	if err != nil {
		return JavaRuntime{}, err
	}
	if err := os.MkdirAll(filepath.Join(r.Root, "cache"), 0o755); err != nil {
		return JavaRuntime{}, err
	}
	archiveName := pkg.name
	archivePath := filepath.Join(r.Root, "cache", archiveName)
	if err := DownloadFile(ctx, r.Client, pkg.link, archivePath, pkg.sum, "", func(p Progress) {
		p.Stage, p.Message = "java", fmt.Sprintf("Java %d%s", major, strings.TrimPrefix(p.Message, archiveName))
		emit(p)
	}); err != nil {
		return JavaRuntime{}, err
	}
	tmp, err := os.MkdirTemp(filepath.Join(r.Root, kind), ".extract-")
	if err != nil {
		if err := os.MkdirAll(filepath.Join(r.Root, kind), 0o755); err != nil {
			return JavaRuntime{}, err
		}
		tmp, err = os.MkdirTemp(filepath.Join(r.Root, kind), ".extract-")
		if err != nil {
			return JavaRuntime{}, err
		}
	}
	defer os.RemoveAll(tmp)
	defer os.Remove(archivePath) // large, and not needed once extracted
	if strings.HasSuffix(strings.ToLower(archiveName), ".zip") {
		if err := extractZipArchive(archivePath, tmp, 30000, 2<<30); err != nil {
			return JavaRuntime{}, err
		}
	} else {
		if err := extractTarGz(archivePath, tmp, 30000, 2<<30); err != nil {
			return JavaRuntime{}, err
		}
	}
	home, err := findJavaHome(tmp, javaBinaryName(r.GOOS), 3)
	if err != nil {
		return JavaRuntime{}, err
	}
	dest := filepath.Join(r.Root, kind, strconv.Itoa(major))
	if err := os.RemoveAll(dest); err != nil {
		return JavaRuntime{}, err
	}
	if err := os.Rename(home, dest); err != nil {
		return JavaRuntime{}, err
	}
	jr, ok := r.findManaged(kind, major)
	if !ok {
		return JavaRuntime{}, fmt.Errorf("downloaded Java %d, but its java binary was not found", major)
	}
	if emit != nil {
		emit(Progress{Stage: "java", Message: fmt.Sprintf("Java %d ready.", major)})
	}
	return jr, nil
}

func findJavaHome(root, binary string, maxDepth int) (string, error) {
	var found string
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if found != "" {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		depth := 0
		if rel != "." {
			depth = strings.Count(filepath.ToSlash(rel), "/") + 1
		}
		if d.IsDir() && depth <= maxDepth {
			if _, err := os.Stat(filepath.Join(p, "bin", binary)); err == nil {
				found = p
				return filepath.SkipDir
			}
		}
		if d.IsDir() && depth > maxDepth {
			return filepath.SkipDir
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if found == "" {
		return "", fmt.Errorf("java binary not found in archive")
	}
	return found, nil
}

func extractTarGz(archivePath, dest string, maxFiles int, maxBytes int64) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	var files int
	var total int64
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		files++
		if files > maxFiles {
			return errors.New("archive has too many entries")
		}
		name := strings.TrimPrefix(hdr.Name, "./")
		if name == "" || name == "." {
			continue
		}
		target, err := safeArchivePath(dest, name)
		if err != nil {
			return err
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg, tar.TypeRegA:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			mode := os.FileMode(hdr.Mode) & 0o777
			if mode == 0 {
				mode = 0o644
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
			if err != nil {
				return err
			}
			n, copyErr := io.Copy(out, io.LimitReader(tr, maxBytes-total+1))
			total += n
			closeErr := out.Close()
			if total > maxBytes {
				return errors.New("archive expands beyond the size limit")
			}
			if copyErr != nil {
				return copyErr
			}
			if closeErr != nil {
				return closeErr
			}
		default:
			// Skip symlinks, hardlinks and special entries in runtime archives.
		}
	}
	return nil
}

func extractZipArchive(archivePath, dest string, maxFiles int, maxBytes int64) error {
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return err
	}
	defer zr.Close()
	if len(zr.File) > maxFiles {
		return errors.New("archive has too many entries")
	}
	var total int64
	for _, f := range zr.File {
		name := strings.TrimPrefix(strings.ReplaceAll(f.Name, "\\", "/"), "./")
		if name == "" || strings.HasSuffix(name, "/") {
			continue
		}
		if f.Mode()&os.ModeSymlink != 0 {
			continue
		}
		target, err := safeArchivePath(dest, name)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
		if err != nil {
			rc.Close()
			return err
		}
		n, copyErr := io.Copy(out, io.LimitReader(rc, maxBytes-total+1))
		total += n
		closeErr := out.Close()
		rc.Close()
		if total > maxBytes {
			return errors.New("archive expands beyond the size limit")
		}
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return nil
}

func safeArchivePath(dest, name string) (string, error) {
	if strings.ContainsRune(name, 0) || strings.HasPrefix(name, "/") {
		return "", fmt.Errorf("unsafe archive entry %q", name)
	}
	clean := filepath.Clean(filepath.FromSlash(name))
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("unsafe archive entry %q", name)
	}
	destAbs, err := filepath.Abs(dest)
	if err != nil {
		return "", err
	}
	target := filepath.Join(destAbs, clean)
	rel, err := filepath.Rel(destAbs, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("unsafe archive entry %q", name)
	}
	return target, nil
}
