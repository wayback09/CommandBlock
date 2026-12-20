package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"dev.servebuilder.app/internal/catalog"
	"dev.servebuilder.app/internal/generator"
	"dev.servebuilder.app/internal/model"
	"dev.servebuilder.app/internal/server"
	"dev.servebuilder.app/internal/workspace"
)

type scriptedReply struct {
	Content   string
	ToolCalls []ToolCall
}

type openAIFake struct {
	t       *testing.T
	mu      sync.Mutex
	replies []scriptedReply
	reqs    []struct {
		Messages []Message
		Tools    []Tool
	}
	next int
	ts   *httptest.Server
}

func newOpenAIFake(t *testing.T, replies ...scriptedReply) *openAIFake {
	f := &openAIFake{t: t, replies: replies}
	f.ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-ai-key" {
			http.Error(w, `{"error":{"message":"bad key"}}`, 401)
			return
		}
		var req struct {
			Model    string    `json:"model"`
			Messages []Message `json:"messages"`
			Tools    []Tool    `json:"tools"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		f.mu.Lock()
		idx := f.next
		f.next++
		f.reqs = append(f.reqs, struct {
			Messages []Message
			Tools    []Tool
		}{req.Messages, req.Tools})
		var reply scriptedReply
		if idx < len(f.replies) {
			reply = f.replies[idx]
		} else {
			reply = scriptedReply{Content: "unexpected extra model call"}
		}
		f.mu.Unlock()
		msg := Message{Role: "assistant", Content: reply.Content, ToolCalls: reply.ToolCalls}
		for i := range msg.ToolCalls {
			if msg.ToolCalls[i].Type == "" {
				msg.ToolCalls[i].Type = "function"
			}
			if msg.ToolCalls[i].ID == "" {
				msg.ToolCalls[i].ID = fmt.Sprintf("call_%d", i)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": msg, "finish_reason": "tool_calls"}},
			"usage":   map[string]any{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15},
		})
	}))
	return f
}

func (f *openAIFake) Close() { f.ts.Close() }

func toolCall(id, name string, args any) ToolCall {
	b, _ := json.Marshal(args)
	return ToolCall{ID: id, Type: "function", Function: ToolCallFunction{Name: name, Arguments: string(b)}}
}

func newTestStore(t *testing.T) (*workspace.Store, string) {
	t.Helper()
	store := workspace.NewStore(t.TempDir())
	meta, err := store.CreateProject("Agent Test")
	if err != nil {
		t.Fatal(err)
	}
	return store, meta.ID
}

func TestBriefAsksAndSubmitsSpec(t *testing.T) {
	fakeAI := newOpenAIFake(t,
		scriptedReply{ToolCalls: []ToolCall{toolCall("q", "ask_user", map[string]any{
			"questions": []any{map[string]any{
				"id": "version", "prompt": "Which Minecraft version?", "options": []string{"Latest (1.21.4)", "1.21.1"}, "allow_text": true,
			}},
		})}},
		scriptedReply{ToolCalls: []ToolCall{toolCall("s", "submit_spec", map[string]any{
			"name": "Friends Server", "mc_version": "1.21.4", "loader": "paper", "max_players": 10, "memory_mb": 4096,
			"difficulty": "normal", "gamemode": "survival", "pvp": true, "online_mode": true,
			"features": []string{"land claims", "land claims", ""}, "notes": "Friendly survival for 10 friends",
			"host_intent": "unknown",
		})}},
	)
	defer fakeAI.Close()
	store, id := newTestStore(t)
	client := NewClient(Config{BaseURL: fakeAI.ts.URL, Model: "fake-model", APIKey: "test-ai-key"})
	runner := NewRunner(client, store, nil, nil, nil, nil)
	asked := 0
	ask := func(ctx context.Context, qs []model.Question) ([]model.Answer, error) {
		asked++
		if len(qs) != 1 || qs[0].ID != "version" || len(qs[0].Options) != 2 {
			t.Fatalf("questions = %+v", qs)
		}
		return []model.Answer{{ID: "version", Value: "Latest (1.21.4)"}}, nil
	}
	var events []Event
	emit := func(ev Event) { events = append(events, ev) }
	history := []model.ChatMessage{{Role: "user", Content: "I want a 1.21.4 Paper server for 10 friends with land claims"}}
	res, err := runner.Brief(context.Background(), id, history, emit, ask)
	if err != nil {
		t.Fatalf("Brief: %v", err)
	}
	if !res.Complete || asked != 1 {
		t.Fatalf("result=%+v asked=%d", res, asked)
	}
	spec, err := store.LoadSpec(id)
	if err != nil {
		t.Fatal(err)
	}
	if spec.Name != "Friends Server" || spec.Loader != model.LoaderPaper || spec.MCVersion != "1.21.4" || spec.MaxPlayers != 10 || spec.MemoryMB != 4096 || !spec.PvP || !spec.OnlineMode {
		t.Fatalf("saved spec = %+v", spec)
	}
	if len(spec.Features) != 1 || spec.Features[0] != "land claims" {
		t.Fatalf("deduped features = %v", spec.Features)
	}
	meta, _ := store.LoadMeta(id)
	if meta.Loader != model.LoaderPaper || meta.MCVersion != "1.21.4" || meta.Name != "Friends Server" {
		t.Fatalf("meta = %+v", meta)
	}
	acts, _ := store.ActivityLog(id)
	if len(acts) == 0 {
		t.Fatal("no activity recorded")
	}
	if len(events) == 0 {
		t.Fatal("no events emitted")
	}
	if len(fakeAI.reqs) != 2 {
		t.Fatalf("model calls = %d, want 2", len(fakeAI.reqs))
	}
	// The second model request must include the ask_user result.
	second := fakeAI.reqs[1].Messages
	foundTool := false
	for _, m := range second {
		if m.Role == "tool" && strings.Contains(m.Content, "Latest (1.21.4)") {
			foundTool = true
		}
	}
	if !foundTool {
		t.Fatalf("tool answer not passed back to model: %+v", second)
	}
	// Tool schema must have been supplied.
	if len(fakeAI.reqs[0].Tools) < 2 {
		t.Errorf("brief tools = %d", len(fakeAI.reqs[0].Tools))
	}
}

func TestBriefClarifyingReplyAndValidationRetry(t *testing.T) {
	fakeAI := newOpenAIFake(t,
		scriptedReply{Content: "Which Minecraft version do you want to play on?"},
		scriptedReply{ToolCalls: []ToolCall{toolCall("bad", "submit_spec", map[string]any{
			"mc_version": "", "loader": "paper",
		})}},
		scriptedReply{ToolCalls: []ToolCall{toolCall("good", "submit_spec", map[string]any{
			"name": "Retry Server", "mc_version": "1.20.4", "loader": "paper",
		})}},
	)
	defer fakeAI.Close()
	store, id := newTestStore(t)
	client := NewClient(Config{BaseURL: fakeAI.ts.URL, Model: "fake-model", APIKey: "test-ai-key"})
	runner := NewRunner(client, store, nil, nil, nil, nil)
	history := []model.ChatMessage{{Role: "user", Content: "help me make a server"}}
	res, err := runner.Brief(context.Background(), id, history, nil, nil)
	if err != nil {
		t.Fatalf("Brief clarifying: %v", err)
	}
	if res.Complete || !strings.Contains(res.Reply, "Minecraft version") {
		t.Fatalf("clarifying result = %+v", res)
	}
	history = append(history, model.ChatMessage{Role: "assistant", Content: res.Reply}, model.ChatMessage{Role: "user", Content: "1.20.4 with plugins please"})
	res, err = runner.Brief(context.Background(), id, history, nil, nil)
	if err != nil {
		t.Fatalf("Brief retry: %v", err)
	}
	if !res.Complete || res.Spec.MCVersion != "1.20.4" || res.Spec.Name != "Retry Server" {
		t.Fatalf("retry result = %+v", res)
	}
	// The invalid submit_spec call must have returned an error to the model.
	third := fakeAI.reqs[2].Messages
	foundErr := false
	for _, m := range third {
		if m.Role == "tool" && strings.Contains(m.Content, "mc_version is required") {
			foundErr = true
		}
	}
	if !foundErr {
		t.Fatalf("validation error not fed back: %+v", third)
	}
}

func fakePaperAPI(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	jar := []byte("fake-paper-jar")
	sum := sha256.Sum256(jar)
	sumHex := hex.EncodeToString(sum[:])
	mux := http.NewServeMux()
	mux.HandleFunc("/projects/paper", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"versions": []string{"1.21.4", "1.21.1"}})
	})
	mux.HandleFunc("/projects/paper/versions/1.21.4", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"builds": []int{42}})
	})
	mux.HandleFunc("/projects/paper/versions/1.21.4/builds/42", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"downloads": map[string]any{
			"application": map[string]any{"name": "paper.jar", "sha256": sumHex},
		}})
	})
	mux.HandleFunc("/projects/paper/versions/1.21.4/builds/42/downloads/paper.jar", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(jar)
	})
	return httptest.NewServer(mux), sumHex
}

func fakeCatalog(t *testing.T) *catalog.Service {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/v2/search", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"hits": []map[string]any{{
			"project_id": "p1", "project_type": "plugin", "slug": "claims", "author": "Ada", "title": "Claims",
			"description": "Land claims plugin", "categories": []string{"paper"}, "versions": []string{"1.21.4"},
			"downloads": 5000, "follows": 120, "date_modified": "2025-05-01T00:00:00Z", "license": "MIT", "server_side": "required",
		}}})
	})
	mux.HandleFunc("/v2/project/p1/version", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{{
			"id": "v1", "project_id": "p1", "name": "Claims 1.2", "version_number": "1.2", "version_type": "release",
			"loaders": []string{"paper"}, "game_versions": []string{"1.21.4"}, "date_published": "2025-05-01T00:00:00Z",
			"files": []map[string]any{{"url": "https://cdn.test/claims.jar", "filename": "claims-1.2.jar", "primary": true, "size": 100, "hashes": map[string]string{"sha512": "sha512-claims"}}},
		}})
	})
	mux.HandleFunc("/api/v1/projects", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"result": []any{}})
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	svc := catalog.NewService(nil)
	svc.Modrinth = catalog.NewModrinth(ts.Client())
	svc.Modrinth.BaseURL = ts.URL + "/v2"
	svc.Hangar = catalog.NewHangar(ts.Client())
	svc.Hangar.BaseURL = ts.URL + "/api/v1"
	return svc
}

func dummyRT(t *testing.T, jarAPI *httptest.Server) (*server.Runtime, *server.Manager) {
	t.Helper()
	root := t.TempDir()
	bin := filepath.Join(root, "jdk", "21", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "java"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	rt := server.NewRuntime(root, jarAPI.Client())
	rt.GOOS = "linux"
	mgr := server.NewManager(rt, jarAPI.Client())
	mgr.PaperAPI = jarAPI.URL
	return rt, mgr
}

func TestPlanSearchesWeighsAndProposes(t *testing.T) {
	paperTS, _ := fakePaperAPI(t)
	defer paperTS.Close()
	fakeAI := newOpenAIFake(t,
		scriptedReply{ToolCalls: []ToolCall{toolCall("s1", "search_catalog", map[string]any{"query": "claims", "limit": 5})}},
		scriptedReply{ToolCalls: []ToolCall{toolCall("p1", "propose_plan", map[string]any{
			"installs": []any{map[string]any{
				"source": "modrinth", "project_id": "p1", "reason": "Best match for land claims with strong downloads and recent updates",
			}},
			"generated": []any{map[string]any{
				"slug": "custom-kit", "name": "Custom Kit", "platform": "paper",
				"spec": "Give staff a /kit command with configurable items.", "reason": "No catalog plugin fit the requested kit tool",
			}},
			"config_intents": []any{map[string]any{
				"file": "plugins/Claims/config.yml", "change": "Set max claims per player to 3",
			}},
			"alternatives": []any{map[string]any{"name": "OtherClaims", "reason": "Older and not updated for 1.21.4"}},
			"notes":         []string{"Lean plan with one plugin and one small generated helper"},
		})}},
	)
	defer fakeAI.Close()
	store, id := newTestStore(t)
	rt, srv := dummyRT(t, paperTS)
	gen := generator.NewBuilder(rt, t.TempDir())
	cat := fakeCatalog(t)
	client := NewClient(Config{BaseURL: fakeAI.ts.URL, Model: "fake-model", APIKey: "test-ai-key"})
	runner := NewRunner(client, store, cat, srv, rt, gen)
	spec := model.ServerSpec{Name: "Claims Server", MCVersion: "1.21.4", Loader: model.LoaderPaper, MaxPlayers: 10, MemoryMB: 2048, Notes: "land claims economy server"}
	spec.ApplyDefaults()
	var events []Event
	plan, err := runner.Plan(context.Background(), id, spec, "Add land claims", nil, func(ev Event) { events = append(events, ev) }, nil)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(plan.Installs) != 1 || len(plan.Generated) != 1 || len(plan.ConfigIntents) != 1 {
		t.Fatalf("plan = %+v", plan)
	}
	it := plan.Installs[0]
	if it.Name != "Claims 1.2" || it.Version != "1.2" || it.Source != model.SourceModrinth || it.ProjectID != "p1" || it.Target != "plugins" || it.DownloadURL == "" || it.SHA512 != "sha512-claims" || it.Reason == "" {
		t.Fatalf("install item = %+v", it)
	}
	genItem := plan.Generated[0]
	if genItem.Slug != "custom-kit" || genItem.Platform != model.LoaderPaper || genItem.Target != "plugins" || genItem.Spec == "" {
		t.Fatalf("generated item = %+v", genItem)
	}
	if plan.ServerSoftware.MCVersion != "1.21.4" || plan.ServerSoftware.Build != "42" || plan.ServerSoftware.JavaMajor != 21 {
		t.Fatalf("server software = %+v", plan.ServerSoftware)
	}
	if plan.Revision != 1 || plan.ID == "" || len(plan.Alternatives) != 1 || len(plan.Notes) == 0 {
		t.Fatalf("plan metadata = %+v", plan)
	}
	saved, err := store.LoadPlan(id)
	if err != nil || saved == nil || saved.Revision != 1 {
		t.Fatalf("saved plan = %+v err=%v", saved, err)
	}
	meta, _ := store.LoadMeta(id)
	if meta.Phase != model.PhasePlanned {
		t.Fatalf("meta phase = %q", meta.Phase)
	}
	gotPlanEvent := false
	for _, ev := range events {
		if ev.Kind == "plan" && ev.Plan != nil {
			gotPlanEvent = true
		}
	}
	if !gotPlanEvent {
		t.Fatalf("no plan event emitted: %+v", events)
	}
	// Check search catalog tool result was fed back to the model.
	second := fakeAI.reqs[1].Messages
	searchResult := ""
	for _, m := range second {
		if m.Role == "tool" && m.Name == "search_catalog" {
			searchResult = m.Content
		}
	}
	if !strings.Contains(searchResult, "p1") || !strings.Contains(searchResult, "Claims") || !strings.Contains(searchResult, "downloads") {
		t.Fatalf("search result = %q", searchResult)
	}
	if !strings.Contains(searchResult, "claims") {
		t.Fatalf("search result missing slug: %q", searchResult)
	}

	// Re-plan with the existing plan and generation disabled: keeping the generated
	// item must be rejected with an Error tool result, not panic.
	fakeAI2 := newOpenAIFake(t,
		scriptedReply{ToolCalls: []ToolCall{toolCall("s1", "search_catalog", map[string]any{"query": "claims"})}},
		scriptedReply{ToolCalls: []ToolCall{toolCall("p1", "propose_plan", map[string]any{
			"generated": []any{map[string]any{"slug": "g", "name": "G", "platform": "paper", "spec": "x", "reason": "y"}},
		})}},
		scriptedReply{ToolCalls: []ToolCall{toolCall("p2", "propose_plan", map[string]any{
			"installs": []any{map[string]any{"source": "modrinth", "project_id": "p1", "reason": "Kept existing claims plugin"}},
		})}},
	)
	defer fakeAI2.Close()
	client2 := NewClient(Config{BaseURL: fakeAI2.ts.URL, Model: "fake-model", APIKey: "test-ai-key"})
	runner2 := NewRunner(client2, store, cat, srv, rt, gen)
	runner2.AllowGenerated = false
	plan2, err := runner2.Plan(context.Background(), id, spec, "remove the custom kit", plan, nil, nil)
	if err != nil {
		t.Fatalf("re-plan: %v", err)
	}
	if plan2.Revision != 2 || len(plan2.Generated) != 0 || len(plan2.Installs) != 1 {
		t.Fatalf("revised plan = %+v", plan2)
	}
	// The generation-disabled error must have been returned to the model.
	third := fakeAI2.reqs[2].Messages
	foundDisabled := false
	for _, m := range third {
		if m.Role == "tool" && strings.Contains(m.Content, "disabled") {
			foundDisabled = true
		}
	}
	if !foundDisabled {
		t.Fatalf("generation-disabled error not fed back: %+v", third)
	}
}

func TestBuildConfiguresSandboxedWorkspace(t *testing.T) {
	paperTS, _ := fakePaperAPI(t)
	defer paperTS.Close()
	fakeAI := newOpenAIFake(t,
		scriptedReply{ToolCalls: []ToolCall{toolCall("e1", "write_file", map[string]any{"path": "eula.txt", "content": "eula=true\n"})}},
		scriptedReply{ToolCalls: []ToolCall{toolCall("e2", "write_file", map[string]any{"path": "../escape.txt", "content": "nope"})}},
		scriptedReply{ToolCalls: []ToolCall{toolCall("e3", "edit_file", map[string]any{
			"path": "server.properties", "old_string": "difficulty=normal", "new_string": "difficulty=hard",
		})}},
		scriptedReply{ToolCalls: []ToolCall{toolCall("d1", "list_dir", map[string]any{"path": "."})}},
		scriptedReply{ToolCalls: []ToolCall{toolCall("f1", "finish_phase", map[string]any{"summary": "Configured difficulty to hard and verified the sandbox."})}},
	)
	defer fakeAI.Close()
	store, id := newTestStore(t)
	rt, srv := dummyRT(t, paperTS)
	gen := generator.NewBuilder(rt, t.TempDir())
	cat := fakeCatalog(t)
	client := NewClient(Config{BaseURL: fakeAI.ts.URL, Model: "fake-model", APIKey: "test-ai-key"})
	runner := NewRunner(client, store, cat, srv, rt, gen)

	spec := model.ServerSpec{Name: "Build Server", MCVersion: "1.21.4", Loader: model.LoaderPaper, MaxPlayers: 10, MemoryMB: 512, Difficulty: "normal"}
	spec.ApplyDefaults()
	sw, err := srv.ResolveSoftware(context.Background(), model.LoaderPaper, "1.21.4", "")
	if err != nil {
		t.Fatalf("resolve software: %v", err)
	}
	plan := &model.Plan{
		ID: "build-server-plan-1", Revision: 1, Spec: spec, ServerSoftware: sw,
		Installs: []model.InstallItem{}, Generated: []model.GeneratedItem{},
		ConfigIntents: []model.ConfigIntent{{File: "server.properties", Change: "Set difficulty to hard"}},
		CreatedAt:     timeNowForTest(),
	}
	if err := store.SavePlan(id, plan); err != nil {
		t.Fatal(err)
	}
	// EULA is deliberately not accepted: no server script run happens during build.
	var events []Event
	if err := runner.Build(context.Background(), id, plan, func(ev Event) { events = append(events, ev) }, nil); err != nil {
		t.Fatalf("Build: %v", err)
	}
	p, _ := store.WorkspacePath(id, "server.properties")
	props, _ := os.ReadFile(p)
	if !strings.Contains(string(props), "difficulty=hard") {
		t.Fatalf("server.properties = %q", props)
	}
	if _, err := os.Stat(filepath.Join(store.WorkspaceDir(id), "eula.txt")); err == nil {
		t.Fatal("agent was allowed to write eula.txt")
	}
	if _, err := os.Stat(filepath.Join(store.ProjectDir(id), "escape.txt")); err == nil {
		t.Fatal("path escape succeeded")
	}
	sp, _ := store.WorkspacePath(id, "server.jar")
	if data, err := os.ReadFile(sp); err != nil || string(data) != "fake-paper-jar" {
		t.Fatalf("server.jar = %q err=%v", data, err)
	}
	saved, _ := store.LoadPlan(id)
	if saved == nil || saved.ApprovedAt == nil {
		t.Fatal("plan approval not recorded")
	}
	meta, _ := store.LoadMeta(id)
	if meta.Phase != model.PhaseReady {
		t.Fatalf("meta phase = %q", meta.Phase)
	}
	managed, _ := store.LoadManaged(id)
	if _, ok := managed["server.properties"]; !ok {
		t.Fatal("edited server.properties not managed")
	}
	if managed["server.properties"].Owner != "agent" {
		t.Fatalf("owner = %q", managed["server.properties"].Owner)
	}
	// The forbidden eula write and path escape must have returned errors to the model.
	seen := ""
	for _, req := range fakeAI.reqs {
		for _, m := range req.Messages {
			if m.Role == "tool" && (strings.Contains(m.Content, "cannot be edited") || strings.Contains(m.Content, "escapes")) {
				seen += m.Content + "\n"
			}
		}
	}
	if !strings.Contains(seen, "cannot be edited") || !strings.Contains(seen, "escapes the workspace") {
		t.Fatalf("sandbox errors not returned to model: %q", seen)
	}
	// The model saw the approved plan, spec, and finish summary was recorded.
	firstReq := fakeAI.reqs[0]
	if len(firstReq.Tools) < 8 || !strings.Contains(firstReq.Messages[0].Content, "Build Server") {
		t.Fatalf("build prompt/tools missing: %+v", firstReq)
	}
	acts, _ := store.ActivityLog(id)
	foundSummary := false
	for _, a := range acts {
		if strings.Contains(a.Message, "Configured difficulty to hard") {
			foundSummary = true
		}
	}
	if !foundSummary {
		t.Fatalf("finish summary not recorded in activity: %+v", acts)
	}
	_ = events
}

func timeNowForTest() time.Time { return time.Now().UTC() }

func TestClientSSEStreamingToolCalls(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Stream bool `json:"stream"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if !req.Stream {
			http.Error(w, "expected stream=true", 400)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fl := w.(http.Flusher)
		lines := []string{
			`{"choices":[{"delta":{"content":"Hello "}}]}`,
			`{"choices":[{"delta":{"content":"world"}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_42","type":"function","function":{"name":"search_catalog","arguments":"{\"query\":"}}]}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"claims\"}"}}]}}]}`,
			`{"choices":[{"delta":{},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":7,"completion_tokens":3,"total_tokens":10}}`,
		}
		for _, l := range lines {
			fmt.Fprintf(w, "data: %s\n\n", l)
			fl.Flush()
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
		fl.Flush()
	}))
	defer ts.Close()
	client := NewClient(Config{BaseURL: ts.URL, Model: "m", APIKey: "k"})
	var streamed string
	msg, usage, err := client.Chat(context.Background(), []Message{{Role: "user", Content: "hi"}}, nil, func(delta string) { streamed += delta })
	if err != nil {
		t.Fatalf("Chat SSE: %v", err)
	}
	if msg.Content != "Hello world" || streamed != "Hello world" {
		t.Fatalf("content = %q streamed=%q", msg.Content, streamed)
	}
	if len(msg.ToolCalls) != 1 || msg.ToolCalls[0].Function.Name != "search_catalog" || msg.ToolCalls[0].Function.Arguments != `{"query":"claims"}` || msg.ToolCalls[0].ID != "call_42" {
		t.Fatalf("tool calls = %+v", msg.ToolCalls)
	}
	if usage.TotalTokens != 10 {
		t.Fatalf("usage = %+v", usage)
	}
}

