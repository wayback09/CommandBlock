package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"dev.servebuilder.app/internal/model"
)

type BriefResult struct {
	Spec     model.ServerSpec `json:"spec"`
	Complete bool             `json:"complete"`
	Reply    string           `json:"reply"`
}

func (r *Runner) Brief(ctx context.Context, projectID string, history []model.ChatMessage, emit EmitFunc, ask AskFunc) (_ BriefResult, err error) {
	if err := r.Client.Validate(); err != nil {
		return BriefResult{}, err
	}
	meta, _ := r.Store.LoadMeta(projectID)
	projectName := meta.Name
	if projectName == "" {
		projectName = "Minecraft server"
	}
	existingSpec, _ := r.Store.LoadSpec(projectID)
	s := &session{
		r:              r,
		ctx:            ctx,
		projectID:      projectID,
		phase:          PhaseBrief,
		emit:           emit,
		ask:            ask,
		spec:           existingSpec,
		allowGenerated: r.AllowGenerated,
	}
	s.steps = newStepper(emit, PhaseBrief)
	s.steps.next("Understanding your request")
	defer func() { s.steps.finish(err) }()
	s.keepCurrentVersion() // while the approved plan is still the one on disk
	sysPrompt := briefPrompt(projectName)
	if existingSpec.MCVersion != "" && existingSpec.Loader.Valid() {
		sysPrompt += "\n\nCurrent saved server preferences (ServerSpec):\n" + specJSON(existingSpec) + "\nIf the user asks to change, add to, or remove something, call submit_spec with the COMPLETE updated preferences, preserving existing values that were not mentioned. Keep loader/Minecraft version unless the user explicitly changes them."
	}
	messages := []Message{{Role: "system", Content: sysPrompt}}
	if len(history) > 24 {
		history = history[len(history)-24:]
	}
	var lastUser string
	for _, m := range history {
		role := m.Role
		if role != "user" && role != "assistant" {
			continue
		}
		content := strings.TrimSpace(m.Content)
		if content == "" {
			continue
		}
		if role == "user" {
			lastUser = content
		}
		messages = append(messages, Message{Role: role, Content: content})
	}
	if lastUser == "" {
		return BriefResult{}, fmt.Errorf("no user message")
	}
	s.request = lastUser
	tools := []Tool{askUserTool(), submitSpecTool()}
	var lastText string
	for iter := 0; iter < 8; iter++ {
		if err := ctx.Err(); err != nil {
			return BriefResult{}, err
		}
		msg, usage, err := r.Client.Chat(ctx, messages, tools, func(delta string) {
			if emit != nil && delta != "" {
				emit(Event{Kind: "delta", Phase: PhaseBrief, Text: delta})
			}
		})
		if err != nil {
			return BriefResult{}, err
		}
		if usage.TotalTokens > 0 {
			s.usage = usage
			if emit != nil {
				u := usage
				emit(Event{Kind: "usage", Phase: PhaseBrief, Tokens: usage.TotalTokens, Usage: &u})
			}
		}
		messages = append(messages, msg)
		if msg.Content != "" {
			lastText = msg.Content
			if emit != nil {
				emit(Event{Kind: "message", Phase: PhaseBrief, Text: msg.Content})
			}
		}
		if len(msg.ToolCalls) == 0 {
			if s.submittedSpec != nil {
				return BriefResult{Spec: *s.submittedSpec, Complete: true, Reply: lastText}, nil
			}
			return BriefResult{Spec: s.spec, Complete: false, Reply: msg.Content}, nil
		}
		for _, call := range msg.ToolCalls {
			result, err := s.execTool(call.Function.Name, call.Function.Arguments)
			if err != nil {
				return BriefResult{}, err
			}
			messages = append(messages, Message{
				Role:       "tool",
				ToolCallID: call.ID,
				Name:       call.Function.Name,
				Content:    result,
			})
			if s.submittedSpec != nil {
				return BriefResult{Spec: *s.submittedSpec, Complete: true, Reply: lastText}, nil
			}
		}
	}
	return BriefResult{}, fmt.Errorf("the AI took too many steps to understand your request")
}

