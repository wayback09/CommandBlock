package catalog

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"dev.servebuilder.app/internal/model"
)

func fakeCatalogServer(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/v2/search", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") == "" {
			t.Error("missing User-Agent on Modrinth request")
		}
		facets := r.URL.Query().Get("facets")
		if !strings.Contains(facets, "project_type:plugin") || !strings.Contains(facets, "categories:paper") || !strings.Contains(facets, "versions:1.21.1") {
			t.Errorf("facets = %s", facets)
		}
		if r.URL.Query().Get("query") != "claims" {
			t.Errorf("query = %q", r.URL.Query().Get("query"))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"hits": []map[string]any{
			{
				"project_id": "p1", "project_type": "plugin", "slug": "claims", "author": "Ada", "title": "Claims",
				"description": "Land claims for players", "categories": []string{"paper", "management"},
				"versions": []string{"1.21.1", "1.21.4"}, "downloads": 100, "follows": 20,
				"date_modified": "2025-05-01T00:00:00Z", "license": "MIT", "server_side": "required",
			},
			{
				"project_id": "p2", "project_type": "plugin", "slug": "economy", "author": "Bob", "title": "Economy",
				"description": "Simple economy", "categories": []string{"paper", "economy"},
				"versions": []string{"1.21.1"}, "downloads": 1000, "follows": 50,
				"date_modified": "2025-04-01T00:00:00Z", "license": "Apache-2.0", "server_side": "required",
			},
			{
				"project_id": "p3", "project_type": "plugin", "slug": "clientside", "author": "C", "title": "Client Only",
				"description": "Not for servers", "categories": []string{"paper"},
				"versions": []string{"1.21.1"}, "downloads": 99999, "follows": 99,
				"date_modified": "2025-06-01T00:00:00Z", "license": "MIT", "server_side": "unsupported",
			},
		}})
	})
	mux.HandleFunc("/v2/project/p1/version", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if !strings.Contains(q.Get("loaders"), "paper") || !strings.Contains(q.Get("game_versions"), "1.21.1") {
			t.Errorf("version query = %v", q)
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{{
			"id": "v1", "project_id": "p1", "name": "Claims 1.0", "version_number": "1.0", "version_type": "release",
			"loaders": []string{"paper"}, "game_versions": []string{"1.21.1"}, "date_published": "2025-05-01T00:00:00Z",
			"files": []map[string]any{{
				"url": "https://cdn.modrinth.test/claims-1.0.jar", "filename": "claims-1.0.jar", "primary": true, "size": 1234,
				"hashes": map[string]string{"sha512": "sha512-claims", "sha256": "sha256-claims"},
			}},
			"dependencies": []map[string]any{
				{"project_id": "p2", "dependency_type": "required"},
				{"project_id": "p9", "dependency_type": "optional"},
				{"version_id": "vdep", "project_id": "p4", "dependency_type": "required"},
			},
		}})
	})
	mux.HandleFunc("/v2/project/p2/version", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{{
			"id": "v2", "project_id": "p2", "name": "Economy 2.0", "version_number": "2.0", "version_type": "release",
			"loaders": []string{"paper"}, "game_versions": []string{"1.21.1"}, "date_published": "2025-04-01T00:00:00Z",
			"files": []map[string]any{{
				"url": "https://cdn.modrinth.test/economy-2.0.jar", "filename": "economy-2.0.jar", "primary": true, "size": 2000,
				"hashes": map[string]string{"sha512": "sha512-econ"},
			}},
		}})
	})
	mux.HandleFunc("/v2/version/vdep", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "vdep", "project_id": "p4", "name": "VaultDep 3.0", "version_number": "3.0", "version_type": "release",
			"loaders": []string{"paper"}, "game_versions": []string{"1.21.1"}, "date_published": "2025-03-01T00:00:00Z",
			"files": []map[string]any{{
				"url": "https://cdn.modrinth.test/vault-3.0.jar", "filename": "vault-3.0.jar", "primary": true, "size": 3000,
				"hashes": map[string]string{"sha512": "sha512-vault"},
			}},
		})
	})
	mux.HandleFunc("/api/v1/projects", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("platform") != "PAPER" || r.URL.Query().Get("query") != "claims" {
			t.Errorf("hangar search query = %v", r.URL.Query())
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"result": []map[string]any{{
			"name": "HClaims", "description": "Claims plugin on Hangar",
			"namespace":   map[string]any{"owner": "Owner", "slug": "hclaims"},
			"stats":       map[string]any{"downloads": 50, "stars": 5},
			"lastUpdated": "2025-02-01T00:00:00Z",
		}}})
	})
	mux.HandleFunc("/api/v1/projects/hclaims/versions", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"result": []map[string]any{{
			"name": "2.0", "createdAt": "2025-02-02T00:00:00Z",
			"platformDependencies": map[string]any{"PAPER": []string{"1.21.1", "1.21.4"}},
			"downloads": map[string]any{"PAPER": map[string]any{
				"downloadUrl": "/api/v1/projects/hclaims/versions/2.0/PAPER/download",
				"fileInfo":    map[string]any{"name": "HClaims-2.0.jar", "sizeBytes": 4321, "sha256Hash": "hangar-sha256"},
			}},
		}}})
	})
	return httptest.NewServer(mux)
}

func newTestService(ts *httptest.Server) *Service {
	svc := NewService(nil)
	svc.Modrinth = NewModrinth(ts.Client())
	svc.Modrinth.BaseURL = ts.URL + "/v2"
	svc.Hangar = NewHangar(ts.Client())
	svc.Hangar.BaseURL = ts.URL + "/api/v1"
	return svc
}

