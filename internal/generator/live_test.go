package generator

import (
	"archive/zip"
	"context"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"dev.servebuilder.app/internal/model"
	"dev.servebuilder.app/internal/server"
	"dev.servebuilder.app/internal/workspace"
)

// Code like the AI writes: it uses the game, so the build needs the real thing.
var liveCode = map[model.Loader]string{
	model.LoaderPaper: `package dev.commandblock.generated;

import org.bukkit.event.EventHandler;
import org.bukkit.event.Listener;
import org.bukkit.event.player.PlayerJoinEvent;
import org.bukkit.plugin.java.JavaPlugin;

public final class LiveTestPlugin extends JavaPlugin implements Listener {
    @Override
    public void onEnable() {
        getServer().getPluginManager().registerEvents(this, this);
    }

    @EventHandler
    public void onJoin(PlayerJoinEvent event) {
        event.getPlayer().sendPlainMessage("Welcome!");
    }
}
`,
	model.LoaderFabric: `package dev.commandblock.generated;

import net.fabricmc.api.ModInitializer;
import net.minecraft.core.BlockPos;

public final class LiveTestMod implements ModInitializer {
    @Override
    public void onInitialize() {
        System.out.println("Starting at " + BlockPos.ZERO.above());
    }
}
`,
	model.LoaderNeoForge: `package dev.commandblock.generated;

import net.minecraft.core.BlockPos;
import net.neoforged.fml.common.Mod;

@Mod("live_test")
public final class LiveTestMod {
    public LiveTestMod() {
        System.out.println("Starting at " + BlockPos.ZERO.above());
    }
}
`,
}

// withoutTools hides any installed Java and git, as on a player's computer.
func withoutTools(t *testing.T) {
	path := filepath.Join(os.Getenv("SystemRoot"), "System32")
	if runtime.GOOS != "windows" {
		path = t.TempDir()
		for _, dir := range []string{"/bin", "/usr/bin"} {
			entries, _ := os.ReadDir(dir)
			for _, e := range entries {
				if !strings.HasPrefix(e.Name(), "java") && !strings.HasPrefix(e.Name(), "git") {
					_ = os.Symlink(filepath.Join(dir, e.Name()), filepath.Join(path, e.Name()))
				}
			}
		}
	}
	t.Setenv("PATH", path)
	t.Setenv("JAVA_HOME", "")
	for _, tool := range []string{"java", "git"} {
		if found, err := exec.LookPath(tool); err == nil {
			t.Fatalf("%s is still there: %s", tool, found)
		}
	}
}

// TestRealBuilds downloads the real build tools and builds a plugin or mod for
// the newest Minecraft and for the last version with the old numbers.
func TestRealBuilds(t *testing.T) {
	if os.Getenv("COMMANDBLOCK_LIVE") == "" {
		t.Skip("set COMMANDBLOCK_LIVE=1 to download the real build tools")
	}
	withoutTools(t)
	client := &http.Client{}
	rt := server.NewRuntime(t.TempDir(), client)
	m := server.NewManager(rt, client)
	cache := t.TempDir()
	for _, loader := range []model.Loader{model.LoaderPaper, model.LoaderFabric, model.LoaderNeoForge} {
		for _, version := range []string{"latest", "1.21.11"} {
			t.Run(string(loader)+"/"+version, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), 16*time.Minute)
				defer cancel()
				sw, err := m.ResolveSoftware(ctx, loader, version, "")
				if err != nil {
					t.Fatal(err)
				}
				t.Logf("%s %s (%s), Java %d", loader, sw.MCVersion, sw.LoaderVersion, sw.JavaMajor)
				store := workspace.NewStore(t.TempDir())
				project, err := store.CreateProject("Live")
				if err != nil {
					t.Fatal(err)
				}
				dir := store.WorkspaceDir(project.ID)
				b := NewBuilder(rt, cache)
				item := model.GeneratedItem{Slug: "live-test", Name: `The "Live" Test`}
				state := model.SoftwareState{Loader: loader, MCVersion: sw.MCVersion, LoaderVersion: sw.LoaderVersion, JavaMajor: sw.JavaMajor}
				if err := b.Scaffold(dir, item, state); err != nil {
					t.Fatal(err)
				}
				build := func(what string) string {
					start := time.Now()
					res, err := b.BuildAndInstall(ctx, store, project.ID, item.Slug)
					if err != nil {
						t.Fatalf("%s: %v\n%s", what, err, res.Output)
					}
					t.Logf("%s built in %s", what, time.Since(start).Round(time.Second))
					return filepath.Join(dir, filepath.FromSlash(res.JARPath))
				}
				build("what the app writes")
				class := className(item.Slug, string(loader))
				source := filepath.Join(sourceRoot(dir, item.Slug), "src", "main", "java", "dev", "commandblock", "generated", class+".java")
				if err := os.WriteFile(source, []byte(liveCode[loader]), 0o644); err != nil {
					t.Fatal(err)
				}
				jar, err := zip.OpenReader(build("code that uses the game"))
				if err != nil {
					t.Fatal(err)
				}
				defer jar.Close()
				if _, err := jar.Open("dev/commandblock/generated/" + class + ".class"); err != nil {
					t.Error(err)
				}
			})
		}
	}
}
