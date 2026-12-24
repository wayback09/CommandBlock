package agent

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"dev.servebuilder.app/internal/applog"
	"dev.servebuilder.app/internal/netx"
)

type Config struct {
	BaseURL string `json:"base_url"`
	Model   string `json:"model"`
	APIKey  string `json:"api_key,omitempty"`
}

type ToolFunction struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Parameters  any    `json:"parameters"`
}

type Tool struct {
	Type     string       `json:"type"`
	Function ToolFunction `json:"function"`
}

type ToolCallFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type ToolCall struct {
	ID       string           `json:"id"`
	Type     string           `json:"type"`
	Function ToolCallFunction `json:"function"`
	// ExtraContent carries provider data that must be sent back unchanged, such
	// as Gemini's thought signatures.
	ExtraContent json.RawMessage `json:"extra_content,omitempty"`
}

type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	Name       string     `json:"name,omitempty"`
}

type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

type Client struct {
	Config Config
	HTTP   *http.Client
	// OnStatus, when set, is told what a chat request is currently waiting for.
	OnStatus func(string)
	// OnThinking, when set, receives the reasoning some models share before they answer.
	OnThinking func(string)
}

func (c *Client) status(text string) {
	applog.Status("ai", text)
	if c.OnStatus != nil {
		c.OnStatus(text)
	}
}

func NewClient(cfg Config) *Client {
	applog.Secret(cfg.APIKey)
	return &Client{
		Config: cfg,
		HTTP:   netx.Client(0),
	}
}

func chatURL(base string) string {
	b := strings.TrimRight(strings.TrimSpace(base), "/")
	if strings.HasSuffix(b, "/chat/completions") {
		return b
	}
	u, err := url.Parse(b)
	if err == nil && u.Path != "" && u.Path != "/" {
		if strings.HasSuffix(u.Path, "/v1") {
			return b + "/chat/completions"
		}
		return b + "/chat/completions"
	}
	return b + "/v1/chat/completions"
}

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

func (c *Client) Validate() error {
	if strings.TrimSpace(c.Config.BaseURL) == "" {
		return errors.New("AI provider base URL is not set")
	}
	if _, err := url.ParseRequestURI(strings.TrimSpace(c.Config.BaseURL)); err != nil {
		return fmt.Errorf("invalid AI provider base URL: %w", err)
	}
	if strings.TrimSpace(c.Config.Model) == "" {
		return errors.New("AI model name is not set")
	}
	return nil
}

type chatRequest struct {
	Model      string    `json:"model"`
	Messages   []Message `json:"messages"`
	Tools      []Tool    `json:"tools,omitempty"`
	ToolChoice string    `json:"tool_choice,omitempty"`
	Stream     bool      `json:"stream"`
	MaxTokens  int       `json:"max_tokens,omitempty"`
}

type chatResponse struct {
	Choices []struct {
		Message      Message `json:"message"`
		FinishReason string  `json:"finish_reason"`
	} `json:"choices"`
	Usage Usage `json:"usage"`
	Error json.RawMessage `json:"error"`
}

