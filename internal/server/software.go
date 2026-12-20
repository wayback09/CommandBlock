package server

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"dev.servebuilder.app/internal/model"
	"dev.servebuilder.app/internal/workspace"
)

type Manager struct {
	Client        *http.Client
	Runtime       *Runtime
	PaperAPI      string
	FabricMeta    string
	NeoForgeMaven string
	RunCmd        func(ctx context.Context, dir string, env []string, name string, args ...string) ([]byte, error)
}

func NewManager(rt *Runtime, client *http.Client) *Manager {
	if client == nil {
		client = HTTPClient()
	}
	m := &Manager{
		Client:        client,
		Runtime:       rt,
		PaperAPI:      "https://api.papermc.io/v2",
		FabricMeta:    "https://meta.fabricmc.net/v2",
		NeoForgeMaven: "https://maven.neoforged.net/releases",
	}
	m.RunCmd = func(ctx context.Context, dir string, env []string, name string, args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Dir = dir
		if env != nil {
			cmd.Env = env
		}
		return cmd.CombinedOutput()
	}
	return m
}

func JavaMajorFor(mcVersion string) int {
	v := strings.TrimPrefix(strings.TrimSpace(mcVersion), "v")
	if v == "" || v == "latest" {
		return 21
	}
	parts := strings.Split(v, ".")
	if len(parts) < 2 || parts[0] != "1" {
		return 21
	}
	minor, err := strconv.Atoi(parts[1])
	if err != nil {
		return 21
	}
	patch := 0
	if len(parts) > 2 {
		patch, _ = strconv.Atoi(strings.Split(parts[2], "-")[0])
	}
	switch {
	case minor > 20 || (minor == 20 && patch >= 5):
		return 21
	case minor >= 17:
		return 17
	case minor >= 12:
		return 11
	default:
		return 8
	}
}

func compareVersions(a, b string) int {
	pa := strings.Split(a, ".")
	pb := strings.Split(b, ".")
	n := len(pa)
	if len(pb) > n {
		n = len(pb)
	}
	for i := 0; i < n; i++ {
		sa, sb := "0", "0"
		if i < len(pa) {
			sa = pa[i]
		}
		if i < len(pb) {
			sb = pb[i]
		}
		na, ea := strconv.Atoi(sa)
		nb, eb := strconv.Atoi(sb)
		switch {
		case ea == nil && eb == nil:
			if na != nb {
				if na < nb {
					return -1
				}
				return 1
			}
		case ea == nil && eb != nil:
			return 1
		case ea != nil && eb == nil:
			return -1
		default:
			if c := strings.Compare(sa, sb); c != 0 {
				return c
			}
		}
	}
	return 0
}

func maxVersion(list []string) string {
	best := ""
	for _, v := range list {
		if best == "" || compareVersions(v, best) > 0 {
			best = v
		}
	}
	return best
}

func (m *Manager) ResolveSoftware(ctx context.Context, loader model.Loader, mcVersion, loaderVersion string) (model.ServerSoftware, error) {
	mcVersion = strings.TrimSpace(mcVersion)
	if mcVersion == "" {
		mcVersion = "latest"
	}
	switch loader {
	case model.LoaderPaper:
		return m.resolvePaper(ctx, mcVersion, loaderVersion)
	case model.LoaderFabric:
		return m.resolveFabric(ctx, mcVersion, loaderVersion)
	case model.LoaderNeoForge:
		return m.resolveNeoForge(ctx, mcVersion, loaderVersion)
	}
	return model.ServerSoftware{}, fmt.Errorf("unsupported server platform %q", loader)
}

