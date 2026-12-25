package workspace

import (
	"os"
	"path/filepath"
	"strings"
)

// LevelName returns the folder of the main world of the server in dir, or ""
// when the setting is not a plain folder name.
func LevelName(dir string) string {
	name := "world"
	data, _ := os.ReadFile(filepath.Join(dir, "server.properties"))
	for line := range strings.Lines(string(data)) {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "level-name="); ok && v != "" {
			name = v
		}
	}
	if name != filepath.Base(name) || strings.HasPrefix(name, ".") || strings.ContainsAny(name, `\/`) {
		return ""
	}
	return name
}
