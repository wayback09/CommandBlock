package workspace

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"dev.servebuilder.app/internal/model"
)

func WriteZipFromRoot(dest, root string, rels []string) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dest), ".sbzip-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	zw := zip.NewWriter(tmp)
	seen := map[string]bool{}
	clean := make([]string, 0, len(rels))
	for _, rel := range rels {
		c, err := CleanRel(rel)
		if err != nil {
			zw.Close()
			tmp.Close()
			return fmt.Errorf("zip path %q: %w", rel, err)
		}
		if seen[c] {
			continue
		}
		seen[c] = true
		clean = append(clean, c)
	}
	sort.Strings(clean)
	for _, rel := range clean {
		src, err := SafeJoin(root, rel)
		if err != nil {
			zw.Close()
			tmp.Close()
			return err
		}
		info, err := os.Stat(src)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			zw.Close()
			tmp.Close()
			return err
		}
		if !info.Mode().IsRegular() {
			continue
		}
		hdr, err := zip.FileInfoHeader(info)
		if err != nil {
			zw.Close()
			tmp.Close()
			return err
		}
		hdr.Name = rel
		hdr.Method = zip.Deflate
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			zw.Close()
			tmp.Close()
			return err
		}
		f, err := os.Open(src)
		if err != nil {
			zw.Close()
			tmp.Close()
			return err
		}
		_, copyErr := io.Copy(w, f)
		closeErr := f.Close()
		if copyErr != nil {
			zw.Close()
			tmp.Close()
			return copyErr
		}
		if closeErr != nil {
			zw.Close()
			tmp.Close()
			return closeErr
		}
	}
	if err := zw.Close(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, dest)
}

const (
	MaxZipFiles = 20000
	MaxZipBytes = 2 << 30 // 2 GiB
)

func ExtractZip(zipPath, dest string, maxFiles int, maxBytes int64) ([]string, error) {
	if maxFiles <= 0 {
		maxFiles = MaxZipFiles
	}
	if maxBytes <= 0 {
		maxBytes = MaxZipBytes
	}
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	if len(zr.File) > maxFiles {
		return nil, fmt.Errorf("archive has too many files (%d)", len(zr.File))
	}
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return nil, err
	}
	var extracted []string
	var total int64
	for _, f := range zr.File {
		name := strings.ReplaceAll(f.Name, "\\", "/")
		if strings.HasSuffix(name, "/") {
			continue
		}
		rel, err := CleanRel(name)
		if err != nil {
			return extracted, fmt.Errorf("unsafe zip entry %q: %w", f.Name, err)
		}
		mode := f.Mode()
		if mode&fs.ModeSymlink != 0 || !(mode.IsRegular() || mode == 0) {
			return extracted, fmt.Errorf("zip entry %q is not a regular file", f.Name)
		}
		target, err := SafeJoin(dest, rel)
		if err != nil {
			return extracted, err
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return extracted, err
		}
		rc, err := f.Open()
		if err != nil {
			return extracted, err
		}
		limited := io.LimitReader(rc, maxBytes-total+1)
		out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
		if err != nil {
			rc.Close()
			return extracted, err
		}
		n, copyErr := io.Copy(out, limited)
		closeErr := out.Close()
		rc.Close()
		total += n
		if total > maxBytes {
			return extracted, errors.New("archive expands beyond the size limit")
		}
		if copyErr != nil {
			return extracted, copyErr
		}
		if closeErr != nil {
			return extracted, closeErr
		}
		extracted = append(extracted, rel)
	}
	return extracted, nil
}

// ExportWorkspaceZip packages the workspace for a third-party host. Worlds,
// logs, caches and generated source are left out; libraries are included only
// when the loader needs them (NeoForge).
func (s *Store) ExportWorkspaceZip(id, dest string, includeLibraries bool) ([]string, error) {
	root := s.WorkspaceDir(id)
	var rels []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		if p == root {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		first := strings.ToLower(strings.Split(rel, "/")[0])
		if d.IsDir() {
			if first == "logs" || first == "cache" || first == "crash-reports" || first == "plugins-src" || IsWorldPath(rel) {
				return filepath.SkipDir
			}
			if first == "libraries" && !includeLibraries {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 || !d.Type().IsRegular() {
			return nil
		}
		if first == "libraries" && !includeLibraries {
			return nil
		}
		if strings.HasSuffix(strings.ToLower(rel), ".log") {
			return nil
		}
		rels = append(rels, rel)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := WriteZipFromRoot(dest, root, rels); err != nil {
		return nil, err
	}
	sort.Strings(rels)
	return rels, nil
}

// DiffManifests computes what a deployment must add, update, or delete.
func DiffManifests(managed, deployed model.Manifest) model.Diff {
	var d model.Diff
	for rel, nf := range managed {
		if IsNeverSync(rel) {
			continue
		}
		of, ok := deployed[rel]
		if !ok {
			d.Add = append(d.Add, model.Change{Path: rel, Kind: model.ChangeAdd, New: nf, Size: nf.Size})
			d.Bytes += nf.Size
			continue
		}
		if of.SHA256 != nf.SHA256 || of.Size != nf.Size {
			d.Update = append(d.Update, model.Change{Path: rel, Kind: model.ChangeUpdate, Old: of, New: nf, Size: nf.Size})
			d.Bytes += nf.Size
		}
	}
	for rel, of := range deployed {
		if IsNeverSync(rel) {
			continue
		}
		if _, ok := managed[rel]; !ok {
			d.Delete = append(d.Delete, model.Change{Path: rel, Kind: model.ChangeDelete, Old: of, Size: of.Size})
		}
	}
	sort.Slice(d.Add, func(i, j int) bool { return d.Add[i].Path < d.Add[j].Path })
	sort.Slice(d.Update, func(i, j int) bool { return d.Update[i].Path < d.Update[j].Path })
	sort.Slice(d.Delete, func(i, j int) bool { return d.Delete[i].Path < d.Delete[j].Path })
	return d
}

func (s *Store) SnapshotManifest(id string, snapDir string) (model.Manifest, error) {
	m, err := s.LoadManaged(id)
	if err != nil {
		return nil, err
	}
	if snapDir != "" {
		if err := WriteZipFromRoot(filepath.Join(snapDir, "managed-files.zip"), s.WorkspaceDir(id), keys(m)); err != nil {
			return nil, err
		}
	}
	return m, nil
}

func keys(m model.Manifest) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
