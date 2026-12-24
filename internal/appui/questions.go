package appui

import (
	"context"
	"strings"

	sty "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"dev.servebuilder.app/internal/agent"
	"dev.servebuilder.app/internal/model"
)

type questionSlot struct {
	Index int
	Q     model.Question
}

type pendingAsk struct {
	Questions []questionSlot
}

func (s *serverUI) askDialog() {
	ui.Dialog(s.askOpen, func(panel ui.Element) {
		panel.Label("Questions from the AI agent")
		ui.Column().Style(sty.Gap(12), sty.Width(sty.Fill), sty.MinWidth(0)).Children(func() {
			ui.Text("A few quick choices").Style(h3Style)
			ui.Dynamic(func() {
				ps := s.askState.Get()
				if ps == nil {
					return
				}
				ui.Column().Style(sty.Gap(12), sty.Width(sty.Fill), sty.MinWidth(0)).Children(func() {
					for _, slot := range ps.Questions {
						slot := slot
						ui.Column().Style(sty.Gap(6), sty.MinWidth(0)).Children(func() {
							ui.Text(slot.Q.Prompt).Style(sty.FontWeight(sty.Semibold))
							if len(slot.Q.Options) > 0 {
								ui.Row().Style(sty.Direction(sty.Horizontal), sty.Gap(6), sty.Wrap(true)).Children(func() {
									for _, opt := range slot.Q.Options {
										opt := opt
										ui.Button(opt).OnClick(func() { s.qText[slot.Index].Set(opt) })
									}
								})
							}
							if slot.Q.AllowText {
								ui.TextInput(s.qText[slot.Index]).Placeholder("Type an answer…").Label(slot.Q.Prompt)
							}
							ui.Show(func() bool { return s.qText[slot.Index].Get() != "" }, func() {
								ui.Text(func() string { return "Selected: " + s.qText[slot.Index].Get() }).Style(smallMuted)
							})
						})
					}
				})
			})
			ui.Row().Style(rowWrap).Children(func() {
				ui.PrimaryButton("Continue").OnClick(func() {
					ps := s.askState.Peek()
					answers := make([]model.Answer, 0, 4)
					var summaryParts []string
					if ps != nil {
						for _, slot := range ps.Questions {
							val := strings.TrimSpace(s.qText[slot.Index].Peek())
							if val == "" {
								val = "(no answer — choose a sensible default)"
							}
							answers = append(answers, model.Answer{ID: slot.Q.ID, Value: val})
							summaryParts = append(summaryParts, slot.Q.Prompt+" → "+val)
						}
					}
					s.askOpen.Set(false)
					s.askState.Set(nil)
					if len(summaryParts) > 0 {
						s.appendChat("user", "My answers: "+strings.Join(summaryParts, "; "))
					}
					if ch := s.askReply; ch != nil {
						s.askReply = nil
						ch <- answers
					}
				})
				ui.Button("Use defaults").OnClick(func() {
					ps := s.askState.Peek()
					answers := make([]model.Answer, 0, 4)
					if ps != nil {
						for _, slot := range ps.Questions {
							answers = append(answers, model.Answer{ID: slot.Q.ID, Value: "(no answer — choose a sensible default)"})
						}
					}
					s.askOpen.Set(false)
					s.askState.Set(nil)
					s.appendChat("user", "Use sensible defaults for those questions.")
					if ch := s.askReply; ch != nil {
						s.askReply = nil
						ch <- answers
					}
				})
			})
		})
	})
}

func (s *serverUI) makeAsk() agent.AskFunc {
	return func(ctx context.Context, qs []model.Question) ([]model.Answer, error) {
		if len(qs) > 4 {
			qs = qs[:4]
		}
		replyCh := make(chan []model.Answer, 1)
		s.c.Post(func() {
			s.askReply = replyCh
			for i := range s.qText {
				s.qText[i].Set("")
			}
			slots := make([]questionSlot, 0, len(qs))
			for i, q := range qs {
				slots = append(slots, questionSlot{Index: i, Q: q})
			}
			s.askState.Set(&pendingAsk{Questions: slots})
			s.askOpen.Set(true)
		})
		select {
		case ans := <-replyCh:
			return ans, nil
		case <-ctx.Done():
			s.c.Post(func() {
				s.askOpen.Set(false)
				s.askState.Set(nil)
			})
			return nil, ctx.Err()
		}
	}
}
