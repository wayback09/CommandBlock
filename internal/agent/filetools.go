package agent

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"dev.servebuilder.app/internal/applog"
	"dev.servebuilder.app/internal/server"
	"dev.servebuilder.app/internal/workspace"
)

var sourceExts = map[string]bool{
	".java": true, ".kt": true, ".kts": true, ".gradle": true, ".xml": true, ".json": true,
	".yml": true, ".yaml": true, ".toml": true, ".properties": true, ".txt": true, ".md": true,
	".cfg": true, ".conf": true, ".ini": true,
}

var binaryExts = map[string]bool{
	".jar": true, ".zip": true, ".class": true, ".png": true, ".jpg": true, ".jpeg": true, ".gif": true,
	".dat": true, ".mca": true, ".db": true, ".sqlite": true, ".bin": true, ".exe": true, ".dll": true, ".so": true,
	".tar": true, ".gz": true, ".7z": true, ".webp": true, ".pdf": true,
}

func (s *session) workspaceDir() string { return s.r.Store.WorkspaceDir(s.projectID) }

func (s *session) toolListDir(rawArgs string) (string, error) {
	var args struct {
		Path string `json:"path"`
	}
	if err := unmarshalArgs(rawArgs, &args); err != nil {
		return "Error: " + err.Error(), nil
	}
	p := strings.TrimSpace(args.Path)
	rootAbs := s.workspaceDir()
	display := "."
	if p != "" && p != "." {
		clean, err := workspace.CleanRel(p)
		if err != nil {
			return "Error: " + err.Error(), nil
		}
		if workspace.IsRuntimePath(clean) {
			return "Error: runtime and server-data folders cannot be inspected: " + clean, nil
		}
		abs, err := s.r.Store.WorkspacePath(s.projectID, clean)
		if err != nil {
			return "Error: " + err.Error(), nil
		}
		rootAbs = abs
		display = clean
	}
	entries, err := os.ReadDir(rootAbs)
	if err != nil {
		return "Error: " + err.Error(), nil
	}
	sort.Slice(entries, func(i, j int) bool {
		di, dj := entries[i].IsDir(), entries[j].IsDir()
		if di != dj {
			return di
		}
		return strings.ToLower(entries[i].Name()) < strings.ToLower(entries[j].Name())
	})
	type entryOut struct {
		Name string `json:"name"`
		Dir  bool   `json:"dir"`
		Size int64  `json:"size,omitempty"`
	}
	out := make([]entryOut, 0, len(entries))
	for _, e := range entries {
		info, _ := e.Info()
		var size int64
		if info != nil && !e.IsDir() {
			size = info.Size()
		}
		out = append(out, entryOut{Name: e.Name(), Dir: e.IsDir(), Size: size})
		if len(out) >= 200 {
			break
		}
	}
	s.addActivity("Listed folder " + display)
	b, _ := json.Marshal(map[string]any{"path": display, "entries": out})
	return string(b), nil
}

