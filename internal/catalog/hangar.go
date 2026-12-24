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

type Hangar struct {
	BaseURL string
	Client  *http.Client
}

func NewHangar(client *http.Client) *Hangar {
	if client == nil {
		client = netx.Client(25 * time.Second)
	}
	return &Hangar{BaseURL: "https://hangar.papermc.io/api/v1", Client: client}
}

func (h *Hangar) get(ctx context.Context, path string, q url.Values, dst any) error {
	u := strings.TrimRight(h.BaseURL, "/") + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/json")
	resp, err := netx.Get(h.Client, req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("hangar %s: HTTP %d: %s", path, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(dst)
}

type hangarProject struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Namespace   struct {
		Owner string `json:"owner"`
		Slug  string `json:"slug"`
	} `json:"namespace"`
	Stats struct {
		Downloads int64 `json:"downloads"`
		Stars     int64 `json:"stars"`
	} `json:"stats"`
	CreatedAt   string `json:"createdAt"`
	LastUpdated string `json:"lastUpdated"`
	AvatarURL   string `json:"avatarUrl"`
}

type hangarSearchResponse struct {
	Result []hangarProject `json:"result"`
}

func (h *Hangar) Search(ctx context.Context, query string, mcVersion string, limit int) ([]model.Candidate, error) {
	if limit <= 0 {
		limit = 8
	}
	q := url.Values{}
	q.Set("query", query)
	q.Set("limit", strconv.Itoa(limit))
	q.Set("offset", "0")
	q.Set("platform", "PAPER")
	q.Set("sort", "-downloads")
	if mcVersion != "" && mcVersion != "latest" {
		q.Set("version", mcVersion)
	}
	var resp hangarSearchResponse
	if err := h.get(ctx, "/projects", q, &resp); err != nil {
		return nil, err
	}
	out := make([]model.Candidate, 0, len(resp.Result))
	for _, p := range resp.Result {
		slug := p.Namespace.Slug
		if slug == "" {
			slug = model.NormalizeSlug(p.Name)
		}
		projectID := slug
		if p.Namespace.Owner != "" {
			projectID = p.Namespace.Owner + "/" + slug
		}
		updated, _ := time.Parse(time.RFC3339, p.LastUpdated)
		c := model.Candidate{
			ID:           "hangar:" + projectID,
			Source:       model.SourceHangar,
			ProjectID:    projectID,
			Slug:         slug,
			Title:        p.Name,
			Description:  p.Description,
			Author:       p.Namespace.Owner,
			Downloads:    p.Stats.Downloads,
			Follows:      p.Stats.Stars,
			Updated:      updated,
			License:      "See project page",
			ServerSide:   true,
			Loaders:      []string{"paper"},
			GameVersions: nil,
		}
		out = append(out, c)
	}
	return out, nil
}

type hangarVersion struct {
	Name                 string                     `json:"name"`
	CreatedAt            string                     `json:"createdAt"`
	PlatformDependencies map[string][]string        `json:"platformDependencies"`
	Downloads            map[string]json.RawMessage `json:"downloads"`
}

func hangarSlug(projectID string) string {
	if i := strings.LastIndex(projectID, "/"); i >= 0 {
		return projectID[i+1:]
	}
	return projectID
}

func (h *Hangar) versions(ctx context.Context, projectID string) ([]hangarVersion, error) {
	q := url.Values{}
	q.Set("platform", "PAPER")
	q.Set("limit", "25")
	path := "/projects/" + url.PathEscape(hangarSlug(projectID)) + "/versions"
	var raw json.RawMessage
	if err := h.get(ctx, path, q, &raw); err != nil {
		return nil, err
	}
	trimmed := strings.TrimSpace(string(raw))
	if strings.HasPrefix(trimmed, "[") {
		var list []hangarVersion
		if err := json.Unmarshal(raw, &list); err != nil {
			return nil, err
		}
		return list, nil
	}
	var page struct {
		Result []hangarVersion `json:"result"`
	}
	if err := json.Unmarshal(raw, &page); err != nil {
		return nil, err
	}
	return page.Result, nil
}

func mcCompatible(version, target string) bool {
	if target == "" || target == "latest" {
		return true
	}
	if version == target {
		return true
	}
	// A plugin listing 1.20 supports 1.20.x; a user asking 1.20 accepts 1.20.x.
	if strings.HasPrefix(target, version+".") {
		return true
	}
	if strings.HasPrefix(version, target+".") && strings.Count(target, ".") >= 1 {
		return true
	}
	return false
}

type hangarDownloadInfo struct {
	DownloadURL string `json:"downloadUrl"`
	ExternalURL string `json:"externalUrl"`
	URL         string `json:"url"`
	FileInfo    struct {
		Name       string `json:"name"`
		SizeBytes  int64  `json:"sizeBytes"`
		SHA256Hash string `json:"sha256Hash"`
	} `json:"fileInfo"`
}

func extractHangarDownload(raw json.RawMessage, base, slug, version string) (urlStr, filename, sha256sum string) {
	if len(raw) == 0 {
		return "", "", ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return resolveURL(base, s), "", ""
	}
	var info hangarDownloadInfo
	if err := json.Unmarshal(raw, &info); err != nil {
		return "", "", ""
	}
	urlStr = info.DownloadURL
	if urlStr == "" {
		urlStr = info.ExternalURL
	}
	if urlStr == "" {
		urlStr = info.URL
	}
	filename = info.FileInfo.Name
	if filename == "" {
		filename = fmt.Sprintf("%s-%s.jar", slug, version)
	}
	sha256sum = info.FileInfo.SHA256Hash
	return resolveURL(base, urlStr), filename, sha256sum
}

func resolveURL(base, u string) string {
	if u == "" {
		return ""
	}
	if strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://") {
		return u
	}
	b := strings.TrimRight(base, "/")
	if strings.HasPrefix(u, "/") {
		// Keep only scheme+host of base if the path already begins with /api.
		if parsed, err := url.Parse(b); err == nil {
			return parsed.Scheme + "://" + parsed.Host + u
		}
		return b + u
	}
	return b + "/" + u
}

