package hosting

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"dev.servebuilder.app/internal/workspace"
)

type fakeCalagopus struct {
	t        *testing.T
	mu       sync.Mutex
	files    map[string][]byte
	partials map[string][]byte
	dirs     map[string]bool
	state    string
	logs     string
	created  []string
	apiHits  int
}

func newFakeCalagopus(t *testing.T) (*httptest.Server, *fakeCalagopus) {
	f := &fakeCalagopus{t: t, files: map[string][]byte{}, partials: map[string][]byte{}, dirs: map[string]bool{"/": true}, state: "offline"}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/client/servers/srv1", func(w http.ResponseWriter, r *http.Request) {
		if !f.auth(w, r) {
			return
		}
		if r.URL.Path != "/api/client/servers/srv1" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, `{"server":{"name":"My Server","uuid":"srv1"}}`)
	})
	mux.HandleFunc("/api/client/servers/srv1/files/stat", func(w http.ResponseWriter, r *http.Request) {
		if !f.auth(w, r) {
			return
		}
		var req struct {
			Root  string   `json:"root"`
			Files []string `json:"files"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		var entries []map[string]any
		for _, name := range req.Files {
			full := path.Join(req.Root, name)
			full = path.Clean("/" + full)
			rel := strings.TrimPrefix(full, "/")
			if data, ok := f.files[rel]; ok {
				entries = append(entries, map[string]any{
					"name": path.Base(rel), "size": len(data), "file": true, "directory": false,
					"symlink": false, "modified": "2026-01-02T03:04:05Z",
				})
			} else if f.dirs[full] {
				entries = append(entries, map[string]any{
					"name": path.Base(rel), "size": 0, "file": false, "directory": true, "symlink": false,
				})
			} else {
				http.Error(w, `{"error":"file not found"}`, 404)
				return
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"entries": entries})
	})
	mux.HandleFunc("/api/client/servers/srv1/files/download", func(w http.ResponseWriter, r *http.Request) {
		if !f.auth(w, r) {
			return
		}
		root := r.URL.Query().Get("root")
		files := r.URL.Query()["files"]
		if len(files) == 0 {
			http.Error(w, `{"error":"no files"}`, 400)
			return
		}
		rel := strings.TrimPrefix(path.Clean("/"+path.Join(root, files[0])), "/")
		u := "http://" + r.Host + "/node/download?path=" + url.QueryEscape(rel)
		_ = json.NewEncoder(w).Encode(map[string]any{"url": u})
	})
	mux.HandleFunc("/node/download", func(w http.ResponseWriter, r *http.Request) {
		rel := r.URL.Query().Get("path")
		f.mu.Lock()
		data, ok := f.files[rel]
		f.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(data)
	})
	mux.HandleFunc("/api/client/servers/srv1/files/upload", func(w http.ResponseWriter, r *http.Request) {
		if !f.auth(w, r) {
			return
		}
		u := "http://" + r.Host + "/node/upload?token=abc"
		_ = json.NewEncoder(w).Encode(map[string]any{"url": u})
	})
	mux.HandleFunc("/node/upload", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("token") != "abc" {
			http.Error(w, `{"error":"bad token"}`, 401)
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		relPath := r.URL.Query().Get("file")
		switch r.Method {
		case http.MethodHead:
			off := len(f.partials[relPath])
			w.Header().Set("Upload-Offset", strconv.Itoa(off))
			w.WriteHeader(200)
		case http.MethodPost:
			mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if err != nil || !strings.HasPrefix(mediaType, "multipart/") {
				http.Error(w, "bad content type", 400)
				return
			}
			mr := multipart.NewReader(r.Body, params["boundary"])
			dir := r.URL.Query().Get("directory")
			stored := 0
			for {
				part, err := mr.NextPart()
				if err == io.EOF {
					break
				}
				if err != nil {
					http.Error(w, err.Error(), 400)
					return
				}
				if part.FormName() != "files" {
					http.Error(w, "expected files field", 400)
					return
				}
				data, _ := io.ReadAll(part)
				full := strings.TrimPrefix(path.Clean("/"+path.Join(dir, part.FileName())), "/")
				f.files[full] = data
				stored++
			}
			if stored == 0 {
				http.Error(w, "no files", 400)
				return
			}
			fmt.Fprint(w, `{"ok":true}`)
		case http.MethodPatch:
			offset, _ := strconv.Atoi(r.Header.Get("Upload-Offset"))
			complete := r.Header.Get("Upload-Complete") == "?1"
			cur := f.partials[relPath]
			if offset != len(cur) {
				w.Header().Set("Upload-Offset", strconv.Itoa(len(cur)))
				http.Error(w, "offset mismatch", http.StatusConflict)
				return
			}
			body, _ := io.ReadAll(r.Body)
			cur = append(cur, body...)
			f.partials[relPath] = cur
			if complete {
				f.files[strings.TrimPrefix(relPath, "/")] = cur
				delete(f.partials, relPath)
			}
			w.Header().Set("Upload-Offset", strconv.Itoa(len(cur)))
			w.WriteHeader(200)
		default:
			http.Error(w, "method not allowed", 405)
		}
	})
	mux.HandleFunc("/api/client/servers/srv1/files/create-directory", func(w http.ResponseWriter, r *http.Request) {
		if !f.auth(w, r) {
			return
		}
		var req struct {
			Root string `json:"root"`
			Name string `json:"name"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		f.mu.Lock()
		p := path.Clean("/" + path.Join(req.Root, req.Name))
		f.dirs[p] = true
		f.created = append(f.created, p)
		f.mu.Unlock()
		fmt.Fprint(w, `{}`)
	})
	mux.HandleFunc("/api/client/servers/srv1/files/delete", func(w http.ResponseWriter, r *http.Request) {
		if !f.auth(w, r) {
			return
		}
		var req struct {
			Root  string   `json:"root"`
			Files []string `json:"files"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		f.mu.Lock()
		for _, name := range req.Files {
			rel := strings.TrimPrefix(path.Clean("/"+path.Join(req.Root, name)), "/")
			delete(f.files, rel)
		}
		f.mu.Unlock()
		fmt.Fprint(w, `{"deleted":1}`)
	})
	mux.HandleFunc("/api/client/servers/srv1/power", func(w http.ResponseWriter, r *http.Request) {
		if !f.auth(w, r) {
			return
		}
		var req struct {
			Action string `json:"action"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		f.mu.Lock()
		switch req.Action {
		case "stop":
			f.state = "offline"
		case "start", "restart":
			f.state = "running"
		}
		f.mu.Unlock()
		fmt.Fprint(w, `{}`)
	})
	mux.HandleFunc("/api/client/servers/srv1/resources", func(w http.ResponseWriter, r *http.Request) {
		if !f.auth(w, r) {
			return
		}
		f.mu.Lock()
		st := f.state
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"resources": map[string]any{"state": st}})
	})
	mux.HandleFunc("/api/client/servers/srv1/logs", func(w http.ResponseWriter, r *http.Request) {
		if !f.auth(w, r) {
			return
		}
		f.mu.Lock()
		logs := f.logs
		f.mu.Unlock()
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte(logs))
	})
	ts := httptest.NewServer(mux)
	return ts, f
}

