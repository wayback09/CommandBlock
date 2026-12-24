package appui

import (
	"testing"
	"time"

	"dev.servebuilder.app/internal/hosting"
	"dev.servebuilder.app/internal/model"
	"github.com/egoist/mygo/ui"
)

func TestKeysAreKeptPerProvider(t *testing.T) {
	sec := hosting.NewMemorySecrets()
	_ = sec.Set(aiKeySecret, "or-key") // saved by an older version
	a := NewApp(t.TempDir(), t.TempDir(), sec)
	_ = a.saveSettings(Settings{AIBaseURL: "https://openrouter.ai/api/v1"})
	if got := a.aiKey("https://api.groq.com/openai/v1"); got != "" {
		t.Fatalf("OpenRouter key offered to Groq: %q", got)
	}
	if got := a.aiKey("https://openrouter.ai/api/v1/"); got != "or-key" {
		t.Fatalf("old key lost: %q", got)
	}
	_ = a.saveSettings(Settings{AIBaseURL: "https://api.groq.com/openai/v1"})
	_ = a.secretSet(aiKeyName("https://api.groq.com/openai/v1"), "groq-key")
	if a.aiKey("https://openrouter.ai/api/v1") != "or-key" || a.aiKey("https://api.groq.com/openai/v1") != "groq-key" {
		t.Fatal("keys mixed up after switching provider")
	}
}

func TestPlayTabAppearsAfterBuild(t *testing.T) {
	a := NewApp(t.TempDir(), t.TempDir(), hosting.NewMemorySecrets())
	meta, _ := a.Store.CreateProject("Play")
	var l *localUI
	tt := ui.NewTester(func() {
		if l == nil {
			l = newLocalUI(a, meta.ID, nil)
		}
		l.view()
	}, 1000, 800)
	if !tt.HasText("Not built yet") {
		t.Fatalf("texts=%q", tt.Texts())
	}
	_ = a.Store.WriteStateJSON(meta.ID, "software.json", model.SoftwareState{Loader: model.LoaderPaper, MCVersion: "1.21.11"})
	l.rev.Set(1)
	tt.Advance(50 * time.Millisecond)
	if !tt.HasText("Start server") {
		t.Fatalf("Play tab did not refresh, texts=%q", tt.Texts())
	}
}
