package appui

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"dev.servebuilder.app/internal/agent"
	"dev.servebuilder.app/internal/hosting"
	"github.com/egoist/mygo/ui"
)

func TestLiveStepsShowStagesActionsAndProgress(t *testing.T) {
	hold := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			<-hold
		}
		http.Error(w, "no", http.StatusBadRequest)
	}))
	defer ts.Close()
	a := NewApp(t.TempDir(), t.TempDir(), hosting.NewMemorySecrets())
	_ = a.saveSettings(Settings{AIBaseURL: ts.URL, AIModel: "m"})
	a.updateAIStatus()
	meta, _ := a.Store.CreateProject("Test")
	a.router.Push("/server/" + meta.ID + "?prefill=hi")
	tt := ui.NewTester(a.View, 1200, 1400)
	click(t, tt, "Send")
	waitText(t, tt, "Understanding your request")

	s := a.running[meta.ID]
	s.steps.Set([]*stepRow{})
	s.step.Set("building")
	stage := func(id int, title string, state agent.StepState, detail string, frac float64) {
		s.onStep(agent.Step{ID: id, Title: title, State: state, Detail: detail, Frac: frac})
	}
	stage(1, "Install Paper", agent.StepDone, "", -1)
	stage(2, "AI sets up the server", agent.StepRunning, "", -1)
	stage(3, "Final check", agent.StepPending, "", -1)
	stage(4, "Fix problems", agent.StepPending, "", -1)
	for i := range 10 {
		s.onStep(agent.Step{ID: 10 + i, Parent: 2, Title: "Action " + string(rune('A'+i)), State: agent.StepDone})
	}
	s.onStep(agent.Step{ID: 30, Parent: 1, Title: "Hidden action", State: agent.StepDone})
	waitText(t, tt, "Step 2 of 4")
	text := strings.Join(tt.Texts(), "\n")
	order := -1
	for _, want := range []string{"Install Paper", "1 action", "AI sets up the server", "Action C", "Action J", "Final check"} {
		i := strings.Index(text, want)
		if i <= order {
			t.Errorf("%q is missing or out of order in:\n%s", want, text)
		}
		order = i
	}
	for _, gone := range []string{"Hidden action", "Action B"} {
		if strings.Contains(text, gone) {
			t.Errorf("%q should be folded away", gone)
		}
	}

	// The newest action moves: its line updates and the total bar counts it.
	stage(2, "AI sets up the server", agent.StepRunning, "x.jar: 5 of 10 MB", 0.5)
	waitText(t, tt, "x.jar: 5 of 10 MB")
	if frac, _, _ := s.runProgress(); frac != 0.375 {
		t.Errorf("progress = %v, want 0.375", frac)
	}

	s.onThinking("The user wants a small server with land claims")
	waitText(t, tt, "land claims")
	s.onAIStatus("The AI is writing…")
	waitText(t, tt, "The AI is writing…")
	if strings.Contains(strings.Join(tt.Texts(), "\n"), "land claims") {
		t.Error("old thinking stays on screen")
	}
	close(hold)
	waitText(t, tt, "AI request failed")
	if a.running[meta.ID] != nil {
		t.Error("run did not end")
	}
}

func TestLastWords(t *testing.T) {
	if got := lastWords("one  two\nthree", 50); got != "one two three" {
		t.Errorf("%q", got)
	}
	if got := lastWords("one two three", 8); got != "…three" {
		t.Errorf("%q", got)
	}
}

func TestClosingTheAppEndsRuns(t *testing.T) {
	gone := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		<-r.Context().Done() // the app hung up
		close(gone)
	}))
	defer ts.Close()
	a := NewApp(t.TempDir(), t.TempDir(), hosting.NewMemorySecrets())
	_ = a.saveSettings(Settings{AIBaseURL: ts.URL, AIModel: "m"})
	a.updateAIStatus()
	meta, _ := a.Store.CreateProject("Test")
	a.router.Push("/server/" + meta.ID + "?prefill=hi")
	tt := ui.NewTester(a.View, 1200, 900)
	click(t, tt, "Send")
	waitText(t, tt, "Waiting for the AI to reply…")
	time.Sleep(100 * time.Millisecond)
	start := time.Now()
	a.Shutdown()
	if time.Since(start) > 5*time.Second {
		t.Fatalf("closing took %v", time.Since(start))
	}
	select {
	case <-gone:
	case <-time.After(5 * time.Second):
		t.Fatal("the run went on after closing")
	}
}
