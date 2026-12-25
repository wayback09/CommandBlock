package server

import (
	"os"
	"path/filepath"

	"dev.servebuilder.app/internal/applog"
	"dev.servebuilder.app/internal/workspace"
)

// missingWorlds lists the world folders a first start in dir would create.
func missingWorlds(dir string) []string {
	name := workspace.LevelName(dir)
	if name == "" {
		return nil
	}
	var out []string
	for _, folder := range []string{name, name + "_nether", name + "_the_end"} {
		p := filepath.Join(dir, folder)
		if _, err := os.Lstat(p); os.IsNotExist(err) {
			out = append(out, p)
		}
	}
	return out
}

// dropUnfinished removes worlds that a test start began but never finished.
// The server would refuse to load them next time. Only pass folders that did not
// exist before the start, so nobody can have played in them.
func dropUnfinished(worlds []string) {
	for _, p := range worlds {
		if _, err := os.Lstat(p); err != nil {
			continue
		}
		applog.Result("server", "removed a half-made world from the test start", os.RemoveAll(p), "path", p)
	}
}
