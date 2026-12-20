package workspace

import (
	"archive/zip"
	"os"
	"path/filepath"
	"testing"

	"dev.servebuilder.app/internal/model"
)

func TestCleanRelAndSafeJoin(t *testing.T) {
	good := []string{"server.properties", "plugins/a.jar", "plugins-src/x/src/Main.java"}
	for _, r := range good {
		if _, err := CleanRel(r); err != nil {
			t.Errorf("CleanRel(%q) unexpected error: %v", r, err)
		}
	}
	bad := []string{"", ".", "/etc/passwd", "../secret", "a/../../b", "a\x00b"}
	for _, r := range bad {
		if _, err := CleanRel(r); err == nil {
			t.Errorf("CleanRel(%q) should have failed", r)
		}
	}
	root := t.TempDir()
	if _, err := SafeJoin(root, "../outside"); err == nil {
		t.Error("SafeJoin allowed escape")
	}
	p, err := SafeJoin(root, "plugins/config.yml")
	if err != nil || filepath.Dir(p) != filepath.Join(root, "plugins") {
		t.Errorf("SafeJoin good path: %q %v", p, err)
	}
}

func TestNeverSyncRules(t *testing.T) {
	for _, r := range []string{"world/level.dat", "world_nether/DIM-1/data", "logs/latest.log", "plugins-src/a/Main.java", "cache/x.bin", "plugins-src/plug/src/Main.java"} {
		if !IsNeverSync(r) {
			t.Errorf("expected %q to be excluded from sync", r)
		}
	}
	for _, r := range []string{"server.properties", "plugins/foo.jar", "mods/bar.jar", "config/app.yml", "run.sh", "libraries/x.jar"} {
		if IsNeverSync(r) {
			t.Errorf("expected %q to be syncable", r)
		}
	}
}

func TestManagedRecordRefreshAndDiff(t *testing.T) {
	store := NewStore(t.TempDir())
	meta, err := store.CreateProject("Test Server")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.EnsureProjectDirs(meta.ID); err != nil {
		t.Fatal(err)
	}
	if err := workspaceWrite(store, meta.ID, "server.properties", "difficulty=normal\n"); err != nil {
		t.Fatal(err)
	}
	if err := workspaceWrite(store, meta.ID, "plugins/a.jar", "jar-a"); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordManaged(meta.ID, "server.properties", "config", "test"); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordManaged(meta.ID, "plugins/a.jar", "jar", "TestPlugin"); err != nil {
		t.Fatal(err)
	}
	managed, err := store.LoadManaged(meta.ID)
	if err != nil || len(managed) != 2 {
		t.Fatalf("managed = %+v, err=%v", managed, err)
	}
	deployed := model.Manifest{
		"server.properties": managed["server.properties"],
		"old.jar":           {Path: "old.jar", SHA256: "old", Size: 3},
		"plugins/a.jar":     {Path: "plugins/a.jar", SHA256: "different", Size: 5},
	}
	diff := DiffManifests(managed, deployed)
	if len(diff.Add) != 0 || len(diff.Update) != 1 || diff.Update[0].Path != "plugins/a.jar" || len(diff.Delete) != 1 || diff.Delete[0].Path != "old.jar" {
		t.Fatalf("unexpected diff: %+v", diff)
	}
	// Excluded files in a manifest are ignored by the planner.
	managed["world/level.dat"] = model.ManagedFile{Path: "world/level.dat", SHA256: "x", Size: 1}
	diff = DiffManifests(managed, deployed)
	for _, c := range diff.Add {
		if c.Path == "world/level.dat" {
			t.Fatal("world file leaked into diff")
		}
	}
	// Refresh removes missing managed files and re-hashes changed ones.
	if err := os.Remove(filepath.Join(store.WorkspaceDir(meta.ID), "plugins", "a.jar")); err != nil {
		t.Fatal(err)
	}
	if err := workspaceWrite(store, meta.ID, "server.properties", "difficulty=hard\n"); err != nil {
		t.Fatal(err)
	}
	refreshed, err := store.RefreshManaged(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := refreshed["plugins/a.jar"]; ok {
		t.Error("missing file still in managed manifest")
	}
	if refreshed["server.properties"].SHA256 == managed["server.properties"].SHA256 {
		t.Error("changed file hash was not refreshed")
	}
}

func workspaceWrite(store *Store, id, rel, content string) error {
	p, err := store.WorkspacePath(id, rel)
	if err != nil {
		return err
	}
	return WriteFileAtomic(p, []byte(content), 0o644)
}

func TestZipRoundTripAndSafety(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "plugins", "cfg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "server.properties"), []byte("difficulty=hard"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "plugins", "cfg", "a.yml"), []byte("a: 1"), 0o644); err != nil {
		t.Fatal(err)
	}
	zipPath := filepath.Join(t.TempDir(), "out.zip")
	if err := WriteZipFromRoot(zipPath, root, []string{"server.properties", "plugins/cfg/a.yml"}); err != nil {
		t.Fatal(err)
	}
	dest := t.TempDir()
	got, err := ExtractZip(zipPath, dest, 0, 0)
	if err != nil || len(got) != 2 {
		t.Fatalf("ExtractZip: %v, %v", got, err)
	}
	data, err := os.ReadFile(filepath.Join(dest, "plugins", "cfg", "a.yml"))
	if err != nil || string(data) != "a: 1" {
		t.Fatalf("extracted content = %q, err=%v", data, err)
	}
	// Zip slip entry must be rejected.
	badZip := filepath.Join(t.TempDir(), "bad.zip")
	f, err := os.Create(badZip)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, _ := zw.Create("../escape.txt")
	_, _ = w.Write([]byte("nope"))
	_ = zw.Close()
	_ = f.Close()
	if _, err := ExtractZip(badZip, t.TempDir(), 0, 0); err == nil {
		t.Fatal("zip slip was not rejected")
	}
}

func TestExportWorkspaceZipExcludesWorlds(t *testing.T) {
	store := NewStore(t.TempDir())
	meta, err := store.CreateProject("Export Test")
	if err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"server.properties", "plugins/p.jar", "world/level.dat", "logs/latest.log", "libraries/lib.jar"} {
		if err := workspaceWrite(store, meta.ID, rel, "x"); err != nil {
			t.Fatal(err)
		}
	}
	dest := filepath.Join(t.TempDir(), "export.zip")
	rels, err := store.ExportWorkspaceZip(meta.ID, dest, false)
	if err != nil {
		t.Fatal(err)
	}
	joined := ""
	for _, r := range rels {
		joined += r + "\n"
	}
	if !contains(joined, "server.properties") || !contains(joined, "plugins/p.jar") {
		t.Errorf("missing expected files: %v", rels)
	}
	for _, banned := range []string{"world/", "logs/", "libraries/"} {
		if contains(joined, banned) {
			t.Errorf("export included %q: %v", banned, rels)
		}
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
