package appui

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"dev.servebuilder.app/internal/hosting"
	"github.com/egoist/mygo/ui"
)

func waitText(t *testing.T, tt *ui.Tester, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		tt.Advance(20 * time.Millisecond)
		if strings.Contains(strings.Join(tt.Texts(), "\n"), want) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("never saw %q, texts=%q", want, tt.Texts())
}

func TestChatShowsAIProgressAcrossNavigation(t *testing.T) {
	think, reply := make(chan struct{}), make(chan struct{})
	content := "Which version would you like?"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		<-think
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"reasoning\":\"hmm\"}}]}\n\n")
		w.(http.Flusher).Flush()
		<-reply
		fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\ndata: [DONE]\n\n", content)
	}))
	defer ts.Close()
	a := NewApp(t.TempDir(), t.TempDir(), hosting.NewMemorySecrets())
	if err := a.saveSettings(Settings{AIBaseURL: ts.URL, AIModel: "m"}); err != nil {
		t.Fatal(err)
	}
	a.updateAIStatus()
	meta, err := a.Store.CreateProject("Test")
	if err != nil {
		t.Fatal(err)
	}
	path := "/server/" + meta.ID + "?prefill=small+smp"
	a.router.Push(path)
	tt := ui.NewTester(a.View, 1200, 900)
	if err := tt.Click("Send"); err != nil {
		t.Fatal(err)
	}
	waitText(t, tt, "Waiting for the AI to reply…")
	close(think)
	waitText(t, tt, "The AI is thinking…")

	a.router.Push("/settings")
	waitText(t, tt, "Configured")
	a.router.Push(path)
	waitText(t, tt, "The AI is thinking…")

	close(reply)
	waitText(t, tt, content)
	tt.Advance(100 * time.Millisecond)
	for _, gone := range []string{"The AI is", "Working…", "Waiting for the AI"} {
		if strings.Contains(strings.Join(tt.Texts(), "\n"), gone) {
			t.Errorf("status %q still shown after the reply", gone)
		}
	}
	if len(a.running) != 0 {
		t.Error("run still registered after the reply")
	}

	content = ""
	if msg := emptyReplyMessage(content); msg == "" {
		t.Error("an empty reply must be reported")
	}
}
