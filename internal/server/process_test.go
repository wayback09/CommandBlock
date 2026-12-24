package server

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"dev.servebuilder.app/internal/model"
)

func writeFakeJava(t *testing.T, dir, script string) string {
	t.Helper()
	p := filepath.Join(dir, "fake-java.sh")
	if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRunCheckReadyAndErrors(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script test")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "eula.txt"), []byte("eula=true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sw := model.SoftwareState{Loader: model.LoaderPaper, MCVersion: "1.21.4", JavaMajor: 21, LaunchKind: model.LaunchJar, LaunchFile: "server.jar"}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	good := writeFakeJava(t, t.TempDir(), `#!/bin/sh
echo "[INFO] Starting minecraft server version 1.21.4"
echo "Done (1.234s)! For help, type \"help\""
while read line; do
  if [ "$line" = "stop" ]; then
    echo "[INFO] Stopping the server"
    exit 0
  fi
done
`)
	report, err := RunCheck(ctx, dir, good, sw, 512, 5*time.Second, nil)
	if err != nil {
		t.Fatalf("RunCheck good: %v", err)
	}
	if !report.Ready || report.TimedOut || len(report.Errors) != 0 || report.LogExcerpt == "" {
		t.Fatalf("good report = %+v", report)
	}
	if report.Duration <= 0 {
		t.Errorf("duration = %v", report.Duration)
	}

	// Startup failure: error line and non-zero exit before ready.
	bad := writeFakeJava(t, t.TempDir(), `#!/bin/sh
echo "[INFO] Starting minecraft server version 1.21.4"
echo "ERROR could not load plugin BrokenPlugin"
exit 1
`)
	report, err = RunCheck(ctx, dir, bad, sw, 512, 5*time.Second, nil)
	if err != nil {
		t.Fatalf("RunCheck bad: %v", err)
	}
	if report.Ready {
		t.Fatalf("failed startup marked ready: %+v", report)
	}
	if report.ExitCode == nil || *report.ExitCode != 1 {
		t.Fatalf("exit code = %v", report.ExitCode)
	}
	if len(report.Errors) == 0 || !strings.Contains(report.Errors[0], "could not load plugin BrokenPlugin") {
		t.Fatalf("errors = %v", report.Errors)
	}

	// EULA must not be auto-accepted.
	noEulaDir := t.TempDir()
	if _, err := RunCheck(ctx, noEulaDir, good, sw, 512, 2*time.Second, nil); !errors.Is(err, ErrEulaRequired) {
		t.Fatalf("RunCheck without EULA = %v, want ErrEulaRequired", err)
	}
}

func TestRunCheckTimeout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script test")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "eula.txt"), []byte("eula=true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sw := model.SoftwareState{Loader: model.LoaderPaper, MCVersion: "1.21.4", JavaMajor: 21, LaunchKind: model.LaunchJar, LaunchFile: "server.jar"}
	slow := writeFakeJava(t, t.TempDir(), `#!/bin/sh
echo "[INFO] Starting minecraft server version 1.21.4"
sleep 30
`)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	defer func(old time.Duration) { timeoutGrace = old }(timeoutGrace)
	timeoutGrace = time.Second
	start := time.Now()
	report, err := RunCheck(ctx, dir, slow, sw, 512, 400*time.Millisecond, nil)
	if err != nil {
		t.Fatalf("RunCheck timeout: %v", err)
	}
	if report.Ready || !report.TimedOut {
		t.Fatalf("timeout report = %+v", report)
	}
	if time.Since(start) > 8*time.Second {
		t.Errorf("RunCheck timeout took too long: %v", time.Since(start))
	}
}

func TestRunnerSendAndStop(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script test")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "eula.txt"), []byte("eula=true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	script := writeFakeJava(t, t.TempDir(), `#!/bin/sh
echo "waiting"
while read line; do
  echo "cmd:$line"
  if [ "$line" = "stop" ]; then exit 0; fi
done
`)
	sw := model.SoftwareState{Loader: model.LoaderPaper, MCVersion: "1.21.4", LaunchKind: model.LaunchJar, LaunchFile: "server.jar"}
	var lines []string
	r := NewRunner(func(line string) {
		lines = append(lines, line)
	}, nil)
	if err := r.Start(dir, script, sw, 512); err != nil {
		t.Fatalf("Start: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for len(r.Lines(0)) == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if err := r.Send("say hello"); err != nil {
		t.Fatalf("Send: %v", err)
	}
	deadline = time.Now().Add(3 * time.Second)
	found := false
	for time.Now().Before(deadline) {
		for _, l := range r.Lines(0) {
			if strings.Contains(l, "cmd:say hello") {
				found = true
			}
		}
		if found {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !found {
		t.Fatalf("command output not seen in %v", r.Lines(0))
	}
	stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := r.Stop(stopCtx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if st := r.Status(); st.Running {
		t.Fatalf("still running after stop: %+v", st)
	}
}
