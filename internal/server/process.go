package server

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"dev.servebuilder.app/internal/applog"
	"dev.servebuilder.app/internal/model"
	"dev.servebuilder.app/internal/workspace"
)

type ServerStatus struct {
	Running   bool      `json:"running"`
	Starting  bool      `json:"starting"`
	Ready     bool      `json:"ready"`
	ExitCode  *int      `json:"exit_code,omitempty"`
	LastError string    `json:"last_error,omitempty"`
	StartedAt time.Time `json:"started_at,omitempty"`
}

type Runner struct {
	mu       sync.Mutex
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	lines    []string
	maxLines int
	status   ServerStatus
	errors   []string
	onLine   func(string)
	onStatus func(ServerStatus)
	done     chan struct{}
	doneOnce sync.Once
	stopping bool
	saved    chan struct{} // gets a value when the server has saved its worlds
}

func NewRunner(onLine func(string), onStatus func(ServerStatus)) *Runner {
	return &Runner{
		maxLines: 2000,
		saved:    make(chan struct{}, 1),
		onLine:   onLine,
		onStatus: onStatus,
	}
}

func memoryArgs(memoryMB int) (string, string) {
	if memoryMB < 512 {
		memoryMB = 512
	}
	xms := memoryMB / 2
	if xms < 256 {
		xms = 256
	}
	return fmt.Sprintf("-Xms%dM", xms), fmt.Sprintf("-Xmx%dM", memoryMB)
}

func envWith(javaPath string) []string {
	var out []string
	javaHome := filepath.Dir(filepath.Dir(javaPath))
	binDir := filepath.Dir(javaPath)
	pathKey := "PATH"
	sep := ":"
	if runtime.GOOS == "windows" {
		pathKey = "Path"
		sep = ";"
	}
	pathPrefix := strings.ToUpper(pathKey) + "="
	for _, kv := range os.Environ() {
		upper := strings.ToUpper(kv)
		if strings.HasPrefix(upper, "JAVA_HOME=") || strings.HasPrefix(upper, pathPrefix) || strings.HasPrefix(kv, pathKey+"=") {
			continue
		}
		out = append(out, kv)
	}
	oldPath := os.Getenv("PATH")
	out = append(out, "JAVA_HOME="+javaHome)
	out = append(out, pathKey+"="+binDir+sep+oldPath)
	return out
}

func (r *Runner) Start(dir, javaPath string, sw model.SoftwareState, memoryMB int) error {
	if !EulaAcceptedDir(dir) {
		return ErrEulaRequired
	}
	r.mu.Lock()
	if r.status.Running {
		r.mu.Unlock()
		return errors.New("server is already running")
	}
	r.mu.Unlock()

	wantMB := memoryMB
	memoryMB = localMemory(memoryMB, systemMemoryMB())
	xms, xmx := memoryArgs(memoryMB)
	var name string
	var args []string
	switch sw.LaunchKind {
	case model.LaunchJar:
		if sw.LaunchFile == "" {
			return errors.New("no server jar configured")
		}
		name = javaPath
		args = []string{xms, xmx, "-jar", sw.LaunchFile, "nogui"}
	case model.LaunchScript:
		launch := sw.LaunchFile
		if launch == "" {
			launch = "run.sh"
		}
		jvmArgsPath := filepath.Join(dir, "user_jvm_args.txt")
		if _, err := os.Stat(jvmArgsPath); err == nil {
			content := "# Managed by CommandBlock\n" + xms + "\n" + xmx + "\n"
			if err := workspace.WriteFileAtomic(jvmArgsPath, []byte(content), 0o644); err != nil {
				return err
			}
		}
		if runtime.GOOS == "windows" {
			name = "cmd.exe"
			args = []string{"/c", launch, "nogui"}
		} else {
			p := filepath.Join(dir, launch)
			_ = os.Chmod(p, 0o755)
			name = "/bin/sh"
			args = []string{launch, "nogui"}
		}
	default:
		return fmt.Errorf("unknown launch kind %q", sw.LaunchKind)
	}

	cmd := exec.Command(name, args...)
	ownProcessGroup(cmd)
	cmd.Dir = dir
	cmd.Env = envWith(javaPath)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		applog.Error("server", "could not start", "dir", dir, "command", strings.Join(cmd.Args, " "), "error", err)
		return err
	}
	applog.Info("server", "started", "pid", cmd.Process.Pid, "dir", dir, "command", strings.Join(cmd.Args, " "))
	done := make(chan struct{})
	var pipes sync.WaitGroup
	pipes.Add(2)
	r.mu.Lock()
	r.cmd = cmd
	r.stdin = stdin
	r.done = done
	r.doneOnce = sync.Once{}
	r.stopping = false
	r.lines = nil
	r.errors = nil
	r.status = ServerStatus{Running: true, Starting: true, StartedAt: time.Now()}
	st := r.status
	r.mu.Unlock()
	if r.onStatus != nil {
		r.onStatus(st)
	}
	if memoryMB < wantMB {
		r.handleLine(fmt.Sprintf("[CommandBlock] This computer cannot spare %d MB, so the server gets %d MB here.", wantMB, memoryMB))
	}
	go r.scanPipe(stdout, &pipes)
	go r.scanPipe(stderr, &pipes)
	go r.wait(cmd, done, &pipes)
	return nil
}

