package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"dev.servebuilder.app/internal/catalog"
	"dev.servebuilder.app/internal/model"
	"dev.servebuilder.app/internal/server"
	"dev.servebuilder.app/internal/workspace"
)

func (r *Runner) Plan(ctx context.Context, projectID string, spec model.ServerSpec, request string, existing *model.Plan, emit EmitFunc, ask AskFunc) (_ *model.Plan, err error) {
	if err := r.Client.Validate(); err != nil {
		return nil, err
	}
	if existing != nil {
		if spec.Loader == "" {
			spec = existing.Spec
		}
	}
	spec.ApplyDefaults()
	if !spec.Loader.Valid() {
		return nil, fmt.Errorf("invalid server platform %q", spec.Loader)
	}
	// Turn "latest" into a concrete Minecraft version when the app can resolve it.
	if (spec.MCVersion == "" || spec.MCVersion == "latest") && r.Server != nil {
		if sw, err := r.Server.ResolveSoftware(ctx, spec.Loader, spec.MCVersion, ""); err == nil && sw.MCVersion != "" {
			spec.MCVersion = sw.MCVersion
			_ = r.Store.SaveSpec(projectID, spec)
		}
	}
	s := &session{
		r:              r,
		ctx:            ctx,
		projectID:      projectID,
		phase:          PhasePlan,
		emit:           emit,
		ask:            ask,
		spec:           spec,
		existing:       existing,
		request:        strings.TrimSpace(request),
		allowGenerated: r.AllowGenerated,
	}
	if s.request == "" {
		s.request = spec.Notes
	}
	s.steps = newStepper(emit, PhasePlan)
	s.steps.next("Finding plugins and making a plan")
	defer func() { s.steps.finish(err) }()
	messages := []Message{
		{Role: "system", Content: planPrompt(spec, s.request, existing, r.AllowGenerated)},
		{Role: "user", Content: "Build the plan now: search the catalogs, weigh the candidates, then call propose_plan. Use concise reasons."},
	}
	tools := []Tool{askUserTool(), searchCatalogTool(), proposePlanTool()}
	if _, err := s.toolLoop(messages, tools, r.maxIter()); err != nil {
		return nil, err
	}
	if s.proposedPlan == nil {
		return nil, fmt.Errorf("the AI finished without proposing a plan")
	}
	return s.proposedPlan, nil
}

