// Package history keeps the versions of a server's settings, plugins and
// generated sources, so that a change can be looked at and undone.
//
// It only follows files that CommandBlock or the AI put there or changed. Plugins
// keep player data, such as homes and money, in the same kinds of files, and
// undoing a setting must never undo that.
package history

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"dev.servebuilder.app/internal/model"
	"dev.servebuilder.app/internal/workspace"
)

const (
	logFile    = "history/log.json"
	objectsDir = "history/objects"
	keep       = 60      // versions kept for each server
	maxSource  = 1 << 20 // larger files under plugins-src are not sources
)

// What made a version.
const (
	ByAI   = "ai"
	ByYou  = "you" // changed outside the AI
	ByUndo = "undo"
)

// Whether the server started with a version; "" when nobody tried.
const (
	Works  = "works"
	Broken = "broken"
)

// The files that describe the server next to its workspace.
var stateFiles = []string{"plan.json", "spec.json", "applied-spec.json"}

// File is one file of a version.
type File struct {
	SHA256  string `json:"sha256,omitempty"`
	Size    int64  `json:"size,omitempty"`
	ModTime int64  `json:"mod_time,omitempty"`
	Kind    string `json:"kind"`
	Owner   string `json:"owner,omitempty"`
	// Original marks the state from before the first change to a file that
	// was not followed until then. Absent means that there was no such file.
	Original bool `json:"original,omitempty"`
	Absent   bool `json:"absent,omitempty"`
}

// Entry is one saved version.
type Entry struct {
	ID        int               `json:"id"`
	Time      time.Time         `json:"time"`
	Title     string            `json:"title"`
	By        string            `json:"by"`
	Check     string            `json:"check,omitempty"`
	Loader    model.Loader      `json:"loader,omitempty"`
	MCVersion string            `json:"mc_version,omitempty"`
	Phase     string            `json:"phase,omitempty"`
	Files     map[string]File   `json:"files"`
	State     map[string]string `json:"state,omitempty"` // name to SHA-256
}

// Log is the history of one server.
type Log struct {
	store *workspace.Store
	id    string
}

// One lock for all is enough: saving takes moments.
var mu sync.Mutex

func For(store *workspace.Store, projectID string) *Log { return &Log{store, projectID} }

// List returns the versions, oldest first.
func (l *Log) List() ([]Entry, error) {
	mu.Lock()
	defer mu.Unlock()
	return l.load()
}

func (l *Log) load() ([]Entry, error) {
	var out []Entry
	err := l.store.ReadStateJSON(l.id, logFile, &out)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return out, err
}

func (l *Log) write(entries []Entry) error {
	return l.store.WriteStateJSON(l.id, logFile, entries)
}

// trim forgets the oldest versions, and then the files only they had.
func (l *Log) trim(entries []Entry) error {
	if len(entries) <= keep {
		return nil
	}
	entries = entries[len(entries)-keep:]
	if err := l.write(entries); err != nil {
		return err
	}
	l.dropUnused(entries)
	return nil
}

// Save records the server as it is now. Nothing is added when no file changed
// since the last version, but a new check result is noted on that one.
func (l *Log) Save(title, by, check string) error {
	mu.Lock()
	defer mu.Unlock()
	entries, err := l.load()
	if err != nil {
		return err
	}
	if entries, err = l.save(entries, title, by, check, nil, ""); err != nil {
		return err
	}
	return l.trim(entries)
}

// Baseline records what changed since the last version, before the AI adds to it.
func (l *Log) Baseline() error {
	mu.Lock()
	defer mu.Unlock()
	entries, err := l.load()
	if err != nil {
		return err
	}
	_, err = l.baseline(entries)
	return err
}

func (l *Log) baseline(entries []Entry) ([]Entry, error) {
	title := "Changes made outside the AI"
	phase := model.PhaseReady
	var state map[string]string
	if n := len(entries); n > 0 {
		// The plan and phase on disk may already be about the next version.
		phase = entries[n-1].Phase
		if state = entries[n-1].State; state == nil {
			state = map[string]string{}
		}
	} else {
		if loader, _ := l.software(); loader == "" {
			return entries, nil // nothing was built yet
		}
		title = "Your server before History was added"
		if plan, err := l.store.LoadPlan(l.id); err != nil || plan == nil || plan.ApprovedAt == nil {
			state = map[string]string{}
		}
	}
	return l.save(entries, title, ByYou, "", state, phase)
}

