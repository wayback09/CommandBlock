package generator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"dev.servebuilder.app/internal/model"
	"dev.servebuilder.app/internal/server"
	"dev.servebuilder.app/internal/workspace"
)

type projectMeta struct {
	Slug          string       `json:"slug"`
	Name          string       `json:"name"`
	Platform      model.Loader `json:"platform"`
	Target        string       `json:"target"`
	JavaMajor     int          `json:"java_major"`
	MCVersion     string       `json:"mc_version"`
	LoaderVersion string       `json:"loader_version"`
	Class         string       `json:"class"`
}

type Builder struct {
	Runtime            *server.Runtime
	CacheDir           string
	Client             *http.Client
	GradleVersion      string
	GradleBaseURL      string
	GradlePath         string
	FabricLoomVersion  string
	NeoForgeMDKVersion string
	RunCmd             func(ctx context.Context, dir string, env []string, name string, args ...string) ([]byte, error)
	Emit               func(server.Progress)
}

func NewBuilder(rt *server.Runtime, cacheDir string) *Builder {
	if cacheDir == "" {
		cacheDir = filepath.Join(os.TempDir(), "serve-builder-cache")
	}
	return &Builder{
		Runtime:            rt,
		CacheDir:           cacheDir,
		Client:             server.HTTPClient(),
		GradleVersion:      "8.10.2",
		GradleBaseURL:      "https://services.gradle.org/distributions",
		FabricLoomVersion:  "1.7-SNAPSHOT",
		NeoForgeMDKVersion: "2.0.151",
		RunCmd: func(ctx context.Context, dir string, env []string, name string, args ...string) ([]byte, error) {
			cmd := exec.CommandContext(ctx, name, args...)
			cmd.Dir = dir
			if env != nil {
				cmd.Env = env
			}
			return server.RunLogged(cmd)
		},
	}
}

func (b *Builder) emit(msg string) { b.progress(server.Progress{Message: msg}) }

func (b *Builder) progress(p server.Progress) {
	if b.Emit != nil {
		b.Emit(p)
	}
}

func firstTwoParts(v string) string {
	parts := strings.Split(v, ".")
	if len(parts) >= 2 {
		return parts[0] + "." + parts[1]
	}
	return v
}

func nextMinorMC(v string) string {
	parts := strings.Split(v, ".")
	if len(parts) >= 2 {
		if minor, err := strconv.Atoi(parts[1]); err == nil {
			return parts[0] + "." + strconv.Itoa(minor+1)
		}
	}
	return v
}

func sourceRoot(workspaceDir, slug string) string {
	return filepath.Join(workspaceDir, "plugins-src", slug)
}

func (b *Builder) metaPath(workspaceDir, slug string) string {
	return filepath.Join(sourceRoot(workspaceDir, slug), "commandblock.json")
}

func (b *Builder) templateFiles(meta projectMeta, javaMajor int, loomVersion, mdkVersion string) ([]templateFile, map[string]string, error) {
	javaV := strconv.Itoa(javaMajor)
	// Minecraft 26.1 brought year-based versions, Java 25 and unobfuscated jars.
	modern := javaMajor >= 25
	apiVersion := meta.MCVersion + "-R0.1-SNAPSHOT"
	if modern {
		apiVersion = meta.MCVersion + ".build.+"
	}
	vars := templateVars(
		meta.Slug, meta.Name, string(meta.Platform), meta.MCVersion, meta.LoaderVersion,
		apiVersion, firstTwoParts(meta.MCVersion), javaV, nextMinorMC(meta.MCVersion),
	)
	vars["{{LOOM_ID}}"], vars["{{LOOM}}"] = "fabric-loom", loomVersion
	vars["{{MAPPINGS}}"], vars["{{MOD_IMPL}}"] = "    mappings loom.officialMojangMappings()\n", "modImplementation"
	if modern {
		vars["{{LOOM_ID}}"], vars["{{LOOM}}"] = "net.fabricmc.fabric-loom", "1.20.2"
		vars["{{MAPPINGS}}"], vars["{{MOD_IMPL}}"] = "", "implementation"
	}
	vars["{{MDK}}"] = mdkVersion
	pkgPath := filepath.Join(strings.Split("dev.commandblock.generated", ".")...)
	mainJava := filepath.Join("src", "main", "java", pkgPath, meta.Class+".java")
	switch meta.Platform {
	case model.LoaderPaper:
		return []templateFile{
			{"settings.gradle", paperSettingsGradle},
			{"build.gradle", paperBuildGradle},
			{filepath.Join("src", "main", "resources", "plugin.yml"), paperPluginYML},
			{mainJava, paperMainJava},
		}, vars, nil
	case model.LoaderFabric:
		if strings.TrimSpace(meta.LoaderVersion) == "" {
			return nil, nil, errors.New("Fabric loader version is not known yet")
		}
		return []templateFile{
			{"settings.gradle", fabricSettingsGradle},
			{"build.gradle", fabricBuildGradle},
			{filepath.Join("src", "main", "resources", "fabric.mod.json"), fabricModJSON},
			{mainJava, fabricMainJava},
		}, vars, nil
	case model.LoaderNeoForge:
		if strings.TrimSpace(meta.LoaderVersion) == "" {
			return nil, nil, errors.New("NeoForge version is not known yet")
		}
		return []templateFile{
			{"settings.gradle", neoforgeSettingsGradle},
			{"build.gradle", neoforgeBuildGradle},
			{filepath.Join("src", "main", "resources", "META-INF", "neoforge.mods.toml"), neoforgeModsTOML},
			{mainJava, neoforgeMainJava},
		}, vars, nil
	}
	return nil, nil, fmt.Errorf("unsupported generated platform %q", meta.Platform)
}

