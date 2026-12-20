package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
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
		dest, err := store.WorkspacePath(projectID, rel)
		if err != nil {
			return installed, err
		}
		emit(Progress{Stage: "plugin", Message: "Downloading " + item.Name, Path: rel})
		if err := DownloadFile(ctx, client, item.DownloadURL, dest, item.SHA256, item.SHA512, func(p Progress) {
			p.Stage = "plugin"
			p.Message = item.Name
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

func CleanDownloadName(name string) string {
	name = filepath.Base(filepath.Clean(strings.ReplaceAll(name, "\\", "/")))
	if name == "." || name == string(filepath.Separator) || name == "" {
		return ""
	}
	return name
}

var ErrNothingToInstall = errors.New("no install items in plan")
