package agent

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"dev.servebuilder.app/internal/backup"
	"dev.servebuilder.app/internal/generator"
	"dev.servebuilder.app/internal/history"
	"dev.servebuilder.app/internal/model"
	"dev.servebuilder.app/internal/server"
)

// TestWholeLoopSurvivesABadConnectionAndACrash runs a chat message all the way
// to a verified server. The internet drops before every AI reply, and the AI
// first breaks the config, so the server crashes and the AI has to repair it.
func TestWholeLoopSurvivesABadConnectionAndACrash(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script test")
	}
	defer func(old time.Duration) { offlineRetry = old }(offlineRetry)
	offlineRetry = time.Millisecond
	paperTS, sum := fakePaperAPI(t)
	defer paperTS.Close()
	call := func(name string, args map[string]any) scriptedReply {
		return scriptedReply{ToolCalls: []ToolCall{toolCall(name, name, args)}}
	}
	fakeAI := newOpenAIFake(t,
		// Chat
		call("submit_spec", map[string]any{"name": "Loop", "mc_version": "1.21.4", "loader": "paper", "max_players": 10, "memory_mb": 1024}),
		// Plan
		call("search_catalog", map[string]any{"query": "claims"}),
		call("propose_plan", map[string]any{"installs": []any{map[string]any{"source": "modrinth", "project_id": "p1", "reason": "Best match for land claims"}}}),
		// Build: a bad edit, declared finished
		call("edit_file", map[string]any{"path": "server.properties", "old_string": "difficulty=normal", "new_string": "difficulty=broken"}),
		call("finish_phase", map[string]any{"summary": "Configured."}),
		// Repair after the crash
		call("read_file", map[string]any{"path": "server.properties"}),
		call("edit_file", map[string]any{"path": "server.properties", "old_string": "difficulty=broken", "new_string": "difficulty=hard"}),
		call("finish_phase", map[string]any{"summary": "Fixed the difficulty."}),
	)
	defer fakeAI.Close()
	store, id := newTestStore(t)
	rt, srv := dummyRT(t, paperTS)
	java := `#!/bin/sh
echo start >> starts.txt
if grep -q difficulty=broken server.properties; then
  echo "[12:00:00 ERROR]: Failed to start the server: unknown difficulty broken"
  exit 1
fi
mkdir -p world && echo ok > world/level.dat
echo '[12:00:00 INFO]: Done (1.0s)! For help, type "help"'
read command
`
	if err := os.WriteFile(filepath.Join(rt.Root, "jdk", "21", "bin", "java"), []byte(java), 0o755); err != nil {
		t.Fatal(err)
	}
	client := NewClient(Config{BaseURL: fakeAI.ts.URL, Model: "fake-model", APIKey: "test-ai-key"})
	client.HTTP = &http.Client{Transport: &everyOtherDrop{next: http.DefaultTransport}}
	runner := NewRunner(client, store, fakeCatalog(t), srv, rt, generator.NewBuilder(rt, t.TempDir()))
	runner.CheckTimeout = 10 * time.Second
	var log stepLog
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	brief, err := runner.Brief(ctx, id, []model.ChatMessage{{Role: "user", Content: "small smp for 10 with claims"}}, log.emit, nil)
	if err != nil || !brief.Complete {
		t.Fatalf("chat: %+v %v", brief, err)
	}
	plan, err := runner.Plan(ctx, id, brief.Spec, "small smp", nil, log.emit, nil)
	if err != nil || len(plan.Installs) == 0 {
		t.Fatalf("plan: %+v %v", plan, err)
	}
	// The catalog's example file does not exist, so serve one from here.
	plan.Installs[0].DownloadURL, plan.Installs[0].SHA256, plan.Installs[0].SHA512 = paperTS.URL+"/paper.jar", sum, ""
	if err := server.AcceptEula(store, id); err != nil {
		t.Fatal(err)
	}
	if err := runner.Build(ctx, id, plan, log.emit, nil); err != nil {
		t.Fatalf("build: %v", err)
	}

	ws := store.WorkspaceDir(id)
	if props, _ := os.ReadFile(filepath.Join(ws, "server.properties")); !strings.Contains(string(props), "difficulty=hard") {
		t.Errorf("the repair is missing: %s", props)
	}
	if jars, _ := filepath.Glob(filepath.Join(ws, "plugins", "*.jar")); len(jars) != len(plan.Installs) {
		t.Errorf("plugins = %v", jars)
	}
	if meta, _ := store.LoadMeta(id); meta.Phase != model.PhaseReady {
		t.Errorf("phase = %q", meta.Phase)
	}
	if starts, _ := os.ReadFile(filepath.Join(ws, "starts.txt")); strings.Count(string(starts), "start") != 3 {
		t.Errorf("want a first, a crashing and a repaired start, got %q", starts)
	}
	// Both the broken and the repaired version are in the history.
	entries, err := history.For(store, id).List()
	if err != nil || len(entries) != 2 {
		t.Fatalf("history = %+v %v", entries, err)
	}
	if e := entries[0]; e.Title != "Configured." || e.Check != history.Broken {
		t.Errorf("first version = %+v", e)
	}
	if e := entries[1]; e.Title != "Fixed the difficulty." || e.Check != history.Works || e.Phase != model.PhaseReady {
		t.Errorf("second version = %+v", e)
	}
	if fakeAI.next != 8 {
		t.Errorf("the AI was asked %d times, want 8", fakeAI.next)
	}
	var stages []string
	for i := range log.order {
		if st := log.at(i); st.Parent == 0 {
			stages = append(stages, st.Title)
			if st.State != StepDone {
				t.Errorf("stage left open: %+v", st)
			}
		}
	}
	if got := strings.Join(stages, " | "); !strings.Contains(got, "Final check | Fix startup problems") {
		t.Errorf("stages = %s", got)
	}

	// Building the same plan again skips the slow first start.
	fakeAI.mu.Lock()
	fakeAI.replies = append(fakeAI.replies, call("finish_phase", map[string]any{"summary": "Nothing to do."}))
	fakeAI.mu.Unlock()
	if err := runner.Build(ctx, id, plan, log.emit, nil); err != nil {
		t.Fatalf("second build: %v", err)
	}
	if starts, _ := os.ReadFile(filepath.Join(ws, "starts.txt")); strings.Count(string(starts), "start") != 4 {
		t.Errorf("the first start was repeated: %q", starts)
	}

	if made, err := backup.For(store, id).List(); err != nil || len(made) != 1 || made[0].Reason != backup.BeforeChanges {
		t.Errorf("the world was not backed up before the second build: %+v %v", made, err)
	}

	// A later change breaks the server. The repair is told what changed since it
	// last worked, and puts that one file back.
	fakeAI.mu.Lock()
	first := len(fakeAI.reqs)
	fakeAI.replies = append(fakeAI.replies,
		call("edit_file", map[string]any{"path": "server.properties", "old_string": "difficulty=hard", "new_string": "difficulty=broken"}),
		call("finish_phase", map[string]any{"summary": "Made it harder."}),
		call("view_history", map[string]any{}),
		call("compare_version", map[string]any{"version": 2}),
		call("restore_file", map[string]any{"version": 2, "path": "server.properties"}),
		call("finish_phase", map[string]any{"summary": "Put the old settings back."}),
	)
	fakeAI.mu.Unlock()
	if err := runner.Build(ctx, id, plan, log.emit, nil); err != nil {
		t.Fatalf("third build: %v", err)
	}
	if props, _ := os.ReadFile(filepath.Join(ws, "server.properties")); !strings.Contains(string(props), "difficulty=hard") {
		t.Errorf("the old settings are not back: %s", props)
	}
	fakeAI.mu.Lock()
	var asked string
	for _, req := range fakeAI.reqs[first:] {
		for _, m := range req.Messages {
			asked += fmt.Sprintln(m.Content)
		}
	}
	fakeAI.mu.Unlock()
	for _, want := range []string{"Version 2 of this server did start", "- difficulty=hard", "+ difficulty=broken", "Made it harder. [did not start]"} {
		if !strings.Contains(asked, want) {
			t.Errorf("the AI was not told %q", want)
		}
	}
}

// everyOtherDrop loses the connection before every request that goes through.
type everyOtherDrop struct {
	next http.RoundTripper
	n    int
}

func (d *everyOtherDrop) RoundTrip(r *http.Request) (*http.Response, error) {
	if d.n++; d.n%2 == 1 {
		return (&dropDNS{drops: 1}).RoundTrip(r)
	}
	return d.next.RoundTrip(r)
}
