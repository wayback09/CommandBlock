package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"dev.servebuilder.app/internal/applog"
	"dev.servebuilder.app/internal/backup"
	"dev.servebuilder.app/internal/model"
	"dev.servebuilder.app/internal/server"
)

type BuildVerifyError struct {
	Report  server.CheckReport
	Summary string
}

func (e *BuildVerifyError) Error() string {
	if len(e.Report.Errors) > 0 {
		return "server test start failed: " + e.Report.Errors[0]
	}
	if e.Report.TimedOut {
		return "server did not finish starting in time"
	}
	return "server test start failed"
}

func (r *Runner) Build(ctx context.Context, projectID string, plan *model.Plan, emit EmitFunc, ask AskFunc) (err error) {
	if err := r.Client.Validate(); err != nil {
		return err
	}
	if plan == nil {
		return errors.New("no plan to build")
	}
	spec := plan.Spec
	spec.ApplyDefaults()
	if !spec.Loader.Valid() {
		return fmt.Errorf("invalid server platform %q", spec.Loader)
	}
	if r.Server == nil || r.Runtime == nil || r.Store == nil {
		return errors.New("server tooling is not configured")
	}
	s := &session{
		r:              r,
		ctx:            ctx,
		projectID:      projectID,
		phase:          PhaseBuild,
		emit:           emit,
		ask:            ask,
		spec:           spec,
		plan:           plan,
		allowGenerated: r.AllowGenerated,
		eulaAccepted:   server.EulaAccepted(r.Store, projectID),
	}

	const (
		stageSave  = "Back up your world"
		stageJava  = "Get Java ready"
		stageTest  = "First test start"
		stageSetUp = "AI sets up the server"
		stageCheck = "Final check"
	)
	stageSoftware := "Install " + spec.Loader.Label() + " " + spec.MCVersion
	stagePlugins := fmt.Sprintf("Install %d plugins and mods", len(plan.Installs))
	if len(plan.Installs) == 1 {
		stagePlugins = "Install " + plan.Installs[0].Name
	}
	stages := []string{stageSoftware}
	worlds := backup.For(r.Store, projectID)
	hasWorld := worlds.HasWorld()
	if hasWorld {
		stages = []string{stageSave, stageSoftware}
	}
	if len(plan.Installs) > 0 {
		stages = append(stages, stagePlugins)
	}
	stages = append(stages, stageJava)
	if s.eulaAccepted {
		stages = append(stages, stageTest)
	}
	stages = append(stages, stageSetUp)
	if s.eulaAccepted {
		stages = append(stages, stageCheck)
	}
	s.steps = newStepper(emit, PhaseBuild, stages...)
	defer func() { s.steps.finish(err) }()
	if hasWorld {
		s.steps.next(stageSave)
		if err := s.backUp(worlds); err != nil {
			return err
		}
	}
	s.steps.next(stageSoftware)
	s.keepCurrentVersion()
	defer func() {
		if err != nil {
			s.saveVersion("A build that was not finished", "")
		}
	}()

	if plan.ServerSoftware.URL == "" || plan.ServerSoftware.Retired() {
		emitStatus(emit, PhaseBuild, "Resolving "+spec.Loader.Label()+" "+spec.MCVersion)
		resolved, err := r.Server.ResolveSoftware(ctx, spec.Loader, spec.MCVersion, plan.ServerSoftware.LoaderVersion)
		if err != nil {
			return fmt.Errorf("resolve server software: %w", err)
		}
		plan.ServerSoftware = resolved
		if resolved.MCVersion != "" && spec.MCVersion != resolved.MCVersion {
			spec.MCVersion = resolved.MCVersion
			plan.Spec.MCVersion = resolved.MCVersion
		}
		_ = r.Store.SavePlan(projectID, plan)
		_ = r.Store.SaveSpec(projectID, spec)
	}

	emitStatus(emit, PhaseBuild, "Preparing server settings")
	if _, err := server.EnsureServerProperties(r.Store, projectID, spec); err != nil {
		return fmt.Errorf("prepare server.properties: %w", err)
	}

	// Install server software unless a matching install is already present.
	var swState model.SoftwareState
	readErr := r.Store.ReadStateJSON(projectID, "software.json", &swState)
	needInstall := readErr != nil || swState.Loader != plan.ServerSoftware.Loader || swState.MCVersion != plan.ServerSoftware.MCVersion
	if plan.ServerSoftware.LoaderVersion != "" && swState.LoaderVersion != plan.ServerSoftware.LoaderVersion {
		needInstall = true
	}
	if !needInstall {
		if p, err := r.Store.WorkspacePath(projectID, swState.LaunchFile); err != nil {
			needInstall = true
		} else if _, err := os.Stat(p); err != nil {
			needInstall = true
		}
	}
	var lastProgress time.Time
	number, count := 0, 0 // which file of how many
	emitProgress := func(p server.Progress) {
		if p.Total > 0 && p.Done < p.Total && time.Since(lastProgress) < 600*time.Millisecond {
			return
		}
		lastProgress = time.Now()
		msg := p.Message
		if msg == "" {
			msg = p.Stage
		}
		applog.Status(PhaseBuild, msg)
		p.Message = msg
		s.steps.download(p, number, count)
	}
	if needInstall {
		emitStatus(emit, PhaseBuild, "Installing "+plan.ServerSoftware.Loader.Label()+" "+plan.ServerSoftware.MCVersion)
		var err error
		swState, err = r.Server.InstallSoftware(ctx, r.Store, projectID, plan.ServerSoftware, emitProgress)
		if err != nil {
			return fmt.Errorf("install server software: %w", err)
		}
	} else {
		emitStatus(emit, PhaseBuild, plan.ServerSoftware.Loader.Label()+" "+plan.ServerSoftware.MCVersion+" already installed")
	}
	if err := server.FetchVanilla(ctx, r.Server.Client, r.Store.WorkspaceDir(projectID), swState.LaunchFile, emitProgress); err != nil {
		return fmt.Errorf("download Minecraft: %w", err)
	}
	s.swState = swState
	if s.swState.JavaMajor == 0 {
		s.swState.JavaMajor = server.JavaMajorFor(spec.MCVersion)
	}

	if len(plan.Installs) > 0 {
		s.steps.next(stagePlugins)
		emitStatus(emit, PhaseBuild, "Installing requested plugins/mods")
		count = len(plan.Installs)
		current := ""
		installed, err := server.InstallPlanItems(ctx, r.Server.Client, r.Store, projectID, plan, func(p server.Progress) {
			if p.Path != current {
				current = p.Path
				number++
			}
			emitProgress(p)
		})
		number, count = 0, 0
		if err != nil {
			return fmt.Errorf("install plugins/mods: %w", err)
		}
		if len(installed) > 0 {
			s.addActivity(fmt.Sprintf("Installed %d plugin/mod jar(s)", len(installed)))
		}
	}

	removed, err := server.PruneManagedJars(r.Store, projectID, plan)
	if err != nil {
		return fmt.Errorf("remove plugins/mods that left the plan: %w", err)
	}
	if len(removed) > 0 {
		s.addActivity("Removed jars no longer in the plan: " + strings.Join(removed, ", "))
	}

	s.steps.next(stageJava)
	emitStatus(emit, PhaseBuild, "Preparing Java "+strconv.Itoa(s.swState.JavaMajor))
	ensureJava := r.Runtime.EnsureJava
	if len(plan.Generated) > 0 {
		ensureJava = r.Runtime.EnsureJDK // compiling needs the full kit, so fetch only that
	}
	jr, err := ensureJava(ctx, s.swState.JavaMajor, emitProgress)
	if err != nil {
		return err
	}
	s.javaPath = jr.JavaPath

	if len(plan.Generated) > 0 {
		if r.Generator == nil {
			return errors.New("plugin generator is not configured")
		}
		for _, g := range plan.Generated {
			if g.Platform == "" {
				g.Platform = spec.Loader
			}
			if g.Target == "" {
				g.Target = g.Platform.TargetDir()
			}
			if err := r.Generator.Scaffold(r.Store.WorkspaceDir(projectID), g, swState); err != nil {
				return fmt.Errorf("prepare generated item %s: %w", g.Name, err)
			}
		}
		s.addActivity(fmt.Sprintf("Prepared %d generated project(s) under plugins-src", len(plan.Generated)))
	}

	var dry *server.CheckReport
	if saved := s.savedFirstStart(); s.eulaAccepted && saved != nil {
		dry = saved // an earlier build of this plan got this far
	} else if s.eulaAccepted {
		s.steps.next(stageTest)
		emitStatus(emit, PhaseBuild, "Test-starting the server to generate default configs")
		rep, cerr := s.runCheck(0)
		if cerr != nil {
			if errors.Is(cerr, server.ErrEulaRequired) {
				s.eulaAccepted = false
			} else if ctx.Err() != nil {
				return ctx.Err()
			} else {
				rep = server.CheckReport{Errors: []string{cerr.Error()}, LogExcerpt: cerr.Error()}
				s.lastCheck = &rep
			}
		}
		dry = &rep
		s.saveFirstStart(rep)
	} else {
		s.addActivity("Minecraft EULA not accepted yet — skipping the default-config test start")
	}

	messages := []Message{
		{Role: "system", Content: buildPrompt(spec, plan, swState, s.eulaAccepted, dry) + s.historyNote()},
		{Role: "user", Content: "Configure the server workspace now, write and compile any generated items, then call finish_phase with a short summary."},
	}
	tools := buildTools()
	s.steps.next(stageSetUp)
	s.done = false
	s.summary = ""
	if _, err := s.toolLoop(messages, tools, r.maxIter()); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("configure server: %w", err)
	}
	if !s.done {
		return errors.New("the AI stopped before finishing the configuration")
	}

	if s.eulaAccepted {
		s.steps.next(stageCheck)
		emitStatus(emit, PhaseBuild, "Checking that the server starts cleanly")
		report, cerr := s.runCheck(0)
		if cerr != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if !errors.Is(cerr, server.ErrEulaRequired) {
				report.Errors = append(report.Errors, cerr.Error())
			}
		}
		s.saveChecked(report)
		for attempt := 0; attempt < 2 && (!report.Ready || len(report.Errors) > 0); attempt++ {
			s.steps.next("Fix startup problems")
			emitStatus(emit, PhaseBuild, fmt.Sprintf("Fixing startup problems (attempt %d)", attempt+1))
			s.done = false
			s.summary = ""
			repairMessages := []Message{
				{Role: "system", Content: repairPrompt(spec, plan, report) + s.sinceLastWorking()},
				{Role: "user", Content: "Fix the startup problems now using the tools, then call finish_phase."},
			}
			if _, rerr := s.toolLoop(repairMessages, tools, 12); rerr != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return fmt.Errorf("repair server configuration: %w", rerr)
			}
			report, cerr = s.runCheck(0)
			if cerr != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if errors.Is(cerr, server.ErrEulaRequired) {
					s.eulaAccepted = false
					break
				}
				report.Errors = append(report.Errors, cerr.Error())
			}
			s.saveChecked(report)
		}
		if s.eulaAccepted && report.Ready && len(report.Errors) > 0 {
			s.addActivity(fmt.Sprintf("The server starts, but still logs %d error line(s). First: %s", len(report.Errors), trimText(report.Errors[0], 200)))
		}
		if s.eulaAccepted && !report.Ready {
			summary := "Server verification needs more work"
			if len(report.Errors) > 0 {
				summary += ": " + report.Errors[0]
			}
			s.addActivity(summary)
			return &BuildVerifyError{Report: report, Summary: summary}
		}
	}

	now := time.Now().UTC()
	if plan.ApprovedAt == nil {
		plan.ApprovedAt = &now
	}
	plan.Spec = spec
	if err := r.Store.SavePlan(projectID, plan); err != nil {
		return err
	}
	if err := r.Store.UpdateMeta(projectID, func(m *model.ProjectMeta) {
		m.Loader = spec.Loader
		m.MCVersion = spec.MCVersion
		m.Phase = model.PhaseReady
	}); err != nil {
		return err
	}
	s.saveVersion(s.summary, "") // now with the finished plan
	emitStatus(emit, PhaseBuild, "Server build complete")
	return nil
}

