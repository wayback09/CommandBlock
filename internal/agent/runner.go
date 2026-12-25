package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"dev.servebuilder.app/internal/applog"
	"dev.servebuilder.app/internal/catalog"
	"dev.servebuilder.app/internal/generator"
	"dev.servebuilder.app/internal/model"
	"dev.servebuilder.app/internal/server"
	"dev.servebuilder.app/internal/workspace"
)

const (
	PhaseBrief = "brief"
	PhasePlan  = "plan"
	PhaseBuild = "build"
	PhaseEdit  = "edit"
)

type Event struct {
	Kind     string
	Phase    string
	Text     string
	Activity *model.Activity
	Step     *Step
	Plan     *model.Plan
	Usage    *Usage
	Tokens   int
}

type EmitFunc func(Event)

type AskFunc func(ctx context.Context, questions []model.Question) ([]model.Answer, error)

type Runner struct {
	Client         *Client
	Catalog        *catalog.Service
	Store          *workspace.Store
	Server         *server.Manager
	Runtime        *server.Runtime
	Generator      *generator.Builder
	AllowGenerated bool
	MaxIterations  int
	CheckTimeout   time.Duration
}

func NewRunner(client *Client, store *workspace.Store, cat *catalog.Service, srv *server.Manager, rt *server.Runtime, gen *generator.Builder) *Runner {
	return &Runner{
		Client:         client,
		Catalog:        cat,
		Store:          store,
		Server:         srv,
		Runtime:        rt,
		Generator:      gen,
		AllowGenerated: true,
		MaxIterations:  28,
	}
}

func (r *Runner) maxIter() int {
	if r.MaxIterations > 0 {
		return r.MaxIterations
	}
	return 28
}

func (r *Runner) activity(projectID, phase, msg string, emit EmitFunc) {
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return
	}
	msg = cutText(msg, 400)
	applog.Info(phase, msg, "server", projectID)
	act := model.Activity{Time: time.Now().UTC(), Phase: phase, Kind: "agent", Message: msg}
	if r.Store != nil && projectID != "" {
		_ = r.Store.AppendActivity(projectID, act)
	}
	if emit != nil {
		emit(Event{Kind: "activity", Phase: phase, Text: msg, Activity: &act})
	}
}

func emitStatus(emit EmitFunc, phase, text string) {
	applog.Status(phase, text)
	if emit != nil {
		emit(Event{Kind: "status", Phase: phase, Text: text})
	}
}

func fnTool(name, description string, properties map[string]any, required ...string) Tool {
	params := map[string]any{
		"type":       "object",
		"properties": properties,
	}
	if len(required) > 0 {
		params["required"] = required
	}
	return Tool{
		Type: "function",
		Function: ToolFunction{
			Name:        name,
			Description: description,
			Parameters:  params,
		},
	}
}

func askUserTool() Tool {
	return fnTool("ask_user",
		"Ask the user up to 4 short questions when essential information is missing. Give clear options; set allow_text=true when the user may type their own answer.",
		map[string]any{
			"questions": map[string]any{
				"type":     "array",
				"minItems": 1,
				"maxItems": 4,
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"id":         map[string]any{"type": "string"},
						"prompt":     map[string]any{"type": "string"},
						"options":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
						"allow_text": map[string]any{"type": "boolean"},
					},
					"required": []string{"id", "prompt", "allow_text"},
				},
			},
		},
		"questions",
	)
}

func submitSpecTool() Tool {
	return fnTool("submit_spec",
		"Save the structured server preferences once you understand what the user wants. Missing optional fields get sensible defaults.",
		map[string]any{
			"name":        map[string]any{"type": "string"},
			"mc_version":  map[string]any{"type": "string", "description": "Minecraft Java version like 1.21.4, or latest"},
			"loader":      map[string]any{"type": "string", "enum": []string{"paper", "fabric", "neoforge"}, "description": "paper for plugins (recommended unless mods are needed), fabric or neoforge for mods"},
			"max_players": map[string]any{"type": "integer"},
			"memory_mb":   map[string]any{"type": "integer", "description": "RAM for the server in MB, e.g. 2048 or 4096"},
			"difficulty":  map[string]any{"type": "string", "enum": []string{"peaceful", "easy", "normal", "hard"}},
			"gamemode":    map[string]any{"type": "string", "enum": []string{"survival", "creative", "adventure", "spectator"}},
			"pvp":         map[string]any{"type": "boolean"},
			"online_mode": map[string]any{"type": "boolean"},
			"motd":        map[string]any{"type": "string"},
			"port":        map[string]any{"type": "integer"},
			"features":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"notes":       map[string]any{"type": "string", "description": "Short summary of the user's preferences and goals"},
			"host_intent": map[string]any{"type": "string", "enum": []string{"self", "host", "unknown"}},
		},
		"mc_version", "loader",
	)
}

