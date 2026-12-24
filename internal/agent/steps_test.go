package agent

import (
	"errors"
	"strings"
	"testing"
	"time"

	"dev.servebuilder.app/internal/server"
)

// stepLog keeps the newest state of every step, in order of appearance.
type stepLog struct {
	order []int
	byID  map[int]Step
}

func (l *stepLog) emit(ev Event) {
	if ev.Step == nil {
		return
	}
	if l.byID == nil {
		l.byID = map[int]Step{}
	}
	if _, ok := l.byID[ev.Step.ID]; !ok {
		l.order = append(l.order, ev.Step.ID)
	}
	l.byID[ev.Step.ID] = *ev.Step
}

func (l *stepLog) at(i int) Step { return l.byID[l.order[i]] }

func TestStepsFollowTheRun(t *testing.T) {
	var log stepLog
	st := newStepper(log.emit, PhaseBuild, "Download", "Java", "Configure", "Check")
	if len(log.order) != 4 || log.at(0).State != StepPending {
		t.Fatalf("stages not announced: %+v", log.byID)
	}
	st.next("Download")
	st.download(server.Progress{Message: "a.jar: 5 of 10 MB", Path: "a", Done: 5, Total: 10}, 2, 4)
	if got := log.at(0); got.Frac != 0.375 || got.Detail != "2 of 4 · a.jar: 5 of 10 MB" {
		t.Fatalf("download: %+v", got)
	}
	st.next("Configure") // Java was not needed
	done := st.tool("write_file", `{"path":"server.properties","content":"a\nb\n"}`)
	st.consoleLine("[12:00:00 INFO]: Preparing spawn area: 45%")
	if got := log.at(4); got.Parent != log.at(2).ID || got.State != StepRunning || got.Detail != "Preparing spawn area: 45%" {
		t.Fatalf("action: %+v", got)
	}
	done("ok", nil)
	if got := log.at(4); got.State != StepDone || got.Title != "Writing server.properties" || got.Detail != "2 lines" {
		t.Fatalf("action end: %+v", got)
	}
	st.next("Fixing startup problems")
	if got := log.at(5); got.Parent != 0 || got.State != StepRunning {
		t.Fatalf("extra stage: %+v", got)
	}
	st.finish(nil)
	for _, id := range log.order {
		if log.byID[id].State != StepDone {
			t.Errorf("not finished: %+v", log.byID[id])
		}
	}
	if log.at(1).Detail != "Not needed" {
		t.Errorf("skipped stage: %+v", log.at(1))
	}
}

func TestStepsShowWhatFailed(t *testing.T) {
	var log stepLog
	st := newStepper(log.emit, PhaseBuild, "One", "Two")
	st.next("One")
	st.tool("read_file", `{"path":"x.yml"}`)("Error: no such file", nil)
	if got := log.at(2); got.State != StepFailed || got.Detail != "no such file" {
		t.Fatalf("%+v", got)
	}
	st.finish(errors.New("boom"))
	if log.at(0).State != StepFailed || log.at(1).State != StepPending {
		t.Fatalf("%+v", log.byID)
	}
	var none *stepper // sessions without a view must not crash
	none.next("x")
	none.update("x", 0)
	none.tool("read_file", "{}")("", nil)
	none.finish(nil)
}

func TestSpeedometer(t *testing.T) {
	var m speedometer
	now := time.Unix(0, 0)
	if got := m.text("a", 0, 100<<20, now); got != "" {
		t.Errorf("no speed is known yet: %q", got)
	}
	var got string
	for i := int64(1); i <= 10; i++ {
		got = m.text("a", i*512<<10, 100<<20, now.Add(time.Duration(i)*time.Second))
	}
	if got != " · 512 KB/s · about 3 min left" {
		t.Errorf("got %q", got)
	}
	// After a slowdown the old speed must be forgotten.
	base := int64(5 << 20)
	for i := int64(1); i <= 12; i++ {
		got = m.text("a", base+i*10<<10, 100<<20, now.Add(time.Duration(10+i)*time.Second))
	}
	if !strings.Contains(got, " 10 KB/s") {
		t.Errorf("stale speed: %q", got)
	}
}
