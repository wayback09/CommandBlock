package applog

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSecretsNeverReachTheFile(t *testing.T) {
	dir := t.TempDir()
	t.Cleanup(Close)
	if err := Init(dir); err != nil {
		t.Fatal(err)
	}
	defer Close()
	Secret(`hunter2 "x"`)
	Info("test", `password hunter2 "x"`, "value", `a hunter2 "x" b`)
	Result("test", "request", errors.New(`Get "https://user:pw123@host/a?token=abc123": Authorization: Bearer zzz999`))
	Info("test", "key sk-or-v1-abcdef123456 AIzaSyABCDEFGHIJK\nsecond line")
	data, _ := os.ReadFile(filepath.Join(dir, fileName))
	got := string(data)
	for _, bad := range []string{"hunter2", "pw123", "abc123", "zzz999", "abcdef123456", "SyABCDEF"} {
		if strings.Contains(got, bad) {
			t.Errorf("%q leaked into the log:\n%s", bad, got)
		}
	}
	if strings.Count(got, "\n") != 3 || !strings.Contains(got, "ERROR test") || !strings.Contains(got, "https://host/a?…") {
		t.Errorf("log = %s", got)
	}
	info, _ := os.Stat(filepath.Join(dir, fileName))
	if info.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/' {
		t.Errorf("log is readable by others: %v", info.Mode())
	}
}

func TestRotationKeepsLogsBounded(t *testing.T) {
	defer func(old int64) { maxSize = old }(maxSize)
	maxSize = 64 << 10
	dir := t.TempDir()
	t.Cleanup(Close)
	if err := Init(dir); err != nil {
		t.Fatal(err)
	}
	defer Close()
	line := strings.Repeat("x", maxValue)
	for range 6 * maxSize / maxValue {
		Info("test", line)
	}
	files, _ := filepath.Glob(filepath.Join(dir, fileName+"*"))
	var total int64
	for _, f := range files {
		info, _ := os.Stat(f)
		total += info.Size()
	}
	if len(files) != keepOld+1 || total > (keepOld+1)*(maxSize+2*maxValue) {
		t.Fatalf("files=%v total=%d", files, total)
	}
}

func TestStatusSkipsRepeats(t *testing.T) {
	dir := t.TempDir()
	t.Cleanup(Close)
	_ = Init(dir)
	defer Close()
	for range 5 {
		Status("build", "Downloading Paper")
	}
	Status("build", "Done")
	data, _ := os.ReadFile(filepath.Join(dir, fileName))
	if strings.Count(string(data), "\n") != 2 {
		t.Fatalf("log = %s", data)
	}
}