func searchCatalogTool() Tool {
	return fnTool("search_catalog",
		"Search Modrinth and (for Paper) Hangar for plugins or mods. Returns candidates with compatibility, popularity, license and freshness facts for you to weigh against the user's preferences.",
		map[string]any{
			"query": map[string]any{"type": "string", "description": "What the plugin/mod should do, e.g. 'land claims' or 'economy shop'"},
			"limit": map[string]any{"type": "integer", "description": "Maximum candidates, 1-20 (default 8)"},
		},
		"query",
	)
}

func proposePlanTool() Tool {
	return fnTool("propose_plan",
		"Submit the complete installation and configuration plan. Every install is resolved to a pinned latest-compatible version by the app. List installed items separately from generated items. Use generated items only when no catalog candidate fits; generated plugins/mods are clearly marked for user approval.",
		map[string]any{
			"installs": map[string]any{
				"type": "array",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"source":     map[string]any{"type": "string", "enum": []string{"modrinth", "hangar"}},
						"project_id": map[string]any{"type": "string", "description": "project_id from search_catalog"},
						"reason":     map[string]any{"type": "string"},
						"target":     map[string]any{"type": "string", "enum": []string{"plugins", "mods"}},
					},
					"required": []string{"source", "project_id", "reason"},
				},
			},
			"generated": map[string]any{
				"type": "array",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"slug":     map[string]any{"type": "string", "description": "lowercase letters, digits and dashes"},
						"name":     map[string]any{"type": "string"},
						"platform": map[string]any{"type": "string", "enum": []string{"paper", "fabric", "neoforge"}},
						"spec":     map[string]any{"type": "string", "description": "What the generated plugin/mod must do, including commands, behavior and config"},
						"target":   map[string]any{"type": "string", "enum": []string{"plugins", "mods"}},
						"reason":   map[string]any{"type": "string"},
					},
					"required": []string{"slug", "name", "platform", "spec", "reason"},
				},
			},
			"config_intents": map[string]any{
				"type": "array",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"file":   map[string]any{"type": "string"},
						"change": map[string]any{"type": "string"},
					},
					"required": []string{"file", "change"},
				},
			},
			"alternatives": map[string]any{
				"type": "array",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"name":   map[string]any{"type": "string"},
						"reason": map[string]any{"type": "string"},
					},
					"required": []string{"name", "reason"},
				},
			},
			"notes": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		},
	)
}

func listDirTool() Tool {
	return fnTool("list_dir", "List files and folders in the server workspace (for example ., plugins, config, or plugins-src/<slug>).",
		map[string]any{"path": map[string]any{"type": "string", "description": "Folder relative to the server root; omit for the root"}})
}

func readFileTool() Tool {
	return fnTool("read_file", "Read a text file from the server workspace. Configs, logs excluded; source files under plugins-src are allowed.",
		map[string]any{
			"path":   map[string]any{"type": "string"},
			"offset": map[string]any{"type": "integer", "description": "1-based starting line (default 1)"},
			"limit":  map[string]any{"type": "integer", "description": "Lines to read (default 300, max 800)"},
		},
		"path",
	)
}

func searchWorkspaceTool() Tool {
	return fnTool("search_workspace", "Search text files in the workspace for a substring (case-insensitive).",
		map[string]any{
			"query": map[string]any{"type": "string"},
			"path":  map[string]any{"type": "string", "description": "Optional subfolder"},
			"limit": map[string]any{"type": "integer"},
		},
		"query",
	)
}

func writeFileTool() Tool {
	return fnTool("write_file", "Create or replace a config file or generated source file. Content is validated for config formats and backed up before writing.",
		map[string]any{
			"path":    map[string]any{"type": "string", "description": "Relative path, e.g. server.properties, plugins/MyPlugin/config.yml, plugins-src/kit-tools/src/main/java/.../Main.java"},
			"content": map[string]any{"type": "string"},
		},
		"path", "content",
	)
}