func (m *Manager) resolvePaper(ctx context.Context, mcVersion, buildOverride string) (model.ServerSoftware, error) {
	base := strings.TrimRight(m.PaperAPI, "/")
	var project struct {
		Versions []string `json:"versions"`
	}
	if err := GetJSON(ctx, m.Client, base+"/projects/paper", &project); err != nil {
		return model.ServerSoftware{}, fmt.Errorf("paper versions: %w", err)
	}
	chosen := ""
	if mcVersion == "" || mcVersion == "latest" {
		chosen = maxVersion(project.Versions)
	} else {
		for _, v := range project.Versions {
			if v == mcVersion {
				chosen = v
				break
			}
		}
	}
	if chosen == "" {
		return model.ServerSoftware{}, fmt.Errorf("Paper does not have Minecraft %s (available: %s)", mcVersion, strings.Join(project.Versions, ", "))
	}
	var info struct {
		Builds []int `json:"builds"`
	}
	if err := GetJSON(ctx, m.Client, base+"/projects/paper/versions/"+url.PathEscape(chosen), &info); err != nil {
		return model.ServerSoftware{}, fmt.Errorf("paper builds: %w", err)
	}
	if len(info.Builds) == 0 {
		return model.ServerSoftware{}, fmt.Errorf("paper %s has no builds yet", chosen)
	}
	build := 0
	if buildOverride != "" {
		want, err := strconv.Atoi(strings.TrimSpace(buildOverride))
		if err != nil {
			return model.ServerSoftware{}, fmt.Errorf("invalid Paper build %q", buildOverride)
		}
		for _, b := range info.Builds {
			if b == want {
				build = b
				break
			}
		}
		if build == 0 {
			return model.ServerSoftware{}, fmt.Errorf("Paper %s does not have build %s", chosen, buildOverride)
		}
	} else {
		for _, b := range info.Builds {
			if b > build {
				build = b
			}
		}
	}
	buildURL := fmt.Sprintf("%s/projects/paper/versions/%s/builds/%d", base, url.PathEscape(chosen), build)
	var buildInfo struct {
		Downloads struct {
			Application struct {
				Name   string `json:"name"`
				SHA256 string `json:"sha256"`
			} `json:"application"`
		} `json:"downloads"`
	}
	if err := GetJSON(ctx, m.Client, buildURL, &buildInfo); err != nil {
		return model.ServerSoftware{}, fmt.Errorf("paper build %d: %w", build, err)
	}
	if buildInfo.Downloads.Application.Name == "" {
		return model.ServerSoftware{}, fmt.Errorf("paper build %d has no application download", build)
	}
	return model.ServerSoftware{
		Loader:    model.LoaderPaper,
		MCVersion: chosen,
		Build:     strconv.Itoa(build),
		URL:       buildURL + "/downloads/" + url.PathEscape(buildInfo.Downloads.Application.Name),
		Checksum:  buildInfo.Downloads.Application.SHA256,
		JavaMajor: JavaMajorFor(chosen),
	}, nil
}

type fabricVersionInfo struct {
	Version string `json:"version"`
	Stable  bool   `json:"stable"`
}

func (m *Manager) resolveFabric(ctx context.Context, mcVersion, loaderVersion string) (model.ServerSoftware, error) {
	base := strings.TrimRight(m.FabricMeta, "/")
	var games []fabricVersionInfo
	if err := GetJSON(ctx, m.Client, base+"/versions/game", &games); err != nil {
		return model.ServerSoftware{}, fmt.Errorf("fabric game versions: %w", err)
	}
	if len(games) == 0 {
		return model.ServerSoftware{}, errors.New("fabric returned no game versions")
	}
	game := ""
	if mcVersion == "" || mcVersion == "latest" {
		for _, g := range games {
			if g.Stable {
				game = g.Version
				break
			}
		}
		if game == "" {
			game = games[0].Version
		}
	} else {
		for _, g := range games {
			if g.Version == mcVersion {
				game = g.Version
				break
			}
		}
	}
	if game == "" {
		return model.ServerSoftware{}, fmt.Errorf("Fabric does not support Minecraft %s", mcVersion)
	}
	var loaders []fabricVersionInfo
	if err := GetJSON(ctx, m.Client, base+"/versions/loader", &loaders); err != nil {
		return model.ServerSoftware{}, fmt.Errorf("fabric loader versions: %w", err)
	}
	loader := strings.TrimSpace(loaderVersion)
	if loader == "" {
		for _, l := range loaders {
			if l.Stable {
				loader = l.Version
				break
			}
		}
		if loader == "" && len(loaders) > 0 {
			loader = loaders[0].Version
		}
	}
	if loader == "" {
		return model.ServerSoftware{}, errors.New("fabric returned no loader versions")
	}
	var installers []fabricVersionInfo
	if err := GetJSON(ctx, m.Client, base+"/versions/installer", &installers); err != nil {
		return model.ServerSoftware{}, fmt.Errorf("fabric installer versions: %w", err)
	}
	installer := ""
	for _, i := range installers {
		if i.Stable {
			installer = i.Version
			break
		}
	}
	if installer == "" && len(installers) > 0 {
		installer = installers[0].Version
	}
	if installer == "" {
		return model.ServerSoftware{}, errors.New("fabric returned no installer versions")
	}
	serverURL := fmt.Sprintf("%s/versions/loader/%s/%s/%s/server/jar", base, url.PathEscape(game), url.PathEscape(loader), url.PathEscape(installer))
	return model.ServerSoftware{
		Loader:        model.LoaderFabric,
		MCVersion:     game,
		LoaderVersion: loader,
		Build:         installer,
		URL:           serverURL,
		JavaMajor:     JavaMajorFor(game),
	}, nil
}

