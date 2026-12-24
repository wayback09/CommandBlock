package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"dev.servebuilder.app/internal/model"
	"dev.servebuilder.app/internal/workspace"
)

func TestGeminiStyleToolCalls(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, `data: {"choices":[{"delta":{"tool_calls":[{"id":"a","function":{"name":"one","arguments":"{\"x\":1}"},"extra_content":{"google":{"thought_signature":"sig"}}}]}}]}`+"\n\n")
		io.WriteString(w, `data: {"choices":[{"delta":{"tool_calls":[{"id":"b","function":{"name":"two","arguments":"{}"}}]}}]}`+"\n\ndata: [DONE]\n\n")
	}))
	defer ts.Close()
	msg, _, err := NewClient(Config{BaseURL: ts.URL, Model: "m"}).Chat(context.Background(), []Message{{Role: "user", Content: "hi"}}, nil, nil)
	if err != nil || len(msg.ToolCalls) != 2 || msg.ToolCalls[0].Function.Arguments != `{"x":1}` || msg.ToolCalls[1].Function.Name != "two" {
		t.Fatalf("msg=%+v err=%v", msg, err)
	}
	b, _ := json.Marshal(msg)
	if !strings.Contains(string(b), `"extra_content":{"google":{"thought_signature":"sig"}}`) || strings.Count(string(b), "extra_content") != 1 {
		t.Fatalf("signature not sent back: %s", b)
	}
}

func TestRateLimits(t *testing.T) {
	calls, body, after := 0, `{"error":{"message":"slow down"}}`, "0.2"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 || after == "" {
			if after != "" {
				w.Header().Set("Retry-After", after)
			}
			http.Error(w, body, 429)
			return
		}
		io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"OK"}}]}`)
	}))
	defer ts.Close()
	c := NewClient(Config{BaseURL: ts.URL, Model: "m"})
	start := time.Now()
	if err := c.TestConnection(context.Background()); err != nil || calls != 2 || time.Since(start) < 200*time.Millisecond {
		t.Fatalf("err=%v calls=%d after %v", err, calls, time.Since(start))
	}
	calls, after, body = 0, "", `{"error":{"message":"Rate limit exceeded: free-models-per-day"}}`
	err := c.TestConnection(context.Background())
	if err == nil || calls != 1 || !strings.Contains(FriendlyError(err), "quota") {
		t.Fatalf("daily limit: err=%v calls=%d", err, calls)
	}
}

func TestFriendlyErrorReadsProviderFormats(t *testing.T) {
	for body, want := range map[string]string{
		`[{"error":{"code":400,"message":"API key not valid"}}]`:                                "API key not valid",
		`{"error":{"message":"Provider returned error","metadata":{"raw":"upstream is full"}}}`: "upstream is full",
		`{"message":"Unauthorized"}`:                                                            "Unauthorized",
	} {
		got := FriendlyError(&StatusError{Code: 401, Body: body})
		if !strings.Contains(got, want) || strings.Contains(got, "{") {
			t.Errorf("FriendlyError(%s) = %q", body, got)
		}
	}
}

func TestOmittedOnlineModeStaysOn(t *testing.T) {
	store := workspace.NewStore(t.TempDir())
	meta, _ := store.CreateProject("S")
	s := &session{r: &Runner{Store: store}, projectID: meta.ID}
	if _, err := s.toolSubmitSpec(`{"mc_version":"1.21.11","loader":"paper"}`); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.LoadSpec(meta.ID); !got.OnlineMode || !got.PvP {
		t.Fatalf("spec = %+v", got)
	}
	if _, err := s.toolSubmitSpec(`{"mc_version":"1.21.11","loader":"paper","online_mode":false}`); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.LoadSpec(meta.ID); got.OnlineMode || got.Loader != model.LoaderPaper {
		t.Fatalf("explicit choice ignored: %+v", got)
	}
}
