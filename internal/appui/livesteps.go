package appui

import (
	"fmt"
	"strings"
	"time"

	sty "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"dev.servebuilder.app/internal/agent"
)

// shownActions is how many of the AI's newest actions stay visible in a stage.
const shownActions = 8

// stepRow is one line of the live view. The row stays while its step changes,
// so spinners and bars keep moving smoothly.
type stepRow struct {
	id, parent int
	step       *ui.Signal[agent.Step]
}

func (s *serverUI) onStep(st agent.Step) {
	for _, r := range s.steps.Peek() {
		if r.id == st.ID {
			r.step.Set(st)
			return
		}
	}
	row := &stepRow{id: st.ID, parent: st.Parent, step: ui.NewSignal(st)}
	s.steps.Update(func(rows []*stepRow) []*stepRow {
		// An action goes below the last one of the same stage.
		at := len(rows)
		if st.Parent != 0 {
			for i, r := range rows {
				if r.id == st.Parent || r.parent == st.Parent {
					at = i + 1
				}
			}
		}
		out := append(make([]*stepRow, 0, len(rows)+1), rows[:at]...)
		return append(append(out, row), rows[at:]...)
	})
	s.scrollChatToEnd()
}

// visibleSteps folds the actions of finished stages, and older ones of long stages.
func (s *serverUI) visibleSteps() []*stepRow {
	rows := s.steps.Get()
	var out []*stepRow
	for i := 0; i < len(rows); i++ {
		stage := rows[i]
		out = append(out, stage)
		first := i + 1
		for i+1 < len(rows) && rows[i+1].parent != 0 {
			i++
		}
		if stage.step.Get().State == agent.StepDone {
			continue
		}
		out = append(out, rows[max(first, i+1-shownActions):i+1]...)
	}
	return out
}

func (s *serverUI) actionCount(stage int) int {
	n := 0
	for _, r := range s.steps.Get() {
		if r.parent == stage {
			n++
		}
	}
	return n
}

// runProgress counts finished stages, plus the known part of the running one.
func (s *serverUI) runProgress() (frac float64, number, total int) {
	var sum float64
	for _, r := range s.steps.Get() {
		if r.parent != 0 {
			continue
		}
		total++
		switch st := r.step.Get(); st.State {
		case agent.StepDone:
			sum++
			number++
		case agent.StepRunning:
			sum += max(st.Frac, 0)
		}
	}
	if total == 0 {
		return -1, 0, 0
	}
	return sum / float64(total), min(number+1, total), total
}

// currentStep is the title of what is running now.
func (s *serverUI) currentStep() string {
	title := ""
	for _, r := range s.steps.Get() {
		if st := r.step.Get(); st.State == agent.StepRunning {
			title = st.Title
		}
	}
	return title
}

func (s *serverUI) stepFailed() bool {
	for _, r := range s.steps.Get() {
		if r.parent == 0 && r.step.Get().State == agent.StepFailed {
			return true
		}
	}
	return false
}

// stepsView is the live list of stages and AI actions.
func (s *serverUI) stepsView() {
	ui.Column().Style(sty.Gap(8), sty.Width(sty.Fill), sty.MinWidth(0)).Children(func() {
		ui.For(s.visibleSteps, func(r *stepRow) int { return r.id }, s.stepLine)
	})
}

func (s *serverUI) stepLine(r *stepRow) {
	state := ui.NewMemo(func() agent.StepState { return r.step.Get().State })
	indent, titleStyle := float32(0), sty.Of(bodyStyle, sty.FontWeight(sty.Semibold))
	if r.parent != 0 {
		indent, titleStyle = 28, bodyStyle
	}
	ui.Row().Style(sty.Direction(sty.Horizontal), sty.Gap(10), sty.Align(sty.Start), sty.Width(sty.Fill), sty.MinWidth(0), sty.Padding(0, 0, 0, indent)).Children(func() {
		ui.Box().Style(sty.Width(18), sty.Height(18), sty.Shrink(0), sty.Align(sty.Center), sty.Justify(sty.Center)).Children(func() {
			ui.Dynamic(func() {
				switch state.Get() {
				case agent.StepRunning:
					ui.Spinner().Style(sty.Width(16), sty.Height(16)).Label("In progress")
				case agent.StepDone:
					ui.Text("✓").Label("Done").Style(bodyStyle, sty.FontWeight(sty.Bold), sty.TextColor(sty.Palette.Accent))
				case agent.StepFailed:
					ui.Text("✗").Label("Failed").Style(bodyStyle, sty.FontWeight(sty.Bold), sty.TextColor(sty.Palette.Danger))
				default:
					ui.Text("○").Label("Waiting").Style(bodyStyle, sty.TextColor(sty.Palette.TextMuted))
				}
			})
		})
		ui.Column().Style(sty.Grow(1), sty.Gap(4), sty.MinWidth(0)).Children(func() {
			ui.Text(func() string { return r.step.Get().Title }).Style(titleStyle, sty.Dynamic(func() sty.Attr {
				if state.Get() == agent.StepPending {
					return sty.TextColor(sty.Palette.TextMuted)
				}
				return sty.TextColor(sty.Palette.Text)
			}))
			ui.Show(func() bool { return s.stepDetail(r) != "" }, func() {
				ui.Text(func() string { return s.stepDetail(r) }).Style(smallMuted)
			})
			ui.Show(func() bool { st := r.step.Get(); return st.State == agent.StepRunning && st.Frac >= 0 }, func() {
				ui.ProgressBar(func() float64 { return max(r.step.Get().Frac, 0) }).Style(sty.Width(sty.Fill)).Label("Download progress")
			})
		})
		ui.Text(func() string { return tookText(r.step.Get().Took) }).Style(smallMuted, sty.Shrink(0))
	})
}

func (s *serverUI) stepDetail(r *stepRow) string {
	st := r.step.Get()
	if r.parent == 0 && st.State == agent.StepDone && st.Detail == "" {
		if n := s.actionCount(r.id); n == 1 {
			return "1 action"
		} else if n > 1 {
			return fmt.Sprintf("%d actions", n)
		}
	}
	return st.Detail
}

func tookText(d time.Duration) string {
	switch {
	case d < time.Second:
		return ""
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	return fmt.Sprintf("%dm %02ds", int(d.Minutes()), int(d.Seconds())%60)
}

// thoughts collects the reasoning a model streams and shows its newest part a
// few times a second. The AI client calls it from one goroutine at a time.
type thoughts struct {
	text  string
	shown time.Time
}

func (s *serverUI) onThinking(delta string) {
	t := &s.thoughts
	t.text += delta
	if r := []rune(t.text); len(r) > 2000 {
		t.text = string(r[len(r)-1000:])
	}
	if time.Since(t.shown) < 200*time.Millisecond {
		return
	}
	t.shown = time.Now()
	text := lastWords(t.text, 220)
	s.c.Post(func() {
		if s.busy.Peek() {
			s.thinking.Set(text)
		}
	})
}

func (s *serverUI) clearThinking() {
	s.thoughts = thoughts{}
	s.c.Post(func() { s.thinking.Set("") })
}

// lastWords returns the end of text on one line, starting at a whole word.
func lastWords(text string, limit int) string {
	text = strings.Join(strings.Fields(text), " ")
	r := []rune(text)
	if len(r) <= limit {
		return text
	}
	text = string(r[len(r)-limit:])
	if _, rest, ok := strings.Cut(text, " "); ok {
		text = rest
	}
	return "…" + text
}
