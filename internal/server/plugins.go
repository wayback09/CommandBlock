package server

import (
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"dev.servebuilder.app/internal/model"
	"dev.servebuilder.app/internal/workspace"
)

func installFileName(item model.InstallItem, fallback string) string {
	name := strings.TrimSpace(item.FileName)
	if name == "" && item.DownloadURL != "" {
		if u, err := url.Parse(item.DownloadURL); err == nil {
			name = path.Base(u.Path)
		}
	}
	name = path.Base(strings.ReplaceAll(name, "\\", "/"))
	if name == "." || name == "/" || name == "" {
		name = fallback + ".jar"
	}
	if !strings.HasSuffix(strings.ToLower(name), ".jar") {
		name += ".jar"
	}
	return name
}

// jarPath picks the file for an item, avoiding names already taken by other projects.
func jarPath(used map[string]string, item model.InstallItem, target string) string {
	fallback := model.NormalizeSlug(item.ProjectID)
	if i := strings.LastIndex(fallback, "-"); i > 0 && strings.Contains(item.ProjectID, "/") {
		fallback = model.NormalizeSlug(item.ProjectID[i+1:])
	}
	name := installFileName(item, fallback)
	rel := target + "/" + name
	if prev, ok := used[rel]; ok && prev != item.ProjectID {
		prefix := model.NormalizeSlug(strings.ReplaceAll(item.ProjectID, "/", "-"))
		rel = target + "/" + prefix + "-" + name
	}
	used[rel] = item.ProjectID
	return rel
}

// planJarPaths lists every jar the plan puts in plugins/ or mods/.
func planJarPaths(plan *model.Plan) []string {
	used := map[string]string{}
	var out []string
	for _, item := range plan.Installs {
		if item.Source == model.SourceGenerated {
			continue
		}
		target := item.Target
		if target == "" {
			target = plan.Spec.Loader.TargetDir()
		}
		out = append(out, jarPath(used, item, target))
	}
	for _, g := range plan.Generated {
		target := g.Target
		if target == "" {
			target = plan.Spec.Loader.TargetDir()
		}
		out = append(out, target+"/"+g.Slug+".jar", target+"/"+g.Slug+"-1.0.0.jar")
	}
	return out
}

func InstallPlanItems(ctx context.Context, client *http.Client, store *workspace.Store, projectID string, plan *model.Plan, emit func(Progress)) ([]string, error) {
	if emit == nil {
		emit = func(Progress) {}
	}
	if client == nil {
		client = HTTPClient()
	}
	used := map[string]string{}
	var installed []string
	for _, item := range plan.Installs {
		if item.Source == model.SourceGenerated {
			continue
		}
		target := item.Target
		if target == "" {
			target = plan.Spec.Loader.TargetDir()
		}
		if target != "plugins" && target != "mods" {
			return installed, fmt.Errorf("plugin %q has invalid target %q", item.Name, target)
		}
		if item.DownloadURL == "" {
			return installed, fmt.Errorf("plugin %q has no download URL", item.Name)
		}
		rel := jarPath(used, item, target)
		dest, err := store.WorkspacePath(projectID, rel)
		if err != nil {
			return installed, err
		}
		emit(Progress{Stage: "plugin", Message: "Downloading " + item.Name, Path: rel})
		if alreadyDownloaded(dest, item) {
			// Keep the file from an earlier build.
		} else if err := DownloadFile(ctx, client, item.DownloadURL, dest, item.SHA256, item.SHA512, func(p Progress) {
			p.Stage = "plugin"
			p.Message = item.Name + strings.TrimPrefix(p.Message, path.Base(rel))
			p.Path = rel
			emit(p)
		}); err != nil {
			return installed, fmt.Errorf("download %s: %w", item.Name, err)
		}
		if err := store.RecordManaged(projectID, rel, "jar", item.Name); err != nil {
			return installed, err
		}
		installed = append(installed, rel)
		emit(Progress{Stage: "plugin", Message: item.Name + " installed", Path: rel})
	}
	return installed, nil
}

func alreadyDownloaded(p string, item model.InstallItem) bool {
	want, h := item.SHA256, sha256.New()
	if want == "" {
		want, h = item.SHA512, sha512.New()
	}
	if want == "" {
		return false
	}
	f, err := os.Open(p)
	if err != nil {
		return false
	}
	defer f.Close()
	if _, err := io.Copy(h, f); err != nil {
		return false
	}
	return strings.EqualFold(hex.EncodeToString(h.Sum(nil)), want)
}

// PruneManagedJars removes plugin and mod jars that CommandBlock installed for an
// earlier plan and that this plan no longer has. Otherwise removed plugins keep
// loading, and updated ones load twice. Jars the user added are not managed and stay.
func PruneManagedJars(store *workspace.Store, projectID string, plan *model.Plan) ([]string, error) {
	keep := map[string]bool{}
	for _, rel := range planJarPaths(plan) {
		keep[rel] = true
	}
	managed, err := store.LoadManaged(projectID)
	if err != nil {
		return nil, err
	}
	var removed []string
	for rel, f := range managed {
		if f.Kind != "jar" || keep[rel] || !(strings.HasPrefix(rel, "plugins/") || strings.HasPrefix(rel, "mods/")) {
			continue
		}
		p, err := store.WorkspacePath(projectID, rel)
		if err != nil {
			return removed, err
		}
		if _, err := store.BackupFile(projectID, rel); err != nil {
			return removed, err
		}
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return removed, err
		}
		if err := store.DropManaged(projectID, rel); err != nil {
			return removed, err
		}
		removed = append(removed, path.Base(rel))
	}
	sort.Strings(removed)
	return removed, nil
}

func CleanDownloadName(name string) string {
	name = filepath.Base(filepath.Clean(strings.ReplaceAll(name, "\\", "/")))
	if name == "." || name == string(filepath.Separator) || name == "" {
		return ""
	}
	return name
}

var ErrNothingToInstall = errors.New("no install items in plan")