func editFileTool() Tool {
	return fnTool("edit_file", "Replace an exact text snippet in a config or generated source file. Include enough surrounding text to match once, or set replace_all.",
		map[string]any{
			"path":        map[string]any{"type": "string"},
			"old_string":  map[string]any{"type": "string"},
			"new_string":  map[string]any{"type": "string"},
			"replace_all": map[string]any{"type": "boolean"},
		},
		"path", "old_string", "new_string",
	)
}

func validateConfigTool() Tool {
	return fnTool("validate_config", "Check that a config file parses as valid properties/YAML/JSON/TOML.",
		map[string]any{"path": map[string]any{"type": "string"}},
		"path",
	)
}

func buildGeneratedTool() Tool {
	return fnTool("build_generated", "Compile a generated plugin/mod from plugins-src/<slug> and install the resulting jar. Returns compiler output so you can fix errors.",
		map[string]any{"slug": map[string]any{"type": "string"}},
		"slug",
	)
}

func runServerCheckTool() Tool {
	return fnTool("run_server_check", "Start the server briefly without players, wait for it to finish loading, then stop it. Returns startup status, errors and recent log lines.",
		map[string]any{})
}

func finishPhaseTool() Tool {
	return fnTool("finish_phase", "Call when you are done configuring the workspace. Give a one-sentence summary of what you changed.",
		map[string]any{"summary": map[string]any{"type": "string"}},
		"summary",
	)
}

type session struct {
	r              *Runner
	ctx            context.Context
	projectID      string
	phase          string
	emit           EmitFunc
	ask            AskFunc
	spec           model.ServerSpec
	plan           *model.Plan
	existing       *model.Plan
	request        string
	allowGenerated bool
	submittedSpec  *model.ServerSpec
	proposedPlan   *model.Plan
	done           bool
	summary        string
	swState        model.SoftwareState
	javaPath       string
	eulaAccepted   bool
	lastCheck      *server.CheckReport
	usage          Usage
	steps          *stepper
}

func (s *session) addActivity(msg string) {
	s.r.activity(s.projectID, s.phase, msg, s.emit)
}

func (s *session) emitText(kind, text string) {
	if s.emit != nil && text != "" {
		s.emit(Event{Kind: kind, Phase: s.phase, Text: text})
	}
}

func unmarshalArgs(raw string, dst any) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		raw = "{}"
	}
	if err := json.Unmarshal([]byte(raw), dst); err != nil {
		return fmt.Errorf("invalid JSON arguments: %w", err)
	}
	return nil
}

func (s *session) toolLoop(messages []Message, tools []Tool, maxIter int) (string, error) {
	if maxIter <= 0 {
		maxIter = s.r.maxIter()
	}
	for iter := 0; iter < maxIter; iter++ {
		if err := s.ctx.Err(); err != nil {
			return "", err
		}
		msg, usage, err := s.r.Client.Chat(s.ctx, messages, tools, func(delta string) {
			if s.emit != nil && delta != "" {
				s.emit(Event{Kind: "delta", Phase: s.phase, Text: delta})
			}
		})
		if err != nil {
			return "", err
		}
		if usage.TotalTokens > 0 {
			s.usage = usage
			if s.emit != nil {
				u := usage
				s.emit(Event{Kind: "usage", Phase: s.phase, Tokens: usage.TotalTokens, Usage: &u})
			}
		}
		messages = append(messages, msg)
		if msg.Content != "" {
			s.emitText("message", msg.Content)
		}
		if len(msg.ToolCalls) == 0 {
			if s.done {
				return s.summary, nil
			}
			messages = append(messages, Message{
				Role:    "user",
				Content: "Continue by calling the available tools. Do not reply with plain text only. Finish the phase with the required tool.",
			})
			continue
		}
		for _, call := range msg.ToolCalls {
			result, err := s.execTool(call.Function.Name, call.Function.Arguments)
			if err != nil {
				if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
					return "", err
				}
				result = "Error: " + err.Error()
			}
			messages = append(messages, Message{
				Role:       "tool",
				ToolCallID: call.ID,
				Name:       call.Function.Name,
				Content:    result,
			})
			if s.done {
				return s.summary, nil
			}
		}
	}
	return "", errors.New("the AI used too many steps without finishing")
}