func (s *session) toolReadFile(rawArgs string) (string, error) {
	var args struct {
		Path   string `json:"path"`
		Offset int    `json:"offset"`
		Limit  int    `json:"limit"`
	}
	if err := unmarshalArgs(rawArgs, &args); err != nil {
		return "Error: " + err.Error(), nil
	}
	clean, err := workspace.CleanRel(args.Path)
	if err != nil {
		return "Error: " + err.Error(), nil
	}
	if workspace.IsRuntimePath(clean) {
		return "Error: runtime and server-data folders cannot be read: " + clean, nil
	}
	if binaryExts[strings.ToLower(path.Ext(clean))] {
		return "Error: binary files cannot be read: " + clean, nil
	}
	abs, err := s.r.Store.WorkspacePath(s.projectID, clean)
	if err != nil {
		return "Error: " + err.Error(), nil
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "Error: " + err.Error(), nil
	}
	if !info.Mode().IsRegular() {
		return "Error: not a regular file: " + clean, nil
	}
	offset := args.Offset
	if offset <= 0 {
		offset = 1
	}
	limit := args.Limit
	if limit <= 0 {
		limit = 300
	}
	if limit > 800 {
		limit = 800
	}
	f, err := os.Open(abs)
	if err != nil {
		return "Error: " + err.Error(), nil
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	var lines []string
	lineNo := 0
	total := 0
	for sc.Scan() {
		lineNo++
		total = lineNo
		if lineNo < offset {
			continue
		}
		if len(lines) < limit {
			l := strings.TrimRight(sc.Text(), "\r")
			if len(l) > 4000 {
				l = l[:4000] + "…"
			}
			lines = append(lines, l)
		}
	}
	if err := sc.Err(); err != nil {
		return "Error: " + err.Error(), nil
	}
	if len(lines) == 0 && offset > total {
		return "", nil
	}
	out := strings.Join(lines, "\n")
	if offset+len(lines)-1 < total {
		out += fmt.Sprintf("\n[truncated: showed %d line(s); file continues]", len(lines))
	}
	return out, nil
}

func (s *session) toolSearchWorkspace(rawArgs string) (string, error) {
	var args struct {
		Query string `json:"query"`
		Path  string `json:"path"`
		Limit int    `json:"limit"`
	}
	if err := unmarshalArgs(rawArgs, &args); err != nil {
		return "Error: " + err.Error(), nil
	}
	query := strings.ToLower(strings.TrimSpace(args.Query))
	if query == "" {
		return "Error: query is required", nil
	}
	limit := args.Limit
	if limit <= 0 {
		limit = 30
	}
	if limit > 80 {
		limit = 80
	}
	rootAbs := s.workspaceDir()
	if p := strings.TrimSpace(args.Path); p != "" && p != "." {
		clean, err := workspace.CleanRel(p)
		if err != nil {
			return "Error: " + err.Error(), nil
		}
		if workspace.IsRuntimePath(clean) {
			return "Error: runtime and server-data folders cannot be searched: " + clean, nil
		}
		rootAbs, err = s.r.Store.WorkspacePath(s.projectID, clean)
		if err != nil {
			return "Error: " + err.Error(), nil
		}
	}
	var matches []string
	stop := errors.New("stop")
	_ = filepath.WalkDir(rootAbs, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, rerr := filepath.Rel(s.workspaceDir(), p)
		if rerr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		if d.IsDir() {
			lower := strings.ToLower(d.Name())
			if workspace.IsRuntimePath(rel) || lower == "node_modules" || lower == "build" && strings.Contains(rel, "plugins-src/") || lower == ".gradle" {
				return filepath.SkipDir
			}
			return nil
		}
		if len(matches) >= limit {
			return stop
		}
		if d.Type()&fs.ModeSymlink != 0 || !d.Type().IsRegular() {
			return nil
		}
		if binaryExts[strings.ToLower(path.Ext(rel))] {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil || info.Size() > 256*1024 {
			return nil
		}
		f, oerr := os.Open(p)
		if oerr != nil {
			return nil
		}
		defer f.Close()
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 32*1024), 256*1024)
		lineNo := 0
		for sc.Scan() && len(matches) < limit {
			lineNo++
			line := sc.Text()
			if strings.Contains(strings.ToLower(line), query) {
				matches = append(matches, fmt.Sprintf("%s:%d: %s", rel, lineNo, trimText(line, 200)))
			}
		}
		return nil
	})
	if len(matches) == 0 {
		return "No matches.", nil
	}
	return strings.Join(matches, "\n"), nil
}