func (s *session) toolSubmitSpec(rawArgs string) (string, error) {
	var spec model.ServerSpec
	if err := unmarshalArgs(rawArgs, &spec); err != nil {
		return "Error: " + err.Error(), nil
	}
	// An omitted switch must not silently become "off": online_mode=false would let
	// anyone join under any name.
	var given struct {
		PvP        *bool `json:"pvp"`
		OnlineMode *bool `json:"online_mode"`
	}
	_ = unmarshalArgs(rawArgs, &given)
	known := s.spec.MCVersion != ""
	if given.PvP == nil {
		spec.PvP = !known || s.spec.PvP
	}
	if given.OnlineMode == nil {
		spec.OnlineMode = !known || s.spec.OnlineMode
	}
	spec.Name = strings.TrimSpace(spec.Name)
	spec.MCVersion = strings.TrimSpace(spec.MCVersion)
	spec.Difficulty = strings.ToLower(strings.TrimSpace(spec.Difficulty))
	spec.Gamemode = strings.ToLower(strings.TrimSpace(spec.Gamemode))
	spec.HostIntent = strings.ToLower(strings.TrimSpace(spec.HostIntent))
	spec.Loader = model.Loader(strings.ToLower(strings.TrimSpace(string(spec.Loader))))

	meta, _ := s.r.Store.LoadMeta(s.projectID)
	if spec.Name == "" {
		spec.Name = meta.Name
	}
	if spec.Name == "" {
		spec.Name = "My Server"
	}
	if spec.MCVersion == "" {
		return "Error: mc_version is required (for example 1.21.4, or latest)", nil
	}
	if spec.Loader == "" {
		spec.Loader = s.spec.Loader
	}
	if spec.Loader == "" {
		spec.Loader = model.LoaderPaper
	}
	if !spec.Loader.Valid() {
		return "Error: loader must be one of paper, fabric, neoforge", nil
	}
	if spec.MaxPlayers != 0 && (spec.MaxPlayers < 1 || spec.MaxPlayers > 500) {
		return "Error: max_players must be between 1 and 500", nil
	}
	if spec.MemoryMB != 0 && (spec.MemoryMB < 256 || spec.MemoryMB > 131072) {
		return "Error: memory_mb must be between 256 and 131072", nil
	}
	if spec.Port != 0 && (spec.Port < 1 || spec.Port > 65535) {
		return "Error: port must be between 1 and 65535", nil
	}
	if spec.Difficulty != "" {
		switch spec.Difficulty {
		case "peaceful", "easy", "normal", "hard":
		default:
			return "Error: difficulty must be peaceful, easy, normal or hard", nil
		}
	}
	if spec.Gamemode != "" {
		switch spec.Gamemode {
		case "survival", "creative", "adventure", "spectator":
		default:
			return "Error: gamemode must be survival, creative, adventure or spectator", nil
		}
	}
	switch spec.HostIntent {
	case "self", "host", "unknown", "":
		if spec.HostIntent == "" {
			spec.HostIntent = "unknown"
		}
	default:
		spec.HostIntent = "unknown"
	}
	var features []string
	seen := map[string]bool{}
	for _, f := range spec.Features {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		key := strings.ToLower(f)
		if seen[key] {
			continue
		}
		seen[key] = true
		features = append(features, f)
		if len(features) >= 30 {
			break
		}
	}
	spec.Features = features
	spec.Notes = strings.TrimSpace(spec.Notes)
	if spec.Notes == "" {
		spec.Notes = strings.TrimSpace(s.request)
	}
	if len(spec.Notes) > 1500 {
		spec.Notes = spec.Notes[:1500]
	}
	spec.ApplyDefaults()
	if err := s.r.Store.SaveSpec(s.projectID, spec); err != nil {
		return "Error: save preferences: " + err.Error(), nil
	}
	_ = s.r.Store.UpdateMeta(s.projectID, func(m *model.ProjectMeta) {
		if spec.Name != "" {
			m.Name = spec.Name
		}
		m.Loader = spec.Loader
		m.MCVersion = spec.MCVersion
		m.Phase = model.PhaseDraft
	})
	s.spec = spec
	cp := spec
	s.submittedSpec = &cp
	s.done = true
	s.addActivity(fmt.Sprintf("Preferences saved: %s %s, %d players, %d MB RAM, %s — %s",
		spec.Loader.Label(), spec.MCVersion, spec.MaxPlayers, spec.MemoryMB, spec.Difficulty, spec.Name))
	out, _ := json.Marshal(map[string]any{"ok": true, "spec": spec})
	return string(out), nil
}

func specJSON(spec model.ServerSpec) string {
	b, _ := json.MarshalIndent(spec, "", "  ")
	return string(b)
}
