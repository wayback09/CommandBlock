package catalog

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"dev.servebuilder.app/internal/model"
	"dev.servebuilder.app/internal/netx"
)

const userAgent = "CommandBlock/0.1.1 (desktop app)"

type Modrinth struct {
	BaseURL string
	Client  *http.Client
}

func NewModrinth(client *http.Client) *Modrinth {
	if client == nil {
		client = netx.Client(25 * time.Second)
	}
	return &Modrinth{BaseURL: "https://api.modrinth.com/v2", Client: client}
}

func (m *Modrinth) get(ctx context.Context, path string, q url.Values, dst any) error {
	u := strings.TrimRight(m.BaseURL, "/") + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/json")
	resp, err := netx.Get(m.Client, req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("modrinth %s: HTTP %d: %s", path, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(dst)
}

type modrinthSearchHit struct {
	ProjectID    string   `json:"project_id"`
	ProjectType  string   `json:"project_type"`
	Slug         string   `json:"slug"`
	Author       string   `json:"author"`
	Title        string   `json:"title"`
	Description  string   `json:"description"`
	Categories   []string `json:"categories"`
	Versions     []string `json:"versions"`
	Downloads    int64    `json:"downloads"`
	Follows      int64    `json:"follows"`
	DateModified string   `json:"date_modified"`
	License      string   `json:"license"`
	ServerSide   string   `json:"server_side"`
	ClientSide   string   `json:"client_side"`
}

type modrinthSearchResponse struct {
	Hits []modrinthSearchHit `json:"hits"`
}

type modrinthVersion struct {
	ID            string   `json:"id"`
	ProjectID     string   `json:"project_id"`
	Name          string   `json:"name"`
	VersionNumber string   `json:"version_number"`
	VersionType   string   `json:"version_type"`
	Loaders       []string `json:"loaders"`
	GameVersions  []string `json:"game_versions"`
	DatePublished string   `json:"date_published"`
	Files         []struct {
		URL      string            `json:"url"`
		Filename string            `json:"filename"`
		Primary  bool              `json:"primary"`
		Size     int64             `json:"size"`
		Hashes   map[string]string `json:"hashes"`
	} `json:"files"`
	Dependencies []struct {
		VersionID      string `json:"version_id"`
		ProjectID      string `json:"project_id"`
		FileName       string `json:"file_name"`
		DependencyType string `json:"dependency_type"`
	} `json:"dependencies"`
}

func modrinthLoaders(loader model.Loader) []string {
	switch loader {
	case model.LoaderPaper:
		return []string{"paper", "spigot", "bukkit", "purpur"}
	case model.LoaderFabric:
		return []string{"fabric"}
	case model.LoaderNeoForge:
		return []string{"neoforge"}
	}
	return nil
}

func modrinthProjectType(loader model.Loader) string {
	if loader.IsPlugin() {
		return "plugin"
	}
	return "mod"
}

func (m *Modrinth) Search(ctx context.Context, query string, loader model.Loader, mcVersion string, limit int) ([]model.Candidate, error) {
	if limit <= 0 {
		limit = 8
	}
	loaders := modrinthLoaders(loader)
	if len(loaders) == 0 {
		return nil, fmt.Errorf("unknown loader %q", loader)
	}
	facets := [][]string{
		{"project_type:" + modrinthProjectType(loader)},
	}
	cats := make([]string, 0, len(loaders))
	for _, l := range loaders {
		cats = append(cats, "categories:"+l)
	}
	facets = append(facets, cats)
	if mcVersion != "" && mcVersion != "latest" {
		facets = append(facets, []string{"versions:" + mcVersion})
	}
	facetsJSON, _ := json.Marshal(facets)
	q := url.Values{}
	q.Set("query", query)
	q.Set("limit", strconv.Itoa(limit))
	q.Set("index", "relevance")
	if query == "" {
		q.Set("index", "downloads")
	}
	q.Set("facets", string(facetsJSON))
	var resp modrinthSearchResponse
	if err := m.get(ctx, "/search", q, &resp); err != nil {
		return nil, err
	}
	out := make([]model.Candidate, 0, len(resp.Hits))
	for _, h := range resp.Hits {
		updated, _ := time.Parse(time.RFC3339, h.DateModified)
		serverSide := h.ServerSide == "required" || h.ServerSide == "optional" || h.ServerSide == ""
		if h.ServerSide == "unsupported" {
			serverSide = false
		}
		c := model.Candidate{
			ID:           "modrinth:" + h.ProjectID,
			Source:       model.SourceModrinth,
			ProjectID:    h.ProjectID,
			Slug:         h.Slug,
			Title:        h.Title,
			Description:  h.Description,
			Author:       h.Author,
			Downloads:    h.Downloads,
			Follows:      h.Follows,
			Updated:      updated,
			License:      h.License,
			ServerSide:   serverSide,
			Loaders:      h.Categories,
			GameVersions: h.Versions,
		}
		out = append(out, c)
	}
	return out, nil
}

func (m *Modrinth) versions(ctx context.Context, projectID string, loader model.Loader, mcVersion string) ([]modrinthVersion, error) {
	q := url.Values{}
	if loaders := modrinthLoaders(loader); len(loaders) > 0 {
		b, _ := json.Marshal(loaders)
		q.Set("loaders", string(b))
	}
	if mcVersion != "" && mcVersion != "latest" {
		b, _ := json.Marshal([]string{mcVersion})
		q.Set("game_versions", string(b))
	}
	var list []modrinthVersion
	if err := m.get(ctx, "/project/"+url.PathEscape(projectID)+"/version", q, &list); err != nil {
		return nil, err
	}
	return list, nil
}

func (m *Modrinth) versionByID(ctx context.Context, versionID string) (modrinthVersion, error) {
	var v modrinthVersion
	err := m.get(ctx, "/version/"+url.PathEscape(versionID), nil, &v)
	return v, err
}

func versionRank(versionType string) int {
	switch versionType {
	case "release":
		return 3
	case "beta":
		return 2
	case "alpha":
		return 1
	}
	return 0
}

func chooseModrinthVersion(list []modrinthVersion, loader model.Loader, mcVersion string) (*modrinthVersion, error) {
	if len(list) == 0 {
		return nil, fmt.Errorf("no compatible versions found")
	}
	allowed := map[string]bool{}
	for _, l := range modrinthLoaders(loader) {
		allowed[l] = true
	}
	type scored struct {
		v   modrinthVersion
		typ int
		at  time.Time
	}
	var candidates []scored
	for _, v := range list {
		okLoader := false
		for _, l := range v.Loaders {
			if allowed[l] {
				okLoader = true
				break
			}
		}
		if !okLoader {
			continue
		}
		if mcVersion != "" && mcVersion != "latest" {
			okVer := false
			for _, gv := range v.GameVersions {
				if gv == mcVersion {
					okVer = true
					break
				}
			}
			if !okVer {
				continue
			}
		}
		at, _ := time.Parse(time.RFC3339, v.DatePublished)
		candidates = append(candidates, scored{v: v, typ: versionRank(v.VersionType), at: at})
	}
	if len(candidates) == 0 {
		return nil, fmt.Errorf("no compatible version for %s %s", loader, mcVersion)
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].typ != candidates[j].typ {
			return candidates[i].typ > candidates[j].typ
		}
		return candidates[i].at.After(candidates[j].at)
	})
	return &candidates[0].v, nil
}

