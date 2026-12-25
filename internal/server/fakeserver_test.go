package server

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dev.servebuilder.app/internal/model"
)

// TestMain lets this test program play the part of Java, so that starting and
// stopping a server is tested on Windows too, where shell scripts do not run.
func TestMain(m *testing.M) {
	mode := os.Getenv("COMMANDBLOCK_FAKE_SERVER")
	if mode == "" {
		os.Exit(m.Run())
	}
	fmt.Println(`[12:00:00 INFO]: Done (1.0s)! For help, type "help"`)
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		if mode == "stops" {
			f, _ := os.OpenFile("commands.txt", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
			fmt.Fprintln(f, in.Text())
			f.Close()
			say := func(text string) { fmt.Println("[12:00:01 INFO]: " + text) }
			switch strings.TrimPrefix(in.Text(), "minecraft:") {
			case "ban Anna":
				say("<bob> Banned Anna: lol")
				say("System chat: \x1b[38;2;255;85;85mBanned Anna: Banned by an operator.\x1b[0m")
			case "op anna":
				say("Made Bob a server operator") // someone else did that
				say("Made Anna a server operator")
			case "whitelist add Nobody":
				say("That player does not exist")
			case "whitelist on":
				say("Whitelist is now turned on")
			}
			if in.Text() == "save-all flush" {
				fmt.Println("[12:00:01 INFO]: <bob> Saved the game")
				fmt.Println("[12:00:01 INFO]: System chat: \x1b[0mSaved the game\x1b[0m")
			}
		}
		if in.Text() == "stop" && mode == "stops" {
			_ = os.WriteFile("saved.txt", nil, 0o644)
			os.Exit(0)
		}
	}
	time.Sleep(time.Minute) // ignores being asked to stop
}

func startFakeServer(t *testing.T, mode string) (*Runner, string) {
	t.Helper()
	t.Setenv("COMMANDBLOCK_FAKE_SERVER", mode)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "eula.txt"), []byte("eula=true\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "server.jar"), nil, 0o644)
	r := NewRunner(nil, nil)
	if err := r.Start(dir, exe, model.SoftwareState{LaunchKind: model.LaunchJar, LaunchFile: "server.jar"}, 512); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(20 * time.Second); !r.Status().Ready; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("never ready: %+v %v", r.Status(), r.Lines(0))
		}
	}
	return r, dir
}

func TestServerStartsAndStopsOnThisSystem(t *testing.T) {
	r, dir := startFakeServer(t, "stops")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := r.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if st := r.Status(); st.Running {
		t.Errorf("still running: %+v", st)
	}
	if _, err := os.Stat(filepath.Join(dir, "saved.txt")); err != nil {
		t.Error("the server was not asked to stop and save")
	}
}

func TestRunningServerHoldsStillForABackup(t *testing.T) {
	r, dir := startFakeServer(t, "stops")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	seen := ""
	if err := r.WhileSaved(ctx, func() error {
		data, err := os.ReadFile(filepath.Join(dir, "commands.txt"))
		seen = string(data)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if seen != "save-off\nsave-all flush\n" {
		t.Errorf("during the backup: %q", seen)
	}
	err := r.WhileSaved(ctx, func() error { return r.Stop(ctx) })
	if err == nil {
		t.Error("a server that stopped during the backup went unnoticed")
	}
	data, _ := os.ReadFile(filepath.Join(dir, "commands.txt"))
	if string(data) != "save-off\nsave-all flush\nsave-on\nsave-off\nsave-all flush\nstop\n" {
		t.Errorf("commands = %q", data)
	}
	if err := r.WhileSaved(ctx, func() error { return nil }); err == nil {
		t.Error("a stopped server cannot save")
	}

	r, _ = startFakeServer(t, "stuck")
	defer r.Kill()
	defer func(old time.Duration) { saveTimeout = old }(saveTimeout)
	saveTimeout = 50 * time.Millisecond
	if err := r.WhileSaved(ctx, func() error { t.Error("copied an unsaved world"); return nil }); err == nil {
		t.Error("a server that never saves went unnoticed")
	}
}

func TestStuckServerIsKilledOnThisSystem(t *testing.T) {
	r, _ := startFakeServer(t, "ignores")
	r.Kill()
	if !r.WaitStop(10 * time.Second) {
		t.Errorf("still running: %+v", r.Status())
	}
}
