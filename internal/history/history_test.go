package history

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dev.servebuilder.app/internal/model"
	"dev.servebuilder.app/internal/workspace"
)

type fixture struct {
	*testing.T
	*Log
	st *workspace.Store
	id string
}

func setup(t *testing.T) *fixture {
	st := workspace.NewStore(t.TempDir())
	meta, err := st.CreateProject("Test")
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t, For(st, meta.ID), st, meta.ID}
	f.ok(st.WriteStateJSON(meta.ID, "software.json", model.SoftwareState{Loader: model.LoaderPaper, MCVersion: "26.3"}))
	return f
}

func (f *fixture) ok(err error) {
	f.Helper()
	if err != nil {
		f.Fatal(err)
	}
}

// write puts a file in the workspace, and follows it when kind is not empty.
func (f *fixture) write(rel, text, kind string) {
	f.Helper()
	p, err := f.st.WorkspacePath(f.id, rel)
	f.ok(err)
	f.ok(os.MkdirAll(filepath.Dir(p), 0o755))
	f.ok(os.WriteFile(p, []byte(text), 0o644))
	if kind != "" {
		f.ok(f.st.RecordManaged(f.id, rel, kind, "test"))
	}
}

func (f *fixture) read(rel string) string {
	p, _ := f.st.WorkspacePath(f.id, rel)
	data, err := os.ReadFile(p)
	if err != nil {
		return "(none)"
	}
	return string(data)
}

func (f *fixture) plan(name string, phase string) {
	now := time.Now()
	f.ok(f.st.SavePlan(f.id, &model.Plan{ID: name, ApprovedAt: &now}))
	f.ok(f.st.UpdateMeta(f.id, func(m *model.ProjectMeta) { m.Phase = phase }))
}

// edit changes a config the way the AI's tools do.
func (f *fixture) edit(rel, text string) {
	f.Helper()
	f.ok(f.NoteOriginal(rel))
	f.write(rel, text, "config")
}

func (f *fixture) entries() []Entry {
	f.Helper()
	e, err := f.List()
	f.ok(err)
	return e
}