func (b *Builder) Scaffold(workspaceDir string, item model.GeneratedItem, sw model.SoftwareState) error {
	if !model.ValidSlug(item.Slug) {
		return fmt.Errorf("invalid generated item slug %q", item.Slug)
	}
	if item.Platform == "" {
		item.Platform = sw.Loader
	}
	if item.Target == "" {
		item.Target = item.Platform.TargetDir()
	}
	if item.Platform != sw.Loader {
		return fmt.Errorf("generated item %s targets %s, but the server is %s", item.Slug, item.Platform, sw.Loader)
	}
	meta := projectMeta{
		Slug:          item.Slug,
		Name:          item.Name,
		Platform:      item.Platform,
		Target:        item.Target,
		JavaMajor:     sw.JavaMajor,
		MCVersion:     sw.MCVersion,
		LoaderVersion: sw.LoaderVersion,
		Class:         className(item.Slug, string(item.Platform)),
	}
	if meta.JavaMajor == 0 {
		meta.JavaMajor = 21
	}
	if meta.Name == "" {
		meta.Name = item.Name
	}
	if meta.Name == "" {
		meta.Name = item.Slug
	}
	files, vars, err := b.templateFiles(meta, meta.JavaMajor, b.FabricLoomVersion, b.NeoForgeMDKVersion)
	if err != nil {
		return err
	}
	root := sourceRoot(workspaceDir, item.Slug)
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	for _, f := range files {
		target := filepath.Join(root, f.Rel)
		if _, err := os.Stat(target); err == nil {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		content := applyTemplate(f.Raw, vars)
		if err := workspace.WriteFileAtomic(target, []byte(content), 0o644); err != nil {
			return err
		}
	}
	metaPath := filepath.Join(root, "commandblock.json")
	if _, err := os.Stat(metaPath); errors.Is(err, os.ErrNotExist) {
		data, _ := json.MarshalIndent(meta, "", "  ")
		if err := workspace.WriteFileAtomic(metaPath, data, 0o644); err != nil {
			return err
		}
	}
	return nil
}

func fetchText(ctx context.Context, client *http.Client, urlStr string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, urlStr, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "CommandBlock/0.1.0 (desktop app)")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("GET %s: HTTP %d", urlStr, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

func (b *Builder) gradleBinary(ctx context.Context, javaMajor int) (string, error) {
	if b.GradlePath != "" {
		return b.GradlePath, nil
	}
	version := b.GradleVersion
	if version == "" {
		version = "8.10.2"
	}
	if javaMajor >= 25 {
		version = "9.9.4" // Gradle 8 cannot run on Java 25
	}
	binName := "gradle"
	if filepath.Separator == '\\' {
		binName = "gradle.bat"
	}
	gradleDir := filepath.Join(b.CacheDir, "gradle-"+version)
	bin := filepath.Join(gradleDir, "bin", binName)
	if _, err := os.Stat(bin); err == nil {
		return bin, nil
	}
	if err := os.MkdirAll(b.CacheDir, 0o755); err != nil {
		return "", err
	}
	urlStr := strings.TrimRight(b.GradleBaseURL, "/") + "/gradle-" + version + "-bin.zip"
	b.emit("Downloading build tool (Gradle " + version + ")")
	sha, err := fetchText(ctx, b.Client, urlStr+".sha256")
	if err != nil {
		return "", fmt.Errorf("gradle checksum: %w", err)
	}
	sha = strings.Fields(sha)[0]
	zipPath := filepath.Join(b.CacheDir, "gradle-"+version+"-bin.zip")
	if err := server.DownloadFile(ctx, b.Client, urlStr, zipPath, sha, "", b.progress); err != nil {
		return "", fmt.Errorf("gradle download: %w", err)
	}
	tmp := filepath.Join(b.CacheDir, fmt.Sprintf(".gradle-unzip-%d", time.Now().UnixNano()))
	if _, err := workspace.ExtractZip(zipPath, tmp, 10000, 512<<20); err != nil {
		os.RemoveAll(tmp)
		return "", fmt.Errorf("gradle unzip: %w", err)
	}
	_ = os.RemoveAll(gradleDir)
	if err := os.Rename(filepath.Join(tmp, "gradle-"+version), gradleDir); err != nil {
		os.RemoveAll(tmp)
		return "", fmt.Errorf("gradle install: %w", err)
	}
	os.RemoveAll(tmp)
	if _, err := os.Stat(bin); err != nil {
		return "", errors.New("gradle binary missing after extraction")
	}
	if err := os.Chmod(bin, 0o755); err != nil {
		return "", fmt.Errorf("make gradle executable: %w", err)
	}
	return bin, nil
}

type BuildResult struct {
	Slug      string `json:"slug"`
	Output    string `json:"output"`
	JARName   string `json:"jar_name,omitempty"`
	JARPath   string `json:"jar_path,omitempty"`
	Target    string `json:"target,omitempty"`
	Installed bool   `json:"installed"`
}

func (b *Builder) Build(ctx context.Context, workspaceDir string, slug string) (BuildResult, error) {
	var res BuildResult
	res.Slug = slug
	metaPath := b.metaPath(workspaceDir, slug)
	data, err := os.ReadFile(metaPath)
	if err != nil {
		return res, fmt.Errorf("generated project %q was not scaffolded: %w", slug, err)
	}
	var meta projectMeta
	if err := json.Unmarshal(data, &meta); err != nil {
		return res, fmt.Errorf("read generated project metadata: %w", err)
	}
	if meta.JavaMajor == 0 {
		meta.JavaMajor = 21
	}
	javaMajor := meta.JavaMajor
	b.emit("Preparing Java " + strconv.Itoa(javaMajor))
	jr, err := b.Runtime.EnsureJDK(ctx, javaMajor, b.progress)
	if err != nil {
		return res, err
	}
	gradle, err := b.gradleBinary(ctx, javaMajor)
	if err != nil {
		return res, err
	}
	projDir := sourceRoot(workspaceDir, slug)
	env := append(os.Environ(),
		"JAVA_HOME="+jr.HomeDir,
		"PATH="+filepath.Join(jr.HomeDir, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"),
	)
	b.emit("Compiling " + meta.Name)
	out, runErr := b.RunCmd(ctx, projDir, env, gradle, "--no-daemon", "--console=plain", "build", "-x", "test")
	res.Output = tail(out)
	if runErr != nil {
		return res, fmt.Errorf("build failed for %s: %w", meta.Name, runErr)
	}
	libsDir := filepath.Join(projDir, "build", "libs")
	entries, err := os.ReadDir(libsDir)
	if err != nil {
		return res, fmt.Errorf("build produced no jars: %w", err)
	}
	var jars []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasSuffix(strings.ToLower(name), ".jar") {
			continue
		}
		lower := strings.ToLower(name)
		if strings.HasSuffix(lower, "-sources.jar") || strings.HasSuffix(lower, "-javadoc.jar") ||
			strings.HasSuffix(lower, "-plain.jar") || strings.Contains(lower, "-dev") {
			continue
		}
		jars = append(jars, name)
	}
	if len(jars) == 0 {
		return res, errors.New("build finished but no plugin/mod jar was produced")
	}
	sort.Slice(jars, func(i, j int) bool {
		fi, _ := os.Stat(filepath.Join(libsDir, jars[i]))
		fj, _ := os.Stat(filepath.Join(libsDir, jars[j]))
		if fi != nil && fj != nil {
			return fi.ModTime().After(fj.ModTime())
		}
		return jars[i] < jars[j]
	})
	res.JARName = jars[0]
	res.JARPath = filepath.Join(libsDir, res.JARName)
	res.Target = meta.Target
	if res.Target == "" {
		res.Target = meta.Platform.TargetDir()
	}
	res.Installed = false
	return res, nil
}

func (b *Builder) BuildAndInstall(ctx context.Context, store *workspace.Store, projectID, slug string) (BuildResult, error) {
	res, err := b.Build(ctx, store.WorkspaceDir(projectID), slug)
	if err != nil {
		return res, err
	}
	target := res.Target
	if target == "" {
		target = "plugins"
	}
	rel := target + "/" + res.JARName
	dst, err := store.WorkspacePath(projectID, rel)
	if err != nil {
		return res, err
	}
	if err := workspace.CopyFile(res.JARPath, dst, 0o644); err != nil {
		return res, err
	}
	owner := strings.TrimSuffix(res.JARName, ".jar")
	if err := store.RecordManaged(projectID, rel, "jar", owner); err != nil {
		return res, err
	}
	res.JARPath = rel
	res.Installed = true
	return res, nil
}

func tail(out []byte) string {
	s := strings.TrimRight(string(out), "\n")
	lines := strings.Split(s, "\n")
	if len(lines) > 160 {
		lines = lines[len(lines)-160:]
	}
	res := strings.Join(lines, "\n")
	if len(res) > 12000 {
		res = res[len(res)-12000:]
	}
	return res
}