func (f *fakeCalagopus) auth(w http.ResponseWriter, r *http.Request) bool {
	f.mu.Lock()
	f.apiHits++
	f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer test-key" {
		http.Error(w, `{"error":"invalid api key"}`, 401)
		return false
	}
	return true
}

func TestCalagopusTestSnapshotDownload(t *testing.T) {
	ts, fake := newFakeCalagopus(t)
	defer ts.Close()
	ctx := context.Background()
	c := NewCalagopus(ts.URL, "srv1", "test-key", ts.Client())
	if err := c.Test(ctx); err != nil {
		t.Fatalf("Test: %v", err)
	}
	bad := NewCalagopus(ts.URL, "srv1", "wrong", ts.Client())
	if err := bad.Test(ctx); err == nil {
		t.Fatal("wrong API key accepted")
	}
	fake.files["server.properties"] = []byte("difficulty=normal\n")
	fake.files["plugins/a.jar"] = []byte("jar-a")

	snap, err := c.Snapshot(ctx, []string{"server.properties", "plugins/a.jar", "plugins/missing.jar"})
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if len(snap) != 2 || snap["plugins/a.jar"].Size != 5 || snap["server.properties"].Size != 18 {
		t.Fatalf("snapshot = %+v", snap)
	}
	if _, ok := snap["plugins/missing.jar"]; ok {
		t.Fatal("missing file appeared in snapshot")
	}
	var buf bytes.Buffer
	if err := c.Download(ctx, "plugins/a.jar", &buf); err != nil {
		t.Fatalf("Download: %v", err)
	}
	if buf.String() != "jar-a" {
		t.Fatalf("downloaded = %q", buf.String())
	}
	var small bytes.Buffer
	if err := c.Download(ctx, "server.properties", &small); err != nil {
		t.Fatalf("Download root file: %v", err)
	}
	if !strings.Contains(small.String(), "difficulty=normal") {
		t.Fatalf("root download = %q", small.String())
	}
}

