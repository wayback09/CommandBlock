package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dev.servebuilder.app/internal/model"
	"dev.servebuilder.app/internal/workspace"
)

func TestPaperResolveAndInstall(t *testing.T) {
	jarData := []byte("fake-paper-server-jar")
	sum := sha256.Sum256(jarData)
	sumHex := hex.EncodeToString(sum[:])
	mux := http.NewServeMux()
	ts := httptest.NewServer(mux)
	defer ts.Close()
	build := func(id int, channel string) map[string]any {
		return map[string]any{"id": id, "channel": channel, "downloads": map[string]any{"server:default": map[string]any{
			"name": "paper.jar", "url": fmt.Sprintf("%s/dl/paper-%d.jar", ts.URL, id), "checksums": map[string]string{"sha256": sumHex},
		}}}
	}
	mux.HandleFunc("/projects/paper", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"versions": map[string][]string{
			"26.4": {"26.4.1", "26.4-rc-2"}, "1.21": {"1.21.4", "1.21.1"}, "1.20": {"1.20.4"},
		}})
	})
	mux.HandleFunc("/projects/paper/versions/26.4.1/builds", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]any{build(9, "BETA"), build(8, "ALPHA")})
	})
	mux.HandleFunc("/projects/paper/versions/1.21.4/builds", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]any{build(43, "ALPHA"), build(42, "STABLE"), build(1, "STABLE")})
	})
	mux.HandleFunc("/dl/", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(jarData) })

	rt := NewRuntime(t.TempDir(), ts.Client())
	mgr := NewManager(rt, ts.Client())
	mgr.PaperAPI = ts.URL
	ctx := context.Background()

	sw, err := mgr.ResolveSoftware(ctx, model.LoaderPaper, "latest", "")
	if err != nil {
		t.Fatalf("resolve paper latest: %v", err)
	}
	if sw.MCVersion != "1.21.4" || sw.Build != "42" || sw.JavaMajor != 21 || sw.Checksum != sumHex || !strings.HasSuffix(sw.URL, "/dl/paper-42.jar") {
		t.Fatalf("resolved paper = %+v", sw)
	}
	newest, err := mgr.ResolveSoftware(ctx, model.LoaderPaper, "26.4.1", "")
	if err != nil || newest.Build != "9" || newest.JavaMajor != 25 {
		t.Fatalf("resolved paper 26.4.1 = %+v err=%v", newest, err)
	}
	swSpecific, err := mgr.ResolveSoftware(ctx, model.LoaderPaper, "1.20.4", "")
	if err == nil {
		t.Fatalf("expected error for 1.20.4 missing builds route, got %+v", swSpecific)
	}
	store := workspace.NewStore(t.TempDir())
	meta, _ := store.CreateProject("Paper Test")
	state, err := mgr.InstallSoftware(ctx, store, meta.ID, sw, nil)
	if err != nil {
		t.Fatalf("install paper: %v", err)
	}
	if state.LaunchKind != model.LaunchJar || state.LaunchFile != "server.jar" || state.JavaMajor != 21 || state.MCVersion != "1.21.4" {
		t.Fatalf("software state = %+v", state)
	}
	p, _ := store.WorkspacePath(meta.ID, "server.jar")
	got, err := os.ReadFile(p)
	if err != nil || string(got) != string(jarData) {
		t.Fatalf("installed jar = %q err=%v", got, err)
	}
	managed, _ := store.LoadManaged(meta.ID)
	if managed["server.jar"].Kind != "server" {
		t.Fatalf("server.jar not recorded: %+v", managed)
	}
	var saved model.SoftwareState
	if err := store.ReadStateJSON(meta.ID, "software.json", &saved); err != nil || saved.LaunchFile != "server.jar" {
		t.Fatalf("saved software.json = %+v err=%v", saved, err)
	}

	// Checksum mismatch must fail and leave no server.jar.
	meta2, _ := store.CreateProject("Bad Checksum")
	sw.Checksum = "deadbeef"
	if _, err := mgr.InstallSoftware(ctx, store, meta2.ID, sw, nil); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("expected checksum error, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(store.WorkspaceDir(meta2.ID), "server.jar")); err == nil {
		t.Fatal("bad checksum still produced server.jar")
	}
}

func TestFabricResolveAndInstall(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/versions/game", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{{"version": "1.21.1", "stable": false}, {"version": "1.21.4", "stable": true}})
	})
	mux.HandleFunc("/versions/loader", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{{"version": "0.16.9", "stable": true}})
	})
	mux.HandleFunc("/versions/installer", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{{"version": "1.0.1", "stable": true}})
	})
	mux.HandleFunc("/versions/loader/1.21.4/0.16.9/1.0.1/server/jar", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("fabric-launch-jar"))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	rt := NewRuntime(t.TempDir(), ts.Client())
	mgr := NewManager(rt, ts.Client())
	mgr.FabricMeta = ts.URL
	ctx := context.Background()
	sw, err := mgr.ResolveSoftware(ctx, model.LoaderFabric, "latest", "")
	if err != nil {
		t.Fatalf("resolve fabric: %v", err)
	}
	if sw.MCVersion != "1.21.4" || sw.LoaderVersion != "0.16.9" || sw.Build != "1.0.1" || sw.JavaMajor != 21 {
		t.Fatalf("resolved fabric = %+v", sw)
	}
	store := workspace.NewStore(t.TempDir())
	meta, _ := store.CreateProject("Fabric Test")
	state, err := mgr.InstallSoftware(ctx, store, meta.ID, sw, nil)
	if err != nil {
		t.Fatalf("install fabric: %v", err)
	}
	if state.LaunchFile != "server.jar" || state.LaunchKind != model.LaunchJar || state.LoaderVersion != "0.16.9" {
		t.Fatalf("fabric state = %+v", state)
	}
	p, _ := store.WorkspacePath(meta.ID, "server.jar")
	data, _ := os.ReadFile(p)
	if string(data) != "fabric-launch-jar" {
		t.Fatalf("fabric jar = %q", data)
	}
}

func TestNeoForgeResolve(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/net/neoforged/neoforge/maven-metadata.xml", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte(`<metadata><versioning><versions>
<version>20.4.1</version><version>21.0.167</version><version>21.1.72</version><version>21.1.180</version>
</versions></versioning></metadata>`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	mgr := NewManager(NewRuntime(t.TempDir(), ts.Client()), ts.Client())
	mgr.NeoForgeMaven = ts.URL
	ctx := context.Background()
	sw, err := mgr.ResolveSoftware(ctx, model.LoaderNeoForge, "1.21.1", "")
	if err != nil {
		t.Fatalf("resolve neoforge: %v", err)
	}
	if sw.LoaderVersion != "21.1.180" || sw.Build != "21.1.180" || sw.MCVersion != "1.21.1" || sw.JavaMajor != 21 || !strings.Contains(sw.URL, "neoforge-21.1.180-installer.jar") {
		t.Fatalf("resolved neoforge = %+v", sw)
	}
	latest, err := mgr.ResolveSoftware(ctx, model.LoaderNeoForge, "latest", "")
	if err != nil || latest.LoaderVersion != "21.1.180" || latest.MCVersion != "1.21.1" {
		t.Fatalf("latest neoforge = %+v err=%v", latest, err)
	}
	old, err := mgr.ResolveSoftware(ctx, model.LoaderNeoForge, "1.20.4", "")
	if err != nil || old.LoaderVersion != "20.4.1" || old.JavaMajor != 17 {
		t.Fatalf("1.20.4 neoforge = %+v err=%v", old, err)
	}
}
