package deploy

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"dev.servebuilder.app/internal/hosting"
	"dev.servebuilder.app/internal/model"
	"dev.servebuilder.app/internal/workspace"
)

type fakeAdapter struct {
	kind      model.HostKind
	cap       hosting.Capabilities
	remote    map[string][]byte
	failReady bool
	timeout   bool
	calls     []string
	deployed  []string
	deleted   []string
	downloads []string
}

func newFake(kind model.HostKind) *fakeAdapter {
	cap := hosting.Capabilities{List: true, Write: true, Delete: true, Power: true, Restart: true, Logs: true, Backup: true}
	if kind == model.HostSFTP {
		cap = hosting.Capabilities{List: true, Write: true, Delete: true, Backup: true}
	}
	return &fakeAdapter{kind: kind, cap: cap, remote: map[string][]byte{}}
}

func (f *fakeAdapter) Kind() model.HostKind               { return f.kind }
func (f *fakeAdapter) Capabilities() hosting.Capabilities { return f.cap }
func (f *fakeAdapter) Test(ctx context.Context) error     { return nil }
func (f *fakeAdapter) Close() error                       { return nil }

func (f *fakeAdapter) Snapshot(ctx context.Context, paths []string) (map[string]hosting.RemoteFile, error) {
	out := map[string]hosting.RemoteFile{}
	for _, p := range paths {
		if b, ok := f.remote[p]; ok {
			out[p] = hosting.RemoteFile{Path: p, Size: int64(len(b)), ModTime: time.Now()}
		}
	}
	return out, nil
}

func (f *fakeAdapter) Download(ctx context.Context, path string, w io.Writer) error {
	f.downloads = append(f.downloads, path)
	b, ok := f.remote[path]
	if !ok {
		return errors.New("HTTP 404: file not found")
	}
	_, err := w.Write(b)
	return err
}

func (f *fakeAdapter) Deploy(ctx context.Context, b hosting.Bundle, progress func(hosting.Progress)) error {
	f.calls = append(f.calls, "deploy")
	f.deployed = nil
	f.deleted = nil
	for _, rel := range b.Update {
		src, err := workspace.SafeJoin(b.WorkspaceDir, rel)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		f.remote[rel] = data
		f.deployed = append(f.deployed, rel)
	}
	for _, rel := range b.Deletes {
		delete(f.remote, rel)
		f.deleted = append(f.deleted, rel)
	}
	return nil
}

func (f *fakeAdapter) Power(ctx context.Context, action hosting.PowerAction) error {
	f.calls = append(f.calls, "power:"+string(action))
	return nil
}

func (f *fakeAdapter) WaitReady(ctx context.Context, timeout time.Duration, progress func(hosting.Progress)) (hosting.LogReport, error) {
	f.calls = append(f.calls, "wait")
	if f.failReady {
		return hosting.LogReport{Ready: false, Errors: []string{"ERROR could not load plugin"}}, nil
	}
	if f.timeout {
		return hosting.LogReport{Ready: false, TimedOut: true}, nil
	}
	return hosting.LogReport{Ready: true}, nil
}

func setupProject(t *testing.T) (*workspace.Store, string) {
	t.Helper()
	store := workspace.NewStore(t.TempDir())
	meta, err := store.CreateProject("Deploy Test")
	if err != nil {
		t.Fatal(err)
	}
	return store, meta.ID
}