// save adds a version. A nil state and an empty phase mean those on disk.
func (l *Log) save(entries []Entry, title, by, check string, state map[string]string, phase string) ([]Entry, error) {
	var last *Entry
	if n := len(entries); n > 0 {
		last = &entries[n-1]
	}
	files, err := l.scan(last)
	if err != nil {
		return entries, err
	}
	if len(files) == 0 {
		return entries, nil
	}
	if state == nil {
		state = map[string]string{}
		for _, name := range stateFiles {
			data, err := os.ReadFile(filepath.Join(l.store.StateDir(l.id), name))
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return entries, err
			}
			if state[name], err = l.put(data); err != nil {
				return entries, err
			}
		}
	}
	if phase == "" {
		meta, _ := l.store.LoadMeta(l.id)
		phase = meta.Phase
	}
	if last != nil && len(l.changes(*last, Entry{Files: files})) == 0 {
		if check != "" {
			last.Check = check
		}
		last.State, last.Phase = state, phase
		return entries, l.write(entries)
	}
	loader, version := l.software()
	e := Entry{
		ID: 1, Time: time.Now().UTC(), Title: strings.TrimSpace(title), By: by, Check: check,
		Loader: loader, MCVersion: version, Phase: phase, Files: files, State: state,
	}
	if last != nil {
		e.ID = last.ID + 1
	}
	entries = append(entries, e)
	return entries, l.write(entries)
}

// software returns what is installed, not what a plan asks for.
func (l *Log) software() (model.Loader, string) {
	var sw model.SoftwareState
	_ = l.store.ReadStateJSON(l.id, "software.json", &sw)
	return sw.Loader, sw.MCVersion
}

// scan reads and keeps every followed file.
func (l *Log) scan(last *Entry) (map[string]File, error) {
	managed, err := l.store.LoadManaged(l.id)
	if err != nil {
		return nil, err
	}
	out := map[string]File{}
	add := func(rel, kind, owner string) error {
		p, err := l.store.WorkspacePath(l.id, rel)
		if err != nil {
			return err
		}
		info, err := os.Stat(p)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		f := File{Size: info.Size(), ModTime: info.ModTime().UnixNano(), Kind: kind, Owner: owner}
		if last != nil {
			// Reading every jar again would be slow. A file saved just before the
			// last version may have changed since without a new time, so read that.
			settled := last.Time.Add(-3 * time.Second).UnixNano()
			if old := last.Files[rel]; old.SHA256 != "" && old.Size == f.Size && old.ModTime == f.ModTime && old.ModTime < settled && l.has(old.SHA256) {
				f.SHA256 = old.SHA256
				out[rel] = f
				return nil
			}
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if f.SHA256, err = l.put(data); err != nil {
			return err
		}
		out[rel] = f
		return nil
	}
	for rel, f := range managed {
		if (f.Kind != "config" && f.Kind != "jar") || strings.EqualFold(rel, "eula.txt") {
			continue
		}
		if err := add(rel, f.Kind, f.Owner); err != nil {
			return nil, err
		}
	}
	root := l.store.WorkspaceDir(l.id)
	err = filepath.WalkDir(filepath.Join(root, "plugins-src"), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case "build", "run", "bin", "out", ".gradle":
				return fs.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil || !info.Mode().IsRegular() || info.Size() > maxSource || strings.HasSuffix(p, ".jar") {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		return add(filepath.ToSlash(rel), "source", "")
	})
	return out, err
}

// NoteOriginal keeps a config file as it is before the AI first changes it.
func (l *Log) NoteOriginal(rel string) error {
	mu.Lock()
	defer mu.Unlock()
	entries, err := l.load()
	if err != nil || len(entries) == 0 {
		return err
	}
	last := &entries[len(entries)-1]
	if _, known := last.Files[rel]; known {
		return nil
	}
	p, err := l.store.WorkspacePath(l.id, rel)
	if err != nil {
		return err
	}
	f := File{Kind: "config", Owner: "agent", Original: true}
	data, err := os.ReadFile(p)
	switch {
	case errors.Is(err, os.ErrNotExist):
		f.Absent = true
	case err != nil:
		return err
	default:
		f.Size = int64(len(data))
		if f.SHA256, err = l.put(data); err != nil {
			return err
		}
	}
	last.Files[rel] = f
	return l.write(entries)
}

// objectPath is where content is kept, under the name of its checksum.
func (l *Log) objectPath(sum string) (string, error) {
	if len(sum) != 64 || strings.Trim(sum, "0123456789abcdef") != "" {
		return "", fmt.Errorf("invalid checksum %q in the history", sum)
	}
	return filepath.Join(l.store.StateDir(l.id), filepath.FromSlash(objectsDir), sum[:2], sum), nil
}

func (l *Log) has(sum string) bool {
	p, err := l.objectPath(sum)
	if err != nil {
		return false
	}
	_, err = os.Stat(p)
	return err == nil
}

func (l *Log) put(data []byte) (string, error) {
	h := sha256.Sum256(data)
	sum := hex.EncodeToString(h[:])
	if l.has(sum) {
		return sum, nil
	}
	p, err := l.objectPath(sum)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return "", err
	}
	return sum, workspace.WriteFileAtomic(p, data, 0o600) // settings can hold passwords
}

