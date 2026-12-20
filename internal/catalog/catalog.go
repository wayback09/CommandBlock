package catalog

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"dev.servebuilder.app/internal/model"
)

type Service struct {
	Modrinth *Modrinth
	Hangar   *Hangar

	mu    sync.Mutex
	cache map[string]cacheEntry
}

type cacheEntry struct {
	cands []model.Candidate
	at    time.Time
}

func NewService(client *http.Client) *Service {
	return &Service{
		Modrinth: NewModrinth(client),
		Hangar:   NewHangar(client),
		cache:    map[string]cacheEntry{},
	}
}

func (s *Service) Search(ctx context.Context, query string, loader model.Loader, mcVersion string, limit int) ([]model.Candidate, error) {
	if limit <= 0 {
		limit = 8
	}
	key := strings.Join([]string{strings.ToLower(strings.TrimSpace(query)), string(loader), mcVersion, fmt.Sprint(limit)}, "|")
	s.mu.Lock()
	if e, ok := s.cache[key]; ok && time.Since(e.at) < 10*time.Minute {
		out := append([]model.Candidate(nil), e.cands...)
		s.mu.Unlock()
		return out, nil
	}
	s.mu.Unlock()

	var (
		mu     sync.Mutex
		merged []model.Candidate
		errs   []error
		wg     sync.WaitGroup
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		cands, err := s.Modrinth.Search(ctx, query, loader, mcVersion, limit)
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			errs = append(errs, err)
			return
		}
		merged = append(merged, cands...)
	}()
	if loader == model.LoaderPaper {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cands, err := s.Hangar.Search(ctx, query, mcVersion, limit)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, err)
				return
			}
			merged = append(merged, cands...)
		}()
	}
	wg.Wait()
	if len(merged) == 0 && len(errs) > 0 {
		return nil, errs[0]
	}
	now := time.Now()
	seen := map[string]int{}
	var deduped []model.Candidate
	for _, c := range merged {
		if !c.ServerSide {
			continue
		}
		if !candidateCompatible(&c, loader, mcVersion) {
			continue
		}
		c.Score = scoreCandidate(&c, now)
		dk := strings.ToLower(c.Slug)
		if dk == "" {
			dk = strings.ToLower(c.Title)
		}
		if idx, ok := seen[dk]; ok {
			if c.Score > deduped[idx].Score {
				deduped[idx] = c
			}
			continue
		}
		seen[dk] = len(deduped)
		deduped = append(deduped, c)
	}
	sort.SliceStable(deduped, func(i, j int) bool { return deduped[i].Score > deduped[j].Score })
	if len(deduped) > limit {
		deduped = deduped[:limit]
	}
	s.mu.Lock()
	s.cache[key] = cacheEntry{cands: append([]model.Candidate(nil), deduped...), at: now}
	s.mu.Unlock()
	return deduped, nil
}

func candidateCompatible(c *model.Candidate, loader model.Loader, mcVersion string) bool {
	if c.Source == model.SourceHangar {
		if loader != model.LoaderPaper {
			return false
		}
		if mcVersion == "" || mcVersion == "latest" || len(c.GameVersions) == 0 {
			return true
		}
		for _, gv := range c.GameVersions {
			if mcCompatible(gv, mcVersion) {
				return true
			}
		}
		return false
	}
	if len(c.Loaders) > 0 {
		allowed := map[string]bool{}
		for _, l := range modrinthLoaders(loader) {
			allowed[l] = true
		}
		ok := false
		for _, l := range c.Loaders {
			if allowed[strings.ToLower(l)] {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	if mcVersion != "" && mcVersion != "latest" && len(c.GameVersions) > 0 {
		ok := false
		for _, gv := range c.GameVersions {
			if gv == mcVersion {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	return true
}

func scoreCandidate(c *model.Candidate, now time.Time) float64 {
	score := 0.0
	if c.Downloads > 0 {
		score += 2 * math.Log10(1+float64(c.Downloads))
	}
	if c.Follows > 0 {
		score += math.Log10(1 + float64(c.Follows))
	}
	if !c.Updated.IsZero() {
		days := now.Sub(c.Updated).Hours() / 24
		if days < 0 {
			days = 0
		}
		score += 3 * math.Exp(-days/365)
	}
	if c.License != "" {
		score += 0.2
	}
	if c.ServerSide {
		score += 0.5
	}
	if c.LatestVersionID != "" {
		score += 0.3
	}
	return score
}

func (s *Service) Resolve(ctx context.Context, source model.Source, projectID string, loader model.Loader, mcVersion string) (model.InstallItem, error) {
	switch source {
	case model.SourceModrinth:
		return s.Modrinth.Resolve(ctx, projectID, loader, mcVersion)
	case model.SourceHangar:
		return s.Hangar.Resolve(ctx, projectID, loader, mcVersion)
	default:
		return model.InstallItem{}, fmt.Errorf("unknown plugin source %q", source)
	}
}

func (s *Service) ResolveFlat(ctx context.Context, source model.Source, projectID string, loader model.Loader, mcVersion string) ([]model.InstallItem, error) {
	root, err := s.Resolve(ctx, source, projectID, loader, mcVersion)
	if err != nil {
		return nil, err
	}
	visited := map[string]bool{}
	var out []model.InstallItem
	var flatten func(item model.InstallItem, requiredBy string)
	flatten = func(item model.InstallItem, requiredBy string) {
		key := string(item.Source) + ":" + item.ProjectID + ":" + item.VersionID
		if visited[key] {
			return
		}
		visited[key] = true
		deps := item.Dependencies
		item.Dependencies = nil
		item.RequiredBy = requiredBy
		if item.Target == "" {
			item.Target = loader.TargetDir()
		}
		out = append(out, item)
		for _, dep := range deps {
			flatten(dep, item.Name)
		}
	}
	flatten(root, "")
	return out, nil
}

func ValidatePlanItem(item model.InstallItem, loader model.Loader) error {
	if item.Name == "" {
		return fmt.Errorf("install item has no name")
	}
	if !item.Source.Valid() || item.Source == model.SourceGenerated {
		return fmt.Errorf("install item %q has invalid source %q", item.Name, item.Source)
	}
	if item.ProjectID == "" {
		return fmt.Errorf("install item %q has no project id", item.Name)
	}
	if item.DownloadURL == "" {
		return fmt.Errorf("install item %q has no download URL", item.Name)
	}
	if item.Target != "plugins" && item.Target != "mods" {
		return fmt.Errorf("install item %q has invalid target %q", item.Name, item.Target)
	}
	if item.Target != loader.TargetDir() {
		return fmt.Errorf("install item %q target %q does not match %s (need %q)", item.Name, item.Target, loader.Label(), loader.TargetDir())
	}
	return nil
}