func writeManaged(t *testing.T, store *workspace.Store, id, rel, content, kind, owner string) {
	t.Helper()
	p, err := store.WorkspacePath(id, rel)
	if err != nil {
		t.Fatal(err)
	}
	if err := workspace.WriteFileAtomic(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordManaged(id, rel, kind, owner); err != nil {
		t.Fatal(err)
	}
}

func TestAutoSyncDeltaAndRollback(t *testing.T) {
	store, id := setupProject(t)
	mgr := NewManager(store)
	target := model.HostTarget{ID: "host1", Name: "Host 1", Kind: model.HostCalagopus}
	fake := newFake(model.HostCalagopus)
	ctx := context.Background()

	writeManaged(t, store, id, "server.properties", "difficulty=normal\n", "config", "server.properties")
	writeManaged(t, store, id, "plugins/a.jar", "jar-a-v1", "jar", "PluginA")
	writeManaged(t, store, id, "plugins/b.jar", "jar-b-v1", "jar", "PluginB")

	res, err := mgr.Sync(ctx, id, target, fake, SyncOptions{})
	if err != nil {
		t.Fatalf("initial sync: %v", err)
	}
	if res.NeedsConfirmation || res.Revision.ID != 1 {
		t.Fatalf("unexpected result: %+v", res)
	}
	if len(fake.remote) != 3 || len(fake.deployed) != 3 || len(fake.deleted) != 0 {
		t.Fatalf("initial deploy remote=%d deployed=%v deleted=%v", len(fake.remote), fake.deployed, fake.deleted)
	}
	if strings.Join(fake.calls, ",") != "power:stop,deploy,power:start,wait" {
		t.Fatalf("calls = %v", fake.calls)
	}
	st, err := mgr.LoadState(id, "host1")
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Deployed) != 3 || len(st.History) != 1 || st.History[0].Status != model.StatusVerified {
		t.Fatalf("state after sync: deployed=%d history=%+v", len(st.Deployed), st.History)
	}
	if j, _ := mgr.LoadJournal(id, "host1"); j != nil {
		t.Fatalf("journal left behind: %+v", j)
	}

	// Second sync: one update, one add, one delete; only the delta should be deployed.
	fake.calls = nil
	writeManaged(t, store, id, "server.properties", "difficulty=hard\n", "config", "server.properties")
	writeManaged(t, store, id, "plugins/c.jar", "jar-c-v1", "jar", "PluginC")
	if err := os.Remove(filepath.Join(store.WorkspaceDir(id), "plugins", "b.jar")); err != nil {
		t.Fatal(err)
	}
	res, err = mgr.Sync(ctx, id, target, fake, SyncOptions{})
	if err != nil {
		t.Fatalf("second sync: %v", err)
	}
	sort.Strings(fake.deployed)
	sort.Strings(fake.deleted)
	if strings.Join(fake.deployed, ",") != "plugins/c.jar,server.properties" || strings.Join(fake.deleted, ",") != "plugins/b.jar" {
		t.Fatalf("delta deploy = %v delete=%v", fake.deployed, fake.deleted)
	}
	if res.Revision.FilesAdded != 1 || res.Revision.FilesUpdated != 1 || res.Revision.FilesDeleted != 1 {
		t.Fatalf("revision counts = %+v", res.Revision)
	}
	if _, ok := fake.remote["plugins/b.jar"]; ok {
		t.Fatal("deleted file still remote")
	}

	// No changes -> no calls.
	fake.calls = nil
	res, err = mgr.Sync(ctx, id, target, fake, SyncOptions{})
	if err != nil || res.Revision.ID != 0 && !res.Diff.Empty() {
		t.Fatalf("no-op sync: res=%+v err=%v", res, err)
	}
	if len(fake.calls) != 0 {
		t.Fatalf("no-op sync touched host: %v", fake.calls)
	}

	// Failed startup -> automatic rollback to the previous deployed files.
	fake.calls = nil
	fake.failReady = true
	writeManaged(t, store, id, "server.properties", "difficulty=peaceful\n", "config", "server.properties")
	writeManaged(t, store, id, "plugins/d.jar", "jar-d-v1", "jar", "PluginD")
	if _, err := mgr.Sync(ctx, id, target, fake, SyncOptions{}); err == nil {
		t.Fatal("expected failed sync due to bad startup")
	}
	if string(fake.remote["server.properties"]) != "difficulty=hard\n" {
		t.Fatalf("server.properties was not rolled back: %q", fake.remote["server.properties"])
	}
	if _, ok := fake.remote["plugins/d.jar"]; ok {
		t.Fatal("newly added plugin was not removed by rollback")
	}
	if _, ok := fake.remote["plugins/c.jar"]; !ok {
		t.Fatal("unchanged plugin went missing during rollback")
	}
	st, _ = mgr.LoadState(id, "host1")
	last := st.History[len(st.History)-1]
	if last.Status != model.StatusRolledBack {
		t.Fatalf("last revision status = %q, want rolled_back", last.Status)
	}
	if j, _ := mgr.LoadJournal(id, "host1"); j != nil {
		t.Fatalf("journal left after rollback: %+v", j)
	}
	// Restore the workspace to the deployed state to compare next operations.
	writeManaged(t, store, id, "server.properties", "difficulty=hard\n", "config", "server.properties")
	fake.failReady = false
}