func (l *Log) get(sum string) ([]byte, error) {
	p, err := l.objectPath(sum)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	if h := sha256.Sum256(data); hex.EncodeToString(h[:]) != sum {
		return nil, errors.New("the saved copy is damaged")
	}
	return data, nil
}

func (l *Log) dropUnused(entries []Entry) {
	used := map[string]bool{}
	for _, e := range entries {
		for _, f := range e.Files {
			used[f.SHA256] = true
		}
		for _, sum := range e.State {
			used[sum] = true
		}
	}
	root := filepath.Join(l.store.StateDir(l.id), filepath.FromSlash(objectsDir))
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && !used[d.Name()] {
			_ = os.Remove(p)
		}
		return nil
	})
}

// fileAt finds a file as it was in entries[i], also when it was not followed
// yet. known is false when nobody can tell, and the file is best left alone.
func fileAt(entries []Entry, i int, rel string) (f File, known bool) {
	if f, ok := entries[i].Files[rel]; ok {
		return f, true
	}
	for _, e := range entries[i+1:] {
		f, ok := e.Files[rel]
		if !ok {
			continue
		}
		if f.Original {
			return f, true
		}
		// Plugins and sources are followed from the start, so it was not there.
		return File{Kind: f.Kind, Absent: true}, f.Kind != "config"
	}
	return File{}, false
}

// ErrOtherVersion is returned for a version of another Minecraft or platform.
// A world that was opened in a newer Minecraft cannot go back to an older one.
var ErrOtherVersion = errors.New("that version was for a different Minecraft version or platform, and your world may not survive going back")

// Restore puts the files of a version back, and records that as a new version,
// so that it can be undone too. The server must not be running.
func (l *Log) Restore(entryID int) (Entry, error) {
	mu.Lock()
	defer mu.Unlock()
	entries, err := l.load()
	if err != nil {
		return Entry{}, err
	}
	at := -1
	for i, e := range entries {
		if e.ID == entryID {
			at = i
		}
	}
	if at < 0 {
		return Entry{}, errors.New("that version is no longer kept")
	}
	target := entries[at]
	if loader, version := l.software(); target.Loader != loader || target.MCVersion != version {
		return Entry{}, ErrOtherVersion
	}
	// Keep what is there now first. Nothing may get lost by going back.
	if entries, err = l.baseline(entries); err != nil {
		return Entry{}, fmt.Errorf("keep the current version: %w", err)
	}
	paths := map[string]bool{}
	for _, e := range entries[at:] {
		for rel := range e.Files {
			paths[rel] = true
		}
	}
	type write struct {
		rel  string
		file File
		data []byte
	}
	var writes []write
	var removes []string
	now := entries[len(entries)-1].Files
	for rel := range paths {
		f, known := fileAt(entries, at, rel)
		if !known {
			continue
		}
		if f.Absent {
			removes = append(removes, rel)
			continue
		}
		if cur, ok := now[rel]; ok && cur.SHA256 == f.SHA256 {
			continue
		}
		// Read everything before changing anything.
		data, err := l.get(f.SHA256)
		if err != nil {
			return Entry{}, fmt.Errorf("%s: %w", rel, err)
		}
		writes = append(writes, write{rel, f, data})
	}
	state := map[string][]byte{}
	for name, sum := range target.State {
		if state[name], err = l.get(sum); err != nil {
			return Entry{}, fmt.Errorf("%s: %w", name, err)
		}
	}

	for _, w := range writes {
		p, err := l.store.WorkspacePath(l.id, w.rel)
		if err != nil {
			return Entry{}, err
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return Entry{}, err
		}
		if err := workspace.WriteFileAtomic(p, w.data, 0o644); err != nil {
			return Entry{}, err
		}
		if w.file.Kind != "source" {
			if err := l.store.RecordManaged(l.id, w.rel, w.file.Kind, w.file.Owner); err != nil {
				return Entry{}, err
			}
		}
	}
	for _, rel := range removes {
		p, err := l.store.WorkspacePath(l.id, rel)
		if err != nil {
			return Entry{}, err
		}
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return Entry{}, err
		}
		if err := l.store.DropManaged(l.id, rel); err != nil {
			return Entry{}, err
		}
	}
	for _, name := range stateFiles {
		if data, ok := state[name]; ok {
			if err := workspace.WriteFileAtomic(filepath.Join(l.store.StateDir(l.id), name), data, 0o644); err != nil {
				return Entry{}, err
			}
		}
	}
	if target.Phase != "" {
		if err := l.store.UpdateMeta(l.id, func(m *model.ProjectMeta) { m.Phase = target.Phase }); err != nil {
			return Entry{}, err
		}
	}
	title := target.Title
	if target.By != ByUndo { // not "Went back to: Went back to: …"
		title = "Went back to: " + title
	}
	entries, err = l.save(entries, title, ByUndo, target.Check, nil, "")
	if err != nil {
		return Entry{}, err
	}
	return entries[len(entries)-1], l.trim(entries)
}