func (r *Runner) scanPipe(rd io.Reader, wg *sync.WaitGroup) {
	defer wg.Done()
	sc := bufio.NewScanner(rd)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		r.handleLine(sc.Text())
	}
}

func isReadyLine(line string) bool {
	return strings.Contains(line, "Done (") && (strings.Contains(line, "For help") || strings.Contains(line, "help"))
}

// harmlessErrors are error lines that say nothing about the server's setup:
// failed update checks and advice to plugin authors.
var harmlessErrors = []string{"[PAPERVERSIONFETCHER]", "ERROR OBTAINING VERSION INFORMATION", "NAG AUTHOR(S)"}

func isErrorLine(line string) bool {
	upper := strings.ToUpper(line)
	for _, s := range []string{"COULD NOT LOAD", "FAILED TO START", "UNSUPPORTEDCLASSVERSIONERROR", "FAILED TO BIND"} {
		if strings.Contains(upper, s) {
			return true
		}
	}
	// Info and warning lines often mention errors in passing.
	if strings.Contains(upper, "INFO]") || strings.Contains(upper, "WARN]") {
		return false
	}
	for _, s := range harmlessErrors {
		if strings.Contains(upper, s) {
			return false
		}
	}
	return strings.Contains(upper, "ERROR") || strings.Contains(upper, "EXCEPTION") || strings.Contains(upper, "CAUSED BY:")
}

func isWarningLine(line string) bool {
	return strings.Contains(strings.ToUpper(line), "WARN")
}

func trimLine(line string) string {
	line = strings.TrimRight(line, "\r")
	if len(line) > 1200 {
		line = line[:1200] + "…"
	}
	return line
}

func (r *Runner) handleLine(line string) {
	line = trimLine(line)
	applog.Info("console", line)
	r.mu.Lock()
	r.lines = append(r.lines, line)
	if len(r.lines) > r.maxLines {
		r.lines = r.lines[len(r.lines)-r.maxLines:]
	}
	changed := false
	if !r.status.Ready && isReadyLine(line) {
		r.status.Ready = true
		r.status.Starting = false
		changed = true
	}
	if isErrorLine(line) {
		r.errors = append(r.errors, line)
		if len(r.errors) > 40 {
			r.errors = r.errors[len(r.errors)-40:]
		}
		r.status.LastError = line
		changed = true
	}
	st := r.status
	r.mu.Unlock()
	if strings.Contains(line, "Saved the game") && !strings.Contains(line, "<") { // not a player saying so
		select {
		case r.saved <- struct{}{}:
		default:
		}
	}
	if r.onLine != nil {
		r.onLine(line)
	}
	if changed && r.onStatus != nil {
		r.onStatus(st)
	}
}