func TestDriftConfirmation(t *testing.T) {
	store, id := setupProject(t)
	mgr := NewManager(store)
	target := model.HostTarget{ID: "host1", Name: "Host 1", Kind: model.HostCalagopus}
	fake := newFake(model.HostCalagopus)
	ctx := context.Background()
	writeManaged(t, store, id, "server.properties", "difficulty=normal\n", "config", "server.properties")
	if _, err := mgr.Sync(ctx, id, target, fake, SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	// Someone edits the remote file to a different size.
	fake.remote["server.properties"] = []byte("difficulty=normal\nmax-players=99\n")
	writeManaged(t, store, id, "server.properties", "difficulty=hard\n", "config", "server.properties")

	fake.calls = nil
	_, err := mgr.Sync(ctx, id, target, fake, SyncOptions{})
	var de *DriftError
	if !errors.As(err, &de) || len(de.Drift) != 1 {
		t.Fatalf("expected DriftError, got %v", err)
	}
	if len(fake.calls) != 0 {
		t.Fatalf("host was touched before drift confirmation: %v", fake.calls)
	}

	confirmed := false
	_, err = mgr.Sync(ctx, id, target, fake, SyncOptions{ConfirmDrift: func(ctx context.Context, drift []Drift) (bool, error) {
		confirmed = true
		return false, nil
	}})
	if err == nil || !confirmed || len(fake.calls) != 0 {
		t.Fatalf("cancel drift: err=%v confirmed=%v calls=%v", err, confirmed, fake.calls)
	}

	fake.downloads = nil
	_, err = mgr.Sync(ctx, id, target, fake, SyncOptions{ConfirmDrift: func(ctx context.Context, drift []Drift) (bool, error) { return true, nil }})
	if err != nil {
		t.Fatalf("confirmed sync failed: %v", err)
	}
	if len(fake.downloads) == 0 {
		t.Fatal("remote file was not downloaded for backup before overwrite")
	}
	if string(fake.remote["server.properties"]) != "difficulty=hard\n" {
		t.Fatalf("remote after sync = %q", fake.remote["server.properties"])
	}
}

func TestSFTPAwaitingConfirmationAndUndo(t *testing.T) {
	store, id := setupProject(t)
	mgr := NewManager(store)
	target := model.HostTarget{ID: "sftp1", Name: "SFTP Host", Kind: model.HostSFTP}
	fake := newFake(model.HostSFTP)
	ctx := context.Background()
	writeManaged(t, store, id, "server.properties", "one\n", "config", "server.properties")
	writeManaged(t, store, id, "plugins/a.jar", "a1", "jar", "A")

	res, err := mgr.Sync(ctx, id, target, fake, SyncOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !res.NeedsConfirmation || res.ManualHost {
		t.Fatalf("SFTP sync result = %+v", res)
	}
	st, _ := mgr.LoadState(id, "sftp1")
	if len(st.History) != 1 || st.History[0].Status != model.StatusAwaiting {
		t.Fatalf("history = %+v", st.History)
	}
	if _, err := mgr.Sync(ctx, id, target, fake, SyncOptions{}); !errors.Is(err, ErrAwaitingConfirmation) {
		t.Fatalf("second sync while awaiting = %v, want ErrAwaitingConfirmation", err)
	}
	if _, err := mgr.Confirm(id, "sftp1"); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	st, _ = mgr.LoadState(id, "sftp1")
	if st.History[0].Status != model.StatusVerified {
		t.Fatalf("status after confirm = %q", st.History[0].Status)
	}
	if j, _ := mgr.LoadJournal(id, "sftp1"); j != nil {
		t.Fatal("journal left after confirm")
	}

	// An update that awaits confirmation can be undone with Rollback.
	writeManaged(t, store, id, "server.properties", "two\n", "config", "server.properties")
	writeManaged(t, store, id, "plugins/b.jar", "b1", "jar", "B")
	if _, err := mgr.Sync(ctx, id, target, fake, SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	if string(fake.remote["server.properties"]) != "two\n" {
		t.Fatalf("uploaded file = %q", fake.remote["server.properties"])
	}
	if _, err := mgr.Rollback(ctx, id, "sftp1", fake, nil); err != nil {
		t.Fatalf("rollback: %v", err)
	}
	if string(fake.remote["server.properties"]) != "one\n" {
		t.Fatalf("file not restored: %q", fake.remote["server.properties"])
	}
	if _, ok := fake.remote["plugins/b.jar"]; ok {
		t.Fatal("created file not removed by rollback")
	}
	st, _ = mgr.LoadState(id, "sftp1")
	if st.History[len(st.History)-1].Status != model.StatusRolledBack {
		t.Fatalf("last history status = %+v", st.History[len(st.History)-1])
	}
	if len(st.Deployed) != 2 || st.Deployed["server.properties"].SHA256 == "" {
		t.Fatalf("deployed manifest not restored: %+v", st.Deployed)
	}
}

func TestManualHostPackagesAndMirror(t *testing.T) {
	store, id := setupProject(t)
	mgr := NewManager(store)
	exportDir := t.TempDir()
	target := model.HostTarget{ID: "manual1", Name: "Aternos", Kind: model.HostManual, ExportDir: exportDir}
	fake := hosting.NewManual(target, exportDir)
	ctx := context.Background()
	writeManaged(t, store, id, "server.properties", "v1\n", "config", "server.properties")
	writeManaged(t, store, id, "plugins/a.jar", "a1", "jar", "A")

	res, err := mgr.Sync(ctx, id, target, fake, SyncOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !res.NeedsConfirmation || !res.ManualHost {
		t.Fatalf("manual sync result = %+v", res)
	}
	zipPath := filepath.Join(exportDir, "commandblock-update-1.zip")
	if _, err := os.Stat(zipPath); err != nil {
		t.Fatalf("update zip missing: %v", err)
	}
	if res.ManualZip != zipPath {
		t.Fatalf("ManualZip = %q, want %q", res.ManualZip, zipPath)
	}
	st, _ := mgr.LoadState(id, "manual1")
	if len(st.Deployed) != 0 {
		t.Fatalf("manual deploy should not advance until confirm: %+v", st.Deployed)
	}
	if _, err := mgr.Sync(ctx, id, target, fake, SyncOptions{}); !errors.Is(err, ErrAwaitingConfirmation) {
		t.Fatalf("second manual sync = %v", err)
	}
	if _, err := mgr.Confirm(id, "manual1"); err != nil {
		t.Fatalf("confirm manual: %v", err)
	}
	st, _ = mgr.LoadState(id, "manual1")
	if len(st.Deployed) != 2 {
		t.Fatalf("deployed after manual confirm = %+v", st.Deployed)
	}

	// Next change: before.zip should contain the previous file content.
	writeManaged(t, store, id, "server.properties", "v2\n", "config", "server.properties")
	writeManaged(t, store, id, "plugins/a.jar", "a2", "jar", "A")
	res, err = mgr.Sync(ctx, id, target, fake, SyncOptions{})
	if err != nil {
		t.Fatal(err)
	}
	rollbackZip := filepath.Join(exportDir, "commandblock-rollback-2.zip")
	if _, err := os.Stat(rollbackZip); err != nil {
		t.Fatalf("rollback zip missing: %v", err)
	}
	dest := t.TempDir()
	if _, err := workspace.ExtractZip(rollbackZip, dest, 0, 0); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(dest, "server.properties"))
	if string(data) != "v1\n" {
		t.Fatalf("rollback package has %q, want v1", data)
	}
	data, _ = os.ReadFile(filepath.Join(dest, "plugins", "a.jar"))
	if string(data) != "a1" {
		t.Fatalf("rollback package jar = %q, want a1", data)
	}

	// Undo while waiting: state stays at the confirmed revision and rollback zip is reported.
	_, err = mgr.Rollback(ctx, id, "manual1", fake, nil)
	if err != nil {
		t.Fatalf("manual rollback: %v", err)
	}
	st, _ = mgr.LoadState(id, "manual1")
	if st.History[len(st.History)-1].Status != model.StatusRolledBack {
		t.Fatalf("manual rollback status = %+v", st.History[len(st.History)-1])
	}
	if st.Deployed["server.properties"].SHA256 == "" {
		t.Fatal("deployed manifest lost after manual rollback")
	}
}

func TestInterruptedJournalRecovery(t *testing.T) {
	store, id := setupProject(t)
	mgr := NewManager(store)
	target := model.HostTarget{ID: "host1", Kind: model.HostCalagopus}
	fake := newFake(model.HostCalagopus)
	ctx := context.Background()
	writeManaged(t, store, id, "server.properties", "v1\n", "config", "server.properties")
	if _, err := mgr.Sync(ctx, id, target, fake, SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	managed, _ := store.RefreshManaged(id)
	state, _ := mgr.LoadState(id, "host1")
	// Simulate a crash mid-sync: journal with previous/new manifests and an unrecovered new file.
	fake.remote["plugins/half.jar"] = []byte("partial")
	j := &Journal{
		TargetID: "host1", Revision: 2, Phase: PhaseUploaded, Adapter: model.HostCalagopus,
		Previous:     state.Deployed.Clone(),
		New:          managed.Clone(),
		Diff:         model.Diff{Add: []model.Change{{Path: "plugins/half.jar", Kind: model.ChangeAdd, New: managed["server.properties"]}}},
		CreatedPaths: []string{"plugins/half.jar"},
		BeforeDir:    "snapshots/host1/2/before",
	}
	if err := mgr.saveJournal(id, j); err != nil {
		t.Fatal(err)
	}
	beforeAbs, _ := mgr.absState(id, j.BeforeDir)
	if err := os.MkdirAll(beforeAbs, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(beforeAbs, "server.properties"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	j.BeforeFiles = []string{"server.properties"}
	state.History = append(state.History, model.Revision{ID: 2, Status: model.StatusPending})
	_ = mgr.SaveState(id, state)
	_ = mgr.saveJournal(id, j)
	writeManaged(t, store, id, "server.properties", "v2\n", "config", "server.properties")

	fake.calls = nil
	if _, err := mgr.Sync(ctx, id, target, fake, SyncOptions{}); err != nil {
		t.Fatalf("recovery sync failed: %v", err)
	}
	if _, ok := fake.remote["plugins/half.jar"]; ok {
		t.Fatal("interrupted file was not rolled back")
	}
	if string(fake.remote["server.properties"]) != "v2\n" {
		t.Fatalf("recovered sync remote = %q", fake.remote["server.properties"])
	}
	if !containsCall(fake.calls, "power:stop") || !containsCall(fake.calls, "deploy") {
		t.Fatalf("recovery did not deploy/stop: %v", fake.calls)
	}
}

func containsCall(calls []string, want string) bool {
	for _, c := range calls {
		if c == want {
			return true
		}
	}
	return false
}
