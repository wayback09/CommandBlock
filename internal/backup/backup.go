// Package backup saves and restores the worlds of a server, together with what
// its plugins remember about the players, such as homes, money and claims.
// Settings are not part of it: the history package looks after those.
package backup

import (
	"archive/zip"
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"dev.servebuilder.app/internal/applog"
	"dev.servebuilder.app/internal/model"
	"dev.servebuilder.app/internal/workspace"
)

// Why a backup was made.
const (
	ByYou         = "you"
	BeforeChanges = "changes" // before the AI worked on the server
	BeforeRestore = "restore" // before going back to another backup
	Daily         = "daily"   // at the first start of the day
)

const (
	keepAutomatic = 5         // backups made by ByYou stay until deleted
	spare         = 512 << 20 // disk space that is never used up
	stampLayout   = "2006-01-02_15-04-05"
)

// Info describes a backup. It is kept in a small file next to the ZIP.
type Info struct {
	Name      string       `json:"name"` // of the ZIP file
	Time      time.Time    `json:"time"`
	Reason    string       `json:"reason"`
	Worlds    []string     `json:"worlds"`
	Files     int          `json:"files"`
	Bytes     int64        `json:"bytes"` // unpacked
	ZipBytes  int64        `json:"zip_bytes"`
	Newest    int64        `json:"newest"` // modification time of the newest file
	Loader    model.Loader `json:"loader,omitempty"`
	MCVersion string       `json:"mc_version,omitempty"`
}

// Set is the backups of one server.
type Set struct {
	store *workspace.Store
	id    string
}

// One backup at a time is enough for any disk.
var mu sync.Mutex

func For(store *workspace.Store, projectID string) *Set { return &Set{store, projectID} }

// Dir is the folder with the ZIP files.
func (s *Set) Dir() string { return filepath.Join(s.store.ProjectDir(s.id), "world-backups") }

// ZipPath is where the ZIP file of a backup is.
func (s *Set) ZipPath(b Info) string { return filepath.Join(s.Dir(), filepath.Base(b.Name)) }

func infoPath(zipPath string) string { return strings.TrimSuffix(zipPath, ".zip") + ".json" }

// List returns the backups, newest first.
func (s *Set) List() ([]Info, error) {
	entries, err := os.ReadDir(s.Dir())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Info
	for _, e := range entries {
		if e.IsDir() || path.Ext(e.Name()) != ".json" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(s.Dir(), e.Name()))
		if err != nil {
			return nil, err
		}
		var b Info
		if json.Unmarshal(data, &b) != nil || infoPath(b.Name) != e.Name() {
			continue
		}
		if _, err := os.Stat(s.ZipPath(b)); err != nil {
			continue // the user deleted the ZIP
		}
		out = append(out, b)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Time.After(out[j].Time) })
	return out, nil
}

// Progress reports how many of the bytes are done.
type Progress func(done, total int64)

// ErrNoWorld is returned when the server has no world yet.
var ErrNoWorld = errors.New("this server has no world yet; start it once first")

// slow passes on at most a few reports a second.
func slow(p Progress) Progress {
	var last time.Time
	return func(done, total int64) {
		if p != nil && (done >= total || time.Since(last) > 200*time.Millisecond) {
			last = time.Now()
			p(done, total)
		}
	}
}

type file struct {
	rel  string
	size int64
	mod  int64
}

// Create saves the worlds now. When the server is running it must have been told
// to stop writing them first; see server.Runner.WhileSaved.
func (s *Set) Create(ctx context.Context, reason string, progress Progress) (Info, error) {
	mu.Lock()
	defer mu.Unlock()
	return s.create(ctx, reason, "", slow(progress))
}

// CreateIfChanged makes an automatic backup, unless the newest one still
// matches. made is false when there was nothing to do.
func (s *Set) CreateIfChanged(ctx context.Context, reason string, progress Progress) (made bool, err error) {
	mu.Lock()
	defer mu.Unlock()
	worlds, files, err := s.collect()
	if err != nil || len(worlds) == 0 {
		return false, err
	}
	list, err := s.List()
	if err != nil {
		return false, err
	}
	if len(list) > 0 {
		bytes, newest := sum(files)
		if b := list[0]; b.Files == len(files) && b.Bytes == bytes && b.Newest == newest {
			return false, nil
		}
	}
	_, err = s.create(ctx, reason, "", slow(progress))
	return err == nil, err
}

func sum(files []file) (bytes, newest int64) {
	for _, f := range files {
		bytes += f.size
		newest = max(newest, f.mod)
	}
	return bytes, newest
}

