package hosting

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path"
	"sort"
	"strings"
	"testing"
	"time"

	"dev.servebuilder.app/internal/model"
	"dev.servebuilder.app/internal/workspace"
)

type fakeFileInfo struct {
	name string
	size int64
	dir  bool
}

func (fi fakeFileInfo) Name() string { return fi.name }
func (fi fakeFileInfo) Size() int64  { return fi.size }
func (fi fakeFileInfo) Mode() os.FileMode {
	if fi.dir {
		return os.ModeDir | 0o755
	}
	return 0o644
}
func (fi fakeFileInfo) ModTime() time.Time { return time.Unix(1700000000, 0) }
func (fi fakeFileInfo) IsDir() bool        { return fi.dir }
func (fi fakeFileInfo) Sys() any           { return nil }

type fakeSFTPFS struct {
	files map[string][]byte
	dirs  map[string]bool
}

func newFakeSFTPFS() *fakeSFTPFS {
	return &fakeSFTPFS{files: map[string][]byte{}, dirs: map[string]bool{"/": true, ".": true}}
}

func cleanRemote(p string) string {
	if p == "" || p == "." {
		return "."
	}
	c := path.Clean("/" + strings.ReplaceAll(p, "\\", "/"))
	return strings.TrimPrefix(c, "/")
}

func (f *fakeSFTPFS) Stat(p string) (os.FileInfo, error) {
	key := cleanRemote(p)
	if key == "." || f.dirs[key] {
		return fakeFileInfo{name: path.Base(key), dir: true}, nil
	}
	if data, ok := f.files[key]; ok {
		return fakeFileInfo{name: path.Base(key), size: int64(len(data))}, nil
	}
	return nil, &os.PathError{Op: "stat", Path: p, Err: os.ErrNotExist}
}

func (f *fakeSFTPFS) Open(p string) (io.ReadCloser, error) {
	data, ok := f.files[cleanRemote(p)]
	if !ok {
		return nil, &os.PathError{Op: "open", Path: p, Err: os.ErrNotExist}
	}
	return io.NopCloser(bytes.NewReader(append([]byte(nil), data...))), nil
}

type fakeWriteFile struct {
	fs   *fakeSFTPFS
	path string
	buf  bytes.Buffer
}

func (w *fakeWriteFile) Write(p []byte) (int, error) { return w.buf.Write(p) }
func (w *fakeWriteFile) Close() error {
	w.fs.files[cleanRemote(w.path)] = append([]byte(nil), w.buf.Bytes()...)
	return nil
}

func (f *fakeSFTPFS) Create(p string) (io.WriteCloser, error) {
	return &fakeWriteFile{fs: f, path: p}, nil
}

func (f *fakeSFTPFS) MkdirAll(p string) error {
	key := cleanRemote(p)
	if key == "." {
		return nil
	}
	parts := strings.Split(key, "/")
	cur := ""
	for _, part := range parts {
		cur += "/" + part
		f.dirs[strings.TrimPrefix(cur, "/")] = true
	}
	return nil
}

func (f *fakeSFTPFS) Rename(oldp, newp string) error {
	oldKey := cleanRemote(oldp)
	data, ok := f.files[oldKey]
	if !ok {
		return &os.PathError{Op: "rename", Path: oldp, Err: os.ErrNotExist}
	}
	f.files[cleanRemote(newp)] = data
	delete(f.files, oldKey)
	return nil
}

func (f *fakeSFTPFS) Remove(p string) error {
	key := cleanRemote(p)
	if _, ok := f.files[key]; ok {
		delete(f.files, key)
		return nil
	}
	if f.dirs[key] {
		delete(f.dirs, key)
		return nil
	}
	return &os.PathError{Op: "remove", Path: p, Err: os.ErrNotExist}
}

func (f *fakeSFTPFS) Close() error { return nil }

