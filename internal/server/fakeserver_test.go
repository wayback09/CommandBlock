package server

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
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

func TestStuckServerIsKilledOnThisSystem(t *testing.T) {
	r, _ := startFakeServer(t, "ignores")
	r.Kill()
	if !r.WaitStop(10 * time.Second) {
		t.Errorf("still running: %+v", r.Status())
	}
}
