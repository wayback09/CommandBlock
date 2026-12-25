package backup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dev.servebuilder.app/internal/model"
	"dev.servebuilder.app/internal/workspace"
)

type fixture struct {
	*testing.T
	*Set
	root string
}

var ctx = context.Background()

func setup(t *testing.T) *fixture {
	st := workspace.NewStore(t.TempDir())
	meta, err := st.CreateProject("Test")
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t, For(st, meta.ID), st.WorkspaceDir(meta.ID)}
	f.software(model.LoaderPaper, "26.3")
	return f
}

func (f *fixture) software(l model.Loader, version string) {
	f.ok(f.store.WriteStateJSON(f.id, "software.json", model.SoftwareState{Loader: l, MCVersion: version}))
}

func (f *fixture) ok(err error) {
	f.Helper()
	if err != nil {
		f.Fatal(err)
	}
}

func (f *fixture) write(files map[string]string) {
	f.Helper()
	for rel, text := range files {
		p := filepath.Join(f.root, filepath.FromSlash(rel))
		f.ok(os.MkdirAll(filepath.Dir(p), 0o755))
		f.ok(os.WriteFile(p, []byte(text), 0o644))
	}
}

func (f *fixture) want(files map[string]string) {
	f.Helper()
	for rel, text := range files {
		data, err := os.ReadFile(filepath.Join(f.root, filepath.FromSlash(rel)))
		if err != nil {
			data = []byte("(none)")
		}
		if string(data) != text {
			f.Errorf("%s = %q, want %q", rel, data, text)
		}
	}
}

func (f *fixture) list() []Info {
	f.Helper()
	l, err := f.List()
	f.ok(err)
	return l
}

func TestGoingBackBringsBackWorldsAndPlayerData(t *testing.T) {
	f := setup(t)
	if _, err := f.Create(ctx, ByYou, nil); !errors.Is(err, ErrNoWorld) {
		t.Fatalf("no world: %v", err)
	}
	f.write(map[string]string{
		"server.properties":                    "level-name=survival\n",
		"survival/level.dat":                   "old level",
		"survival/region/r.0.0.mca":            strings.Repeat("old region ", 1000),
		"survival/session.lock":                "locked",
		"minigames/level.dat":                  "arena",
		"libraries/a/level.txt":                "not a world",
		"plugins/Essentials.jar":               "jar",
		"plugins/Essentials/config.yml":        "settings",
		"plugins/Essentials/userdata/anna.yml": "money: 5",
		"plugins/Claims/claims.db":             "old claims",
		"plugins/Claims/limits.yml":            "followed by History",
		"plugins/dynmap/web/tiles/1.png":       "map",
	})
	f.ok(f.store.RecordManaged(f.id, "plugins/Claims/limits.yml", "config", "agent"))
	var last, total int64
	b, err := f.Create(ctx, ByYou, func(d, n int64) { last, total = d, n })
	f.ok(err)
	if strings.Join(b.Worlds, ",") != "minigames,survival" || b.Files != 5 || last != total || total != b.Bytes {
		t.Fatalf("backup = %+v, progress %d of %d", b, last, total)
	}

	f.write(map[string]string{
		"survival/level.dat":                   "new level",
		"survival/region/r.0.1.mca":            "new region",
		"survival_nether/region/r.0.0.mca":     "new nether",
		"plugins/Essentials/config.yml":        "new settings",
		"plugins/Essentials/userdata/anna.yml": "money: 500",
		"plugins/Essentials/userdata/bob.yml":  "money: 1",
		"plugins/Claims/claims.db":             "new claims",
		"plugins/Claims/claims.db-wal":         "journal of the new claims",
		"plugins/Claims/limits.yml":            "new limits",
	})
	f.ok(f.Restore(ctx, b, nil))
	f.want(map[string]string{
		"survival/level.dat":                   "old level",
		"survival/region/r.0.0.mca":            strings.Repeat("old region ", 1000),
		"survival/region/r.0.1.mca":            "(none)",
		"survival_nether/region/r.0.0.mca":     "(none)",
		"minigames/level.dat":                  "arena",
		"plugins/Essentials.jar":               "jar",
		"plugins/Essentials/config.yml":        "new settings",
		"plugins/Essentials/userdata/anna.yml": "money: 5",
		"plugins/Essentials/userdata/bob.yml":  "money: 1",
		"plugins/Claims/claims.db":             "old claims",
		"plugins/Claims/claims.db-wal":         "(none)",
		"plugins/Claims/limits.yml":            "new limits",
	})

	// What was there before is a backup too.
	list := f.list()
	if len(list) != 2 || list[0].Reason != BeforeRestore {
		t.Fatalf("backups = %+v", list)
	}
	f.ok(f.Restore(ctx, list[0], nil))
	f.want(map[string]string{
		"survival/level.dat":                   "new level",
		"survival_nether/region/r.0.0.mca":     "new nether",
		"plugins/Essentials/userdata/anna.yml": "money: 500",
		"plugins/Claims/claims.db":             "new claims",
		"plugins/Claims/claims.db-wal":         "journal of the new claims",
	})
	f.nothingLeft()
}

