package appui

import (
	"fmt"
	"strings"
	"time"

	sty "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// beginRun marks the AI as working and starts the visible timer.
func (s *serverUI) beginRun() {
	s.busy.Set(true)
	s.aiStatus.Set("")
	s.stopping.Set(false)
	s.steps.Set([]*stepRow{})
	s.thinking.Set("")
	s.elapsed.Set(0)
	if s.a.running == nil {
		s.a.running = map[string]*serverUI{}
	}
	s.a.running[s.id] = s
	started := time.Now()
	s.runSeq++
	seq := s.runSeq
	var tick func()
	tick = func() {
		if s.runSeq != seq || !s.busy.Peek() {
			return
		}
		s.elapsed.Set(int(time.Since(started).Seconds()))
		s.c.After(time.Second, tick)
	}
	s.c.After(time.Second, tick)
}

func (s *serverUI) endRun() {
	s.busy.Set(false)
	s.aiStatus.Set("")
	s.thinking.Set("")
	if s.a.running[s.id] == s {
		delete(s.a.running, s.id)
	}
}

// onAIStatus receives progress from the AI client on a background goroutine.
func (s *serverUI) onAIStatus(text string) {
	if text != "The AI is thinking…" {
		s.clearThinking()
	}
	s.c.Post(func() {
		if s.busy.Peek() {
			s.aiStatus.Set(text)
		}
	})
}

func (s *serverUI) runStatusText() string {
	text := s.aiStatus.Get()
	switch {
	case s.stopping.Get():
		text = "Stopping…"
	case s.askOpen.Get():
		return "Waiting for your answer"
	case text == "":
		if text = s.currentStep(); text == "" {
			text = "Working…"
		}
	}
	secs := s.elapsed.Get()
	if secs >= 60 {
		return fmt.Sprintf("%s  %dm %02ds", text, secs/60, secs%60)
	}
	return fmt.Sprintf("%s  %ds", text, secs)
}

// runStatusRow stays above the message box for as long as the AI is working.
func (s *serverUI) runStatusRow() {
	ui.Show(func() bool { return s.busy.Get() }, func() {
		ui.Row().Style(rowGap, sty.Width(sty.Fill), sty.MinWidth(0)).Children(func() {
			ui.Spinner().Label("AI is working")
			ui.Column().Style(sty.Grow(1), sty.MinWidth(0)).Children(func() {
				ui.Text(s.runStatusText).Style(bodyStyle)
				ui.Show(func() bool { return s.thinking.Get() != "" }, func() {
					ui.Text(s.thinking).Style(smallMuted, sty.Italic(true))
				})
				ui.Show(func() bool { return s.elapsed.Get() >= 30 && s.aiStatus.Get() != "" && !s.askOpen.Get() }, func() {
					ui.Text("Large free models can take a minute or more. If this keeps happening, choose a smaller model in Settings.").Style(smallMuted)
				})
			})
			ui.Show(func() bool { return s.step.Get() == "chat" }, func() {
				ui.Button("Stop").OnClick(func() {
					s.stopping.Set(true)
					s.cancelCurrent()
				})
			})
		})
	})
}

// scrollChatToEnd brings the newest message into view while chatting.
func (s *serverUI) scrollChatToEnd() {
	s.c.After(60*time.Millisecond, func() {
		if s.step.Peek() == "chat" && s.scrollEnd != nil {
			s.scrollEnd()
		}
	})
}

func emptyReplyMessage(reply string) string {
	if strings.TrimSpace(reply) != "" {
		return ""
	}
	return "The AI finished without saying anything. Send your message again, or choose another model in Settings."
}
