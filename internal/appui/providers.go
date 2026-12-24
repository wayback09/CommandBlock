package appui

import (
	"net/url"
	"strings"
)

var aiProviders = []struct{ name, baseURL string }{
	{"OpenRouter", "https://openrouter.ai/api/v1"},
	{"Groq", "https://api.groq.com/openai/v1"},
	{"Gemini", "https://generativelanguage.googleapis.com/v1beta/openai"},
	{"Mistral", "https://api.mistral.ai/v1"},
	{"Cerebras", "https://api.cerebras.ai/v1"},
	{"OpenAI", "https://api.openai.com/v1"},
	{"Ollama (this PC)", "http://localhost:11434/v1"},
}

func providerHost(base string) string {
	u, err := url.Parse(strings.TrimSpace(base))
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Host)
}

func sameProvider(a, b string) bool {
	h := providerHost(a)
	return h != "" && h == providerHost(b)
}

func isLocalURL(base string) bool {
	u, err := url.Parse(strings.TrimSpace(base))
	if err != nil {
		return false
	}
	h := u.Hostname()
	return h == "localhost" || h == "127.0.0.1" || h == "::1"
}

func aiKeyName(base string) string { return aiKeySecret + "." + providerHost(base) }

// aiKey returns the key saved for a provider. Older versions kept a single key,
// which belongs to whichever provider was saved with it.
func (a *App) aiKey(base string) string {
	if key, err := a.secretGet(aiKeyName(base)); err == nil {
		return key
	}
	if sameProvider(base, a.currentSettings().AIBaseURL) {
		if key, err := a.secretGet(aiKeySecret); err == nil {
			// Pin it to this provider before the saved address can change.
			_ = a.secretSet(aiKeyName(base), key)
			_ = a.secretSet(aiKeySecret, "")
			return key
		}
	}
	return ""
}
