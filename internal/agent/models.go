package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"dev.servebuilder.app/internal/netx"
)

func modelsURL(base string) string {
	b := strings.TrimRight(strings.TrimSpace(base), "/")
	if strings.HasSuffix(b, "/models") {
		return b
	}
	if strings.HasSuffix(b, "/chat/completions") {
		b = strings.TrimSuffix(b, "/chat/completions")
		return b + "/models"
	}
	u, err := url.Parse(b)
	if err == nil && u.Path != "" && u.Path != "/" {
		return b + "/models"
	}
	return b + "/v1/models"
}

func isLikelyChatModel(id string) bool {
	lower := strings.ToLower(id)
	for _, bad := range []string{
		"embed", "whisper", "tts", "dall-e", "moderation", "transcribe", "speech",
		"realtime", "audio-preview", "text-to-speech", "stable-diffusion", "sora", "-image",
	} {
		if strings.Contains(lower, bad) {
			return false
		}
	}
	return true
}

// ListModels asks the provider's OpenAI-compatible /models endpoint for the
// chat model IDs it offers. Non-chat models (embeddings, speech, images) are
// omitted; any model can still be typed manually in the selector.
func (c *Client) ListModels(ctx context.Context) ([]string, error) {
	var lastErr error
	for attempt := 0; attempt < listModelsAttempts; attempt++ {
		actx, cancel := context.WithTimeout(ctx, listModelsTimeout)
		list, err := c.listModelsOnce(actx)
		cancel()
		if err == nil {
			return list, nil
		}
		lastErr = err
		if ctx.Err() != nil || !isTransientNetError(err) {
			break
		}
	}
	return nil, explainNetError(lastErr)
}

func (c *Client) listModelsOnce(ctx context.Context) ([]string, error) {
	if strings.TrimSpace(c.Config.BaseURL) == "" {
		return nil, errors.New("AI provider base URL is not set")
	}
	u := modelsURL(c.Config.BaseURL)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "CommandBlock/0.1.0 (desktop app)")
	if c.Config.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.Config.APIKey)
	}
	httpClient := c.HTTP
	if httpClient == nil {
		httpClient = netx.Client(0)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, newStatusError(resp, data)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	var payload struct {
		Data []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"data"`
		Models []struct {
			ID    string `json:"id"`
			Name  string `json:"name"`
			Model string `json:"model"`
		} `json:"models"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, fmt.Errorf("decode model list: %w", err)
	}
	seen := map[string]bool{}
	var out []string
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] || !isLikelyChatModel(id) {
			return
		}
		seen[id] = true
		out = append(out, id)
	}
	for _, m := range payload.Data {
		if m.ID != "" {
			add(m.ID)
		} else {
			add(m.Name)
		}
	}
	for _, m := range payload.Models {
		switch {
		case m.ID != "":
			add(m.ID)
		case m.Name != "":
			add(m.Name)
		default:
			add(m.Model)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("provider returned no chat models")
	}
	sort.Strings(out)
	return out, nil
}