type streamChunk struct {
	Choices []struct {
		Delta struct {
			Content          string `json:"content"`
			Reasoning        string `json:"reasoning"`
			ReasoningContent string `json:"reasoning_content"`
			ToolCalls        []struct {
				Index    int    `json:"index"`
				ID       string `json:"id"`
				Type     string `json:"type"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
				ExtraContent json.RawMessage `json:"extra_content"`
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage Usage         `json:"usage"`
	Error json.RawMessage `json:"error"`
}

func decodeProviderError(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) == nil {
		if s, ok := m["message"].(string); ok && s != "" {
			return s
		}
		if s, ok := m["error"].(string); ok && s != "" {
			return s
		}
	}
	s := strings.TrimSpace(string(raw))
	if len(s) > 400 {
		s = s[:400]
	}
	return s
}

func (c *Client) Chat(ctx context.Context, messages []Message, tools []Tool, onDelta func(string)) (Message, Usage, error) {
	var usage Usage
	var lastErr error
	// Once text has been shown, a retry would repeat it.
	streamed := false
	track := func(delta string) {
		streamed = true
		if onDelta != nil {
			onDelta(delta)
		}
	}
	defer c.status("")
	var offlineSince time.Time
	for attempt := 0; attempt < chatAttempts; attempt++ {
		if netx.Offline(lastErr) {
			// Mobile and weak Wi-Fi connections often come back within minutes.
			c.status("No internet connection. Waiting for it to come back…")
			if netx.Wait(ctx, offlineRetry) != nil {
				return Message{}, usage, explainNetError(lastErr)
			}
		} else if attempt == 0 {
			c.status("Waiting for the AI to reply…")
		} else {
			c.status(fmt.Sprintf("%s Retrying (try %d of %d)…", retryReason(lastErr), attempt+1, chatAttempts))
			if netx.Wait(ctx, retryDelay(lastErr, attempt)) != nil {
				return Message{}, usage, explainNetError(lastErr)
			}
		}
		start := time.Now()
		applog.Info("ai", "request", "model", c.Config.Model, "messages", len(messages), "tools", len(tools), "try", attempt+1)
		msg, u, err := c.chatOnce(ctx, messages, tools, track)
		usage = u
		applog.Result("ai", "reply", err, "took", time.Since(start), "tokens", u.TotalTokens, "tool_calls", len(msg.ToolCalls), "text", msg.Content)
		if err == nil {
			return msg, usage, nil
		}
		lastErr = err
		if netx.Offline(err) && ctx.Err() == nil && !streamed {
			if offlineSince.IsZero() {
				offlineSince = time.Now()
			}
			if time.Since(offlineSince) < offlineLimit {
				attempt-- // being offline is not a failed try
				continue
			}
			return Message{}, usage, fmt.Errorf("your internet connection did not come back within %d minutes. Your work is saved, so check the connection and try again: %w", int(offlineLimit.Minutes()), err)
		}
		offlineSince = time.Time{}
		var se *StatusError
		if errors.As(err, &se) && se.retryable() {
			continue
		}
		if ctx.Err() == nil && !streamed && isTransientNetError(err) {
			continue
		}
		return Message{}, usage, explainNetError(err)
	}
	return Message{}, usage, explainNetError(lastErr)
}

// preparingText names the action the AI is writing. Only the first piece of an
// action carries its name, so later ones keep the text that is showing.
func preparingText(tool, showing string) string {
	switch tool {
	case "":
		if strings.HasPrefix(showing, "The AI is preparing") {
			return showing
		}
	case "propose_plan":
		return "The AI is preparing your plan…"
	case "write_file":
		return "The AI is preparing a file…"
	case "edit_file":
		return "The AI is preparing an edit…"
	case "search_catalog":
		return "The AI is preparing a plugin search…"
	case "ask_user":
		return "The AI is preparing a question…"
	}
	return "The AI is preparing the next step…"
}

func retryReason(err error) string {
	var se *StatusError
	if errors.As(err, &se) {
		if se.Code == http.StatusTooManyRequests {
			return "The provider's rate limit was reached."
		}
		return fmt.Sprintf("The provider had a problem (HTTP %d).", se.Code)
	}
	return "The connection dropped."
}

func (c *Client) chatOnce(ctx context.Context, messages []Message, tools []Tool, onDelta func(string)) (Message, Usage, error) {
	var usage Usage
	if err := c.Validate(); err != nil {
		return Message{}, usage, err
	}
	reqBody := chatRequest{
		Model:    c.Config.Model,
		Messages: messages,
		Tools:    tools,
		Stream:   true,
	}
	body, err := json.Marshal(reqBody)
	if err != nil {
		return Message{}, usage, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, chatURL(c.Config.BaseURL), bytes.NewReader(body))
	if err != nil {
		return Message{}, usage, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream, application/json")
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
		return Message{}, usage, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return Message{}, usage, newStatusError(resp, data)
	}
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if !strings.Contains(ct, "text/event-stream") {
		data, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
		if err != nil {
			return Message{}, usage, err
		}
		var out chatResponse
		if err := json.Unmarshal(data, &out); err != nil {
			return Message{}, usage, fmt.Errorf("decode AI response: %w", err)
		}
		if msg := decodeProviderError(out.Error); msg != "" {
			return Message{}, out.Usage, errors.New(msg)
		}
		if len(out.Choices) == 0 {
			return Message{}, out.Usage, errors.New("AI provider returned no choices")
		}
		msg := out.Choices[0].Message
		for i := range msg.ToolCalls {
			if msg.ToolCalls[i].Type == "" {
				msg.ToolCalls[i].Type = "function"
			}
			if msg.ToolCalls[i].ID == "" {
				msg.ToolCalls[i].ID = fmt.Sprintf("call_%d_%d", time.Now().UnixNano(), i)
			}
		}
		if onDelta != nil && msg.Content != "" {
			onDelta(msg.Content)
		}
		return msg, out.Usage, nil
	}
	// Parse SSE stream.
	br := bufio.NewReaderSize(resp.Body, 64*1024)
	var content strings.Builder
	type tcAcc struct {
		id, name string
		args     strings.Builder
		extra    json.RawMessage
	}
	var calls []*tcAcc
	current := map[int]*tcAcc{} // the call each stream index is filling
	stage := ""
	setStage := func(text string) {
		if text != stage {
			stage = text
			c.status(text)
		}
	}
	for {
		line, rerr := br.ReadString('\n')
		if len(line) > 0 {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "data:") {
				payload := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
				if payload == "[DONE]" {
					break
				}
				if payload != "" {
					var ch streamChunk
					if err := json.Unmarshal([]byte(payload), &ch); err != nil {
						return Message{}, usage, fmt.Errorf("decode AI stream chunk: %w", err)
					}
					if msg := decodeProviderError(ch.Error); msg != "" {
						return Message{}, usage, errors.New(msg)
					}
					if ch.Usage.TotalTokens > 0 || ch.Usage.PromptTokens > 0 || ch.Usage.CompletionTokens > 0 {
						usage = ch.Usage
					}
					if len(ch.Choices) > 0 {
						d := ch.Choices[0].Delta
						switch {
						case len(d.ToolCalls) > 0:
							setStage(preparingText(d.ToolCalls[0].Function.Name, stage))
						case d.Content != "":
							setStage("The AI is writing…")
						case d.Reasoning != "" || d.ReasoningContent != "":
							setStage("The AI is thinking…")
						}
						if thought := cmp.Or(d.Reasoning, d.ReasoningContent); thought != "" && c.OnThinking != nil {
							c.OnThinking(thought)
						}
						if d.Content != "" {
							content.WriteString(d.Content)
							if onDelta != nil {
								onDelta(d.Content)
							}
						}
						for _, td := range d.ToolCalls {
							acc := current[td.Index]
							// Some providers give every parallel call index 0; a new id means a new call.
							if acc == nil || (td.ID != "" && acc.id != "" && td.ID != acc.id) {
								acc = &tcAcc{}
								current[td.Index] = acc
								calls = append(calls, acc)
							}
							if len(td.ExtraContent) > 0 && string(td.ExtraContent) != "null" {
								acc.extra = td.ExtraContent
							}
							if td.ID != "" {
								acc.id = td.ID
							}
							if td.Function.Name != "" {
								if acc.name == "" || len(td.Function.Name) > len(acc.name) {
									acc.name = td.Function.Name
								}
							}
							acc.args.WriteString(td.Function.Arguments)
						}
					}
				}
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				break
			}
			return Message{}, usage, rerr
		}
	}
	msg := Message{Role: "assistant", Content: content.String()}
	for idx, acc := range calls {
		id := acc.id
		if id == "" {
			id = fmt.Sprintf("call_%d_%d", time.Now().UnixNano(), idx)
		}
		msg.ToolCalls = append(msg.ToolCalls, ToolCall{
			ID:   id,
			Type: "function",
			Function: ToolCallFunction{
				Name:      acc.name,
				Arguments: acc.args.String(),
			},
			ExtraContent: acc.extra,
		})
	}
	return msg, usage, nil
}

func (c *Client) TestConnection(ctx context.Context) error {
	if err := c.Validate(); err != nil {
		return err
	}
	tctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	msg, _, err := c.Chat(tctx, []Message{{Role: "user", Content: "Reply with the single word OK."}}, nil, nil)
	if err != nil {
		return err
	}
	if strings.TrimSpace(msg.Content) == "" && len(msg.ToolCalls) == 0 {
		return errors.New("provider answered, but with an empty reply")
	}
	return nil
}