func (s *session) saveWorkspaceFile(rel, content string) (ok bool, msg string) {
	clean, err := workspace.CleanRel(rel)
	if err != nil {
		return false, "Error: " + err.Error()
	}
	if workspace.IsRuntimePath(clean) {
		return false, "Error: runtime and server-data files cannot be written: " + clean
	}
	if strings.ContainsRune(content, 0) {
		return false, "Error: content contains NUL bytes"
	}
	if len(content) > 1<<20 {
		return false, "Error: content is too large (max 1 MB)"
	}
	ext := strings.ToLower(path.Ext(clean))
	lowerClean := strings.ToLower(clean)
	inSource := strings.HasPrefix(lowerClean, "plugins-src/")
	if inSource {
		if ext == ".jar" || ext == ".class" || ext == ".zip" || binaryExts[ext] {
			return false, "Error: binary files cannot be written in generated sources"
		}
		if !sourceExts[ext] && path.Base(clean) != "commandblock.json" {
			return false, "Error: file type " + ext + " is not allowed in generated sources"
		}
	} else {
		switch lowerClean {
		case "eula.txt", "server.jar", "run.sh", "run.bat", "user_jvm_args.txt":
			return false, "Error: " + clean + " is managed by CommandBlock and cannot be edited"
		}
		if ext == ".jar" || ext == ".zip" || ext == ".class" || ext == ".bat" || ext == ".sh" || ext == ".exe" || binaryExts[ext] {
			return false, "Error: jar/binary/launcher files cannot be written"
		}
		if !server.IsConfigPath(clean) {
			return false, "Error: only config files can be written outside plugins-src: " + clean
		}
		if err := server.ValidateConfig(clean, []byte(content)); err != nil {
			return false, "Error: " + err.Error()
		}
	}
	abs, err := s.r.Store.WorkspacePath(s.projectID, clean)
	if err != nil {
		return false, "Error: " + err.Error()
	}
	if !inSource {
		if err := s.history().NoteOriginal(clean); err != nil {
			applog.Error("history", "could not keep the original", "file", clean, "err", err)
		}
	}
	if err := workspace.WriteFileAtomic(abs, []byte(content), 0o644); err != nil {
		return false, "Error: " + err.Error()
	}
	if !inSource {
		if err := s.r.Store.RecordManaged(s.projectID, clean, "config", "agent"); err != nil {
			return false, "Error: record config: " + err.Error()
		}
	}
	s.addActivity("Edited " + clean)
	return true, "ok"
}

func (s *session) toolWriteFile(rawArgs string) (string, error) {
	var args struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if err := unmarshalArgs(rawArgs, &args); err != nil {
		return "Error: " + err.Error(), nil
	}
	if strings.TrimSpace(args.Path) == "" {
		return "Error: path is required", nil
	}
	_, msg := s.saveWorkspaceFile(args.Path, args.Content)
	return msg, nil
}

func (s *session) toolEditFile(rawArgs string) (string, error) {
	var args struct {
		Path       string `json:"path"`
		OldString  string `json:"old_string"`
		NewString  string `json:"new_string"`
		ReplaceAll bool   `json:"replace_all"`
	}
	if err := unmarshalArgs(rawArgs, &args); err != nil {
		return "Error: " + err.Error(), nil
	}
	clean, err := workspace.CleanRel(args.Path)
	if err != nil {
		return "Error: " + err.Error(), nil
	}
	if workspace.IsRuntimePath(clean) || binaryExts[strings.ToLower(path.Ext(clean))] {
		return "Error: this file cannot be edited: " + clean, nil
	}
	abs, err := s.r.Store.WorkspacePath(s.projectID, clean)
	if err != nil {
		return "Error: " + err.Error(), nil
	}
	if args.OldString == "" {
		return "Error: old_string must not be empty", nil
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return "Error: " + err.Error(), nil
	}
	if len(data) > 2<<20 {
		return "Error: file is too large to edit", nil
	}
	content := string(data)
	count := strings.Count(content, args.OldString)
	if count == 0 {
		return "Error: old_string was not found in " + clean, nil
	}
	if count > 1 && !args.ReplaceAll {
		return fmt.Sprintf("Error: old_string matches %d times in %s; include more surrounding text or set replace_all=true", count, clean), nil
	}
	var updated string
	if args.ReplaceAll {
		updated = strings.ReplaceAll(content, args.OldString, args.NewString)
	} else {
		updated = strings.Replace(content, args.OldString, args.NewString, 1)
	}
	_, msg := s.saveWorkspaceFile(clean, updated)
	return msg, nil
}

func (s *session) toolValidateConfig(rawArgs string) (string, error) {
	var args struct {
		Path string `json:"path"`
	}
	if err := unmarshalArgs(rawArgs, &args); err != nil {
		return "Error: " + err.Error(), nil
	}
	clean, err := workspace.CleanRel(args.Path)
	if err != nil {
		return "Error: " + err.Error(), nil
	}
	if workspace.IsRuntimePath(clean) {
		return "Error: runtime and server-data files cannot be read: " + clean, nil
	}
	abs, err := s.r.Store.WorkspacePath(s.projectID, clean)
	if err != nil {
		return "Error: " + err.Error(), nil
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return "Error: " + err.Error(), nil
	}
	if err := server.ValidateConfig(clean, data); err != nil {
		return "Error: " + err.Error(), nil
	}
	return "ok", nil
}
