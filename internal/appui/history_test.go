package appui

import (
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dev.servebuilder.app/internal/history"
	"dev.servebuilder.app/internal/model"
	"github.com/egoist/mygo/ui"
)

func TestHistoryShowsChangesAndGoesBack(t *testing.T) {
	a, meta := setupPlannedProject(t)
	write := func(rel, text, kind string) {
		t.Helper()
		p := filepath.Join(a.Store.WorkspaceDir(meta.ID), filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := a.Store.RecordManaged(meta.ID, rel, kind, "test"); err != nil {
			t.Fatal(err)
		}
	}
	l := history.For(a.Store, meta.ID)
	save := func(title, check string) {
		t.Helper()
		if err := l.Save(title, history.ByAI, check); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.Store.WriteStateJSON(meta.ID, "software.json", model.SoftwareState{Loader: model.LoaderPaper, MCVersion: "1.21.4"}); err != nil {
		t.Fatal(err)
	}
	if err := a.Store.UpdateMeta(meta.ID, func(m *model.ProjectMeta) { m.Phase = model.PhaseReady }); err != nil {
		t.Fatal(err)
	}
	write("server.properties", "difficulty=normal\nmax-players=20\npvp=true\n", "config")
	write("plugins/Claims.jar", "claims", "jar")
	a.router.Push("/server/" + meta.ID + "?tab=history")
	first := ui.NewTester(a.View, 1040, 720)
	waitText(t, first, "Your server before History was added")
	first.Close()
	if err := a.Store.DeleteState(meta.ID, "history/log.json"); err != nil {
		t.Fatal(err)
	}
	save("Set up land claims for 20 players", history.Works)
	write("server.properties", "difficulty=hard\nmax-players=20\npvp=false\n", "config")
	write("plugins/Kits.jar", "kits", "jar")
	save("Added kits, made mobs harder and turned off PvP", history.Broken)

	a.router.Push("/server/" + meta.ID + "?tab=history")
	tt := ui.NewTester(a.View, 1040, 720)
	defer tt.Close()
	waitText(t, tt, "Added kits")
	if !tt.HasText("1 settings file, 1 plugin or mod file changed") || !tt.HasText("Did not start") {
		t.Errorf("texts = %q", tt.Texts())
	}
	click(t, tt, "What changed")
	waitText(t, tt, "+ difficulty=hard")
	picture(t, tt, "history")

	click(t, tt, "Undo")
	waitText(t, tt, "Go back to “Set up land claims for 20 players”?")
	picture(t, tt, "history-undo")
	release := a.hold(meta.ID)
	click(t, tt, "Go back")
	waitText(t, tt, "Wait for that to finish first")
	release()
	click(t, tt, "Go back")
	waitText(t, tt, "Went back to: Set up land claims")
	picture(t, tt, "history-after")
	data, _ := os.ReadFile(filepath.Join(a.Store.WorkspaceDir(meta.ID), "server.properties"))
	if !strings.Contains(string(data), "difficulty=normal") {
		t.Errorf("settings = %s", data)
	}
	if _, err := os.Stat(filepath.Join(a.Store.WorkspaceDir(meta.ID), "plugins", "Kits.jar")); !os.IsNotExist(err) {
		t.Errorf("the plugin is still there: %v", err)
	}
}

// picture saves what the window looks like when SCREENSHOTS names a folder.
func picture(t *testing.T, tt *ui.Tester, name string) {
	t.Helper()
	dir := os.Getenv("SCREENSHOTS")
	if dir == "" {
		return
	}
	tt.Advance(500 * time.Millisecond)
	img := tt.Image()
	f, err := os.Create(filepath.Join(dir, name+".png"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
}