// backUp saves the world before the AI changes the server. Without a backup the
// work goes on, except when another Minecraft would convert the world for good.
func (s *session) backUp(worlds *backup.Set) error {
	_, err := worlds.CreateIfChanged(s.ctx, backup.BeforeChanges, func(done, total int64) {
		s.steps.update(fmt.Sprintf("%d of %d MB", done>>20, total>>20), float64(done)/float64(max(total, 1)))
	})
	if err == nil {
		return nil
	}
	if s.ctx.Err() != nil {
		return s.ctx.Err()
	}
	var sw model.SoftwareState
	if s.r.Store.ReadStateJSON(s.projectID, "software.json", &sw) == nil && (sw.Loader != s.spec.Loader || sw.MCVersion != s.spec.MCVersion) {
		return fmt.Errorf("back up the world before changing the Minecraft version: %w", err)
	}
	s.addActivity("Could not back up the world: " + err.Error())
	return nil
}

const firstStartFile = "first-start.json"

type firstStart struct {
	Key    string             `json:"key"`
	Report server.CheckReport `json:"report"`
}

// firstStartKey changes whenever the software or the plugins do.
func (s *session) firstStartKey() string {
	parts := []string{s.plan.ServerSoftware.URL, s.swState.LoaderVersion}
	for _, it := range s.plan.Installs {
		parts = append(parts, it.DownloadURL)
	}
	return strings.Join(parts, "\n")
}

