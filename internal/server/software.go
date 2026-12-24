package server

import (
	"cmp"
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
	"slices"
	"strconv"
	"strings"
	"time"

	"dev.servebuilder.app/internal/applog"
	"dev.servebuilder.app/internal/model"
	"dev.servebuilder.app/internal/netx"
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
		PaperAPI:      "https://fill.papermc.io/v3",
		FabricMeta:    "https://meta.fabricmc.net/v2",
		NeoForgeMaven: "https://maven.neoforged.net/releases",
	}
	m.RunCmd = func(ctx context.Context, dir string, env []string, name string, args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Dir = dir
		if env != nil {
			cmd.Env = env
		}
		return RunLogged(cmd)
	}
	return m
}

// RunLogged runs a helper program and records its output.
func RunLogged(cmd *exec.Cmd) ([]byte, error) {
	start := time.Now()
	applog.Info("run", strings.Join(cmd.Args, " "), "dir", cmd.Dir)
	out, err := cmd.CombinedOutput()
	applog.Result("run", filepath.Base(cmd.Path)+" finished", err, "took", time.Since(start), "output", tailLines(string(out), 40))
	return out, err
}

func JavaMajorFor(mcVersion string) int {
	v := strings.TrimPrefix(strings.TrimSpace(mcVersion), "v")
	if v == "" || v == "latest" {
		return 21
	}
	parts := strings.Split(v, ".")
	if leadingInt(parts[0]) >= 26 { // year-based versions, from 26.1
		return 25
	}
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

func leadingInt(s string) int {
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			break
		}
		n = n*10 + int(r-'0')
	}
	return n
}

func isPrerelease(v string) bool { return strings.Contains(v, "-") }

// compareVersions orders dotted versions; a pre-release sorts before its release.
func compareVersions(a, b string) int {
	na, sa, _ := strings.Cut(a, "-")
	nb, sb, _ := strings.Cut(b, "-")
	pa, pb := strings.Split(na, "."), strings.Split(nb, ".")
	for i := 0; i < max(len(pa), len(pb)); i++ {
		x, y := 0, 0
		if i < len(pa) {
			x = leadingInt(pa[i])
		}
		if i < len(pb) {
			y = leadingInt(pb[i])
		}
		if x != y {
			return cmp.Compare(x, y)
		}
	}
	switch {
	case sa == sb:
		return 0
	case sa == "":
		return 1
	case sb == "":
		return -1
	}
	return strings.Compare(sa, sb)
}

