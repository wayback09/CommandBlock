package server

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dev.servebuilder.app/internal/model"
	"dev.servebuilder.app/internal/workspace"
)

func TestSeedAndSetProperties(t *testing.T) {
	spec := model.ServerSpec{
		Name: "My Server", MCVersion: "1.21.4", Loader: model.LoaderPaper,
		MaxPlayers: 30, MemoryMB: 4096, Difficulty: "hard", Gamemode: "creative",
		PvP: false, OnlineMode: false, MOTD: "Test & Fun", Port: 25570,
	}
	spec.ApplyDefaults()
	seed := SeedServerProperties(spec)
	props := ParseProperties(seed)
	if props["difficulty"] != "hard" || props["gamemode"] != "creative" || props["max-players"] != "30" ||
		props["server-port"] != "25570" || props["pvp"] != "false" || props["online-mode"] != "false" || props["motd"] != "Test & Fun" {
		t.Fatalf("seeded properties = %v", props)
	}
	if err := ValidateConfig("server.properties", seed); err != nil {
		t.Fatalf("seed properties invalid: %v", err)
	}
	updated := SetProperties(append([]byte("#comment\n"), seed...), map[string]string{
		"difficulty": "peaceful",
		"white-list": "true",
		"new-key":    "new value",
	})
	props = ParseProperties(updated)
	if props["difficulty"] != "peaceful" || props["white-list"] != "true" || props["new-key"] != "new value" || props["motd"] != "Test & Fun" {
		t.Fatalf("updated properties = %v", props)
	}
	if !strings.Contains(string(updated), "#comment") {
		t.Error("comment lost when updating properties")
	}
}

func TestValidateConfig(t *testing.T) {
	valid := map[string]string{
		"plugins/a/config.yml":        "key: value\nlist:\n  - a\n  - b\n",
		"plugins/a/config.json":       `{"enabled": true, "count": 3}`,
		"plugins/a/config.toml":       "enabled = true\ncount = 3\n",
		"plugins/a/config.properties": "key=value\nnumber: 5\n",
	}
	for rel, data := range valid {
		if err := ValidateConfig(rel, []byte(data)); err != nil {
			t.Errorf("valid %s rejected: %v", rel, err)
		}
	}
	invalid := map[string]string{
		"config.yml":        "key: [unterminated\n",
		"config.json":       `{"enabled": true`,
		"config.toml":       "enabled = \n",
		"config.properties": "this line has no separator\n",
	}
	for rel, data := range invalid {
		if err := ValidateConfig(rel, []byte(data)); err == nil {
			t.Errorf("invalid %s accepted", rel)
		}
	}
}

func TestEulaAndServerPropertiesSeed(t *testing.T) {
	store := workspace.NewStore(t.TempDir())
	meta, _ := store.CreateProject("Config Test")
	spec := model.ServerSpec{Name: "Config Test", MCVersion: "1.21.4", Loader: model.LoaderPaper, MOTD: "Hello"}
	spec.ApplyDefaults()
	rel, err := EnsureServerProperties(store, meta.ID, spec)
	if err != nil || rel != "server.properties" {
		t.Fatalf("EnsureServerProperties: %q %v", rel, err)
	}
	p, _ := store.WorkspacePath(meta.ID, "server.properties")
	if err := workspace.WriteFileAtomic(p, []byte("difficulty=hard\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureServerProperties(store, meta.ID, spec); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(p)
	if strings.Contains(string(data), "Hello") {
		t.Fatal("existing server.properties was overwritten")
	}
	if EulaAccepted(store, meta.ID) {
		t.Fatal("EULA accepted before acceptance")
	}
	if err := AcceptEula(store, meta.ID); err != nil {
		t.Fatal(err)
	}
	if !EulaAccepted(store, meta.ID) {
		t.Fatal("EULA not accepted after AcceptEula")
	}
	managed, _ := store.LoadManaged(meta.ID)
	if _, ok := managed["eula.txt"]; !ok {
		t.Fatal("eula.txt not recorded as managed")
	}
	if _, ok := managed["server.properties"]; !ok {
		t.Fatal("server.properties not recorded as managed")
	}
	if err := AcceptEula(store, meta.ID); err != nil {
		t.Fatalf("idempotent AcceptEula: %v", err)
	}
}

func TestJavaMajorFor(t *testing.T) {
	cases := map[string]int{"1.21.4": 21, "1.21.1": 21, "1.20.6": 21, "1.20.4": 17, "1.19.4": 17, "1.16.5": 11, "1.12.2": 11, "latest": 21, "": 21}
	for mc, want := range cases {
		if got := JavaMajorFor(mc); got != want {
			t.Errorf("JavaMajorFor(%q) = %d, want %d", mc, got, want)
		}
	}
	if got := parseJavaMajor(`openjdk version "21.0.2" 2024-01-16`); got != 21 {
		t.Errorf("parseJavaMajor 21 = %d", got)
	}
	if got := parseJavaMajor(`java version "1.8.0_402"`); got != 8 {
		t.Errorf("parseJavaMajor 8 = %d", got)
	}
}

func TestEnsureJavaUsesJavaHome(t *testing.T) {
	home := t.TempDir()
	bin := filepath.Join(home, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	javaPath := filepath.Join(bin, "java")
	if err := os.WriteFile(javaPath, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("JAVA_HOME", home)
	rt := NewRuntime(t.TempDir(), nil)
	rt.GOOS = "linux"
	rt.RunCommand = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		return []byte("openjdk version \"21.0.4\" 2024-07-16\n"), nil
	}
	jr, err := rt.EnsureJava(context.Background(), 21, nil)
	if err != nil {
		t.Fatalf("EnsureJava: %v", err)
	}
	if jr.JavaPath != javaPath || jr.Managed || jr.Major != 21 {
		t.Fatalf("runtime = %+v", jr)
	}
}
