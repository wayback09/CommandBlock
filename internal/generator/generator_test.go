package generator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dev.servebuilder.app/internal/model"
	"dev.servebuilder.app/internal/server"
	"dev.servebuilder.app/internal/workspace"
)

func dummyRuntime(t *testing.T) *server.Runtime {
	t.Helper()
	root := t.TempDir()
	bin := filepath.Join(root, "jdk", "21", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "java"), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	rt := server.NewRuntime(root, nil)
	rt.GOOS = "linux"
	return rt
}

func TestScaffoldTemplatesAndIdempotency(t *testing.T) {
	ws := t.TempDir()
	b := NewBuilder(dummyRuntime(t), t.TempDir())
	b.GradlePath = "/fake/gradle"
	sw := model.SoftwareState{Loader: model.LoaderPaper, MCVersion: "1.21.4", JavaMajor: 21, LoaderVersion: "42"}

	item := model.GeneratedItem{
		Slug: "kit-tools", Name: "Kit Tools", Platform: model.LoaderPaper,
		Spec: "Give staff a /kit command.", Target: "plugins", Reason: "Nothing in catalog fit.",
	}
	if err := b.Scaffold(ws, item, sw); err != nil {
		t.Fatalf("Scaffold paper: %v", err)
	}
	root := filepath.Join(ws, "plugins-src", "kit-tools")
	read := func(rel string) string {
		data, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		return string(data)
	}
	if !strings.Contains(read("build.gradle"), "io.papermc.paper:paper-api:1.21.4-R0.1-SNAPSHOT") || !strings.Contains(read("build.gradle"), "VERSION_1_21") {
		t.Fatalf("paper build.gradle = %s", read("build.gradle"))
	}
	if !strings.Contains(read("src/main/resources/plugin.yml"), "main: dev.commandblock.generated.KitToolsPlugin") || !strings.Contains(read("src/main/resources/plugin.yml"), "name: 'Kit Tools'") {
		t.Fatalf("plugin.yml = %s", read("src/main/resources/plugin.yml"))
	}
	if !strings.Contains(read("src/main/java/dev/commandblock/generated/KitToolsPlugin.java"), "extends JavaPlugin") {
		t.Fatalf("main java = %s", read("src/main/java/dev/commandblock/generated/KitToolsPlugin.java"))
	}
	if !strings.Contains(read("commandblock.json"), `"slug": "kit-tools"`) {
		t.Fatalf("metadata = %s", read("commandblock.json"))
	}
	// Scaffolding again must not overwrite agent edits.
	javaRel := "src/main/java/dev/commandblock/generated/KitToolsPlugin.java"
	edited := "// edited by AI\n" + read(javaRel)
	if err := os.WriteFile(filepath.Join(root, javaRel), []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := b.Scaffold(ws, item, sw); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(read(javaRel), "// edited by AI") {
		t.Fatal("Scaffold overwrote an existing generated file")
	}

	// Invalid slug.
	if err := b.Scaffold(ws, model.GeneratedItem{Slug: "Bad Slug!", Platform: model.LoaderPaper}, sw); err == nil {
		t.Fatal("invalid slug accepted")
	}
	// Platform mismatch.
	if err := b.Scaffold(ws, model.GeneratedItem{Slug: "fabric-thing", Name: "X", Platform: model.LoaderFabric, Spec: "x"}, sw); err == nil {
		t.Fatal("platform mismatch accepted")
	}

	// Fabric template requires a loader version and produces fabric.mod.json.
	fsw := model.SoftwareState{Loader: model.LoaderFabric, MCVersion: "1.21.1", JavaMajor: 21, LoaderVersion: "0.16.9"}
	if err := b.Scaffold(ws, model.GeneratedItem{Slug: "rpg-core", Name: "RPG Core", Platform: model.LoaderFabric, Spec: "RPG systems"}, fsw); err != nil {
		t.Fatalf("Scaffold fabric: %v", err)
	}
	froot := filepath.Join(ws, "plugins-src", "rpg-core")
	fmod, _ := os.ReadFile(filepath.Join(froot, "src/main/resources/fabric.mod.json"))
	fbuild, _ := os.ReadFile(filepath.Join(froot, "build.gradle"))
	if !strings.Contains(string(fmod), `"id": "rpg-core"`) || !strings.Contains(string(fmod), "dev.commandblock.generated.RpgCoreMod") {
		t.Fatalf("fabric.mod.json = %s", fmod)
	}
	if !strings.Contains(string(fbuild), `id 'fabric-loom'`) || !strings.Contains(string(fbuild), `fabric-loader:0.16.9`) || !strings.Contains(string(fbuild), `minecraft:1.21.1`) {
		t.Fatalf("fabric build.gradle = %s", fbuild)
	}
	// Without a loader version, Fabric cannot be scaffolded.
	if err := b.Scaffold(ws, model.GeneratedItem{Slug: "no-loader", Name: "X", Platform: model.LoaderFabric, Spec: "x"}, model.SoftwareState{Loader: model.LoaderFabric, MCVersion: "1.21.1"}); err == nil {
		t.Fatal("Fabric scaffold without loader version succeeded")
	}

	// NeoForge template.
	nsw := model.SoftwareState{Loader: model.LoaderNeoForge, MCVersion: "1.21.1", JavaMajor: 21, LoaderVersion: "21.1.180"}
	if err := b.Scaffold(ws, model.GeneratedItem{Slug: "forge-shop", Name: "Forge Shop", Platform: model.LoaderNeoForge, Spec: "Shop system"}, nsw); err != nil {
		t.Fatalf("Scaffold neoforge: %v", err)
	}
	nroot := filepath.Join(ws, "plugins-src", "forge-shop")
	nmods, _ := os.ReadFile(filepath.Join(nroot, "src/main/resources/META-INF/neoforge.mods.toml"))
	nbuild, _ := os.ReadFile(filepath.Join(nroot, "build.gradle"))
	if !strings.Contains(string(nmods), `modId="forge-shop"`) || !strings.Contains(string(nmods), `versionRange="[21.1,)"`) {
		t.Fatalf("neoforge.mods.toml = %s", nmods)
	}
	if !strings.Contains(string(nbuild), `net.neoforged:neoforge:21.1.180`) || !strings.Contains(string(nbuild), `id 'net.neoforged.gradle.userdev'`) {
		t.Fatalf("neoforge build.gradle = %s", nbuild)
	}
}

func TestBuildSuccessFailureAndInstall(t *testing.T) {
	ws := t.TempDir()
	store := workspace.NewStore(t.TempDir())
	meta, _ := store.CreateProject("Build Test")
	ws = store.WorkspaceDir(meta.ID)
	_ = ws
	rt := dummyRuntime(t)
	b := NewBuilder(rt, t.TempDir())
	b.GradlePath = "/fake/gradle"
	sw := model.SoftwareState{Loader: model.LoaderPaper, MCVersion: "1.21.4", JavaMajor: 21}
	item := model.GeneratedItem{Slug: "kit-tools", Name: "Kit Tools", Platform: model.LoaderPaper, Spec: "Kits", Target: "plugins"}
	if err := b.Scaffold(store.WorkspaceDir(meta.ID), item, sw); err != nil {
		t.Fatal(err)
	}

	var gotDir, gotName string
	var gotArgs []string
	failBuild := false
	b.RunCmd = func(ctx context.Context, dir string, env []string, name string, args ...string) ([]byte, error) {
		gotDir, gotName, gotArgs = dir, name, append([]string(nil), args...)
		if failBuild {
			return []byte("error: cannot find symbol\n  KitToolsPlugin.java:3: error"), errors.New("exit status 1")
		}
		libs := filepath.Join(dir, "build", "libs")
		if err := os.MkdirAll(libs, 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(libs, "kit-tools.jar"), []byte("built-jar"), 0o644); err != nil {
			return nil, err
		}
		_ = os.WriteFile(filepath.Join(libs, "kit-tools-sources.jar"), []byte("sources"), 0o644)
		return []byte("BUILD SUCCESSFUL\n"), nil
	}

	failBuild = true
	res, err := b.Build(context.Background(), store.WorkspaceDir(meta.ID), "kit-tools")
	if err == nil {
		t.Fatal("build failure not reported")
	}
	if !strings.Contains(res.Output, "cannot find symbol") {
		t.Fatalf("failure output = %q", res.Output)
	}
	if gotName != "/fake/gradle" {
		t.Fatalf("gradle binary = %q", gotName)
	}
	if !strings.Contains(strings.Join(gotArgs, " "), "--no-daemon") || !strings.Contains(strings.Join(gotArgs, " "), "build") {
		t.Fatalf("gradle args = %v", gotArgs)
	}
	if !strings.HasSuffix(gotDir, filepath.Join("plugins-src", "kit-tools")) {
		t.Fatalf("build dir = %q", gotDir)
	}

	failBuild = false
	res, err = b.BuildAndInstall(context.Background(), store, meta.ID, "kit-tools")
	if err != nil {
		t.Fatalf("BuildAndInstall: %v", err)
	}
	if !res.Installed || res.JARPath != "plugins/kit-tools.jar" || res.Target != "plugins" || res.JARName != "kit-tools.jar" {
		t.Fatalf("build result = %+v", res)
	}
	p, _ := store.WorkspacePath(meta.ID, res.JARPath)
	data, err := os.ReadFile(p)
	if err != nil || string(data) != "built-jar" {
		t.Fatalf("installed jar = %q %v", data, err)
	}
	managed, _ := store.LoadManaged(meta.ID)
	if _, ok := managed["plugins/kit-tools.jar"]; !ok || managed["plugins/kit-tools.jar"].Kind != "jar" {
		t.Fatalf("installed jar not managed: %+v", managed)
	}
	// Unknown slug must fail without invoking Gradle.
	if _, err := b.Build(context.Background(), store.WorkspaceDir(meta.ID), "missing"); err == nil {
		t.Fatal("build of missing project succeeded")
	}
}
