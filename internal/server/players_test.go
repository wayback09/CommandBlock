package server

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"dev.servebuilder.app/internal/model"
)

func TestWhoIsOnline(t *testing.T) {
	r := NewRunner(nil, nil)
	calls := 0
	r.OnPlayers = func([]string) { calls++ }
	for _, step := range []struct{ line, want string }{
		{"[10:00:00 INFO]: Anna[/192.168.1.5:51234] logged in with entity id 12 at ([world]1.5, 64.0, -3.2)", "Anna"},
		{"[10:00:01] [Server thread/INFO]: Bob_9[/[0:0:0:0:0:0:0:1]:5555] logged in with entity id 13 at (1.0, 2.0, 3.0)", "Anna Bob_9"},
		{"[25Dec2026 10:00:02.120] [Server thread/INFO] [net.minecraft.server.players.PlayerList/]: .Bedrock1[/10.0.0.2:1] logged in with entity id 14 at (0, 0, 0)", "Anna Bob_9 .Bedrock1"},
		{"[10:00:03 INFO]: <Bob_9> Anna lost connection: haha", "Anna Bob_9 .Bedrock1"},
		{"[10:00:03 INFO]: Bob_9: Anna lost connection: haha", "Anna Bob_9 .Bedrock1"},
		{"[10:00:03 INFO]: [Essentials] Anna lost connection: haha", "Anna Bob_9 .Bedrock1"},
		{"[10:00:04 INFO]: Carl (/10.0.0.3:2) lost connection: Not on the whitelist", "Anna Bob_9 .Bedrock1"},
		{"[10:00:05 INFO]: Anna lost connection: Disconnected", "Bob_9 .Bedrock1"},
		{"Anna[/1:2] logged in with entity id 5 at nowhere", "Bob_9 .Bedrock1"},
	} {
		r.handleLine(step.line)
		if got := strings.Join(r.Online(), " "); got != step.want {
			t.Errorf("after %q: online = %q, want %q", step.line, got, step.want)
		}
	}
	if calls != 4 {
		t.Errorf("told %d times, want 4", calls)
	}
}

func TestPlayerNamesCannotSmuggleCommands(t *testing.T) {
	for name, want := range map[string]bool{"Anna": true, "a_9": true, ".Bedrock1": true, "": false, "Anna\nstop": false, "Anna stop": false, "@a": false, "/op": false} {
		if ValidPlayerName(name) != want {
			t.Errorf("%q: want %v", name, want)
		}
	}
}

func TestPlayerCommands(t *testing.T) {
	r, dir := startFakeServer(t, "stops")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := r.Player(ctx, model.LoaderPaper, Ban, "Anna"); err != nil {
		t.Error(err)
	}
	if err := r.Player(ctx, model.LoaderFabric, MakeAdmin, "anna"); err != nil {
		t.Error(err)
	}
	if err := r.Player(ctx, model.LoaderFabric, Allow, "Nobody"); err == nil || !strings.Contains(err.Error(), "check the spelling") {
		t.Errorf("unknown player: %v", err)
	}
	if err := r.OnlyAllowed(ctx, model.LoaderFabric, true); err != nil {
		t.Error(err)
	}
	if err := r.Player(ctx, model.LoaderFabric, Kick, "Anna\nstop"); err == nil {
		t.Error("a name with a command in it was sent")
	}
	defer func(old time.Duration) { answerTimeout = old }(answerTimeout)
	answerTimeout = 50 * time.Millisecond
	if err := r.Player(ctx, model.LoaderFabric, Kick, "Silent"); err == nil {
		t.Error("no answer went unnoticed")
	}
	r.handleLine("[10:00:00 INFO]: Anna[/1.2.3.4:5] logged in with entity id 12 at (0, 0, 0)")
	if err := r.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if n := r.Online(); len(n) != 0 {
		t.Errorf("still online after stopping: %v", n)
	}
	if err := r.Player(ctx, model.LoaderFabric, Kick, "Anna"); err == nil {
		t.Error("a stopped server took a command")
	}
	data, _ := os.ReadFile(filepath.Join(dir, "commands.txt"))
	if want := "minecraft:ban Anna\nop anna\nwhitelist add Nobody\nwhitelist on\nkick Silent\nstop\n"; string(data) != want {
		t.Errorf("commands = %q", data)
	}
}

func TestLoadPeople(t *testing.T) {
	dir := t.TempDir()
	if p, err := LoadPeople(dir); err != nil || p.OnlyAllowed || len(p.Admins) != 0 {
		t.Errorf("a new server: %+v %v", p, err)
	}
	for name, text := range map[string]string{
		"ops.json":            `[{"uuid":"1","name":"zoe","level":4},{"uuid":"2","name":"Anna","level":4}]`,
		"whitelist.json":      `[]`,
		"banned-players.json": `[{"uuid":"3","name":"Troll","reason":"x"}]`,
		"server.properties":   "white-list=true\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	p, err := LoadPeople(dir)
	if err != nil || !p.OnlyAllowed || !slices.Equal(p.Admins, []string{"Anna", "zoe"}) || !slices.Equal(p.Banned, []string{"Troll"}) {
		t.Errorf("%+v %v", p, err)
	}
}
