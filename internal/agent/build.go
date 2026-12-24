package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"dev.servebuilder.app/internal/applog"
	"dev.servebuilder.app/internal/model"
	"dev.servebuilder.app/internal/server"
	"dev.servebuilder.app/internal/workspace"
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
	s.steps.next(stageSoftware)
	defer func() { s.steps.finish(err) }()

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
		{Role: "system", Content: buildPrompt(spec, plan, swState, s.eulaAccepted, dry)},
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
		for attempt := 0; attempt < 2 && (!report.Ready || len(report.Errors) > 0); attempt++ {
			s.steps.next("Fix startup problems")
			emitStatus(emit, PhaseBuild, fmt.Sprintf("Fixing startup problems (attempt %d)", attempt+1))
			s.done = false
			s.summary = ""
			repairMessages := []Message{
				{Role: "system", Content: repairPrompt(spec, plan, report)},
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
	emitStatus(emit, PhaseBuild, "Server build complete")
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

var sourceExts = map[string]bool{
	".java": true, ".kt": true, ".kts": true, ".gradle": true, ".xml": true, ".json": true,
	".yml": true, ".yaml": true, ".toml": true, ".properties": true, ".txt": true, ".md": true,
	".cfg": true, ".conf": true, ".ini": true,
}

var binaryExts = map[string]bool{
	".jar": true, ".zip": true, ".class": true, ".png": true, ".jpg": true, ".jpeg": true, ".gif": true,
	".dat": true, ".mca": true, ".db": true, ".sqlite": true, ".bin": true, ".exe": true, ".dll": true, ".so": true,
	".tar": true, ".gz": true, ".7z": true, ".webp": true, ".pdf": true,
}

func (s *session) workspaceDir() string { return s.r.Store.WorkspaceDir(s.projectID) }

func (s *session) toolListDir(rawArgs string) (string, error) {
	var args struct {
		Path string `json:"path"`
	}
	if err := unmarshalArgs(rawArgs, &args); err != nil {
		return "Error: " + err.Error(), nil
	}
	p := strings.TrimSpace(args.Path)
	rootAbs := s.workspaceDir()
	display := "."
	if p != "" && p != "." {
		clean, err := workspace.CleanRel(p)
		if err != nil {
			return "Error: " + err.Error(), nil
		}
		if workspace.IsRuntimePath(clean) {
			return "Error: runtime and server-data folders cannot be inspected: " + clean, nil
		}
		abs, err := s.r.Store.WorkspacePath(s.projectID, clean)
		if err != nil {
			return "Error: " + err.Error(), nil
		}
		rootAbs = abs
		display = clean
	}
	entries, err := os.ReadDir(rootAbs)
	if err != nil {
		return "Error: " + err.Error(), nil
	}
	sort.Slice(entries, func(i, j int) bool {
		di, dj := entries[i].IsDir(), entries[j].IsDir()
		if di != dj {
			return di
		}
		return strings.ToLower(entries[i].Name()) < strings.ToLower(entries[j].Name())
	})
	type entryOut struct {
		Name string `json:"name"`
		Dir  bool   `json:"dir"`
		Size int64  `json:"size,omitempty"`
	}
	out := make([]entryOut, 0, len(entries))
	for _, e := range entries {
		info, _ := e.Info()
		var size int64
		if info != nil && !e.IsDir() {
			size = info.Size()
		}
		out = append(out, entryOut{Name: e.Name(), Dir: e.IsDir(), Size: size})
		if len(out) >= 200 {
			break
		}
	}
	s.addActivity("Listed folder " + display)
	b, _ := json.Marshal(map[string]any{"path": display, "entries": out})
	return string(b), nil
}

func (s *session) toolReadFile(rawArgs string) (string, error) {
	var args struct {
		Path   string `json:"path"`
		Offset int    `json:"offset"`
		Limit  int    `json:"limit"`
	}
	if err := unmarshalArgs(rawArgs, &args); err != nil {
		return "Error: " + err.Error(), nil
	}
	clean, err := workspace.CleanRel(args.Path)
	if err != nil {
		return "Error: " + err.Error(), nil
	}
	if workspace.IsRuntimePath(clean) {
		return "Error: runtime and server-data folders cannot be read: " + clean, nil
	}
	if binaryExts[strings.ToLower(path.Ext(clean))] {
		return "Error: binary files cannot be read: " + clean, nil
	}
	abs, err := s.r.Store.WorkspacePath(s.projectID, clean)
	if err != nil {
		return "Error: " + err.Error(), nil
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "Error: " + err.Error(), nil
	}
	if !info.Mode().IsRegular() {
		return "Error: not a regular file: " + clean, nil
	}
	offset := args.Offset
	if offset <= 0 {
		offset = 1
	}
	limit := args.Limit
	if limit <= 0 {
		limit = 300
	}
	if limit > 800 {
		limit = 800
	}
	f, err := os.Open(abs)
	if err != nil {
		return "Error: " + err.Error(), nil
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	var lines []string
	lineNo := 0
	total := 0
	for sc.Scan() {
		lineNo++
		total = lineNo
		if lineNo < offset {
			continue
		}
		if len(lines) < limit {
			l := strings.TrimRight(sc.Text(), "\r")
			if len(l) > 4000 {
				l = l[:4000] + "…"
			}
			lines = append(lines, l)
		}
	}
	if err := sc.Err(); err != nil {
		return "Error: " + err.Error(), nil
	}
	if len(lines) == 0 && offset > total {
		return "", nil
	}
	out := strings.Join(lines, "\n")
	if offset+len(lines)-1 < total {
		out += fmt.Sprintf("\n[truncated: showed %d line(s); file continues]", len(lines))
	}
	return out, nil
}

func (s *session) toolSearchWorkspace(rawArgs string) (string, error) {
	var args struct {
		Query string `json:"query"`
		Path  string `json:"path"`
		Limit int    `json:"limit"`
	}
	if err := unmarshalArgs(rawArgs, &args); err != nil {
		return "Error: " + err.Error(), nil
	}
	query := strings.ToLower(strings.TrimSpace(args.Query))
	if query == "" {
		return "Error: query is required", nil
	}
	limit := args.Limit
	if limit <= 0 {
		limit = 30
	}
	if limit > 80 {
		limit = 80
	}
	rootAbs := s.workspaceDir()
	if p := strings.TrimSpace(args.Path); p != "" && p != "." {
		clean, err := workspace.CleanRel(p)
		if err != nil {
			return "Error: " + err.Error(), nil
		}
		if workspace.IsRuntimePath(clean) {
			return "Error: runtime and server-data folders cannot be searched: " + clean, nil
		}
		rootAbs, err = s.r.Store.WorkspacePath(s.projectID, clean)
		if err != nil {
			return "Error: " + err.Error(), nil
		}
	}
	var matches []string
	stop := errors.New("stop")
	_ = filepath.WalkDir(rootAbs, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, rerr := filepath.Rel(s.workspaceDir(), p)
		if rerr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		if d.IsDir() {
			lower := strings.ToLower(d.Name())
			if workspace.IsRuntimePath(rel) || lower == "node_modules" || lower == "build" && strings.Contains(rel, "plugins-src/") || lower == ".gradle" {
				return filepath.SkipDir
			}
			return nil
		}
		if len(matches) >= limit {
			return stop
		}
		if d.Type()&fs.ModeSymlink != 0 || !d.Type().IsRegular() {
			return nil
		}
		if binaryExts[strings.ToLower(path.Ext(rel))] {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil || info.Size() > 256*1024 {
			return nil
		}
		f, oerr := os.Open(p)
		if oerr != nil {
			return nil
		}
		defer f.Close()
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 32*1024), 256*1024)
		lineNo := 0
		for sc.Scan() && len(matches) < limit {
			lineNo++
			line := sc.Text()
			if strings.Contains(strings.ToLower(line), query) {
				matches = append(matches, fmt.Sprintf("%s:%d: %s", rel, lineNo, trimText(line, 200)))
			}
		}
		return nil
	})
	if len(matches) == 0 {
		return "No matches.", nil
	}
	return strings.Join(matches, "\n"), nil
}

func (s *session) saveWorkspaceFile(rel, content string) (ok bool, msg string) {
	clean, err := workspace.CleanRel(rel)
	if err != nil {
		return false, "Error: " + err.Error()
	}
	if workspace.IsRuntimePath(clean) {
		return false, "Error: runtime and server-data files cannot be written: " + clean
	}
	if strings.ContainsRune(content, 0) {
		return false, "Error: content contains NUL bytes"
	}
	if len(content) > 1<<20 {
		return false, "Error: content is too large (max 1 MB)"
	}
	ext := strings.ToLower(path.Ext(clean))
	lowerClean := strings.ToLower(clean)
	inSource := strings.HasPrefix(lowerClean, "plugins-src/")
	if inSource {
		if ext == ".jar" || ext == ".class" || ext == ".zip" || binaryExts[ext] {
			return false, "Error: binary files cannot be written in generated sources"
		}
		if !sourceExts[ext] && path.Base(clean) != "commandblock.json" {
			return false, "Error: file type " + ext + " is not allowed in generated sources"
		}
	} else {
		switch lowerClean {
		case "eula.txt", "server.jar", "run.sh", "run.bat", "user_jvm_args.txt":
			return false, "Error: " + clean + " is managed by CommandBlock and cannot be edited"
		}
		if ext == ".jar" || ext == ".zip" || ext == ".class" || ext == ".bat" || ext == ".sh" || ext == ".exe" || binaryExts[ext] {
			return false, "Error: jar/binary/launcher files cannot be written"
		}
		if !server.IsConfigPath(clean) {
			return false, "Error: only config files can be written outside plugins-src: " + clean
		}
		if err := server.ValidateConfig(clean, []byte(content)); err != nil {
			return false, "Error: " + err.Error()
		}
	}
	abs, err := s.r.Store.WorkspacePath(s.projectID, clean)
	if err != nil {
		return false, "Error: " + err.Error()
	}
	if !inSource {
		if backup, err := s.r.Store.BackupFile(s.projectID, clean); err == nil && backup != "" {
			_ = backup
		}
	}
	if err := workspace.WriteFileAtomic(abs, []byte(content), 0o644); err != nil {
		return false, "Error: " + err.Error()
	}
	if !inSource {
		if err := s.r.Store.RecordManaged(s.projectID, clean, "config", "agent"); err != nil {
			return false, "Error: record config: " + err.Error()
		}
	}
	s.addActivity("Edited " + clean)
	return true, "ok"
}

func (s *session) toolWriteFile(rawArgs string) (string, error) {
	var args struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if err := unmarshalArgs(rawArgs, &args); err != nil {
		return "Error: " + err.Error(), nil
	}
	if strings.TrimSpace(args.Path) == "" {
		return "Error: path is required", nil
	}
	_, msg := s.saveWorkspaceFile(args.Path, args.Content)
	return msg, nil
}

func (s *session) toolEditFile(rawArgs string) (string, error) {
	var args struct {
		Path       string `json:"path"`
		OldString  string `json:"old_string"`
		NewString  string `json:"new_string"`
		ReplaceAll bool   `json:"replace_all"`
	}
	if err := unmarshalArgs(rawArgs, &args); err != nil {
		return "Error: " + err.Error(), nil
	}
	clean, err := workspace.CleanRel(args.Path)
	if err != nil {
		return "Error: " + err.Error(), nil
	}
	if workspace.IsRuntimePath(clean) || binaryExts[strings.ToLower(path.Ext(clean))] {
		return "Error: this file cannot be edited: " + clean, nil
	}
	abs, err := s.r.Store.WorkspacePath(s.projectID, clean)
	if err != nil {
		return "Error: " + err.Error(), nil
	}
	if args.OldString == "" {
		return "Error: old_string must not be empty", nil
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return "Error: " + err.Error(), nil
	}
	if len(data) > 2<<20 {
		return "Error: file is too large to edit", nil
	}
	content := string(data)
	count := strings.Count(content, args.OldString)
	if count == 0 {
		return "Error: old_string was not found in " + clean, nil
	}
	if count > 1 && !args.ReplaceAll {
		return fmt.Sprintf("Error: old_string matches %d times in %s; include more surrounding text or set replace_all=true", count, clean), nil
	}
	var updated string
	if args.ReplaceAll {
		updated = strings.ReplaceAll(content, args.OldString, args.NewString)
	} else {
		updated = strings.Replace(content, args.OldString, args.NewString, 1)
	}
	_, msg := s.saveWorkspaceFile(clean, updated)
	return msg, nil
}

func (s *session) toolValidateConfig(rawArgs string) (string, error) {
	var args struct {
		Path string `json:"path"`
	}
	if err := unmarshalArgs(rawArgs, &args); err != nil {
		return "Error: " + err.Error(), nil
	}
	clean, err := workspace.CleanRel(args.Path)
	if err != nil {
		return "Error: " + err.Error(), nil
	}
	if workspace.IsRuntimePath(clean) {
		return "Error: runtime and server-data files cannot be read: " + clean, nil
	}
	abs, err := s.r.Store.WorkspacePath(s.projectID, clean)
	if err != nil {
		return "Error: " + err.Error(), nil
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return "Error: " + err.Error(), nil
	}
	if err := server.ValidateConfig(clean, data); err != nil {
		return "Error: " + err.Error(), nil
	}
	return "ok", nil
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