func (r *Runner) wait(cmd *exec.Cmd, done chan struct{}, pipes *sync.WaitGroup) {
	pipes.Wait()
	err := cmd.Wait()
	code := 0
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		} else {
			code = 1
		}
	}
	applog.Info("server", "exited", "pid", cmd.Process.Pid, "code", code)
	r.mu.Lock()
	r.status.Running = false
	r.status.Starting = false
	if r.status.LastError == "" && !r.status.Ready {
		r.status.LastError = fmt.Sprintf("Server exited with code %d before finishing startup", code)
	}
	r.status.ExitCode = &code
	st := r.status
	r.mu.Unlock()
	r.doneOnce.Do(func() { close(done) })
	if r.onStatus != nil {
		r.onStatus(st)
	}
}

func (r *Runner) Status() ServerStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.status
}

func (r *Runner) Errors() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.errors...)
}

func (r *Runner) Lines(n int) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if n <= 0 || n > len(r.lines) {
		n = len(r.lines)
	}
	out := make([]string, n)
	copy(out, r.lines[len(r.lines)-n:])
	return out
}

func (r *Runner) Send(line string) error {
	r.mu.Lock()
	stdin := r.stdin
	running := r.status.Running
	r.mu.Unlock()
	if !running || stdin == nil {
		return errors.New("server is not running")
	}
	_, err := io.WriteString(stdin, line+"\n")
	return err
}

// saveTimeout is how long a running server may take to write its worlds.
var saveTimeout = 2 * time.Minute

// WhileSaved lets a running server write its worlds to disk, and calls fn while
// it leaves those files alone. Players can keep playing.
func (r *Runner) WhileSaved(ctx context.Context, fn func() error) error {
	before := r.Status()
	if !before.Running || !before.Ready {
		return errors.New("the server has not finished starting")
	}
	select {
	case <-r.saved:
	default:
	}
	if err := r.Send("save-off"); err != nil {
		return err
	}
	defer func() { _ = r.Send("save-on") }()
	if err := r.Send("save-all flush"); err != nil {
		return err
	}
	select {
	case <-r.saved:
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(saveTimeout):
		return errors.New("the server did not save its world in time")
	}
	if err := fn(); err != nil {
		return err
	}
	if now := r.Status(); !now.Running || !now.StartedAt.Equal(before.StartedAt) {
		return errors.New("the server stopped during the backup")
	}
	return nil
}

func (r *Runner) Stop(ctx context.Context) error {
	r.mu.Lock()
	if !r.status.Running || r.cmd == nil {
		done := r.done
		r.mu.Unlock()
		if done != nil {
			select {
			case <-done:
			default:
			}
		}
		return nil
	}
	r.stopping = true
	stdin := r.stdin
	done := r.done
	cmd := r.cmd
	r.mu.Unlock()
	if stdin != nil {
		_, _ = io.WriteString(stdin, "stop\n")
	}
	// Give the server a moment to shut down on its own before killing it.
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		if cmd.Process != nil {
			killTree(cmd)
		}
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
		return ctx.Err()
	}
}

func (r *Runner) Kill() {
	r.mu.Lock()
	cmd := r.cmd
	done := r.done
	r.mu.Unlock()
	if cmd != nil && cmd.Process != nil {
		killTree(cmd)
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
	}
}

// stopGrace is how long a server may take to save its worlds before it is killed.
const stopGrace = 60 * time.Second

// timeoutGrace is the same for a server that did not start in time.
var timeoutGrace = 30 * time.Second

type CheckReport struct {
	Ready      bool     `json:"ready"`
	TimedOut   bool     `json:"timed_out"`
	ExitCode   *int     `json:"exit_code,omitempty"`
	Duration   float64  `json:"duration_seconds"`
	Errors     []string `json:"errors,omitempty"`
	Warnings   []string `json:"warnings,omitempty"`
	LogExcerpt string   `json:"log_excerpt,omitempty"`
}

