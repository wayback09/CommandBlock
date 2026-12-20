package workspace

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"dev.servebuilder.app/internal/model"
)

type Store struct {
	Root string
	mu   sync.Mutex
}

func NewStore(root string) *Store {
	return &Store{Root: root}
}

func (s *Store) serversDir() string { return filepath.Join(s.Root, "servers") }

func (s *Store) ProjectDir(id string) string { return filepath.Join(s.serversDir(), id) }
func (s *Store) WorkspaceDir(id string) string {
	return filepath.Join(s.ProjectDir(id), "workspace")
}
func (s *Store) StateDir(id string) string { return filepath.Join(s.ProjectDir(id), "state") }

func (s *Store) EnsureProjectDirs(id string) error {
	for _, d := range []string{
		s.WorkspaceDir(id),
		s.StateDir(id),
		filepath.Join(s.StateDir(id), "backups"),
		filepath.Join(s.StateDir(id), "hosts"),
		filepath.Join(s.StateDir(id), "deploy"),
		filepath.Join(s.StateDir(id), "snapshots"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) CreateProject(name string) (model.ProjectMeta, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		name = "My Server"
	}
	if err := os.MkdirAll(s.serversDir(), 0o755); err != nil {
		return model.ProjectMeta{}, err
	}
	base := model.NormalizeSlug(name)
	var id string
	for i := 0; i < 1000; i++ {
		candidate := base
		if i > 0 {
			candidate = fmt.Sprintf("%s-%d", base, i+1)
		}
		if _, err := os.Stat(s.ProjectDir(candidate)); errors.Is(err, os.ErrNotExist) {
			id = candidate
			break
		}
	}
	if id == "" {
		return model.ProjectMeta{}, errors.New("could not allocate project id")
	}
	now := time.Now().UTC()
	meta := model.ProjectMeta{
		ID:        id,
		Name:      name,
		Phase:     model.PhaseDraft,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := s.EnsureProjectDirs(id); err != nil {
		return model.ProjectMeta{}, err
	}
	if err := s.SaveMeta(meta); err != nil {
		return model.ProjectMeta{}, err
	}
	if err := s.SaveSpec(id, model.ServerSpec{Name: name}); err != nil {
		return model.ProjectMeta{}, err
	}
	return meta, nil
}

func (s *Store) LoadMeta(id string) (model.ProjectMeta, error) {
	var meta model.ProjectMeta
	data, err := os.ReadFile(filepath.Join(s.ProjectDir(id), "meta.json"))
	if err != nil {
		return meta, err
	}
	if err := json.Unmarshal(data, &meta); err != nil {
		return meta, err
	}
	return meta, nil
}

func (s *Store) SaveMeta(meta model.ProjectMeta) error {
	meta.UpdatedAt = time.Now().UTC()
	data, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(s.ProjectDir(meta.ID), "meta.json"), data, 0o644)
}

func (s *Store) UpdateMeta(id string, fn func(*model.ProjectMeta)) error {
	meta, err := s.LoadMeta(id)
	if err != nil {
		return err
	}
	fn(&meta)
	return s.SaveMeta(meta)
}

func (s *Store) ListProjects() ([]model.ProjectMeta, error) {
	entries, err := os.ReadDir(s.serversDir())
	if errors.Is(err, os.ErrNotExist) {
		return []model.ProjectMeta{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := make([]model.ProjectMeta, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		meta, err := s.LoadMeta(e.Name())
		if err != nil {
			continue
		}
		out = append(out, meta)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	return out, nil
}

func (s *Store) statePath(id, rel string) (string, error) {
	return SafeJoin(s.StateDir(id), rel)
}

func (s *Store) ReadStateJSON(id, rel string, v any) error {
	p, err := s.statePath(id, rel)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}

func (s *Store) WriteStateJSON(id, rel string, v any) error {
	p, err := s.statePath(id, rel)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(p, data, 0o644)
}

func (s *Store) DeleteState(id, rel string) error {
	p, err := s.statePath(id, rel)
	if err != nil {
		return err
	}
	err = os.Remove(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (s *Store) LoadSpec(id string) (model.ServerSpec, error) {
	var spec model.ServerSpec
	err := s.ReadStateJSON(id, "spec.json", &spec)
	if errors.Is(err, os.ErrNotExist) {
		return spec, nil
	}
	return spec, err
}

func (s *Store) SaveSpec(id string, spec model.ServerSpec) error {
	return s.WriteStateJSON(id, "spec.json", spec)
}

func (s *Store) LoadPlan(id string) (*model.Plan, error) {
	var plan model.Plan
	err := s.ReadStateJSON(id, "plan.json", &plan)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &plan, nil
}

func (s *Store) SavePlan(id string, plan *model.Plan) error {
	return s.WriteStateJSON(id, "plan.json", plan)
}

func (s *Store) LoadChat(id string) ([]model.ChatMessage, error) {
	var msgs []model.ChatMessage
	err := s.ReadStateJSON(id, "chat.json", &msgs)
	if errors.Is(err, os.ErrNotExist) {
		return []model.ChatMessage{}, nil
	}
	return msgs, err
}

func (s *Store) SaveChat(id string, msgs []model.ChatMessage) error {
	return s.WriteStateJSON(id, "chat.json", msgs)
}

func (s *Store) ActivityLog(id string) ([]model.Activity, error) {
	var acts []model.Activity
	err := s.ReadStateJSON(id, "activity.json", &acts)
	if errors.Is(err, os.ErrNotExist) {
		return []model.Activity{}, nil
	}
	return acts, err
}

func (s *Store) AppendActivity(id string, act model.Activity) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	acts, err := s.ActivityLog(id)
	if err != nil {
		return err
	}
	acts = append(acts, act)
	if len(acts) > 500 {
		acts = acts[len(acts)-500:]
	}
	return s.WriteStateJSON(id, "activity.json", acts)
}

func (s *Store) WorkspacePath(id, rel string) (string, error) {
	return SafeJoin(s.WorkspaceDir(id), rel)
}

func HashFile(p string) (string, int64, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

func (s *Store) LoadManaged(id string) (model.Manifest, error) {
	var m model.Manifest
	err := s.ReadStateJSON(id, "managed.json", &m)
	if errors.Is(err, os.ErrNotExist) || (err == nil && m == nil) {
		return model.Manifest{}, nil
	}
	if err != nil {
		return nil, err
	}
	return m, nil
}

func (s *Store) SaveManaged(id string, m model.Manifest) error {
	return s.WriteStateJSON(id, "managed.json", m)
}

func (s *Store) RecordManaged(id, rel, kind, owner string) error {
	rel, err := CleanRel(rel)
	if err != nil {
		return err
	}
	p, err := s.WorkspacePath(id, rel)
	if err != nil {
		return err
	}
	info, err := os.Stat(p)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", rel)
	}
	sum, size, err := HashFile(p)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := s.LoadManaged(id)
	if err != nil {
		return err
	}
	m[rel] = model.ManagedFile{
		Path:    rel,
		SHA256:  sum,
		Size:    size,
		ModTime: info.ModTime().Unix(),
		Kind:    kind,
		Owner:   owner,
	}
	return s.SaveManaged(id, m)
}

func (s *Store) DropManaged(id, rel string) error {
	rel, err := CleanRel(rel)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := s.LoadManaged(id)
	if err != nil {
		return err
	}
	delete(m, rel)
	return s.SaveManaged(id, m)
}

func (s *Store) RefreshManaged(id string) (model.Manifest, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := s.LoadManaged(id)
	if err != nil {
		return nil, err
	}
	changed := false
	for rel := range m {
		p, err := s.WorkspacePath(id, rel)
		if err != nil {
			delete(m, rel)
			changed = true
			continue
		}
		info, err := os.Stat(p)
		if err != nil || !info.Mode().IsRegular() {
			delete(m, rel)
			changed = true
			continue
		}
		sum, size, err := HashFile(p)
		if err != nil {
			return nil, err
		}
		e := m[rel]
		if e.SHA256 != sum || e.Size != size || e.ModTime != info.ModTime().Unix() {
			e.SHA256, e.Size, e.ModTime = sum, size, info.ModTime().Unix()
			m[rel] = e
			changed = true
		}
	}
	if changed {
		if err := s.SaveManaged(id, m); err != nil {
			return nil, err
		}
	}
	return m, nil
}

func (s *Store) RecordManagedBulk(id string, rels []string, kind, owner string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := s.LoadManaged(id)
	if err != nil {
		return err
	}
	for _, rel := range rels {
		clean, err := CleanRel(rel)
		if err != nil {
			return err
		}
		p, err := s.WorkspacePath(id, clean)
		if err != nil {
			return err
		}
		info, err := os.Stat(p)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		sum, size, err := HashFile(p)
		if err != nil {
			return err
		}
		m[clean] = model.ManagedFile{
			Path:    clean,
			SHA256:  sum,
			Size:    size,
			ModTime: info.ModTime().Unix(),
			Kind:    kind,
			Owner:   owner,
		}
	}
	return s.SaveManaged(id, m)
}

func (s *Store) RecordManagedTree(id, rootRel, kind, owner string) ([]string, error) {
	start, err := s.WorkspacePath(id, rootRel)
	if err != nil {
		return nil, err
	}
	var rels []string
	err = filepath.WalkDir(start, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		if d.Type()&fs.ModeSymlink != 0 || !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(s.WorkspaceDir(id), p)
		if err != nil {
			return err
		}
		rels = append(rels, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := s.RecordManagedBulk(id, rels, kind, owner); err != nil {
		return nil, err
	}
	return rels, nil
}

func (s *Store) BackupFile(id, rel string) (string, error) {
	rel, err := CleanRel(rel)
	if err != nil {
		return "", err
	}
	src, err := s.WorkspacePath(id, rel)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(src); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	stamp := time.Now().UTC().Format("20060102T150405.000000000")
	dst, err := SafeJoin(filepath.Join(s.StateDir(id), "backups"), filepath.Join(stamp, rel))
	if err != nil {
		return "", err
	}
	if err := CopyFile(src, dst, 0o644); err != nil {
		return "", err
	}
	return dst, nil
}

func CopyFile(src, dst string, perm fs.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".copy-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := io.Copy(tmp, in); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, dst)
}

func CleanRel(rel string) (string, error) {
	rel = strings.TrimSpace(strings.ReplaceAll(rel, "\\", "/"))
	if strings.ContainsRune(rel, 0) {
		return "", errors.New("path contains NUL")
	}
	if strings.HasPrefix(rel, "/") {
		return "", errors.New("absolute paths are not allowed")
	}
	clean := path.Clean(rel)
	if clean == "." || clean == "" {
		return "", errors.New("empty path")
	}
	if clean == ".." || strings.HasPrefix(clean, "../") {
		return "", errors.New("path escapes the workspace")
	}
	return clean, nil
}

func SafeJoin(root, rel string) (string, error) {
	if rel == "" || rel == "." {
		return root, nil
	}
	clean, err := CleanRel(rel)
	if err != nil {
		return "", err
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	p := filepath.Join(rootAbs, filepath.FromSlash(clean))
	relCheck, err := filepath.Rel(rootAbs, p)
	if err != nil {
		return "", err
	}
	if relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
		return "", errors.New("path escapes the workspace")
	}
	return p, nil
}

func IsWorldPath(rel string) bool {
	clean, err := CleanRel(rel)
	if err != nil {
		return true
	}
	first := strings.Split(clean, "/")[0]
	lower := strings.ToLower(first)
	return strings.HasPrefix(lower, "world") && lower != "worlds"
}

func IsNeverSync(rel string) bool {
	clean, err := CleanRel(rel)
	if err != nil {
		return true
	}
	first := strings.ToLower(strings.Split(clean, "/")[0])
	switch first {
	case "logs", "cache", "crash-reports", "plugins-src", "versions", ".git", "state", ".commandblock":
		return true
	}
	if IsWorldPath(clean) {
		return true
	}
	// Never sync runtime output or temp files.
	base := strings.ToLower(path.Base(clean))
	if strings.HasSuffix(base, ".log") || strings.HasSuffix(base, ".tmp") {
		return true
	}
	return false
}

func IsRuntimePath(rel string) bool {
	clean, err := CleanRel(rel)
	if err != nil {
		return true
	}
	first := strings.ToLower(strings.Split(clean, "/")[0])
	switch first {
	case "logs", "cache", "crash-reports", "libraries", "versions", ".git", "state":
		return true
	}
	return IsWorldPath(clean)
}

func writeFileAtomic(p string, data []byte, perm fs.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), ".sb-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, p)
}

func WriteFileAtomic(p string, data []byte, perm fs.FileMode) error {
	return writeFileAtomic(p, data, perm)
}
