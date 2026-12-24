package appui

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dev.servebuilder.app/internal/hosting"
	"dev.servebuilder.app/internal/model"
	"github.com/egoist/mygo/ui"
)

func deleteTestApp(t *testing.T) (a *App, trash string) {
	t.Helper()
	a, trash = NewApp(t.TempDir(), t.TempDir(), hosting.NewMemorySecrets()), t.TempDir()
	a.trash = func(p string) error { return os.Rename(p, filepath.Join(trash, filepath.Base(p))) }
	return a, trash
}

func click(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	if err := tt.Click(label); err != nil {
		t.Fatalf("click %q: %v, texts=%q", label, err, tt.Texts())
	}
}

func TestDeleteServerThenStartNewOne(t *testing.T) {
	a, trash := deleteTestApp(t)
	old, _ := a.Store.CreateProject("Old SMP")
	keep, _ := a.Store.CreateProject("Keep Me")
	_ = a.Store.SaveChat(old.ID, []model.ChatMessage{{Role: "user", Content: "small smp for 10"}})
	world := filepath.Join(a.Store.WorkspaceDir(old.ID), "world", "level.dat")
	_ = os.MkdirAll(filepath.Dir(world), 0o755)
	_ = os.WriteFile(world, []byte("w"), 0o644)
	a.refreshProjects()
	tt := ui.NewTester(a.View, 1200, 1000)

	click(t, tt, "Delete Old SMP")
	waitText(t, tt, "small smp for 10") // the dialog says which one it is
	click(t, tt, "Cancel")
	if _, err := os.Stat(world); err != nil {
		t.Fatal("Cancel deleted the server")
	}

	click(t, tt, "Delete Old SMP")
	click(t, tt, "Move to trash")
	waitText(t, tt, "1 server")
	if _, err := os.Stat(filepath.Join(trash, old.ID, "workspace", "world", "level.dat")); err != nil {
		t.Fatalf("world is not in the trash: %v", err)
	}
	if _, err := a.Store.LoadMeta(keep.ID); err != nil {
		t.Fatalf("the other server was touched: %v", err)
	}

	// Delete the second one from its own page, then start fresh.
	a.router.Push("/server/" + keep.ID)
	tt.Advance(time.Second) // page transition
	click(t, tt, "Delete this server")
	click(t, tt, "Move to trash")
	waitText(t, tt, "No servers yet")
	click(t, tt, "New server")
	tt.Advance(time.Second) // page transition
	if got := strings.Join(tt.Texts(), "\n"); strings.Contains(got, "small smp") || strings.Contains(got, "Server not found") {
		t.Fatalf("new server is not blank: %s", got)
	}
	if ps := a.projects.Peek(); len(ps) != 1 || ps[0].Name != "New Server" || a.newServerName() != "New Server 2" {
		t.Fatalf("projects=%v next=%q", ps, a.newServerName())
	}
}

func TestDeleteRefusedWhileInUseOrTrashFails(t *testing.T) {
	a, _ := deleteTestApp(t)
	meta, _ := a.Store.CreateProject("Busy")
	exists := func() {
		t.Helper()
		if _, err := a.Store.LoadMeta(meta.ID); err != nil {
			t.Fatalf("server is gone: %v", err)
		}
	}
	a.running = map[string]*serverUI{meta.ID: {}}
	if err := a.deleteProject(meta.ID); err == nil || !strings.Contains(err.Error(), "AI is still working") {
		t.Fatalf("err=%v", err)
	}
	a.running = nil
	release := a.hold(meta.ID)
	if err := a.deleteProject(meta.ID); err == nil || !strings.Contains(err.Error(), "syncing") {
		t.Fatalf("err=%v", err)
	}
	release()
	ok := a.trash
	a.trash = func(string) error { return errors.New("no trash here") }
	if err := a.deleteProject(meta.ID); err == nil || !strings.Contains(err.Error(), "nothing was deleted") {
		t.Fatalf("err=%v", err)
	}
	exists()
	a.trash = ok
	if err := a.deleteProject(meta.ID); err != nil {
		t.Fatal(err)
	}
}

func TestDeleteKeepsHostPasswordsOthersUse(t *testing.T) {
	a, _ := deleteTestApp(t)
	one, _ := a.Store.CreateProject("One")
	two, _ := a.Store.CreateProject("Two")
	shared, own := model.HostTarget{ID: "shared", Name: "Shared"}, model.HostTarget{ID: "own", Name: "Own"}
	for id, targets := range map[string][]model.HostTarget{one.ID: {shared, own}, two.ID: {shared}} {
		for _, target := range targets {
			if err := a.Deploy.SaveTarget(id, target); err != nil {
				t.Fatal(err)
			}
			_ = a.secretSet(hosting.SecretKey(target.ID, hosting.FieldAPIKey), "key-"+target.ID)
		}
	}
	if err := a.deleteProject(one.ID); err != nil {
		t.Fatal(err)
	}
	if v, _ := a.secretGet(hosting.SecretKey("shared", hosting.FieldAPIKey)); v != "key-shared" {
		t.Fatalf("shared key lost: %q", v)
	}
	if v, _ := a.secretGet(hosting.SecretKey("own", hosting.FieldAPIKey)); v != "" {
		t.Fatalf("unused key kept: %q", v)
	}
}