func TestUndoPutsEverythingBackButPlayerData(t *testing.T) {
	f := setup(t)
	f.write("server.properties", "difficulty=normal\n", "config")
	f.write("plugins/claims-1.jar", "old jar", "jar")
	f.write("plugins/Essentials/config.yml", "money: 100\n", "") // the plugin's own file
	f.write("plugins/Essentials/userdata/anna.yml", "balance: 5\n", "")
	f.write("eula.txt", "eula=true\n", "config")
	f.plan("one", model.PhaseReady)
	f.ok(f.Save("First build", ByAI, Works))

	// The next plan is already on disk when its build starts.
	f.plan("two", model.PhasePlanned)
	f.ok(f.Baseline())
	if n := len(f.entries()); n != 1 {
		t.Fatalf("an unchanged server got %d versions", n)
	}
	f.edit("server.properties", "difficulty=hard\n")
	f.edit("plugins/Essentials/config.yml", "money: 9999\n")
	f.edit("plugins/Kits/kits.yml", "starter: sword\n")
	f.write("plugins/kits.jar", "kits", "jar")
	f.write("plugins-src/kits/src/Kits.java", "class Kits {}", "")
	f.write("plugins-src/kits/build/Kits.class", "compiled", "")
	p, _ := f.st.WorkspacePath(f.id, "plugins/claims-1.jar")
	f.ok(os.Remove(p))
	f.ok(f.st.DropManaged(f.id, "plugins/claims-1.jar"))
	f.write("plugins/claims-2.jar", "new jar", "jar")
	f.plan("two", model.PhaseReady)
	f.ok(f.Save("Hard mode and kits", ByAI, Broken))
	f.write("plugins/Essentials/userdata/anna.yml", "balance: 500\n", "") // Anna played

	var got []string
	for _, c := range f.Changes(f.entries(), 1) {
		got = append(got, c.How+" "+c.Path)
	}
	want := "added plugins-src/kits/src/Kits.java, changed plugins/Essentials/config.yml, added plugins/Kits/kits.yml, " +
		"removed plugins/claims-1.jar, added plugins/claims-2.jar, added plugins/kits.jar, changed server.properties"
	if strings.Join(got, ", ") != want {
		t.Errorf("changes = %s", strings.Join(got, ", "))
	}

	check := func(when string, files map[string]string, plan string) {
		t.Helper()
		for rel, text := range files {
			if got := f.read(rel); got != text {
				t.Errorf("%s: %s = %q, want %q", when, rel, got, text)
			}
		}
		if p, _ := f.st.LoadPlan(f.id); p == nil || p.ID != plan {
			t.Errorf("%s: plan = %+v, want %s", when, p, plan)
		}
		if m, _ := f.st.LoadMeta(f.id); m.Phase != model.PhaseReady {
			t.Errorf("%s: phase = %q", when, m.Phase)
		}
	}
	e, err := f.Restore(1)
	f.ok(err)
	if e.Title != "Went back to: First build" || e.Check != Works || e.By != ByUndo {
		t.Errorf("undo recorded as %+v", e)
	}
	check("undo", map[string]string{
		"server.properties":                    "difficulty=normal\n",
		"plugins/Essentials/config.yml":        "money: 100\n",
		"plugins/Essentials/userdata/anna.yml": "balance: 500\n",
		"plugins/Kits/kits.yml":                "(none)",
		"plugins/kits.jar":                     "(none)",
		"plugins/claims-1.jar":                 "old jar",
		"plugins/claims-2.jar":                 "(none)",
		"plugins-src/kits/src/Kits.java":       "(none)",
		"eula.txt":                             "eula=true\n",
	}, "one")
	managed, _ := f.st.LoadManaged(f.id)
	if _, ok := managed["plugins/kits.jar"]; ok || managed["plugins/claims-1.jar"].Kind != "jar" {
		t.Errorf("managed files are wrong after undo: %v", managed)
	}

	// And the undo can be undone.
	_, err = f.Restore(2)
	f.ok(err)
	check("redo", map[string]string{
		"server.properties":                    "difficulty=hard\n",
		"plugins/Essentials/config.yml":        "money: 9999\n",
		"plugins/Essentials/userdata/anna.yml": "balance: 500\n",
		"plugins/Kits/kits.yml":                "starter: sword\n",
		"plugins/kits.jar":                     "kits",
		"plugins/claims-1.jar":                 "(none)",
		"plugins-src/kits/src/Kits.java":       "class Kits {}",
	}, "two")
}

func TestChangesByHandAreKeptBeforeGoingBack(t *testing.T) {
	f := setup(t)
	f.write("server.properties", "a=1\n", "config")
	f.plan("one", model.PhaseReady)
	f.ok(f.Save("One", ByAI, Works))
	f.edit("server.properties", "a=2\n")
	f.ok(f.Save("Two", ByAI, Works))
	f.write("server.properties", "a=mine\n", "")
	_, err := f.Restore(1)
	f.ok(err)
	entries := f.entries()
	if len(entries) != 4 || entries[2].By != ByYou {
		t.Fatalf("versions = %+v", entries)
	}
	if text, err := f.Content(entries[2].ID, "server.properties"); err != nil || text != "a=mine\n" {
		t.Errorf("the change by hand is lost: %q %v", text, err)
	}
}

func TestMinecraftRewritingItsSettingsIsNoChange(t *testing.T) {
	f := setup(t)
	f.write("server.properties", "#Mon\nb=2\na=1\n", "config")
	f.ok(f.Save("One", ByAI, ""))
	f.write("server.properties", "#Tue\na=1\nb=2\n", "")
	f.ok(f.Save("Two", ByAI, Works))
	if e := f.entries(); len(e) != 1 || e[0].Check != Works {
		t.Errorf("versions = %+v", e)
	}
}

