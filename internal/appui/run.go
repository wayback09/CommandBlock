package appui

import (
	"context"
	"errors"
	"strings"

	"dev.servebuilder.app/internal/agent"
	"dev.servebuilder.app/internal/applog"
	"dev.servebuilder.app/internal/server"
)

func (s *serverUI) makeEmit() agent.EmitFunc {
	return func(ev agent.Event) {
		s.c.Post(func() {
			switch ev.Kind {
			case "delta":
				if s.streaming.Peek() == "" {
					s.scrollChatToEnd()
				}
				s.streaming.Update(func(v string) string { return v + ev.Text })
			case "message":
				s.streaming.Set("")
				if strings.TrimSpace(ev.Text) != "" {
					s.appendChat("assistant", ev.Text)
				}
			case "activity":
				if ev.Activity != nil {
					s.appendActivity(*ev.Activity)
				}
			case "step":
				if ev.Step != nil {
					s.onStep(*ev.Step)
				}
			case "plan":
				if ev.Plan != nil {
					s.plan.Set(ev.Plan)
				}
			}
		})
	}
}

func (s *serverUI) send() {
	if s.busy.Peek() {
		return
	}
	text := strings.TrimSpace(s.input.Peek())
	if text == "" {
		return
	}
	if !s.a.aiConfigured.Peek() {
		s.errMsg.Set("Connect your AI provider in Settings first.")
		return
	}
	applog.Info("ui", "chat message sent", "server", s.id, "text", text)
	s.errMsg.Set("")
	s.appendChat("user", text)
	s.input.Set("")
	hist := s.toModelMessages()
	existing := s.plan.Peek()
	s.streaming.Set("")
	s.step.Set("chat")
	s.beginRun()

	ctx, cancel := context.WithCancel(s.a.quit)
	s.cancelRun = cancel
	emit := s.makeEmit()
	ask := s.makeAsk()
	s.a.runs.Add(1)
	go func() {
		defer s.a.runs.Done()
		defer cancel()
		runner, err := s.a.newRunner()
		if err != nil {
			s.c.Post(func() {
				s.endRun()
				s.errMsg.Set(err.Error())
			})
			return
		}
		runner.Client.OnStatus = s.onAIStatus
		runner.Client.OnThinking = s.onThinking
		res, err := runner.Brief(ctx, s.id, hist, emit, ask)
		applog.Result("ai", "brief finished", err, "server", s.id, "complete", res.Complete)
		if err != nil {
			stopped := ctx.Err() != nil // before the deferred cancel
			s.c.Post(func() {
				s.endRun()
				s.streaming.Set("")
				if !stopped {
					s.errMsg.Set("AI request failed: " + agent.FriendlyError(err))
				}
			})
			return
		}
		if !res.Complete {
			s.c.Post(func() {
				s.endRun()
				s.streaming.Set("")
				s.errMsg.Set(emptyReplyMessage(res.Reply))
			})
			return
		}
		s.c.Post(func() {
			s.step.Set("planning")
			s.streaming.Set("")
			s.reloadMeta()
		})
		plan, err := runner.Plan(ctx, s.id, res.Spec, text, existing, emit, ask)
		applog.Result("ai", "plan finished", err, "server", s.id)
		if err != nil {
			stopped := ctx.Err() != nil // before the deferred cancel
			s.c.Post(func() {
				s.endRun()
				s.step.Set("chat")
				if !stopped {
					s.errMsg.Set("Planning failed: " + agent.FriendlyError(err))
				}
			})
			return
		}
		s.c.Post(func() {
			s.plan.Set(plan)
			s.endRun()
			s.step.Set("review")
			s.errMsg.Set("")
			s.reloadMeta()
		})
	}()
}

func (s *serverUI) cancelCurrent() {
	if s.cancelRun != nil {
		applog.Info("ui", "stopped the AI", "server", s.id)
		s.cancelRun()
	}
}

func (s *serverUI) startBuild() {
	if s.busy.Peek() {
		return
	}
	p := s.plan.Peek()
	if p == nil {
		return
	}
	if !s.a.aiConfigured.Peek() {
		s.errMsg.Set("Connect your AI provider in Settings first.")
		return
	}
	if s.local.session.status.Peek().Running || s.local.launching.Peek() {
		s.errMsg.Set("Your server is running. Stop it in Play here first, because building test-starts the same server.")
		return
	}
	if s.local.session.job.Peek() != "" {
		s.errMsg.Set(jobRunning)
		return
	}
	if s.eulaAgree.Peek() {
		if err := server.AcceptEula(s.a.Store, s.id); err != nil {
			s.errMsg.Set("Could not save the EULA acceptance: " + err.Error())
			return
		}
	}
	s.errMsg.Set("")
	s.step.Set("building")
	s.beginRun()
	s.streaming.Set("")

	ctx, cancel := context.WithCancel(s.a.quit)
	s.cancelRun = cancel
	emit := s.makeEmit()
	ask := s.makeAsk()
	s.a.runs.Add(1)
	go func() {
		defer s.a.runs.Done()
		defer cancel()
		runner, err := s.a.newRunner()
		if err != nil {
			s.c.Post(func() {
				s.endRun()
				s.step.Set("review")
				s.errMsg.Set(err.Error())
			})
			return
		}
		runner.Client.OnStatus = s.onAIStatus
		runner.Client.OnThinking = s.onThinking
		applog.Info("build", "started", "server", s.id, "plan", p.ID, "installs", len(p.Installs), "generated", len(p.Generated))
		err = runner.Build(ctx, s.id, p, emit, ask)
		applog.Result("build", "finished", err, "server", s.id)
		stopped := ctx.Err() != nil // before the deferred cancel
		s.c.Post(func() {
			s.endRun()
			s.local.rev.Update(func(n int) int { return n + 1 })
			s.local.accepted.Set(server.EulaAccepted(s.a.Store, s.id))
			if err != nil {
				if stopped {
					s.step.Set("review")
					return
				}
				msg := "Build failed: " + agent.FriendlyError(err)
				var bve *agent.BuildVerifyError
				if errors.As(err, &bve) {
					var lines []string
					lines = append(lines, "The server did not start cleanly after configuration:")
					for i, e := range bve.Report.Errors {
						if i >= 4 {
							break
						}
						lines = append(lines, "• "+oneLine(e, 240))
					}
					if len(bve.Report.Errors) == 0 && bve.Report.TimedOut {
						lines = append(lines, "• The server did not finish starting before the timeout.")
					}
					msg = strings.Join(lines, "\n")
				}
				s.errMsg.Set(msg)
				s.step.Set("review")
				if loaded, _ := s.a.Store.LoadPlan(s.id); loaded != nil {
					s.plan.Set(loaded)
				}
				s.reloadMeta()
				return
			}
			if loaded, _ := s.a.Store.LoadPlan(s.id); loaded != nil {
				s.plan.Set(loaded)
			}
			s.step.Set("ready")
			s.errMsg.Set("")
			s.reloadMeta()
			s.c.Toast("Server built and ready")
		})
	}()
}