func RunCheck(ctx context.Context, dir, javaPath string, sw model.SoftwareState, memoryMB int, readyTimeout time.Duration, onLine func(string)) (CheckReport, error) {
	var report CheckReport
	if readyTimeout <= 0 {
		if sw.Loader == model.LoaderPaper {
			readyTimeout = 3 * time.Minute
		} else {
			readyTimeout = 6 * time.Minute
		}
	}
	statusCh := make(chan ServerStatus, 32)
	timer := newQuietTimer(readyTimeout)
	defer timer.Stop()
	runner := NewRunner(func(line string) {
		timer.heard()
		if onLine != nil {
			onLine(line)
		}
	}, func(st ServerStatus) {
		select {
		case statusCh <- st:
		default:
		}
	})
	fresh := missingWorlds(dir)
	start := time.Now()
	if err := runner.Start(dir, javaPath, sw, memoryMB); err != nil {
		return report, err
	}
	defer func() {
		if !runner.Status().Ready && !runner.Status().Running {
			dropUnfinished(fresh)
		}
	}()
	finish := func(stop bool, grace time.Duration) {
		if stop {
			sctx, cancel := context.WithTimeout(context.Background(), grace)
			_ = runner.Stop(sctx)
			cancel()
		}
		report.Duration = time.Since(start).Seconds()
		st := runner.Status()
		report.Ready = st.Ready
		report.ExitCode = st.ExitCode
		report.Errors = runner.Errors()
		lines := runner.Lines(0)
		var warnings []string
		seenWarn := map[string]bool{}
		for _, l := range lines {
			if isWarningLine(l) && !seenWarn[l] && len(warnings) < 20 {
				seenWarn[l] = true
				warnings = append(warnings, l)
			}
		}
		report.Warnings = warnings
		report.LogExcerpt = tailLines(strings.Join(lines, "\n"), 80)
	}
loop:
	for {
		select {
		case <-ctx.Done():
			finish(true, stopGrace)
			return report, ctx.Err()
		case <-timer.C:
			report.TimedOut = true
			finish(true, timeoutGrace)
			if runner.Status().Ready {
				report.Ready = true
				report.TimedOut = false
			}
			return report, nil
		case st := <-statusCh:
			if st.Ready {
				finish(true, stopGrace)
				report.Ready = true
				report.TimedOut = false
				return report, nil
			}
			if !st.Running {
				time.Sleep(50 * time.Millisecond)
				finish(false, 0)
				return report, nil
			}
			_ = st
			continue
		default:
			st := runner.Status()
			if st.Ready {
				finish(true, stopGrace)
				report.Ready = true
				report.TimedOut = false
				return report, nil
			}
			if !st.Running {
				finish(false, 0)
				return report, nil
			}
			select {
			case <-ctx.Done():
				finish(true, stopGrace)
				return report, ctx.Err()
			case <-timer.C:
				report.TimedOut = true
				finish(true, timeoutGrace)
				if runner.Status().Ready {
					report.Ready = true
					report.TimedOut = false
				}
				return report, nil
			case st := <-statusCh:
				if st.Ready {
					finish(true, stopGrace)
					report.Ready = true
					report.TimedOut = false
					return report, nil
				}
				if !st.Running {
					time.Sleep(50 * time.Millisecond)
					finish(false, 0)
					return report, nil
				}
			case <-time.After(150 * time.Millisecond):
			}
			continue loop
		}
	}
}

func (r *Runner) WaitStop(timeout time.Duration) bool {
	r.mu.Lock()
	done := r.done
	r.mu.Unlock()
	if done == nil {
		return true
	}
	select {
	case <-done:
		return true
	case <-time.After(timeout):
		return false
	}
}

func (r *Runner) ExitCodeString() string {
	st := r.Status()
	if st.ExitCode == nil {
		return ""
	}
	return strconv.Itoa(*st.ExitCode)
}