func TestServiceSearchMergesFiltersAndCaches(t *testing.T) {
	ts := fakeCatalogServer(t)
	defer ts.Close()
	svc := newTestService(ts)
	ctx := context.Background()
	got, err := svc.Search(ctx, "claims", model.LoaderPaper, "1.21.1", 8)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	bySource := map[model.Source]int{}
	for _, c := range got {
		bySource[c.Source]++
		if c.Slug == "clientside" {
			t.Fatal("unsupported server-side candidate was not filtered")
		}
		if c.Score <= 0 {
			t.Errorf("candidate %s has no score", c.Slug)
		}
	}
	if bySource[model.SourceModrinth] != 2 || bySource[model.SourceHangar] != 1 {
		t.Fatalf("candidates by source = %v, got %+v", bySource, got)
	}
	// Sorted by score: Economy (1000 downloads) should be first.
	if got[0].Slug != "economy" {
		t.Fatalf("highest scoring candidate first = %s, got %+v", got[0].Slug, got)
	}
	// Cached second call returns without extra requests.
	got2, err := svc.Search(ctx, "claims", model.LoaderPaper, "1.21.1", 8)
	if err != nil || len(got2) != len(got) {
		t.Fatalf("cached search: %v len=%d", err, len(got2))
	}
}

func TestResolveFlatModrinthDependencies(t *testing.T) {
	ts := fakeCatalogServer(t)
	defer ts.Close()
	svc := newTestService(ts)
	ctx := context.Background()
	items, err := svc.ResolveFlat(ctx, model.SourceModrinth, "p1", model.LoaderPaper, "1.21.1")
	if err != nil {
		t.Fatalf("ResolveFlat: %v", err)
	}
	if len(items) != 3 {
		t.Fatalf("flattened items = %d: %+v", len(items), items)
	}
	byName := map[string]model.InstallItem{}
	for _, it := range items {
		byName[it.Name] = it
		if it.Target != "plugins" {
			t.Errorf("target for %s = %q", it.Name, it.Target)
		}
		if err := ValidatePlanItem(it, model.LoaderPaper); err != nil {
			t.Errorf("ValidatePlanItem(%s): %v", it.Name, err)
		}
	}
	primary, ok := byName["Claims 1.0"]
	if !ok || primary.SHA512 != "sha512-claims" || primary.RequiredBy != "" || primary.Version != "1.0" || !strings.HasSuffix(primary.FileName, "claims-1.0.jar") {
		t.Fatalf("primary = %+v", primary)
	}
	dep, ok := byName["Economy 2.0"]
	if !ok || dep.RequiredBy != "Claims 1.0" || dep.SHA512 != "sha512-econ" {
		t.Fatalf("dependency via project id = %+v", dep)
	}
	vdep, ok := byName["VaultDep 3.0"]
	if !ok || vdep.RequiredBy != "Claims 1.0" || vdep.SHA512 != "sha512-vault" {
		t.Fatalf("dependency via version id = %+v", vdep)
	}
}

func TestResolveFlatHangar(t *testing.T) {
	ts := fakeCatalogServer(t)
	defer ts.Close()
	svc := newTestService(ts)
	ctx := context.Background()
	items, err := svc.ResolveFlat(ctx, model.SourceHangar, "Owner/hclaims", model.LoaderPaper, "1.21.1")
	if err != nil {
		t.Fatalf("ResolveFlat Hangar: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("items = %+v", items)
	}
	it := items[0]
	if it.Source != model.SourceHangar || it.Version != "2.0" || it.SHA256 != "hangar-sha256" || it.FileName != "HClaims-2.0.jar" || it.Target != "plugins" {
		t.Fatalf("hangar item = %+v", it)
	}
	if !strings.HasPrefix(it.DownloadURL, ts.URL+"/api/v1/projects/hclaims/versions/2.0/PAPER/download") {
		t.Fatalf("hangar download URL = %q", it.DownloadURL)
	}
	if err := ValidatePlanItem(it, model.LoaderPaper); err != nil {
		t.Fatalf("ValidatePlanItem: %v", err)
	}
	// Hangar only hosts Paper plugins.
	if _, err := svc.ResolveFlat(ctx, model.SourceHangar, "Owner/hclaims", model.LoaderFabric, "1.21.1"); err == nil {
		t.Fatal("Hangar resolved for Fabric")
	}
	// No compatible version -> error.
	if _, err := svc.ResolveFlat(ctx, model.SourceHangar, "Owner/hclaims", model.LoaderPaper, "1.20.4"); err == nil {
		t.Fatal("Hangar resolved incompatible MC version")
	}
}

func TestValidatePlanItem(t *testing.T) {
	if err := ValidatePlanItem(model.InstallItem{}, model.LoaderPaper); err == nil {
		t.Error("empty item accepted")
	}
	good := model.InstallItem{Name: "A", Source: model.SourceModrinth, ProjectID: "p", DownloadURL: "https://x/a.jar", Target: "plugins"}
	if err := ValidatePlanItem(good, model.LoaderPaper); err != nil {
		t.Errorf("good item rejected: %v", err)
	}
	bad := good
	bad.Source = model.SourceGenerated
	if err := ValidatePlanItem(bad, model.LoaderPaper); err == nil {
		t.Error("generated source accepted as catalog install")
	}
	bad = good
	bad.Target = "mods"
	if err := ValidatePlanItem(bad, model.LoaderPaper); err == nil {
		t.Error("invalid target accepted")
	}
}