func (f *fakeSFTPFS) keys() []string {
	var out []string
	for k := range f.files {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func writeLocal(t *testing.T, root, rel string, data []byte) {
	t.Helper()
	p, err := workspace.SafeJoin(root, rel)
	if err != nil {
		t.Fatal(err)
	}
	if err := workspace.WriteFileAtomic(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestSFTPTestSnapshotDownloadDeploy(t *testing.T) {
	ctx := context.Background()
	fsys := newFakeSFTPFS()
	fsys.dirs["server"] = true
	fsys.files["server/plugins/a.jar"] = []byte("old-a")
	fsys.files["server/server.properties"] = []byte("difficulty=normal\n")
	fsys.files["server/old.txt"] = []byte("old")
	closed := false
	adapter := newSFTPForTest(fsys, "/server", func() error { closed = true; return nil })
	if err := adapter.Test(ctx); err != nil {
		t.Fatalf("Test: %v", err)
	}
	snap, err := adapter.Snapshot(ctx, []string{"plugins/a.jar", "server.properties", "plugins/missing.jar"})
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if len(snap) != 2 || snap["plugins/a.jar"].Size != 5 {
		t.Fatalf("snapshot = %+v", snap)
	}
	var buf bytes.Buffer
	if err := adapter.Download(ctx, "server.properties", &buf); err != nil || !strings.Contains(buf.String(), "difficulty") {
		t.Fatalf("Download: %q %v", buf.String(), err)
	}

	ws := t.TempDir()
	writeLocal(t, ws, "server.properties", []byte("difficulty=hard\n"))
	writeLocal(t, ws, "plugins/a.jar", []byte("new-a"))
	writeLocal(t, ws, "plugins/sub/b.jar", []byte("new-b"))
	var events []Progress
	err = adapter.Deploy(ctx, Bundle{
		WorkspaceDir: ws,
		Update:       []string{"server.properties", "plugins/a.jar", "plugins/sub/b.jar"},
		Deletes:      []string{"old.txt", "plugins/gone.jar"},
		TotalBytes:   40,
	}, func(p Progress) { events = append(events, p) })
	if err != nil {
		t.Fatalf("Deploy: %v", err)
	}
	want := map[string]string{
		"server/server.properties": "difficulty=hard\n",
		"server/plugins/a.jar":     "new-a",
		"server/plugins/sub/b.jar": "new-b",
	}
	for k, v := range want {
		if string(fsys.files[k]) != v {
			t.Errorf("remote %s = %q, want %q", k, fsys.files[k], v)
		}
	}
	if _, ok := fsys.files["server/old.txt"]; ok {
		t.Error("deleted file still present")
	}
	for _, k := range fsys.keys() {
		if strings.Contains(k, ".sb-tmp-") {
			t.Errorf("temp file left behind: %s", k)
		}
	}
	if len(events) < 3 {
		t.Errorf("progress events = %d", len(events))
	}
	if err := adapter.Power(ctx, PowerStop); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Power error = %v, want ErrUnsupported", err)
	}
	if _, err := adapter.WaitReady(ctx, time.Second, nil); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("WaitReady error = %v, want ErrUnsupported", err)
	}
	if err := adapter.Close(); err != nil || !closed {
		t.Fatalf("Close: %v closed=%v", err, closed)
	}
}

func TestSFTPRootDotAndReplacement(t *testing.T) {
	ctx := context.Background()
	fsys := newFakeSFTPFS()
	fsys.files["plugins/a.jar"] = []byte("same-name")
	adapter := newSFTPForTest(fsys, ".", nil)
	ws := t.TempDir()
	writeLocal(t, ws, "plugins/a.jar", []byte("replacement"))
	if err := adapter.Deploy(ctx, Bundle{WorkspaceDir: ws, Update: []string{"plugins/a.jar"}, TotalBytes: 11}, nil); err != nil {
		t.Fatalf("Deploy root .: %v", err)
	}
	if string(fsys.files["plugins/a.jar"]) != "replacement" {
		t.Fatalf("replacement failed: %q", fsys.files["plugins/a.jar"])
	}
	if err := adapter.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestSecretsAndProfiles(t *testing.T) {
	sec := NewMemorySecrets()
	if err := sec.Set("k", "v"); err != nil {
		t.Fatal(err)
	}
	if v, err := sec.Get("k"); err != nil || v != "v" {
		t.Fatalf("memory secret = %q %v", v, err)
	}
	if _, err := sec.Get("missing"); !errors.Is(err, ErrSecretNotFound) {
		t.Fatalf("missing secret error = %v", err)
	}
	if _, ok := FindProfile("calagopus"); !ok {
		t.Fatal("calagopus profile missing")
	}
	if p, ok := FindProfileByName("calagopus panel"); !ok || p.Adapter != model.HostCalagopus {
		t.Fatalf("calagopus profile lookup = %+v %v", p, ok)
	}
	if _, ok := FindProfileByName("aternos"); !ok {
		t.Fatal("aternos profile missing")
	}
	// Adapter construction errors when credentials are missing.
	_, err := NewAdapter(model.HostTarget{ID: "h1", Kind: model.HostCalagopus, PanelURL: "https://panel.example.com", ServerID: "srv"}, sec, AdapterOptions{})
	if err == nil || !strings.Contains(err.Error(), "API key") {
		t.Fatalf("expected missing API key error, got %v", err)
	}
}

func newSFTPForTest(fs sftpFS, root string, closeFn func() error) *SFTP {
	return &SFTP{
		root:    root,
		fs:      fs,
		closeFn: closeFn,
	}
}