func (m *Modrinth) Resolve(ctx context.Context, projectID string, loader model.Loader, mcVersion string) (model.InstallItem, error) {
	list, err := m.versions(ctx, projectID, loader, mcVersion)
	if err != nil {
		return model.InstallItem{}, err
	}
	v, err := chooseModrinthVersion(list, loader, mcVersion)
	if err != nil {
		return model.InstallItem{}, fmt.Errorf("modrinth %s: %w", projectID, err)
	}
	return m.itemFromVersion(ctx, *v, projectID, loader, mcVersion, map[string]bool{})
}

func (m *Modrinth) itemFromVersion(ctx context.Context, v modrinthVersion, projectID string, loader model.Loader, mcVersion string, seen map[string]bool) (model.InstallItem, error) {
	if v.ProjectID != "" {
		projectID = v.ProjectID // the caller may have used the slug
	}
	seen[projectID] = true
	var file *struct {
		URL      string            `json:"url"`
		Filename string            `json:"filename"`
		Primary  bool              `json:"primary"`
		Size     int64             `json:"size"`
		Hashes   map[string]string `json:"hashes"`
	}
	for i := range v.Files {
		if v.Files[i].Primary {
			file = &v.Files[i]
			break
		}
	}
	if file == nil && len(v.Files) > 0 {
		file = &v.Files[0]
	}
	if file == nil {
		return model.InstallItem{}, fmt.Errorf("modrinth version %s has no files", v.ID)
	}
	name := v.Name
	if name == "" {
		name = v.VersionNumber
	}
	item := model.InstallItem{
		Name:        name,
		Source:      model.SourceModrinth,
		ProjectID:   projectID,
		VersionID:   v.ID,
		Version:     v.VersionNumber,
		DownloadURL: file.URL,
		SHA512:      file.Hashes["sha512"],
		SHA256:      file.Hashes["sha256"],
		FileName:    file.Filename,
		Target:      loader.TargetDir(),
	}
	for _, d := range v.Dependencies {
		if d.DependencyType != "required" {
			continue
		}
		if d.ProjectID == "" && d.VersionID == "" {
			continue
		}
		if seen[d.ProjectID] { // already included, or two projects that need each other
			continue
		}
		var dep model.InstallItem
		if d.VersionID != "" {
			dv, err := m.versionByID(ctx, d.VersionID)
			if err != nil {
				return item, fmt.Errorf("resolve dependency %s: %w", d.VersionID, err)
			}
			pid := d.ProjectID
			if pid == "" {
				pid = dv.ProjectID
			}
			if seen[pid] {
				continue
			}
			dep, err = m.itemFromVersion(ctx, dv, pid, loader, mcVersion, seen)
			if err != nil {
				return item, err
			}
		} else {
			depList, err := m.versions(ctx, d.ProjectID, loader, mcVersion)
			if err != nil {
				return item, fmt.Errorf("resolve dependency %s: %w", d.ProjectID, err)
			}
			dv, err := chooseModrinthVersion(depList, loader, mcVersion)
			if err != nil {
				return item, fmt.Errorf("dependency %s: %w", d.ProjectID, err)
			}
			dep, err = m.itemFromVersion(ctx, *dv, d.ProjectID, loader, mcVersion, seen)
			if err != nil {
				return item, err
			}
		}
		item.Dependencies = append(item.Dependencies, dep)
	}
	return item, nil
}