type catalogOut struct {
	Source      string   `json:"source"`
	ProjectID   string   `json:"project_id"`
	Slug        string   `json:"slug,omitempty"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Author      string   `json:"author,omitempty"`
	Downloads   int64    `json:"downloads"`
	Follows     int64    `json:"follows,omitempty"`
	Updated     string   `json:"updated,omitempty"`
	License     string   `json:"license,omitempty"`
	ServerSide  bool     `json:"server_side"`
	Versions    []string `json:"game_versions,omitempty"`
	Loaders     []string `json:"loaders,omitempty"`
}

func trimText(s string, n int) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
	return cutText(s, n)
}

func (s *session) toolSearchCatalog(rawArgs string) (string, error) {
	var args struct {
		Query string `json:"query"`
		Limit int    `json:"limit"`
	}
	if err := unmarshalArgs(rawArgs, &args); err != nil {
		return "Error: " + err.Error(), nil
	}
	query := strings.TrimSpace(args.Query)
	if query == "" {
		return "Error: query is required", nil
	}
	limit := args.Limit
	if limit <= 0 {
		limit = 8
	}
	if limit > 20 {
		limit = 20
	}
	if s.r.Catalog == nil {
		return "Error: plugin catalog is not configured", nil
	}
	cands, err := s.r.Catalog.Search(s.ctx, query, s.spec.Loader, s.spec.MCVersion, limit)
	if err != nil {
		return "Error: catalog search failed: " + err.Error(), nil
	}
	out := make([]catalogOut, 0, len(cands))
	for _, c := range cands {
		ver := c.GameVersions
		if len(ver) > 8 {
			ver = ver[len(ver)-8:]
		}
		loaders := c.Loaders
		if len(loaders) > 6 {
			loaders = loaders[:6]
		}
		upd := ""
		if !c.Updated.IsZero() {
			upd = c.Updated.Format("2006-01-02")
		}
		out = append(out, catalogOut{
			Source:      string(c.Source),
			ProjectID:   c.ProjectID,
			Slug:        c.Slug,
			Title:       c.Title,
			Description: trimText(c.Description, 260),
			Author:      c.Author,
			Downloads:   c.Downloads,
			Follows:     c.Follows,
			Updated:     upd,
			License:     c.License,
			ServerSide:  c.ServerSide,
			Versions:    ver,
			Loaders:     loaders,
		})
	}
	if s.emit != nil {
		s.addActivity(fmt.Sprintf("Searched plugin catalogs for “%s” — %d compatible candidate(s)", query, len(out)))
	}
	b, _ := json.Marshal(out)
	return string(b), nil
}

type installArg struct {
	Source    string `json:"source"`
	ProjectID string `json:"project_id"`
	Target    string `json:"target"`
	Reason    string `json:"reason"`
}

type generatedArg struct {
	Slug     string `json:"slug"`
	Name     string `json:"name"`
	Platform string `json:"platform"`
	Spec     string `json:"spec"`
	Target   string `json:"target"`
	Reason   string `json:"reason"`
}

type configIntentArg struct {
	File   string `json:"file"`
	Change string `json:"change"`
}

type alternativeArg struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

func (s *session) toolProposePlan(rawArgs string) (string, error) {
	var args struct {
		Installs      []installArg      `json:"installs"`
		Generated     []generatedArg    `json:"generated"`
		ConfigIntents []configIntentArg `json:"config_intents"`
		Alternatives  []alternativeArg  `json:"alternatives"`
		Notes         []string          `json:"notes"`
	}
	if err := unmarshalArgs(rawArgs, &args); err != nil {
		return "Error: " + err.Error(), nil
	}
	if len(args.Installs) > 25 {
		return "Error: too many installs; keep the plan focused (max 25 installs)", nil
	}
	if len(args.Generated) > 8 {
		return "Error: too many generated items (max 8)", nil
	}
	targetDir := s.spec.Loader.TargetDir()
	var installs []model.InstallItem
	seen := map[string]bool{}
	for _, arg := range args.Installs {
		src := model.Source(strings.ToLower(strings.TrimSpace(arg.Source)))
		if !src.Valid() || src == model.SourceGenerated {
			return fmt.Sprintf("Error: install source must be modrinth or hangar (got %q)", arg.Source), nil
		}
		pid := strings.TrimSpace(arg.ProjectID)
		if pid == "" {
			return "Error: install project_id is required (use project_id from search_catalog)", nil
		}
		if strings.TrimSpace(arg.Target) != "" && strings.TrimSpace(arg.Target) != targetDir {
			return fmt.Sprintf("Error: target %q does not match %s platform (use %q)", arg.Target, s.spec.Loader.Label(), targetDir), nil
		}
		items, err := s.r.Catalog.ResolveFlat(s.ctx, src, pid, s.spec.Loader, s.spec.MCVersion)
		if err != nil {
			return fmt.Sprintf("Error: could not resolve %s %s: %v — pick another candidate or generate it", src, pid, err), nil
		}
		if len(items) == 0 {
			return fmt.Sprintf("Error: %s %s resolved to no files", src, pid), nil
		}
		primaryReason := strings.TrimSpace(arg.Reason)
		if primaryReason == "" {
			primaryReason = "Chosen to match your request"
		}
		for i := range items {
			it := items[i]
			it.Target = targetDir
			if i == 0 {
				it.Reason = primaryReason
				it.RequiredBy = ""
			} else {
				if it.RequiredBy == "" {
					it.RequiredBy = items[0].Name
				}
				it.Reason = "Required by " + it.RequiredBy
			}
			if err := catalog.ValidatePlanItem(it, s.spec.Loader); err != nil {
				return "Error: " + err.Error(), nil
			}
			key := string(it.Source) + ":" + it.ProjectID // two versions of one plugin cannot coexist
			if seen[key] {
				continue
			}
			seen[key] = true
			installs = append(installs, it)
		}
		label := items[0].Name
		if items[0].Version != "" {
			label += " " + items[0].Version
		}
		s.addActivity(fmt.Sprintf("Selected %s from %s — %s", label, items[0].Source, trimText(primaryReason, 180)))
	}

	var generated []model.GeneratedItem
	if len(args.Generated) > 0 && !s.allowGenerated {
		return "Error: generated plugins/mods are disabled in settings; choose catalog items only or explain in notes", nil
	}
	genSeen := map[string]bool{}
	for _, g := range args.Generated {
		slug := strings.ToLower(strings.TrimSpace(g.Slug))
		if !model.ValidSlug(slug) {
			return fmt.Sprintf("Error: generated slug %q must be 2-48 characters of lowercase letters, digits and dashes", g.Slug), nil
		}
		if genSeen[slug] {
			return fmt.Sprintf("Error: duplicate generated slug %q", slug), nil
		}
		genSeen[slug] = true
		platform := model.Loader(strings.ToLower(strings.TrimSpace(g.Platform)))
		if platform == "" {
			platform = s.spec.Loader
		}
		if !platform.Valid() {
			return fmt.Sprintf("Error: generated item %q has invalid platform %q", slug, g.Platform), nil
		}
		if platform != s.spec.Loader {
			return fmt.Sprintf("Error: generated item %q targets %s, but the server is %s", slug, platform.Label(), s.spec.Loader.Label()), nil
		}
		target := strings.TrimSpace(g.Target)
		if target == "" {
			target = platform.TargetDir()
		}
		if target != platform.TargetDir() {
			return fmt.Sprintf("Error: generated item %q target must be %q", slug, platform.TargetDir()), nil
		}
		name := strings.TrimSpace(g.Name)
		if name == "" {
			name = slug
		}
		spec := strings.TrimSpace(g.Spec)
		if spec == "" {
			return fmt.Sprintf("Error: generated item %q needs a spec describing what it must do", slug), nil
		}
		reason := strings.TrimSpace(g.Reason)
		if reason == "" {
			reason = "No catalog candidate matched this requirement"
		}
		generated = append(generated, model.GeneratedItem{
			Slug: slug, Name: name, Platform: platform, Spec: spec, Target: target, Reason: reason,
		})
		s.addActivity(fmt.Sprintf("Will generate new %s “%s” — %s", platform.KindLabel(), name, trimText(reason, 160)))
	}

	var intents []model.ConfigIntent
	intentSeen := map[string]bool{}
	for _, ci := range args.ConfigIntents {
		file := strings.TrimSpace(ci.File)
		change := strings.TrimSpace(ci.Change)
		if file == "" || change == "" {
			return "Error: every config intent needs file and change", nil
		}
		if _, err := workspace.CleanRel(file); err != nil {
			return fmt.Sprintf("Error: invalid config intent file %q: %v", ci.File, err), nil
		}
		if intentSeen[file+"\x00"+change] {
			continue
		}
		intentSeen[file+"\x00"+change] = true
		intents = append(intents, model.ConfigIntent{File: file, Change: change})
		if len(intents) >= 30 {
			break
		}
	}
	var alts []model.Alternative
	for _, a := range args.Alternatives {
		name := strings.TrimSpace(a.Name)
		reason := strings.TrimSpace(a.Reason)
		if name == "" || reason == "" {
			continue
		}
		alts = append(alts, model.Alternative{Name: name, Reason: reason})
		if len(alts) >= 10 {
			break
		}
	}
	var notes []string
	seenNote := map[string]bool{}
	for _, n := range args.Notes {
		n = strings.TrimSpace(n)
		if n == "" || seenNote[n] {
			continue
		}
		seenNote[n] = true
		notes = append(notes, n)
		if len(notes) >= 20 {
			break
		}
	}

	sw := model.ServerSoftware{}
	reuse := s.existing != nil &&
		s.existing.ServerSoftware.Loader == s.spec.Loader &&
		s.existing.ServerSoftware.MCVersion == s.spec.MCVersion &&
		s.existing.ServerSoftware.URL != "" &&
		s.existing.ServerSoftware.JavaMajor != 0 &&
		!s.existing.ServerSoftware.Retired()
	if reuse {
		sw = s.existing.ServerSoftware
	} else if s.r.Server != nil {
		resolved, err := s.r.Server.ResolveSoftware(s.ctx, s.spec.Loader, s.spec.MCVersion, "")
		if err != nil {
			sw = model.ServerSoftware{
				Loader:    s.spec.Loader,
				MCVersion: s.spec.MCVersion,
				JavaMajor: server.JavaMajorFor(s.spec.MCVersion),
			}
			notes = append(notes, "Server version will be confirmed when building: "+err.Error())
		} else {
			sw = resolved
			if sw.MCVersion != "" && s.spec.MCVersion != sw.MCVersion {
				s.spec.MCVersion = sw.MCVersion
				_ = s.r.Store.SaveSpec(s.projectID, s.spec)
			}
		}
	} else {
		sw = model.ServerSoftware{
			Loader:    s.spec.Loader,
			MCVersion: s.spec.MCVersion,
			JavaMajor: server.JavaMajorFor(s.spec.MCVersion),
		}
	}

	rev := 1
	if s.existing != nil {
		rev = s.existing.Revision + 1
	}
	plan := &model.Plan{
		ID:             model.NormalizeSlug(s.spec.Name) + "-plan-" + strconv.Itoa(rev),
		Revision:       rev,
		Spec:           s.spec,
		ServerSoftware: sw,
		Installs:       installs,
		Generated:      generated,
		ConfigIntents:  intents,
		Notes:          notes,
		Alternatives:   alts,
		CreatedAt:      time.Now().UTC(),
	}
	if plan.Installs == nil {
		plan.Installs = []model.InstallItem{}
	}
	if plan.Generated == nil {
		plan.Generated = []model.GeneratedItem{}
	}
	if plan.ConfigIntents == nil {
		plan.ConfigIntents = []model.ConfigIntent{}
	}
	if err := s.r.Store.SavePlan(s.projectID, plan); err != nil {
		return "Error: save plan: " + err.Error(), nil
	}
	_ = s.r.Store.SaveSpec(s.projectID, s.spec)
	_ = s.r.Store.UpdateMeta(s.projectID, func(m *model.ProjectMeta) {
		m.Loader = s.spec.Loader
		m.MCVersion = s.spec.MCVersion
		m.Phase = model.PhasePlanned
	})
	s.proposedPlan = plan
	s.done = true
	s.summary = "Plan proposed"
	s.addActivity(fmt.Sprintf("Plan ready: %d plugin/mod install(s), %d generated item(s), %d config change(s)",
		len(installs), len(generated), len(intents)))
	if s.emit != nil {
		s.emit(Event{Kind: "plan", Phase: PhasePlan, Plan: plan})
	}
	b, _ := json.Marshal(map[string]any{"ok": true, "installs": len(installs), "generated": len(generated)})
	return string(b), nil
}
