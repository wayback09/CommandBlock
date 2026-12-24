package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
	"gopkg.in/yaml.v3"

	"dev.servebuilder.app/internal/model"
	"dev.servebuilder.app/internal/workspace"
)

var ErrEulaRequired = errors.New("the Minecraft EULA must be accepted before the server can start")

func SeedServerProperties(spec model.ServerSpec) []byte {
	values := map[string]string{
		"allow-nether":         "true",
		"difficulty":           spec.Difficulty,
		"enable-command-block": "false",
		"gamemode":             spec.Gamemode,
		"max-players":          strconv.Itoa(spec.MaxPlayers),
		"motd":                 spec.MOTD,
		"online-mode":          strconv.FormatBool(spec.OnlineMode),
		"pvp":                  strconv.FormatBool(spec.PvP),
		"server-port":          strconv.Itoa(spec.Port),
		"simulation-distance":  "10",
		"view-distance":        "10",
		"white-list":           "false",
	}
	lines := []string{
		"#Minecraft server properties",
		"#Managed by CommandBlock",
	}
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		lines = append(lines, k+"="+values[k])
	}
	return []byte(strings.Join(lines, "\n") + "\n")
}

func splitPropertyLine(line string) (key, value string, ok bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "!") {
		return "", "", false
	}
	idx := strings.IndexAny(trimmed, "=:")
	if idx < 0 {
		return "", "", false
	}
	key = strings.TrimSpace(trimmed[:idx])
	value = strings.TrimSpace(trimmed[idx+1:])
	if key == "" {
		return "", "", false
	}
	return key, value, true
}

func ParseProperties(data []byte) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		if k, v, ok := splitPropertyLine(line); ok {
			out[k] = v
		}
	}
	return out
}

func SetProperties(existing []byte, updates map[string]string) []byte {
	if len(updates) == 0 {
		return existing
	}
	remaining := map[string]string{}
	for k, v := range updates {
		remaining[k] = v
	}
	lines := strings.Split(strings.TrimRight(string(existing), "\n"), "\n")
	if len(lines) == 1 && lines[0] == "" {
		lines = nil
	}
	for i, line := range lines {
		if k, _, ok := splitPropertyLine(line); ok {
			if v, found := remaining[k]; found {
				lines[i] = k + "=" + v
				delete(remaining, k)
			}
		}
	}
	keys := make([]string, 0, len(remaining))
	for k := range remaining {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		lines = append(lines, k+"="+remaining[k])
	}
	return []byte(strings.Join(lines, "\n") + "\n")
}

func IsConfigPath(rel string) bool {
	switch strings.ToLower(path.Ext(rel)) {
	case ".properties", ".json", ".yml", ".yaml", ".toml", ".conf", ".cfg", ".ini", ".txt":
		return true
	}
	return false
}

func ValidateConfig(rel string, data []byte) error {
	if len(data) > 4<<20 {
		return fmt.Errorf("%s is too large (%d bytes)", rel, len(data))
	}
	switch strings.ToLower(path.Ext(rel)) {
	case ".json":
		if !json.Valid(data) {
			return fmt.Errorf("%s is not valid JSON", rel)
		}
	case ".yml", ".yaml":
		var v any
		if err := yaml.Unmarshal(data, &v); err != nil {
			return fmt.Errorf("%s is not valid YAML: %w", rel, err)
		}
	case ".toml":
		var v map[string]any
		if err := toml.Unmarshal(data, &v); err != nil {
			return fmt.Errorf("%s is not valid TOML: %w", rel, err)
		}
	case ".properties", ".conf", ".cfg", ".ini":
		for i, line := range strings.Split(string(data), "\n") {
			trim := strings.TrimSpace(line)
			if trim == "" || strings.HasPrefix(trim, "#") || strings.HasPrefix(trim, "!") || strings.HasPrefix(trim, ";") {
				continue
			}
			if strings.HasPrefix(trim, "[") && strings.HasSuffix(trim, "]") {
				continue
			}
			if _, _, ok := splitPropertyLine(line); !ok {
				return fmt.Errorf("%s line %d: expected key=value", rel, i+1)
			}
		}
	}
	return nil
}

// appliedSpecFile records the preferences last written to server.properties.
const appliedSpecFile = "applied-spec.json"

func EnsureServerProperties(store *workspace.Store, projectID string, spec model.ServerSpec) (string, error) {
	rel := "server.properties"
	p, err := store.WorkspacePath(projectID, rel)
	if err != nil {
		return "", err
	}
	content := SeedServerProperties(spec)
	if existing, err := os.ReadFile(p); err == nil {
		// Apply only the preferences that changed since the last build, so edits made
		// by the user or the AI survive.
		var applied model.ServerSpec
		if store.ReadStateJSON(projectID, appliedSpecFile, &applied) != nil {
			return rel, store.WriteStateJSON(projectID, appliedSpecFile, spec)
		}
		before, changed := ParseProperties(SeedServerProperties(applied)), map[string]string{}
		for k, v := range ParseProperties(content) {
			if before[k] != v {
				changed[k] = v
			}
		}
		if len(changed) == 0 {
			return rel, nil
		}
		content = SetProperties(existing, changed)
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err := workspace.WriteFileAtomic(p, content, 0o644); err != nil {
		return "", err
	}
	if err := store.WriteStateJSON(projectID, appliedSpecFile, spec); err != nil {
		return "", err
	}
	if err := store.RecordManaged(projectID, rel, "config", "server.properties"); err != nil {
		return "", err
	}
	return rel, nil
}

func EulaAcceptedDir(dir string) bool {
	data, err := os.ReadFile(path.Join(dir, "eula.txt"))
	if err != nil {
		return false
	}
	return parseEula(string(data))
}

func parseEula(text string) bool {
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if ok && strings.TrimSpace(strings.ToLower(k)) == "eula" {
			return strings.TrimSpace(strings.ToLower(v)) == "true"
		}
	}
	return false
}

func EulaAccepted(store *workspace.Store, projectID string) bool {
	p, err := store.WorkspacePath(projectID, "eula.txt")
	if err != nil {
		return false
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return false
	}
	return parseEula(string(data))
}

func AcceptEula(store *workspace.Store, projectID string) error {
	p, err := store.WorkspacePath(projectID, "eula.txt")
	if err != nil {
		return err
	}
	content := "#By changing the setting below to TRUE you are indicating your agreement to our EULA (https://aka.ms/MinecraftEULA).\neula=true\n"
	if err := workspace.WriteFileAtomic(p, []byte(content), 0o644); err != nil {
		return err
	}
	return store.RecordManaged(projectID, "eula.txt", "config", "eula")
}
