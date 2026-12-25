package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"dev.servebuilder.app/internal/model"
	"dev.servebuilder.app/internal/server"
)

type StepState int

const (
	StepPending StepState = iota
	StepRunning
	StepDone
	StepFailed
)

// Step is one line of the live view: a stage of the run, or something the AI
// did during a stage (Parent is then the stage's ID).
type Step struct {
	ID, Parent int
	Title      string
	Detail     string
	State      StepState
	Frac       float64 // 0 to 1, or negative when unknown
	Took       time.Duration
}

var stepIDs atomic.Int64

// stepper reports the run's steps as they start, move and end.
type stepper struct {
	mu     sync.Mutex
	emit   EmitFunc
	phase  string
	stages []*Step
	stage  *Step // running stage
	action *Step // running AI action
	begun  map[*Step]time.Time
	speed  speedometer
}

func newStepper(emit EmitFunc, phase string, stages ...string) *stepper {
	t := &stepper{emit: emit, phase: phase, begun: map[*Step]time.Time{}}
	for _, title := range stages {
		t.stages = append(t.stages, t.add(0, title))
	}
	return t
}

func (t *stepper) add(parent int, title string) *Step {
	st := &Step{ID: int(stepIDs.Add(1)), Parent: parent, Title: title, Frac: -1}
	t.send(st)
	return st
}

func (t *stepper) send(st *Step) {
	if t.emit != nil {
		c := *st
		t.emit(Event{Kind: "step", Phase: t.phase, Step: &c})
	}
}

func (t *stepper) run(st *Step) {
	st.State = StepRunning
	t.begun[st] = time.Now()
	t.send(st)
}

func (t *stepper) end(st *Step, detail string, failed bool) {
	if st == nil || st.State != StepRunning {
		return
	}
	st.State, st.Detail, st.Frac = StepDone, detail, -1
	if failed {
		st.State = StepFailed
	}
	st.Took = time.Since(t.begun[st])
	t.send(st)
}

// next ends the running stage and starts the one called title, adding it if
// it was not announced.
func (t *stepper) next(title string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.end(t.stage, "", false)
	t.stage = nil
	for _, st := range t.stages {
		if st.State == StepPending && st.Title == title {
			t.stage = st
			break
		}
	}
	if t.stage == nil {
		t.stage = t.add(0, title)
		t.stages = append(t.stages, t.stage)
	}
	t.run(t.stage)
}

// finish ends the run: whatever is left was not needed, or failed with err.
func (t *stepper) finish(err error) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if err != nil {
		t.end(t.action, "Stopped", true)
		why := "Did not finish"
		if errors.Is(err, context.Canceled) {
			why = "Stopped"
		}
		t.end(t.stage, why, true)
		return
	}
	t.end(t.stage, "", false)
	for _, st := range t.stages {
		if st.State == StepPending {
			st.State, st.Detail = StepDone, "Not needed"
			t.send(st)
		}
	}
}

// update shows what the running step is doing right now.
func (t *stepper) update(detail string, frac float64) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	st := t.action
	if st == nil {
		st = t.stage
	}
	if st == nil || st.State != StepRunning || (st.Detail == detail && st.Frac == frac) {
		return
	}
	st.Detail, st.Frac = detail, frac
	t.send(st)
}

// download shows a file transfer with its speed. It is item number of count.
func (t *stepper) download(p server.Progress, number, count int) {
	if t == nil {
		return
	}
	detail, frac := p.Message, p.Fraction()
	if frac >= 0 {
		t.mu.Lock()
		detail += t.speed.text(p.Path, p.Done, p.Total, time.Now())
		t.mu.Unlock()
	}
	if count > 1 {
		detail = fmt.Sprintf("%d of %d · %s", number, count, detail)
		frac = (float64(number-1) + max(frac, 0)) / float64(count)
	}
	t.update(detail, frac)
}

// consoleLine shows the newest line of a starting server.
func (t *stepper) consoleLine(line string) {
	if i := strings.Index(line, "]: "); i >= 0 {
		line = line[i+3:]
	}
	if line = strings.TrimSpace(line); line != "" {
		t.update(cutText(line, 110), -1)
	}
}