func (h *Hangar) Resolve(ctx context.Context, projectID string, loader model.Loader, mcVersion string) (model.InstallItem, error) {
	if loader != model.LoaderPaper {
		return model.InstallItem{}, fmt.Errorf("hangar only hosts Paper plugins, not %s", loader)
	}
	list, err := h.versions(ctx, projectID)
	if err != nil {
		return model.InstallItem{}, err
	}
	type candidate struct {
		v  hangarVersion
		at time.Time
	}
	var candidates []candidate
	for _, v := range list {
		ok := false
		for _, gv := range v.PlatformDependencies["PAPER"] {
			if mcCompatible(gv, mcVersion) {
				ok = true
				break
			}
		}
		if !ok {
			continue
		}
		at, _ := time.Parse(time.RFC3339, v.CreatedAt)
		candidates = append(candidates, candidate{v: v, at: at})
	}
	if len(candidates) == 0 {
		return model.InstallItem{}, fmt.Errorf("hangar %s: no compatible version for %s", projectID, mcVersion)
	}
	sort.SliceStable(candidates, func(i, j int) bool { return candidates[i].at.After(candidates[j].at) })
	v := candidates[0].v
	raw := v.Downloads["PAPER"]
	urlStr, filename, sha := extractHangarDownload(raw, h.BaseURL, hangarSlug(projectID), v.Name)
	if urlStr == "" {
		return model.InstallItem{}, fmt.Errorf("hangar %s version %s has no Paper download", projectID, v.Name)
	}
	if filename == "" {
		filename = hangarSlug(projectID) + "-" + v.Name + ".jar"
	}
	return model.InstallItem{
		Name:        hangarSlug(projectID),
		Source:      model.SourceHangar,
		ProjectID:   projectID,
		VersionID:   v.Name,
		Version:     v.Name,
		DownloadURL: urlStr,
		SHA256:      sha,
		FileName:    filename,
		Target:      "plugins",
	}, nil
}