func TestExistingServerGetsAFirstVersion(t *testing.T) {
	f := setup(t)
	f.write("server.properties", "a=1\n", "config")
	software, err := os.ReadFile(filepath.Join(f.st.StateDir(f.id), "software.json"))
	f.ok(err)
	f.ok(f.st.DeleteState(f.id, "software.json"))
	f.ok(f.Baseline())
	if n := len(f.entries()); n != 0 {
		t.Fatal("a server that was never built has no versions")
	}
	f.ok(os.WriteFile(filepath.Join(f.st.StateDir(f.id), "software.json"), software, 0o644))
	f.plan("one", model.PhaseReady)
	f.ok(f.Baseline())
	f.plan("two", model.PhasePlanned)
	f.edit("server.properties", "a=2\n")
	f.ok(f.Save("Two", ByAI, Works))
	_, err = f.Restore(1)
	f.ok(err)
	if p, _ := f.st.LoadPlan(f.id); f.read("server.properties") != "a=1\n" || p.ID != "one" {
		t.Errorf("got %q and plan %s", f.read("server.properties"), p.ID)
	}
}

func TestNothingChangesWhenAVersionCannotBeRestored(t *testing.T) {
	f := setup(t)
	f.write("server.properties", "a=1\n", "config")
	f.write("plugins/a.jar", "one", "jar")
	f.ok(f.Save("One", ByAI, Works))
	f.write("server.properties", "a=2\n", "config")
	f.write("plugins/a.jar", "two!", "jar")
	f.ok(f.Save("Two", ByAI, Works))
	p, err := f.objectPath(f.entries()[0].Files["plugins/a.jar"].SHA256)
	f.ok(err)
	f.ok(os.WriteFile(p, []byte("damaged"), 0o600))
	if _, err := f.Restore(1); err == nil || f.read("server.properties") != "a=2\n" {
		t.Errorf("err = %v, settings = %q", err, f.read("server.properties"))
	}

	f.ok(f.st.WriteStateJSON(f.id, "software.json", model.SoftwareState{Loader: model.LoaderPaper, MCVersion: "26.4"}))
	if _, err := f.Restore(1); !errors.Is(err, ErrOtherVersion) {
		t.Errorf("going back to an older Minecraft: %v", err)
	}
}

func TestOldVersionsAreDropped(t *testing.T) {
	f := setup(t)
	for i := range keep + 5 {
		f.write("server.properties", fmt.Sprintf("a=%d\n", i), "config")
		f.ok(f.Save("v", ByAI, ""))
	}
	entries := f.entries()
	if len(entries) != keep || entries[0].ID != 6 {
		t.Fatalf("%d versions, the first is %d", len(entries), entries[0].ID)
	}
	n := 0
	_ = filepath.WalkDir(filepath.Join(f.st.StateDir(f.id), "history", "objects"), func(_ string, d os.DirEntry, _ error) error {
		if !d.IsDir() {
			n++
		}
		return nil
	})
	if n > keep+2 {
		t.Errorf("%d files kept for %d versions", n, keep)
	}
	f.write("server.properties", "a=mine\n", "") // one more version, while the list is full
	_, err := f.Restore(entries[0].ID)
	f.ok(err)
	if f.read("server.properties") != "a=5\n" {
		t.Errorf("got %q", f.read("server.properties"))
	}
}

func TestCompare(t *testing.T) {
	a := strings.Split("1 2 3 4 5 6 7 8 9", " ")
	b := strings.Split("1 2 3 4 five 6 7 8 9 10", " ")
	var got strings.Builder
	for _, l := range compare(a, b, 1) {
		got.WriteString(string(l.Op) + l.Text + " ")
	}
	if got.String() != " 4 -5 +five  6 …  9 +10 " {
		t.Errorf("%q", got.String())
	}
	if len(compare(a, a, 1)) != 0 {
		t.Error("equal files differ")
	}
}