func (s *session) execTool(name, rawArgs string) (string, error) {
	start := time.Now()
	applog.Info("tool", name, "args", rawArgs)
	done := s.steps.tool(name, rawArgs)
	result, err := s.runTool(name, rawArgs)
	done(result, err)
	if err == nil && strings.HasPrefix(result, "Error: ") {
		applog.Error("tool", name+" refused", "took", time.Since(start), "result", result)
	} else {
		applog.Result("tool", name+" done", err, "took", time.Since(start), "result", result)
	}
	return result, err
}

func (s *session) runTool(name, rawArgs string) (string, error) {
	switch name {
	case "ask_user":
		return s.toolAskUser(rawArgs)
	case "submit_spec":
		return s.toolSubmitSpec(rawArgs)
	case "search_catalog":
		return s.toolSearchCatalog(rawArgs)
	case "propose_plan":
		return s.toolProposePlan(rawArgs)
	case "list_dir":
		return s.toolListDir(rawArgs)
	case "read_file":
		return s.toolReadFile(rawArgs)
	case "search_workspace":
		return s.toolSearchWorkspace(rawArgs)
	case "write_file":
		return s.toolWriteFile(rawArgs)
	case "edit_file":
		return s.toolEditFile(rawArgs)
	case "validate_config":
		return s.toolValidateConfig(rawArgs)
	case "build_generated":
		return s.toolBuildGenerated(rawArgs)
	case "run_server_check":
		return s.toolRunServerCheck(rawArgs)
	case "view_history":
		return s.toolViewHistory()
	case "compare_version":
		return s.toolCompareVersion(rawArgs)
	case "restore_file":
		return s.toolRestoreFile(rawArgs)
	case "finish_phase":
		return s.toolFinishPhase(rawArgs)
	}
	return "Error: unknown tool " + name, nil
}

func (s *session) toolAskUser(rawArgs string) (string, error) {
	var args struct {
		Questions []struct {
			ID        string   `json:"id"`
			Prompt    string   `json:"prompt"`
			Options   []string `json:"options"`
			AllowText bool     `json:"allow_text"`
		} `json:"questions"`
	}
	if err := unmarshalArgs(rawArgs, &args); err != nil {
		return "Error: " + err.Error(), nil
	}
	if len(args.Questions) == 0 {
		return "Error: at least one question is required", nil
	}
	if len(args.Questions) > 4 {
		return "Error: ask at most 4 questions at once", nil
	}
	qs := make([]model.Question, 0, len(args.Questions))
	for i, q := range args.Questions {
		id := strings.TrimSpace(q.ID)
		if id == "" {
			id = fmt.Sprintf("q%d", i+1)
		}
		prompt := strings.TrimSpace(q.Prompt)
		if prompt == "" {
			return "Error: every question needs a prompt", nil
		}
		allowText := q.AllowText
		if len(q.Options) == 0 {
			allowText = true
		}
		qs = append(qs, model.Question{ID: id, Prompt: prompt, Options: q.Options, AllowText: allowText})
	}
	if s.ask == nil {
		return "Error: no interactive user interface is available; proceed with sensible defaults", nil
	}
	answers, err := s.ask(s.ctx, qs)
	if err != nil {
		return "", err
	}
	byID := map[string]string{}
	for _, a := range answers {
		byID[a.ID] = a.Value
	}
	out := make([]model.Answer, 0, len(qs))
	for _, q := range qs {
		v, ok := byID[q.ID]
		if !ok || strings.TrimSpace(v) == "" {
			out = append(out, model.Answer{ID: q.ID, Value: "(no answer — choose a sensible default)"})
			continue
		}
		out = append(out, model.Answer{ID: q.ID, Value: v})
	}
	b, _ := json.Marshal(map[string]any{"answers": out})
	return string(b), nil
}

func (s *session) toolFinishPhase(rawArgs string) (string, error) {
	var args struct {
		Summary string `json:"summary"`
	}
	if err := unmarshalArgs(rawArgs, &args); err != nil {
		return "Error: " + err.Error(), nil
	}
	if strings.TrimSpace(args.Summary) == "" {
		return "Error: summary is required", nil
	}
	s.summary = strings.TrimSpace(args.Summary)
	s.done = true
	s.addActivity(s.summary)
	return "ok", nil
}