// Change is a file that differs between two versions.
type Change struct {
	Path string
	Kind string // of the file: config, jar or source
	How  string // added, removed or changed
	Old  string // checksums
	New  string
}

func (l *Log) changes(a, b Entry) []Change {
	var out []Change
	paths := map[string]bool{}
	for rel := range a.Files {
		paths[rel] = true
	}
	for rel := range b.Files {
		paths[rel] = true
	}
	for rel := range paths {
		x, y := a.Files[rel], b.Files[rel]
		if x.SHA256 == y.SHA256 {
			continue
		}
		c := Change{Path: rel, Kind: x.Kind + y.Kind, How: "changed", Old: x.SHA256, New: y.SHA256}
		switch {
		case x.SHA256 == "":
			c.How, c.Kind = "added", y.Kind
		case y.SHA256 == "":
			c.How, c.Kind = "removed", x.Kind
		default:
			c.Kind = y.Kind
			if l.sameProperties(c) {
				continue
			}
		}
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// sameProperties reports whether only the date and the order of a .properties
// file changed. Minecraft writes both anew on each start.
func (l *Log) sameProperties(c Change) bool {
	if path.Ext(c.Path) != ".properties" {
		return false
	}
	a, errA := l.get(c.Old)
	b, errB := l.get(c.New)
	return errA == nil && errB == nil && strings.Join(lines(c.Path, a), "\n") == strings.Join(lines(c.Path, b), "\n")
}

// Changes tells what a version changed compared to the one before it.
func (l *Log) Changes(entries []Entry, i int) []Change {
	if i <= 0 || i >= len(entries) {
		return nil
	}
	return l.changes(entries[i-1], entries[i])
}

// Since tells what changed on disk since a version.
func (l *Log) Since(e Entry) ([]Change, error) {
	mu.Lock()
	defer mu.Unlock()
	files, err := l.scan(&e)
	if err != nil {
		return nil, err
	}
	return l.changes(e, Entry{Files: files}), nil
}

// Content returns a text file as it was in a version.
func (l *Log) Content(entryID int, rel string) (string, error) {
	entries, err := l.List()
	if err != nil {
		return "", err
	}
	for i, e := range entries {
		if e.ID != entryID {
			continue
		}
		f, known := fileAt(entries, i, rel)
		if !known || f.Kind == "jar" {
			return "", fmt.Errorf("%s is not in version %d", rel, entryID)
		}
		if f.Absent {
			return "", fmt.Errorf("%s did not exist in version %d", rel, entryID)
		}
		data, err := l.get(f.SHA256)
		return string(data), err
	}
	return "", fmt.Errorf("there is no version %d", entryID)
}

// LastWorking returns the newest version that is known to start.
func LastWorking(entries []Entry) (Entry, bool) {
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].Check == Works {
			return entries[i], true
		}
	}
	return Entry{}, false
}