func TestListModelsFiltersAndURLs(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet {
			http.Error(w, "method", 405)
			return
		}
		if r.Header.Get("Authorization") != "Bearer good-key" {
			http.Error(w, `{"error":{"message":"invalid api key"}}`, 401)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"data":[
			{"id":"gpt-4o-mini"},
			{"id":"text-embedding-3-small"},
			{"id":"gpt-4o"},
			{"id":"whisper-1"},
			{"id":"gpt-4o-mini"},
			{"id":"tts-1"},
			{"id":"dall-e-3"},
			{"id":"o3-mini"}
		]}`)
	}))
	defer ts.Close()
	ctx := context.Background()
	got, err := NewClient(Config{BaseURL: ts.URL, APIKey: "good-key"}).ListModels(ctx)
	if err != nil {
		t.Fatalf("ListModels: %v", err)
	}
	want := []string{"gpt-4o", "gpt-4o-mini", "o3-mini"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("models = %v, want %v", got, want)
	}
	got2, err := NewClient(Config{BaseURL: ts.URL + "/v1", APIKey: "good-key"}).ListModels(ctx)
	if err != nil || len(got2) != 3 {
		t.Fatalf("ListModels(/v1 base): %v %v", got2, err)
	}
	_, err = NewClient(Config{BaseURL: ts.URL, APIKey: "bad-key"}).ListModels(ctx)
	if err == nil || !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "invalid api key") {
		t.Fatalf("bad key error = %v", err)
	}
	if u := modelsURL(ts.URL + "/v1"); u != ts.URL+"/v1/models" {
		t.Errorf("modelsURL(/v1) = %q", u)
	}
	if u := modelsURL("https://x.test/v1/chat/completions"); u != "https://x.test/v1/models" {
		t.Errorf("modelsURL(full chat) = %q", u)
	}
	if u := modelsURL("https://x.test/custom"); u != "https://x.test/custom/models" {
		t.Errorf("modelsURL(custom path) = %q", u)
	}
}

func TestClientErrorsAndConnectionTest(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer bad" {
			http.Error(w, `{"error":{"message":"invalid api key"}}`, 401)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"OK"}}],"usage":{"total_tokens":2}}`)
	}))
	defer ts.Close()
	base := ts.URL + "/v1"
	if got := chatURL(base); got != base+"/chat/completions" {
		t.Errorf("chatURL(/v1) = %q", got)
	}
	if got := chatURL(ts.URL); got != ts.URL+"/v1/chat/completions" {
		t.Errorf("chatURL(root) = %q", got)
	}
	if err := NewClient(Config{BaseURL: base, Model: "m", APIKey: "good"}).TestConnection(context.Background()); err != nil {
		t.Fatalf("TestConnection good: %v", err)
	}
	err := NewClient(Config{BaseURL: base, Model: "m", APIKey: "bad"}).TestConnection(context.Background())
	if err == nil || !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "invalid api key") {
		t.Fatalf("TestConnection bad = %v", err)
	}
	if err := (NewClient(Config{BaseURL: "", Model: "m"})).Validate(); err == nil {
		t.Fatal("empty base URL accepted")
	}
}