// preferStable drops pre-releases when at least one release is available.
func preferStable(list []string) []string {
	var stable []string
	for _, v := range list {
		if !isPrerelease(v) {
			stable = append(stable, v)
		}
	}
	if len(stable) > 0 {
		return stable
	}
	return list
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

type paperBuild struct {
	ID        int    `json:"id"`
	Channel   string `json:"channel"`
	Downloads map[string]struct {
		Name      string `json:"name"`
		URL       string `json:"url"`
		Checksums struct {
			SHA256 string `json:"sha256"`
		} `json:"checksums"`
	} `json:"downloads"`
}

// newestPaperBuild returns the newest stable build, or the newest of any kind.
func newestPaperBuild(builds []paperBuild) (best paperBuild, stable bool) {
	for _, b := range builds {
		s := b.Channel == "STABLE" || b.Channel == "RECOMMENDED"
		if best.ID == 0 || (s && !stable) || (s == stable && b.ID > best.ID) {
			best, stable = b, s
		}
	}
	return best, stable
}

func (m *Manager) resolvePaper(ctx context.Context, mcVersion, buildOverride string) (model.ServerSoftware, error) {
	base := strings.TrimRight(m.PaperAPI, "/") + "/projects/paper"
	var project struct {
		Versions map[string][]string `json:"versions"`
	}
	if err := GetJSON(ctx, m.Client, base, &project); err != nil {
		return model.ServerSoftware{}, fmt.Errorf("paper versions: %w", err)
	}
	var all []string
	for _, group := range project.Versions {
		all = append(all, group...)
	}
	slices.SortFunc(all, func(a, b string) int { return compareVersions(b, a) })
	releases := preferStable(all)
	buildsFor := func(v string) ([]paperBuild, error) {
		var builds []paperBuild
		if err := GetJSON(ctx, m.Client, base+"/versions/"+url.PathEscape(v)+"/builds", &builds); err != nil {
			return nil, fmt.Errorf("paper %s builds: %w", v, err)
		}
		return builds, nil
	}

	chosen := ""
	var build paperBuild
	if mcVersion == "" || mcVersion == "latest" {
		// A brand-new Minecraft version only has experimental Paper builds for a while.
		for i, v := range releases {
			if i == 8 {
				break
			}
			builds, err := buildsFor(v)
			if err != nil {
				return model.ServerSoftware{}, err
			}
			b, stable := newestPaperBuild(builds)
			if b.ID != 0 && (stable || chosen == "") {
				chosen, build = v, b
			}
			if stable {
				break
			}
		}
		if chosen == "" {
			return model.ServerSoftware{}, errors.New("Paper has no builds available")
		}
	} else {
		if !slices.Contains(all, mcVersion) {
			return model.ServerSoftware{}, fmt.Errorf("Paper does not have Minecraft %s (available: %s)", mcVersion, strings.Join(releases, ", "))
		}
		chosen = mcVersion
		builds, err := buildsFor(chosen)
		if err != nil {
			return model.ServerSoftware{}, err
		}
		if want := strings.TrimSpace(buildOverride); want != "" {
			for _, b := range builds {
				if strconv.Itoa(b.ID) == want {
					build = b
				}
			}
			if build.ID == 0 {
				return model.ServerSoftware{}, fmt.Errorf("Paper %s does not have build %s", chosen, want)
			}
		} else if build, _ = newestPaperBuild(builds); build.ID == 0 {
			return model.ServerSoftware{}, fmt.Errorf("paper %s has no builds yet", chosen)
		}
	}
	dl := build.Downloads["server:default"]
	if dl.URL == "" {
		return model.ServerSoftware{}, fmt.Errorf("paper build %d has no server download", build.ID)
	}
	return model.ServerSoftware{
		Loader:    model.LoaderPaper,
		MCVersion: chosen,
		Build:     strconv.Itoa(build.ID),
		URL:       dl.URL,
		Checksum:  dl.Checksums.SHA256,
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

// NeoForge drops the leading "1." of old Minecraft versions (1.21.4 -> 21.4.x) and
// uses all three parts of year-based ones (26.1 -> 26.1.0.x).
func neoForgePrefix(mcVersion string) string {
	if leadingInt(mcVersion) >= 26 {
		if strings.Count(mcVersion, ".") < 2 {
			mcVersion += ".0"
		}
		return mcVersion + "."
	}
	s := strings.TrimPrefix(mcVersion, "1.")
	parts := strings.Split(s, ".")
	if len(parts) == 1 {
		return parts[0] + ".0."
	}
	return parts[0] + "." + parts[1] + "."
}

func neoForgeMinecraft(ver string) string {
	parts := strings.Split(ver, ".")
	if len(parts) < 3 {
		return ""
	}
	if leadingInt(parts[0]) >= 26 {
		return strings.TrimSuffix(strings.Join(parts[:3], "."), ".0")
	}
	return strings.TrimSuffix("1."+parts[0]+"."+parts[1], ".0")
}

func (m *Manager) resolveNeoForge(ctx context.Context, mcVersion, versionOverride string) (model.ServerSoftware, error) {
	base := strings.TrimRight(m.NeoForgeMaven, "/")
	metaURL := base + "/net/neoforged/neoforge/maven-metadata.xml"
	req, err := newRequest(ctx, metaURL)
	if err != nil {
		return model.ServerSoftware{}, err
	}
	resp, err := netx.Get(m.Client, req)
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
	ver := maxVersion(preferStable(candidates))
	mc := mcVersion
	if mc == "" || mc == "latest" {
		mc = neoForgeMinecraft(ver)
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
	jr, err := m.Runtime.EnsureJava(ctx, sw.JavaMajor, emit)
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
