package appui

import (
	"os"
	"path/filepath"
	"testing"

	"dev.servebuilder.app/internal/model"
	"dev.servebuilder.app/internal/server"
	"github.com/egoist/mygo/ui"
)

func TestPlayersPane(t *testing.T) {
	a, meta := setupPlannedProject(t)
	if err := a.Store.WriteStateJSON(meta.ID, "software.json", model.SoftwareState{Loader: model.LoaderPaper, MCVersion: "1.21.4"}); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"ops.json":            `[{"name":"Anna"}]`,
		"whitelist.json":      `[{"name":"Anna"},{"name":"Bob_9"}]`,
		"banned-players.json": `[{"name":"GrieferX"}]`,
	} {
		if err := os.WriteFile(filepath.Join(a.Store.WorkspaceDir(meta.ID), name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	a.router.Push("/server/" + meta.ID + "?tab=play")
	tt := ui.NewTester(a.View, 1040, 1000)
	defer tt.Close()
	click(t, tt, "Players")
	waitText(t, tt, "Your server is not running.")

	l := a.localSessionFor(meta.ID)
	l.status.Set(server.ServerStatus{Running: true, Ready: true})
	l.runner.OnPlayers([]string{"Anna", "Bob_9"})
	waitText(t, tt, "Running — 2 players online")
	waitText(t, tt, "Anyone who has the address can join. The list below only counts once you switch it on.")
	picture(t, tt, "players")
	click(t, tt, "Ban Bob_9")
	waitText(t, tt, "Ban Bob_9?")
	picture(t, tt, "players-ban")
	click(t, tt, "Ban") // the pretend server is not really running
	waitText(t, tt, "Start the server first.")
	if tt.HasText("Make admin Anna") {
		t.Error("Anna is an admin already")
	}
	l.runner.OnPlayers(nil)
	waitText(t, tt, "Nobody is playing right now.")
}