// savedFirstStart returns the report of a successful first start of the same
// setup, so trying a failed build again does not repeat that slow step.
func (s *session) savedFirstStart() *server.CheckReport {
	var saved firstStart
	if s.r.Store.ReadStateJSON(s.projectID, firstStartFile, &saved) != nil || !saved.Report.Ready || saved.Key != s.firstStartKey() {
		return nil
	}
	return &saved.Report
}

func (s *session) saveFirstStart(rep server.CheckReport) {
	if rep.Ready {
		_ = s.r.Store.WriteStateJSON(s.projectID, firstStartFile, firstStart{Key: s.firstStartKey(), Report: rep})
	}
}

func buildTools() []Tool {
	return []Tool{
		askUserTool(),
		listDirTool(),
		readFileTool(),
		searchWorkspaceTool(),
		writeFileTool(),
		editFileTool(),
		validateConfigTool(),
		buildGeneratedTool(),
		runServerCheckTool(),
		viewHistoryTool(),
		compareVersionTool(),
		restoreFileTool(),
		finishPhaseTool(),
	}
}

func (s *session) runCheck(timeout time.Duration) (server.CheckReport, error) {
	if !server.EulaAccepted(s.r.Store, s.projectID) {
		return server.CheckReport{}, server.ErrEulaRequired
	}
	if timeout <= 0 {
		if s.r.CheckTimeout > 0 {
			timeout = s.r.CheckTimeout
		} else if s.spec.Loader == model.LoaderPaper {
			timeout = 3 * time.Minute
		} else {
			timeout = 5 * time.Minute
		}
	}
	if s.javaPath == "" {
		jr, err := s.r.Runtime.EnsureJava(s.ctx, s.swState.JavaMajor, nil)
		if err != nil {
			return server.CheckReport{}, err
		}
		s.javaPath = jr.JavaPath
	}
	report, err := server.RunCheck(s.ctx, s.r.Store.WorkspaceDir(s.projectID), s.javaPath, s.swState, s.spec.MemoryMB, timeout, s.steps.consoleLine)
	if err != nil {
		if errors.Is(err, server.ErrEulaRequired) {
			s.eulaAccepted = false
			return report, err
		}
		if s.ctx.Err() != nil {
			return report, s.ctx.Err()
		}
		report.Errors = append(report.Errors, err.Error())
		report.LogExcerpt = err.Error()
	}
	s.lastCheck = &report
	if report.Ready && len(report.Errors) == 0 {
		s.addActivity("Test start: server loaded cleanly")
	} else if report.Ready {
		s.addActivity(fmt.Sprintf("Test start: server loaded with %d error line(s)", len(report.Errors)))
	} else if report.TimedOut {
		s.addActivity("Test start: server did not finish starting in time")
	} else {
		first := "unknown error"
		if len(report.Errors) > 0 {
			first = report.Errors[0]
		}
		s.addActivity("Test start failed: " + trimText(first, 220))
	}
	return report, nil
}