func (s *Set) create(ctx context.Context, reason, keep string, progress Progress) (Info, error) {
	worlds, files, err := s.collect()
	if err != nil {
		return Info{}, err
	}
	if len(worlds) == 0 {
		return Info{}, ErrNoWorld
	}
	bytes, newest := sum(files)
	if err := os.MkdirAll(s.Dir(), 0o755); err != nil {
		return Info{}, err
	}
	s.cleanUp()
	if err := s.needSpace(bytes); err != nil {
		return Info{}, err
	}
	var sw model.SoftwareState
	_ = s.store.ReadStateJSON(s.id, "software.json", &sw)
	b := Info{
		Time: time.Now().UTC(), Reason: reason, Worlds: worlds, Files: len(files), Bytes: bytes, Newest: newest,
		Loader: sw.Loader, MCVersion: sw.MCVersion,
	}
	stamp := time.Now().Format(stampLayout)
	for n := 1; ; n++ {
		b.Name = stamp + ".zip"
		if n > 1 {
			b.Name = fmt.Sprintf("%s_%d.zip", stamp, n)
		}
		if _, err := os.Lstat(s.ZipPath(b)); errors.Is(err, os.ErrNotExist) {
			break
		}
	}
	started := time.Now()
	err = s.writeZip(ctx, &b, files, progress)
	applog.Result("backup", "saved the worlds", err, "server", s.id, "reason", reason, "name", b.Name, "bytes", b.Bytes, "zip", b.ZipBytes, "took", time.Since(started).Round(time.Millisecond))
	if err != nil {
		return Info{}, err
	}
	if err := s.dropOld(b.Name, keep); err != nil {
		applog.Error("backup", "could not remove old backups", "err", err)
	}
	return b, nil
}

func (s *Set) writeZip(ctx context.Context, b *Info, files []file, progress Progress) (err error) {
	tmp, err := os.CreateTemp(s.Dir(), ".new-*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			tmp.Close() // Windows cannot remove an open file
			_ = os.Remove(tmp.Name())
		}
	}()
	buf := bufio.NewWriterSize(tmp, 1<<20)
	zw := zip.NewWriter(buf)
	var done int64
	chunk := make([]byte, 256<<10)
	for _, f := range files {
		p, err := s.store.WorkspacePath(s.id, f.rel)
		if err != nil {
			return err
		}
		n, err := addFile(ctx, zw, p, f, chunk, func(n int64) {
			progress(done+n, b.Bytes)
		})
		if err != nil {
			return fmt.Errorf("%s: %w", f.rel, err)
		}
		done += n
	}
	if err := zw.Close(); err != nil {
		return err
	}
	if err := buf.Flush(); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	info, err := tmp.Stat()
	if err != nil {
		return err
	}
	b.ZipBytes = info.Size()
	if err := tmp.Close(); err != nil {
		return err
	}
	data, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return err
	}
	if err := workspace.WriteFileAtomic(infoPath(s.ZipPath(*b)), data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), s.ZipPath(*b))
}

func addFile(ctx context.Context, zw *zip.Writer, p string, f file, chunk []byte, progress func(int64)) (int64, error) {
	in, err := os.Open(p)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil // plugins remove files while the server runs
	}
	if err != nil {
		return 0, err
	}
	defer in.Close()
	hdr := &zip.FileHeader{Name: f.rel, Method: zip.Deflate, Modified: time.Unix(0, f.mod)}
	hdr.SetMode(0o644)
	switch path.Ext(f.rel) {
	case ".mca", ".mcr", ".mcc", ".dat", ".dat_old", ".gz", ".zip", ".png":
		hdr.Method = zip.Store // packed already
	}
	out, err := zw.CreateHeader(hdr)
	if err != nil {
		return 0, err
	}
	var done int64
	for {
		if err := ctx.Err(); err != nil {
			return done, err
		}
		n, err := in.Read(chunk)
		if n > 0 {
			if _, err := out.Write(chunk[:n]); err != nil {
				return done, err
			}
			done += int64(n)
			progress(done)
		}
		if err == io.EOF {
			return done, nil
		}
		if err != nil {
			return done, err
		}
	}
}

// Folders that plugins fill with things they can make again, such as maps.
var skipFolders = map[string]bool{
	"tiles": true, "cache": true, ".cache": true, "logs": true, "log": true, "backups": true, "backup": true,
	"libraries": true, "tmp": true, "libs": true, "lib": true, ".paper-remapped": true, "web": true,
}

// Files that hold settings, not data about players.
var settingNames = map[string]bool{
	"config": true, "configuration": true, "settings": true, "messages": true, "lang": true, "language": true, "locale": true,
}

