package appui

import (
	"os"
	"path/filepath"
	"testing"

	"dev.servebuilder.app/internal/backup"
	"dev.servebuilder.app/internal/model"
	"github.com/egoist/mygo/ui"
)

func TestBackUpAndGoBack(t *testing.T) {
	a, meta := setupPlannedProject(t)
	a.trash = os.Remove
	level := filepath.Join(a.Store.WorkspaceDir(meta.ID), "world", "level.dat")
	write := func(text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(level), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(level, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.Store.WriteStateJSON(meta.ID, "software.json", model.SoftwareState{Loader: model.LoaderPaper, MCVersion: "1.21.4"}); err != nil {
		t.Fatal(err)
	}
	a.router.Push("/server/" + meta.ID + "?tab=backups")
	tt := ui.NewTester(a.View, 1040, 720)
	defer tt.Close()
	waitText(t, tt, "No backups yet.")
	click(t, tt, "Back up now")
	waitText(t, tt, "This server has no world yet; start it once first")

	write("old castle")
	click(t, tt, "Back up now")
	waitText(t, tt, "Made by you")
	waitText(t, tt, "Minecraft 1.21.4")
	picture(t, tt, "backups")

	write("castle blown up")
	click(t, tt, "Go back to this")
	waitText(t, tt, "Everything built and collected")
	picture(t, tt, "backups-confirm")
	release := a.hold(meta.ID)
	click(t, tt, "Go back")
	waitText(t, tt, "Wait for that to finish first")
	release()
	click(t, tt, "Go back")
	waitText(t, tt, "Before going back to another backup")
	picture(t, tt, "backups-after")
	if data, _ := os.ReadFile(level); string(data) != "old castle" {
		t.Errorf("world = %q", data)
	}

	list, err := backup.For(a.Store, meta.ID).List()
	if err != nil || len(list) != 2 {
		t.Fatalf("%+v %v", list, err)
	}
	click(t, tt, "Delete the backup of "+list[1].Time.Local().Format("Jan 2, 15:04"))
	if list, _ = backup.For(a.Store, meta.ID).List(); len(list) != 1 {
		t.Errorf("%d backups left", len(list))
	}
}

func TestNothingStartsDuringABackup(t *testing.T) {
	a, meta := setupPlannedProject(t)
	a.router.Push("/server/" + meta.ID)
	tt := ui.NewTester(a.View, 1040, 1600)
	defer tt.Close()
	a.localSessionFor(meta.ID).job.Set("Backing up your world…")
	a.aiConfigured.Set(true)
	click(t, tt, "Approve & build")
	waitText(t, tt, "A backup is being made")
}