func neoForgePrefix(mcVersion string) string {
	s := strings.TrimPrefix(mcVersion, "1.")
	parts := strings.Split(s, ".")
	if len(parts) == 1 {
		return parts[0] + ".0."
	}
	return parts[0] + "." + parts[1] + "."
}

func (m *Manager) resolveNeoForge(ctx context.Context, mcVersion, versionOverride string) (model.ServerSoftware, error) {
	base := strings.TrimRight(m.NeoForgeMaven, "/")
	metaURL := base + "/net/neoforged/neoforge/maven-metadata.xml"
	req, err := newRequest(ctx, metaURL)
	if err != nil {
		return model.ServerSoftware{}, err
	}
	resp, err := m.Client.Do(req)
	if err != nil {
		return model.ServerSoftware{}, fmt.Errorf("neoforge metadata: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return model.ServerSoftware{}, fmt.Errorf("neoforge metadata: HTTP %d", resp.StatusCode)
	}
	var meta struct {
		Versions []string `xml:"versioning>versions>version"`
	}
	if err := xml.NewDecoder(resp.Body).Decode(&meta); err != nil {
		return model.ServerSoftware{}, fmt.Errorf("parse neoforge metadata: %w", err)
	}
	prefix := ""
	if mcVersion != "" && mcVersion != "latest" {
		prefix = neoForgePrefix(mcVersion)
	}
	var candidates []string
	for _, v := range meta.Versions {
		if versionOverride != "" {
			if v == versionOverride {
				candidates = append(candidates, v)
			}
			continue
		}
		if prefix == "" || strings.HasPrefix(v, prefix) {
			candidates = append(candidates, v)
		}
	}
	if len(candidates) == 0 {
		return model.ServerSoftware{}, fmt.Errorf("no NeoForge version found for Minecraft %s", mcVersion)
	}
	ver := maxVersion(candidates)
	mc := mcVersion
	if mc == "" || mc == "latest" {
		parts := strings.Split(ver, ".")
		if len(parts) >= 2 {
			mc = "1." + parts[0]
			if parts[1] != "0" {
				mc += "." + parts[1]
			}
		}
	}
	installerURL := fmt.Sprintf("%s/net/neoforged/neoforge/%s/neoforge-%s-installer.jar", base, url.PathEscape(ver), url.PathEscape(ver))
	return model.ServerSoftware{
		Loader:        model.LoaderNeoForge,
		MCVersion:     mc,
		LoaderVersion: ver,
		Build:         ver,
		URL:           installerURL,
		JavaMajor:     JavaMajorFor(mc),
	}, nil
}

func tailLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	out := strings.Join(lines, "\n")
	if len(out) > 4000 {
		out = out[len(out)-4000:]
	}
	return out
}

func (m *Manager) InstallSoftware(ctx context.Context, store *workspace.Store, projectID string, sw model.ServerSoftware, emit func(Progress)) (model.SoftwareState, error) {
	if emit == nil {
		emit = func(Progress) {}
	}
	if sw.JavaMajor == 0 {
		sw.JavaMajor = JavaMajorFor(sw.MCVersion)
	}
	switch sw.Loader {
	case model.LoaderPaper, model.LoaderFabric:
		dest, err := store.WorkspacePath(projectID, "server.jar")
		if err != nil {
			return model.SoftwareState{}, err
		}
		emit(Progress{Stage: "server", Message: "Downloading " + sw.Loader.Label() + " " + sw.MCVersion})
		if err := DownloadFile(ctx, m.Client, sw.URL, dest, sw.Checksum, "", func(p Progress) {
			p.Stage = "server"
			emit(p)
		}); err != nil {
			return model.SoftwareState{}, err
		}
		info, err := os.Stat(dest)
		if err != nil || info.Size() == 0 {
			return model.SoftwareState{}, errors.New("downloaded server jar is empty")
		}
		if err := store.RecordManaged(projectID, "server.jar", "server", "server"); err != nil {
			return model.SoftwareState{}, err
		}
		state := model.SoftwareState{
			Loader:        sw.Loader,
			MCVersion:     sw.MCVersion,
			LoaderVersion: sw.LoaderVersion,
			JavaMajor:     sw.JavaMajor,
			LaunchKind:    model.LaunchJar,
			LaunchFile:    "server.jar",
		}
		if err := store.WriteStateJSON(projectID, "software.json", state); err != nil {
			return model.SoftwareState{}, err
		}
		emit(Progress{Stage: "server", Message: sw.Loader.Label() + " " + sw.MCVersion + " installed"})
		return state, nil
	case model.LoaderNeoForge:
		return m.installNeoForge(ctx, store, projectID, sw, emit)
	}
	return model.SoftwareState{}, fmt.Errorf("unsupported server platform %q", sw.Loader)
}