func (s *session) toolBuildGenerated(rawArgs string) (string, error) {
	var args struct {
		Slug string `json:"slug"`
	}
	if err := unmarshalArgs(rawArgs, &args); err != nil {
		return "Error: " + err.Error(), nil
	}
	slug := strings.ToLower(strings.TrimSpace(args.Slug))
	if !model.ValidSlug(slug) {
		return "Error: invalid slug", nil
	}
	inPlan := false
	if s.plan != nil {
		for _, g := range s.plan.Generated {
			if g.Slug == slug {
				inPlan = true
				break
			}
		}
	}
	if !inPlan {
		return "Error: generated item " + slug + " is not in the approved plan", nil
	}
	if s.r.Generator == nil {
		return "Error: the plugin generator is not configured", nil
	}
	emitStatus(s.emit, s.phase, "Compiling generated item "+slug)
	builder := *s.r.Generator // shared by every server, so report through a copy
	builder.Emit = func(p server.Progress) { s.steps.download(p, 0, 0) }
	res, err := builder.BuildAndInstall(s.ctx, s.r.Store, s.projectID, slug)
	out := map[string]any{}
	if err != nil {
		if s.ctx.Err() != nil {
			return "", s.ctx.Err()
		}
		out["ok"] = false
		out["error"] = err.Error()
		out["output"] = trimOutput(res.Output, 9000)
		s.addActivity("Generated item " + slug + " did not compile yet; the AI will fix the errors")
	} else {
		out["ok"] = true
		out["jar"] = res.JARPath
		out["output"] = trimOutput(res.Output, 2500)
		s.addActivity("Compiled generated item " + slug + " → " + res.JARPath)
	}
	b, _ := json.Marshal(out)
	return string(b), nil
}

func trimOutput(s string, max int) string {
	s = strings.TrimRight(s, "\n")
	if len(s) > max {
		s = s[len(s)-max:]
	}
	return s
}

func (s *session) toolRunServerCheck(rawArgs string) (string, error) {
	if strings.TrimSpace(rawArgs) != "" {
		var args map[string]any
		_ = unmarshalArgs(rawArgs, &args)
	}
	if !server.EulaAccepted(s.r.Store, s.projectID) {
		return "Error: the Minecraft EULA has not been accepted yet, so the server cannot be test-started. Do not edit eula.txt; configure files and call finish_phase.", nil
	}
	report, err := s.runCheck(0)
	if err != nil {
		if s.ctx.Err() != nil {
			return "", s.ctx.Err()
		}
		if errors.Is(err, server.ErrEulaRequired) {
			return "Error: the Minecraft EULA has not been accepted yet.", nil
		}
		return "Error: " + err.Error(), nil
	}
	b, _ := json.Marshal(map[string]any{
		"ready":       report.Ready,
		"timed_out":   report.TimedOut,
		"errors":      report.Errors,
		"warnings":    headStrings(report.Warnings, 10),
		"log_excerpt": report.LogExcerpt,
	})
	return string(b), nil
}