// collect finds the worlds and the player data of plugins.
func (s *Set) collect() (worlds []string, files []file, err error) {
	root := s.store.WorkspaceDir(s.id)
	if worlds, err = findWorlds(root); err != nil || len(worlds) == 0 {
		return worlds, nil, err
	}
	managed, err := s.store.LoadManaged(s.id)
	if err != nil {
		return nil, nil, err
	}
	walk := func(folder string, skip func(rel string, dir bool) bool) error {
		return filepath.WalkDir(filepath.Join(root, folder), func(p string, d fs.DirEntry, err error) error {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			r, err := filepath.Rel(root, p)
			if err != nil {
				return err
			}
			rel := filepath.ToSlash(r)
			if d.IsDir() {
				if skip(rel, true) {
					return fs.SkipDir
				}
				return nil
			}
			if !d.Type().IsRegular() || skip(rel, false) {
				return nil
			}
			info, err := d.Info()
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			files = append(files, file{rel, info.Size(), info.ModTime().UnixNano()})
			return nil
		})
	}
	for _, w := range worlds {
		// The running server keeps session.lock locked, and makes a new one itself.
		err := walk(w, func(rel string, dir bool) bool { return !dir && path.Base(rel) == "session.lock" })
		if err != nil {
			return nil, nil, err
		}
	}
	err = walk("plugins", func(rel string, dir bool) bool {
		name := strings.ToLower(path.Base(rel))
		if dir {
			return rel != "plugins" && skipFolders[name]
		}
		_, followed := managed[rel]
		return followed || strings.Count(rel, "/") < 2 || path.Ext(name) == ".jar" ||
			settingNames[strings.TrimSuffix(name, path.Ext(name))]
	})
	return worlds, files, err
}

// HasWorld reports whether there is anything to back up.
func (s *Set) HasWorld() bool {
	worlds, err := findWorlds(s.store.WorkspaceDir(s.id))
	return err == nil && len(worlds) > 0
}

func findWorlds(root string) ([]string, error) {
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	level := workspace.LevelName(root)
	var out []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		_, err := os.Stat(filepath.Join(root, name, "level.dat"))
		if err == nil || name == level || name == level+"_nether" || name == level+"_the_end" {
			out = append(out, name)
		}
	}
	return out, nil
}

func (s *Set) needSpace(bytes int64) error {
	free, err := freeSpace(s.Dir())
	if err != nil {
		return nil // unknown; writing will tell
	}
	if free < bytes+spare {
		return fmt.Errorf("not enough disk space: the world is %s and only %s is free", size(bytes), size(free))
	}
	return nil
}

func size(n int64) string {
	if n >= 1<<30 {
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	}
	return fmt.Sprintf("%d MB", (n+1<<20-1)>>20)
}

// dropOld removes the oldest automatic backups, but none of the named ones.
func (s *Set) dropOld(keep ...string) error {
	list, err := s.List()
	if err != nil {
		return err
	}
	n := 0
	for _, b := range list {
		if b.Reason == ByYou {
			continue
		}
		if n++; n <= keepAutomatic || b.Name == keep[0] || b.Name == keep[1] {
			continue
		}
		if err := s.Delete(b, os.Remove); err != nil {
			return err
		}
	}
	return nil
}

// Delete takes a backup away with remove, which gets the path of the ZIP file.
func (s *Set) Delete(b Info, remove func(string) error) error {
	p := s.ZipPath(b)
	if err := remove(p); err != nil {
		return err
	}
	if err := os.Remove(infoPath(p)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// cleanUp removes what a backup or restore left behind when the app was killed.
func (s *Set) cleanUp() {
	entries, _ := os.ReadDir(s.Dir())
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".new-") {
			_ = os.RemoveAll(filepath.Join(s.Dir(), e.Name()))
		}
	}
}

// Restore puts the worlds of a backup back. What is there now is saved first,
// as a backup of its own. The server must not be running.
func (s *Set) Restore(ctx context.Context, b Info, progress Progress) error {
	mu.Lock()
	defer mu.Unlock()
	started := time.Now()
	err := s.restore(ctx, b, slow(progress))
	applog.Result("backup", "went back to a backup", err, "server", s.id, "name", b.Name, "took", time.Since(started).Round(time.Millisecond))
	return err
}