func (f *fixture) nothingLeft() {
	f.Helper()
	left, _ := filepath.Glob(filepath.Join(f.Dir(), ".*"))
	if len(left) != 0 {
		f.Errorf("left behind: %v", left)
	}
}

func TestADamagedBackupChangesNothing(t *testing.T) {
	f := setup(t)
	f.write(map[string]string{"world/level.dat": "old", "world/region/r.0.0.mca": strings.Repeat("region", 2000)})
	b, err := f.Create(ctx, ByYou, nil)
	f.ok(err)
	f.write(map[string]string{"world/level.dat": "new"})
	data, err := os.ReadFile(f.ZipPath(b))
	f.ok(err)
	data[len(data)/2] ^= 0xff
	f.ok(os.WriteFile(f.ZipPath(b), data, 0o644))
	if err := f.Restore(ctx, b, nil); err == nil || !strings.Contains(err.Error(), "nothing was changed") {
		t.Errorf("err = %v", err)
	}
	f.want(map[string]string{"world/level.dat": "new"})
	f.nothingLeft()
}

func TestAStoppedBackupLeavesNothing(t *testing.T) {
	f := setup(t)
	f.write(map[string]string{"world/level.dat": "old", "world/a.bin": "a", "world/b.bin": "b"})
	c, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := f.Create(c, ByYou, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
	if n := len(f.list()); n != 0 {
		t.Errorf("%d backups", n)
	}
	f.nothingLeft()
}

func TestAutomaticBackups(t *testing.T) {
	f := setup(t)
	auto := func() bool {
		t.Helper()
		made, err := f.CreateIfChanged(ctx, Daily, nil)
		f.ok(err)
		return made
	}
	if auto() {
		t.Error("backed up a server without a world")
	}
	f.write(map[string]string{"world/level.dat": "0"})
	mine, err := f.Create(ctx, ByYou, nil)
	f.ok(err)
	if auto() {
		t.Error("backed up the same world twice")
	}
	for i := range keepAutomatic + 3 {
		f.write(map[string]string{"world/level.dat": strings.Repeat("x", i+2)})
		if !auto() {
			t.Error("missed a change")
		}
	}
	list := f.list()
	if len(list) != keepAutomatic+1 || list[len(list)-1].Name != mine.Name {
		t.Errorf("backups = %+v", list)
	}
	files, _ := os.ReadDir(f.Dir())
	if len(files) != 2*len(list) {
		t.Errorf("%d files for %d backups", len(files), len(list))
	}

	// The backup someone goes back to is not dropped to make room.
	oldest := list[len(list)-2]
	f.write(map[string]string{"world/level.dat": "now"})
	f.ok(f.Restore(ctx, oldest, nil))
	f.want(map[string]string{"world/level.dat": "xxxxx"})
	if _, err := os.Stat(f.ZipPath(oldest)); err != nil {
		t.Error(err)
	}
}

func TestBackupsFromAnotherServerType(t *testing.T) {
	f := setup(t)
	f.write(map[string]string{"world/level.dat": "26.3"})
	b, err := f.Create(ctx, ByYou, nil)
	f.ok(err)
	f.software(model.LoaderPaper, "1.21.11")
	if err := f.Restore(ctx, b, nil); err == nil {
		t.Error("an older Minecraft got a newer world")
	}
	f.software(model.LoaderFabric, "26.3")
	if err := f.Restore(ctx, b, nil); err == nil {
		t.Error("Fabric got the world of Paper")
	}
	f.software(model.LoaderPaper, "26.4")
	f.ok(f.Restore(ctx, b, nil))
	for _, c := range []struct {
		a, b string
		want bool
	}{{"26.3", "1.21.11", true}, {"1.21.4", "1.21.11", false}, {"1.21", "1.21", false}, {"1.21.1", "1.21", true}, {"26w14a", "26.3", false}} {
		if newer(c.a, c.b) != c.want {
			t.Error(fmt.Sprint(c))
		}
	}
}

func TestFreeSpace(t *testing.T) {
	n, err := freeSpace(t.TempDir())
	if err != nil || n <= 0 {
		t.Errorf("%d %v", n, err)
	}
}