func (m *Manager) installNeoForge(ctx context.Context, store *workspace.Store, projectID string, sw model.ServerSoftware, emit func(Progress)) (model.SoftwareState, error) {
	emit(Progress{Stage: "java", Message: "Preparing Java " + strconv.Itoa(sw.JavaMajor)})
	jr, err := m.Runtime.EnsureJava(ctx, sw.JavaMajor, func(msg string) {
		emit(Progress{Stage: "java", Message: msg})
	})
	if err != nil {
		return model.SoftwareState{}, err
	}
	installer := filepath.Join(store.StateDir(projectID), "downloads", "neoforge-installer.jar")
	emit(Progress{Stage: "server", Message: "Downloading NeoForge " + sw.LoaderVersion})
	if err := DownloadFile(ctx, m.Client, sw.URL, installer, "", "", func(p Progress) {
		p.Stage = "server"
		emit(p)
	}); err != nil {
		return model.SoftwareState{}, err
	}
	emit(Progress{Stage: "server", Message: "Installing NeoForge (this can take a minute)"})
	env := append(os.Environ(),
		"JAVA_HOME="+jr.HomeDir,
		"PATH="+filepath.Join(jr.HomeDir, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"),
	)
	out, err := m.RunCmd(ctx, store.WorkspaceDir(projectID), env, jr.JavaPath, "-jar", installer, "--installServer")
	if err != nil {
		return model.SoftwareState{}, fmt.Errorf("NeoForge installer failed: %w\n%s", err, tailLines(string(out), 20))
	}
	ws := store.WorkspaceDir(projectID)
	runSh := filepath.Join(ws, "run.sh")
	runBat := filepath.Join(ws, "run.bat")
	launchFile := ""
	launchKind := model.LaunchScript
	switch {
	case runtime.GOOS == "windows":
		if _, err := os.Stat(runBat); err == nil {
			launchFile = "run.bat"
		}
	case true:
		if _, err := os.Stat(runSh); err == nil {
			_ = os.Chmod(runSh, 0o755)
			launchFile = "run.sh"
		}
	}
	if launchFile == "" {
		if _, err := os.Stat(runSh); err == nil {
			_ = os.Chmod(runSh, 0o755)
			launchFile = "run.sh"
		} else if _, err := os.Stat(runBat); err == nil {
			launchFile = "run.bat"
		}
	}
	if launchFile == "" {
		return model.SoftwareState{}, errors.New("NeoForge installer did not create run.sh or run.bat")
	}
	jvmArgs := filepath.Join(ws, "user_jvm_args.txt")
	if _, err := os.Stat(jvmArgs); errors.Is(err, os.ErrNotExist) {
		if err := workspace.WriteFileAtomic(jvmArgs, []byte("# Memory settings are managed by CommandBlock\n-Xmx2G\n"), 0o644); err != nil {
			return model.SoftwareState{}, err
		}
	}
	var rootFiles []string
	entries, err := os.ReadDir(ws)
	if err != nil {
		return model.SoftwareState{}, err
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() {
			continue
		}
		switch {
		case name == "run.sh" || name == "run.bat" || name == "user_jvm_args.txt" || strings.HasSuffix(name, ".jar"):
			rootFiles = append(rootFiles, name)
		}
	}
	if err := store.RecordManagedBulk(projectID, rootFiles, "runtime", "server"); err != nil {
		return model.SoftwareState{}, err
	}
	if _, err := store.RecordManagedTree(projectID, "libraries", "runtime", "server"); err != nil {
		return model.SoftwareState{}, err
	}
	state := model.SoftwareState{
		Loader:        sw.Loader,
		MCVersion:     sw.MCVersion,
		LoaderVersion: sw.LoaderVersion,
		JavaMajor:     sw.JavaMajor,
		LaunchKind:    launchKind,
		LaunchFile:    launchFile,
	}
	if err := store.WriteStateJSON(projectID, "software.json", state); err != nil {
		return model.SoftwareState{}, err
	}
	emit(Progress{Stage: "server", Message: "NeoForge " + sw.LoaderVersion + " installed"})
	return state, nil
}