func (s *Set) restore(ctx context.Context, b Info, progress Progress) error {
	var sw model.SoftwareState
	_ = s.store.ReadStateJSON(s.id, "software.json", &sw)
	if b.Loader != "" && sw.Loader != "" && b.Loader != sw.Loader {
		return fmt.Errorf("this backup is from a %s server, and this server is %s now", b.Loader.Label(), sw.Loader.Label())
	}
	if newer(b.MCVersion, sw.MCVersion) {
		return fmt.Errorf("this backup is from Minecraft %s, and an older version like %s cannot open its world", b.MCVersion, sw.MCVersion)
	}
	root := s.store.WorkspaceDir(s.id)
	current, files, err := s.collect()
	if err != nil {
		return err
	}
	s.cleanUp()
	bytes, _ := sum(files)
	if err := s.needSpace(bytes + b.Bytes); err != nil {
		return err
	}
	total := bytes + b.Bytes
	if len(current) > 0 {
		_, err := s.create(ctx, BeforeRestore, b.Name, func(done, _ int64) {
			progress(done, total)
		})
		if err != nil {
			return fmt.Errorf("save the current world first: %w", err)
		}
	}

	// Unpack everything before touching the server. This also checks the ZIP.
	unpacked, err := os.MkdirTemp(s.Dir(), ".new-*")
	if err != nil {
		return err
	}
	keepUnpacked := false
	defer func() {
		if !keepUnpacked {
			_ = os.RemoveAll(unpacked)
		}
	}()
	in, old := filepath.Join(unpacked, "in"), filepath.Join(unpacked, "old")
	rels, err := unzip(ctx, s.ZipPath(b), in, func(done int64) {
		progress(bytes+done, total)
	})
	if err != nil {
		return fmt.Errorf("this backup cannot be read, so nothing was changed: %w", err)
	}
	if err := os.MkdirAll(old, 0o755); err != nil {
		return err
	}
	managed, err := s.store.LoadManaged(s.id)
	if err != nil {
		return err
	}

	// Swap by renaming, which is quick and can be turned back.
	type move struct{ from, to string }
	var moves []move
	rename := func(from, to string) error {
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			return err
		}
		if err := os.Rename(from, to); err != nil {
			return err
		}
		moves = append(moves, move{from, to})
		return nil
	}
	swap := func() error {
		for _, w := range current {
			if err := rename(filepath.Join(root, w), filepath.Join(old, w)); err != nil {
				return err
			}
		}
		for _, w := range b.Worlds {
			from := filepath.Join(in, w)
			if _, err := os.Stat(from); errors.Is(err, os.ErrNotExist) {
				continue // an empty folder is not in the ZIP
			}
			if err := rename(from, filepath.Join(root, w)); err != nil {
				return err
			}
		}
		for _, rel := range rels {
			if _, followed := managed[rel]; followed || !strings.HasPrefix(rel, "plugins/") {
				continue
			}
			to, err := s.store.WorkspacePath(s.id, rel)
			if err != nil {
				return err
			}
			// A database must not be opened with the journal of another one.
			for _, tail := range []string{"", "-wal", "-shm", "-journal"} {
				if _, err := os.Lstat(to + tail); err == nil {
					if err := rename(to+tail, filepath.Join(old, filepath.FromSlash(rel)+tail)); err != nil {
						return err
					}
				}
			}
			if err := rename(filepath.Join(in, filepath.FromSlash(rel)), to); err != nil {
				return err
			}
		}
		return nil
	}
	if err := swap(); err != nil {
		for i := len(moves) - 1; i >= 0; i-- {
			if back := os.Rename(moves[i].to, moves[i].from); back != nil {
				keepUnpacked = true
				applog.Error("backup", "could not put a file back", "from", moves[i].to, "to", moves[i].from, "err", back)
			}
		}
		return err
	}
	return nil
}

func unzip(ctx context.Context, zipPath, dest string, progress func(int64)) ([]string, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	var rels []string
	var done int64
	for _, f := range zr.File {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !f.Mode().IsRegular() {
			return nil, fmt.Errorf("%q is not a file", f.Name)
		}
		rel, err := workspace.CleanRel(f.Name)
		if err != nil {
			return nil, err
		}
		target, err := workspace.SafeJoin(dest, rel)
		if err != nil {
			return nil, err
		}
		if err := unzipFile(f, target); err != nil {
			return nil, fmt.Errorf("%s: %w", rel, err)
		}
		rels = append(rels, rel)
		done += int64(f.UncompressedSize64)
		progress(done)
	}
	return rels, nil
}

func unzipFile(f *zip.File, target string) error {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	in, err := f.Open()
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil { // checks the checksum too
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Chtimes(target, f.Modified, f.Modified)
}

// newer reports whether Minecraft version a came out after b.
func newer(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	x, y := strings.Split(a, "."), strings.Split(b, ".")
	part := func(p []string, i int) int {
		if i >= len(p) {
			return 0
		}
		n, err := strconv.Atoi(p[i])
		if err != nil {
			return math.MinInt // a snapshot: cannot tell
		}
		return n
	}
	for i := range max(len(x), len(y)) {
		m, n := part(x, i), part(y, i)
		if m == math.MinInt || n == math.MinInt {
			return false
		}
		if m != n {
			return m > n
		}
	}
	return false
}
