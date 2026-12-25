package appui

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"dev.servebuilder.app/internal/hosting"
	"github.com/egoist/mygo/ui"
)

func TestPickPreferredModel(t *testing.T) {
	for want, list := range map[string][]string{
		"models/gemini-3.8-flash": {"models/gemini-2.5-flash", "models/gemini-3.8-flash", "models/gemini-3.8-flash-image", "models/gemini-3.6-flash", "models/gemini-9-pro"},
		"z-ai/glm-5.3:free":       {"openai/gpt-4o-mini", "google/gemma-4-31b-it:free", "~z-ai/glm-latest:free", "z-ai/glm-5.3:free"},
		"someone/new-model:free":  {"openai/gpt-4o-mini", "someone/new-model:free"},
		"gpt-4o-mini":             {"gpt-4o", "gpt-4o-mini"},
	} {
		if got := pickPreferredModel(list); got != want {
			t.Errorf("picked %q, want %q", got, want)
		}
	}
}

func TestFreeKeyGuide(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer my-key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodGet {
			fmt.Fprint(w, `{"data":[{"id":"models/gemini-3.6-flash"},{"id":"models/gemini-3.8-flash"}]}`)
			return
		}
		fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
	}))
	defer ts.Close()
	old := freeKeys[0].baseURL
	freeKeys[0].baseURL = ts.URL
	defer func() { freeKeys[0].baseURL = old }()

	a := NewApp(t.TempDir(), t.TempDir(), hosting.NewMemorySecrets())
	tt := ui.NewTester(a.View, 1040, 1000)
	defer tt.Close()
	click(t, tt, "Show me how")
	waitText(t, tt, "Get a free AI key")
	picture(t, tt, "key-guide")
	click(t, tt, "Free key from OpenRouter")
	waitText(t, tt, "50 free requests a day")
	picture(t, tt, "key-guide-openrouter")
	click(t, tt, "Free key from Gemini")
	waitText(t, tt, "Google uses what you send")

	click(t, tt, "Paste the key here")
	tt.Type("my-key")
	waitText(t, tt, "chose models/gemini-3.8-flash")
	click(t, tt, "Save and test")
	waitText(t, tt, "Connected successfully.")
	picture(t, tt, "key-guide-done")
	tt.Resize(1040, 1700)
	picture(t, tt, "key-guide-tall")
	if !a.aiConfigured.Peek() || a.currentSettings().AIModel != "models/gemini-3.8-flash" || a.aiKey(ts.URL) != "my-key" {
		t.Errorf("not saved: %+v", a.currentSettings())
	}
}