func TestCalagopusDeployUploadsAndDeletes(t *testing.T) {
	ts, fake := newFakeCalagopus(t)
	defer ts.Close()
	ctx := context.Background()
	ws := t.TempDir()
	files := map[string][]byte{
		"server.properties":      []byte("difficulty=hard\n"),
		"plugins/small.jar":      []byte("small-jar-content"),
		"plugins/sub/config.yml": []byte("enabled: true\n"),
	}
	for rel, data := range files {
		p, err := workspace.SafeJoin(ws, rel)
		if err != nil {
			t.Fatal(err)
		}
		if err := workspace.WriteFileAtomic(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fake.files["plugins/old.jar"] = []byte("old")
	c := NewCalagopus(ts.URL, "srv1", "test-key", ts.Client())
	bundle := Bundle{
		WorkspaceDir: ws,
		Update:       []string{"server.properties", "plugins/small.jar", "plugins/sub/config.yml"},
		Deletes:      []string{"plugins/old.jar"},
		TotalBytes:   100,
	}
	var events []Progress
	if err := c.Deploy(ctx, bundle, func(p Progress) { events = append(events, p) }); err != nil {
		t.Fatalf("Deploy: %v", err)
	}
	for rel, want := range files {
		if got := string(fake.files[rel]); got != string(want) {
			t.Errorf("remote %s = %q, want %q", rel, got, want)
		}
	}
	if _, ok := fake.files["plugins/old.jar"]; ok {
		t.Error("old file was not deleted")
	}
	if len(events) == 0 {
		t.Error("no progress events")
	}
	if len(fake.created) == 0 {
		t.Error("folders were not created")
	}

	// Large file uses the resumable PATCH protocol.
	bigRel := "plugins/big.jar"
	bigData := bytes.Repeat([]byte("x"), smallUploadLimit+128)
	p, _ := workspace.SafeJoin(ws, bigRel)
	if err := workspace.WriteFileAtomic(p, bigData, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := c.Deploy(ctx, Bundle{WorkspaceDir: ws, Update: []string{bigRel}, TotalBytes: int64(len(bigData))}, nil); err != nil {
		t.Fatalf("Deploy large: %v", err)
	}
	if got := fake.files[bigRel]; len(got) != len(bigData) {
		t.Fatalf("large file remote size = %d, want %d", len(got), len(bigData))
	}
	if len(fake.partials) != 0 {
		t.Fatalf("partials left behind: %v", fake.partials)
	}
}

func TestCalagopusPowerAndWaitReady(t *testing.T) {
	ts, fake := newFakeCalagopus(t)
	defer ts.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	c := NewCalagopus(ts.URL, "srv1", "test-key", ts.Client())
	fake.logs = "old run\nDone (1.0s)! For help, type \"help\"\n"
	if err := c.Power(ctx, PowerStop); err != nil {
		t.Fatalf("Power stop: %v", err)
	}
	if fake.state != "offline" {
		t.Fatalf("state after stop = %q", fake.state)
	}
	if err := c.Power(ctx, PowerStart); err != nil {
		t.Fatalf("Power start: %v", err)
	}
	fake.mu.Lock()
	fake.logs = "Starting minecraft server version 1.21.4\n[INFO] Preparing level\nDone (2.3s)! For help, type \"help\"\n"
	fake.mu.Unlock()
	report, err := c.WaitReady(ctx, 3*time.Second, nil)
	if err != nil {
		t.Fatalf("WaitReady: %v", err)
	}
	if !report.Ready || report.TimedOut || len(report.Lines) == 0 {
		t.Fatalf("report = %+v", report)
	}

	// A failing startup reports errors and does not claim ready.
	fake.mu.Lock()
	fake.logs = "Starting minecraft server version 1.21.4\nERROR could not load plugin foo\n"
	fake.mu.Unlock()
	if err := c.Power(ctx, PowerStart); err != nil {
		t.Fatal(err)
	}
	short, scancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer scancel()
	if _, err := c.WaitReady(short, 5*time.Second, nil); !errors.Is(err, context.DeadlineExceeded) && err == nil {
		t.Fatalf("expected timeout or context error, got %v", err)
	}
}

func TestCalagopusDeployRespectsPermissionsErrors(t *testing.T) {
	ts, fake := newFakeCalagopus(t)
	defer ts.Close()
	ctx := context.Background()
	_ = fake
	bad := NewCalagopus(ts.URL, "srv1", "wrong", ts.Client())
	ws := t.TempDir()
	p, _ := workspace.SafeJoin(ws, "server.properties")
	_ = workspace.WriteFileAtomic(p, []byte("x"), 0o644)
	err := bad.Deploy(ctx, Bundle{WorkspaceDir: ws, Update: []string{"server.properties"}, TotalBytes: 1}, nil)
	if err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("expected HTTP 401 error, got %v", err)
	}
}