// tool shows an AI action while it runs. The returned function ends it.
func (t *stepper) tool(name, rawArgs string) (done func(result string, err error)) {
	title := toolTitle(name, rawArgs)
	if t == nil || title == "" {
		return func(string, error) {}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	parent := 0
	if t.stage != nil {
		parent = t.stage.ID
	}
	st := t.add(parent, title)
	t.action = st
	t.run(st)
	return func(result string, err error) {
		detail, failed := toolOutcome(name, rawArgs, result, err)
		t.mu.Lock()
		defer t.mu.Unlock()
		t.end(st, detail, failed)
		t.action = nil
	}
}

func toolTitle(name, rawArgs string) string {
	var a struct {
		Query, Path, Slug string
	}
	_ = unmarshalArgs(rawArgs, &a)
	file := cutText(a.Path, 80)
	switch name {
	case "ask_user":
		return "Asking you a question"
	case "submit_spec":
		return "Saving your preferences"
	case "search_catalog":
		return "Searching plugins and mods for “" + cutText(a.Query, 60) + "”"
	case "propose_plan":
		return "Checking versions and writing the plan"
	case "list_dir":
		if file == "" || file == "." {
			return "Looking through the server folder"
		}
		return "Looking in " + file
	case "read_file":
		return "Reading " + file
	case "search_workspace":
		return "Searching the server files for “" + cutText(a.Query, 60) + "”"
	case "write_file":
		return "Writing " + file
	case "edit_file":
		return "Editing " + file
	case "validate_config":
		return "Checking " + file
	case "build_generated":
		return "Compiling " + a.Slug
	case "run_server_check":
		return "Test-starting the server"
	case "view_history":
		return "Looking at earlier versions"
	case "compare_version":
		return "Comparing with an earlier version"
	case "restore_file":
		return "Putting back an earlier " + file
	}
	return "" // finish_phase ends the stage, which says so itself
}

func toolOutcome(name, rawArgs, result string, err error) (detail string, failed bool) {
	if err != nil {
		return "Stopped", true
	}
	if msg, bad := strings.CutPrefix(result, "Error: "); bad {
		return cutText(strings.TrimSpace(msg), 160), true
	}
	switch name {
	case "ask_user":
		return "Answered", false
	case "submit_spec":
		var r struct{ Spec model.ServerSpec }
		if json.Unmarshal([]byte(result), &r) == nil && r.Spec.MCVersion != "" {
			return fmt.Sprintf("%s %s, %d players", r.Spec.Loader.Label(), r.Spec.MCVersion, r.Spec.MaxPlayers), false
		}
	case "search_catalog":
		var r []json.RawMessage
		if json.Unmarshal([]byte(result), &r) == nil {
			return fmt.Sprintf("%d found", len(r)), false
		}
	case "propose_plan":
		var r struct{ Installs, Generated int }
		if json.Unmarshal([]byte(result), &r) == nil {
			detail = fmt.Sprintf("%d to install", r.Installs)
			if r.Generated > 0 {
				detail += fmt.Sprintf(", %d to create", r.Generated)
			}
			return detail, false
		}
	case "list_dir":
		var r struct{ Entries []json.RawMessage }
		if json.Unmarshal([]byte(result), &r) == nil {
			return fmt.Sprintf("%d items", len(r.Entries)), false
		}
	case "write_file":
		var a struct{ Content string }
		if unmarshalArgs(rawArgs, &a) == nil {
			return fmt.Sprintf("%d lines", countLines(a.Content)), false
		}
	case "edit_file":
		var a struct {
			Old string `json:"old_string"`
			New string `json:"new_string"`
		}
		if unmarshalArgs(rawArgs, &a) == nil {
			return fmt.Sprintf("+%d −%d lines", countLines(a.New), countLines(a.Old)), false
		}
	case "build_generated":
		var r struct{ OK bool }
		if json.Unmarshal([]byte(result), &r) == nil && !r.OK {
			return "Did not compile, the AI will fix it", true
		}
		return "Compiled", false
	case "run_server_check":
		var r struct {
			Ready  bool
			Errors []string
		}
		if json.Unmarshal([]byte(result), &r) == nil {
			switch {
			case !r.Ready:
				return "The server did not start, the AI will look into it", true
			case len(r.Errors) > 0:
				return fmt.Sprintf("Started with %d errors in the log", len(r.Errors)), false
			}
			return "Started cleanly", false
		}
	}
	return "", false
}

func countLines(s string) int {
	if s = strings.TrimRight(s, "\n"); s == "" {
		return 0
	}
	return strings.Count(s, "\n") + 1
}

// speedometer measures a download over its last few seconds.
type speedometer struct {
	key         string
	old, mark   time.Time
	oldN, markN int64
}

func (m *speedometer) text(key string, done, total int64, now time.Time) string {
	if key != m.key || done < m.markN {
		*m = speedometer{key: key, old: now, mark: now, oldN: done, markN: done}
		return ""
	}
	if now.Sub(m.mark) >= 4*time.Second {
		m.old, m.oldN, m.mark, m.markN = m.mark, m.markN, now, done
	}
	secs := now.Sub(m.old).Seconds()
	if secs < 1 || done <= m.oldN || done >= total {
		return ""
	}
	rate := float64(done-m.oldN) / secs
	out := fmt.Sprintf(" · %.0f KB/s", rate/1024)
	if rate >= 1<<20 {
		out = fmt.Sprintf(" · %.1f MB/s", rate/(1<<20))
	}
	left := time.Duration(float64(total-done) / rate * float64(time.Second))
	switch {
	case left < time.Minute:
		out += fmt.Sprintf(" · about %ds left", max(int(left.Seconds()), 1))
	case left < time.Hour:
		out += fmt.Sprintf(" · about %d min left", int(left.Minutes()+0.5))
	}
	return out
}
