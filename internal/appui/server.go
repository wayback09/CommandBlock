package appui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo"
	sty "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"dev.servebuilder.app/internal/applog"
	"dev.servebuilder.app/internal/agent"
	"dev.servebuilder.app/internal/model"
	"dev.servebuilder.app/internal/server"
)

type chatItem struct {
	ID      int
	Role    string
	Content string
}

type questionSlot struct {
	Index int
	Q     model.Question
}

type pendingAsk struct {
	Questions []questionSlot
}

type serverUI struct {
	a  *App
	c  *ui.Context
	id string
	r  *ui.Route

	tab       *ui.Signal[int]
	name      *ui.Signal[string]
	loader    *ui.Signal[string]
	mcVersion *ui.Signal[string]

	msgs      *ui.Signal[[]chatItem]
	nextID    int
	streaming *ui.Signal[string]
	input     *ui.Signal[string]
	step      *ui.Signal[string]
	busy      *ui.Signal[bool]
	errMsg    *ui.Signal[string]
	plan      *ui.Signal[*model.Plan]
	activities *ui.Signal[[]model.Activity]

	askOpen  *ui.Signal[bool]
	askState *ui.Signal[*pendingAsk]
	askReply chan []model.Answer
	qText    [4]*ui.Signal[string]

	eulaAgree *ui.Signal[bool]
	cancelRun context.CancelFunc

	aiStatus  *ui.Signal[string]
	elapsed   *ui.Signal[int]
	stopping  *ui.Signal[bool]
	runSeq    int
	scrollEnd func()
	steps     *ui.Signal[[]*stepRow]
	thinking  *ui.Signal[string]
	thoughts  thoughts

	local   *localUI
	hosting *hostingUI
}

func (a *App) serverView(r *ui.Route, id string) {
	r.Page().Style(sty.Width(sty.Fill), sty.Height(sty.Fill), sty.Padding(0), sty.Gap(0), sty.MinWidth(0), sty.MinHeight(0), sty.Overflow(sty.Clip))
	meta, err := a.Store.LoadMeta(id)
	if err != nil || meta.ID == "" {
		ui.Column().Style(pageStyle).Children(func() {
			ui.Text("Server not found").Style(h2Style)
			ui.Text("It may have been moved or deleted.").Style(mutedStyle)
			ui.Button("Back to servers").OnClick(func() { a.router.Push("/") })
		})
		return
	}
	spec, _ := a.Store.LoadSpec(id)
	plan, _ := a.Store.LoadPlan(id)
	storedChat, _ := a.Store.LoadChat(id)
	items := make([]chatItem, 0, len(storedChat))
	next := 1
	for _, m := range storedChat {
		if m.Role != "user" && m.Role != "assistant" {
			continue
		}
		items = append(items, chatItem{ID: next, Role: m.Role, Content: m.Content})
		next++
	}
	storedActs, _ := a.Store.ActivityLog(id)
	acts := storedActs
	if len(acts) > 80 {
		acts = acts[len(acts)-80:]
	}
	initialStep := "chat"
	if plan != nil && plan.ApprovedAt == nil {
		initialStep = "review"
	} else if meta.Phase == model.PhaseReady {
		initialStep = "ready"
	}
	tabStr := ui.Untrack(func() string { return r.Query("tab") })
	initialTab := 0
	switch tabStr {
	case "1", "play":
		initialTab = 1
	case "2", "hosting":
		initialTab = 2
	}
	prefill := ui.Untrack(func() string { return r.Query("prefill") })

	s := &serverUI{
		a:          a,
		c:          ui.Current(),
		id:         id,
		r:          r,
		tab:        ui.NewSignal(initialTab),
		name:       ui.NewSignal(meta.Name),
		loader:     ui.NewSignal(string(meta.Loader)),
		mcVersion:  ui.NewSignal(meta.MCVersion),
		msgs:       ui.NewSignalFunc(items, nil),
		nextID:     next,
		streaming:  ui.NewSignal(""),
		input:      ui.NewSignal(prefill),
		step:       ui.NewSignal(initialStep),
		busy:       ui.NewSignal(false),
		errMsg:     ui.NewSignal(""),
		plan:       ui.NewSignal(plan),
		activities: ui.NewSignalFunc(acts, nil),
		askOpen:    ui.NewSignal(false),
		askState:   ui.NewSignal[*pendingAsk](nil),
		eulaAgree:  ui.NewSignal(false),
		aiStatus:   ui.NewSignal(""),
		elapsed:    ui.NewSignal(0),
		stopping:   ui.NewSignal(false),
		steps:      ui.NewSignalFunc([]*stepRow{}, nil),
		thinking:   ui.NewSignal(""),
	}
	for i := range s.qText {
		s.qText[i] = ui.NewSignal("")
	}
	// Coming back while the AI is still working: show that run, not a blank page.
	if live := a.running[id]; live != nil {
		live.r, live.c, live.tab = r, s.c, s.tab
		s = live
	}
	s.local = newLocalUI(a, id, s.tab)
	s.hosting = newHostingUI(a, id)

	ui.Row().Style(
		sty.Width(sty.Fill), sty.Height(sty.Fill), sty.Justify(sty.Center),
		sty.Align(sty.Stretch), sty.MinWidth(0), sty.MinHeight(0),
	).Children(func() {
		ui.Column().Style(
			sty.Width(sty.Fill), sty.MaxWidth(1040), sty.Height(sty.Fill),
			sty.MinWidth(0), sty.MinHeight(0),
		).Children(func() {
			ui.Row().Style(sty.Direction(sty.Horizontal), sty.Align(sty.Center), sty.Gap(10), sty.Padding(6, 24, 8, 24)).Children(func() {
				ui.Button("← Servers").Style(cardSecondaryButtonStyle).OnClick(func() { a.router.Push("/") })
				ui.Text(s.name).Style(h2Style, sty.Grow(1), sty.MinWidth(0), sty.SingleLine(true))
				ui.Badge(func() string { return loaderLabel(model.Loader(s.loader.Get())) }).Style(badgeStyle)
				ui.Show(func() bool { return s.mcVersion.Get() != "" }, func() {
					ui.Badge(s.mcVersion).Style(badgeStyle)
				})
				ui.Button("Delete").Label("Delete this server").Style(cardDangerButtonStyle).OnClick(func() { a.askDelete(id) })
			})
			ui.Show(func() bool { return !a.aiConfigured.Get() }, func() {
				ui.Row().Style(
					warnCardStyle, sty.Padding(12, 14), sty.Radius(12),
					sty.Margin(0, 24, 8, 24), sty.Align(sty.Center), sty.Gap(12),
				).Children(func() {
					ui.Text("Connect your AI provider to use the AI agent.").Style(bodyStyle, sty.Grow(1), sty.MinWidth(0))
					ui.Button("Open settings").Style(cardSecondaryButtonStyle).OnClick(func() { a.router.Push("/settings") })
				})
			})
			ui.Box().Style(sty.Padding(0, 24, 0, 24)).Children(func() {
				ui.Tabs(s.tab, "Chat & Plan", "Play here", "Hosting")
			})
			ui.Box().Style(sty.Grow(1), sty.Width(sty.Fill), sty.MinWidth(0), sty.MinHeight(0)).Children(func() {
				ui.Column().Style(sty.Width(sty.Fill), sty.Height(sty.Fill), sty.MinWidth(0), sty.MinHeight(0), sty.Padding(20, 24, 18, 24)).
					Hidden(func() bool { return s.tab.Get() != 0 }).Children(func() { s.chatPanel() })
				ui.Column().Style(sty.Width(sty.Fill), sty.Height(sty.Fill), sty.MinWidth(0), sty.MinHeight(0), sty.Padding(20, 24, 18, 24)).
					Hidden(func() bool { return s.tab.Get() != 1 }).Children(func() { s.local.view() })
				ui.Column().Style(sty.Width(sty.Fill), sty.Height(sty.Fill), sty.MinWidth(0), sty.MinHeight(0), sty.Padding(20, 24, 18, 24)).
					Hidden(func() bool { return s.tab.Get() != 2 }).Children(func() { s.hosting.view() })
			})
		})
	})
	logText("ui", s.errMsg)
	s.askDialog()
	if spec.Name == "" && meta.Name != "" {
		spec.Name = meta.Name
	}
	_ = spec
}

func (s *serverUI) chatPanel() {
	ui.Column().Style(sty.Width(sty.Fill), sty.Height(sty.Fill), sty.Gap(10), sty.MinWidth(0), sty.MinHeight(0)).Children(func() {
		scroll := ui.ScrollView()
		s.scrollEnd = func() { scroll.ScrollTo(0, 1e6) }
		scroll.Style(sty.Grow(1), sty.Padding(4), sty.Gap(14), sty.MinWidth(0), sty.MinHeight(0)).Children(func() {
			ui.Show(func() bool { return s.step.Get() == "review" && s.plan.Get() != nil }, func() {
				s.reviewCard()
			})
			ui.Show(func() bool { st := s.step.Get(); return st == "planning" || st == "building" }, func() {
				s.progressCard()
			})
			ui.Show(func() bool { return s.step.Get() == "ready" }, func() {
				s.readyCard()
			})
			ui.Show(func() bool {
				return len(s.msgs.Get()) == 0 && s.streaming.Get() == "" && s.step.Get() != "review" && s.step.Get() != "building" && s.step.Get() != "planning"
			}, func() {
				s.welcomeCard()
			}, func() {
				ui.Column().Style(sty.Gap(10), sty.Width(sty.Fill), sty.MinWidth(0)).Children(func() {
					ui.For(s.msgs, func(it chatItem) int { return it.ID }, func(it chatItem) {
						s.bubble(it)
					})
					ui.Show(func() bool { return s.streaming.Get() != "" }, func() {
						ui.Row().Style(sty.Width(sty.Fill), sty.MinWidth(0)).Children(func() {
							ui.Column().Style(assistantBubbleStyle).Children(func() {
								ui.Text(s.streaming).Style(bodyStyle)
							})
						})
					})
				})
			})
			// In the chat, or after a run that failed, the steps follow the messages.
			ui.Show(func() bool {
				st := s.step.Get()
				return st != "planning" && st != "building" && len(s.steps.Get()) > 0 && (s.busy.Get() || s.stepFailed())
			}, func() {
				ui.Column().Style(cardStyle, sty.Width(sty.Fill), sty.MinWidth(0)).Children(func() { s.stepsView() })
			})
			ui.Show(func() bool { return len(s.activities.Get()) > 0 && !s.busy.Get() }, func() {
				ui.Column().Style(sty.Gap(4), sty.Width(sty.Fill), sty.MinWidth(0), sty.Padding(10, 12), sty.Background(sty.Palette.Background), sty.Radius(8), sty.BorderWidth(1), sty.BorderColor(sty.Palette.Border)).Children(func() {
					ui.Text("AI & build activity").Style(smallMuted, sty.FontWeight(sty.Semibold))
					ui.For(s.activities, func(act model.Activity) string {
						return strconv.FormatInt(act.Time.UnixNano(), 10) + "|" + act.Phase + "|" + act.Message
					}, func(act model.Activity) {
						ui.Row().Style(sty.Align(sty.Start), sty.Gap(6), sty.MinWidth(0)).Children(func() {
							ui.Text("•").Style(smallMuted)
							ui.Text(act.Message).Style(smallMuted, sty.Grow(1), sty.MinWidth(0))
						})
					})
				})
			})
		})
		ui.Show(func() bool { return s.errMsg.Get() != "" }, func() {
			ui.Row().Style(errBannerStyle).Children(func() {
				ui.Text(s.errMsg).Style(bodyStyle, sty.TextColor(sty.Palette.Danger), sty.Grow(1), sty.MinWidth(0))
				ui.Button("Dismiss").OnClick(func() { s.errMsg.Set("") })
			})
		})
		s.runStatusRow()
		ui.Row().Style(sty.Direction(sty.Horizontal), sty.Align(sty.End), sty.Gap(8), sty.MinWidth(0)).Children(func() {
			ui.TextArea(s.input).Placeholder("Describe your server or ask for a change…").Label("Message").
				Style(sty.Grow(1), sty.MinWidth(0), sty.Height(70))
			ui.PrimaryButton("Send").Disabled(func() bool {
				if s.busy.Get() {
					return true
				}
				if strings.TrimSpace(s.input.Get()) == "" {
					return true
				}
				st := s.step.Get()
				return st == "review" || st == "planning" || st == "building"
			}).OnClick(s.send)
		})
	})
}

func (s *serverUI) welcomeCard() {
	ui.Column().Style(cardStyle, sty.Width(sty.Fill)).Children(func() {
		ui.Text("Describe your Minecraft server").Style(h3Style)
		ui.Text("Tell CommandBlock what you want in plain language: the Minecraft version, how many players, whether you want plugins or mods, difficulty, PvP, and what the gameplay should feel like. The AI checks Modrinth and Hangar, weighs the candidates, and shows a plan before anything is built.").Style(mutedStyle)
		ui.Text("PvP, land claims, economy, anti-cheat or something custom — just say it. You can keep chatting after the build to make changes.").Style(smallMuted)
	})
}

func (s *serverUI) bubble(it chatItem) {
	if it.Role == "user" {
		ui.Row().Style(sty.Width(sty.Fill), sty.Direction(sty.Horizontal), sty.Justify(sty.End), sty.MinWidth(0)).Children(func() {
			ui.Column().Style(userBubbleStyle).Children(func() {
				ui.Text(it.Content).Style(bodyStyle)
			})
		})
		return
	}
	ui.Row().Style(sty.Width(sty.Fill), sty.Direction(sty.Horizontal), sty.Justify(sty.Start), sty.MinWidth(0)).Children(func() {
		ui.Column().Style(assistantBubbleStyle).Children(func() {
			ui.Text(it.Content).Style(bodyStyle)
		})
	})
}

func (s *serverUI) reviewCard() {
	ui.Column().Style(cardStyle, sty.Width(sty.Fill), sty.MinWidth(0)).Children(func() {
		ui.Dynamic(func() {
			p := s.plan.Get()
			if p == nil {
				return
			}
			ui.Column().Style(sty.Gap(12), sty.Width(sty.Fill), sty.MinWidth(0)).Children(func() {
				ui.Column().Style(sty.Gap(3)).Children(func() {
					ui.Text("Review the plan").Style(h2Style)
					ui.Text("Nothing is built until you approve. This is what CommandBlock will install and configure.").Style(mutedStyle)
				})
				ui.Column().Style(cardStyle).Children(func() {
					ui.Text(p.Spec.Name).Style(h3Style)
					ui.Text(specSummaryLine(p.Spec)).Style(mutedStyle)
					sw := p.ServerSoftware
					swLabel := sw.Loader.Label() + " " + sw.MCVersion
					if sw.LoaderVersion != "" {
						swLabel += " · loader/build " + sw.LoaderVersion
					}
					if sw.JavaMajor > 0 {
						swLabel += fmt.Sprintf(" · Java %d", sw.JavaMajor)
					}
					ui.Text("Server software: " + swLabel).Style(smallMuted)
				})
				if len(p.Installs) > 0 {
					ui.Column().Style(sty.Gap(6)).Children(func() {
						ui.Text("Plugins & mods to install").Style(h3Style)
						for _, it := range p.Installs {
							ui.Column().Style(sty.Padding(10, 12), sty.Radius(8), sty.Background(sty.Palette.Background), sty.BorderWidth(1), sty.BorderColor(sty.Palette.Border), sty.Gap(3)).Children(func() {
								ui.Row().Style(sty.Direction(sty.Horizontal), sty.Gap(8), sty.Align(sty.Center), sty.Wrap(true)).Children(func() {
									ui.Text(it.Name).Style(sty.FontWeight(sty.Semibold))
									if it.Version != "" {
										ui.Text(it.Version).Style(smallMuted)
									}
									badgeEl(string(it.Source))
									if it.RequiredBy != "" {
										badgeEl("dependency of " + it.RequiredBy)
									}
								})
								if it.Reason != "" {
									ui.Text(it.Reason).Style(mutedStyle)
								}
							})
						}
					})
				}
				if len(p.Generated) > 0 {
					ui.Column().Style(noticeStyle).Children(func() {
						ui.Row().Style(rowGap).Children(func() {
							dangerBadgeEl("Generated by AI")
							ui.Text("These run with full server permissions. Approving the plan allows CommandBlock to compile and install them.").Style(mutedStyle, sty.Grow(1), sty.MinWidth(0))
						})
						for _, g := range p.Generated {
							ui.Column().Style(cardStyle).Children(func() {
								ui.Row().Style(rowGap).Children(func() {
									ui.Text(g.Name).Style(sty.FontWeight(sty.Semibold))
									badgeEl(g.Slug)
									badgeEl(string(g.Platform.KindLabel()))
								})
								ui.Text(g.Spec).Style(bodyStyle)
								if g.Reason != "" {
									ui.Text(g.Reason).Style(smallMuted)
								}
							})
						}
					})
				}
				if len(p.ConfigIntents) > 0 {
					ui.Column().Style(sty.Gap(4)).Children(func() {
						ui.Text("Configuration to apply").Style(h3Style)
						for _, ci := range p.ConfigIntents {
							ui.Row().Style(sty.Align(sty.Start), sty.Gap(6), sty.MinWidth(0)).Children(func() {
								ui.Text("•").Style(smallMuted)
								ui.Text(ci.File + " — " + ci.Change).Style(mutedStyle, sty.Grow(1), sty.MinWidth(0))
							})
						}
					})
				}
				if len(p.Alternatives) > 0 {
					ui.Column().Style(sty.Gap(4)).Children(func() {
						ui.Text("Considered, not chosen").Style(h3Style)
						for _, alt := range p.Alternatives {
							ui.Row().Style(sty.Align(sty.Start), sty.Gap(6), sty.MinWidth(0)).Children(func() {
								ui.Text("•").Style(smallMuted)
								ui.Text(alt.Name + " — " + alt.Reason).Style(smallMuted, sty.Grow(1), sty.MinWidth(0))
							})
						}
					})
				}
				if len(p.Notes) > 0 {
					ui.Column().Style(sty.Gap(4)).Children(func() {
						ui.Text("Notes").Style(h3Style)
						for _, n := range p.Notes {
							ui.Text("• " + n).Style(mutedStyle)
						}
					})
				}
				ui.Column().Style(noticeStyle).Children(func() {
					ui.Checkbox(s.eulaAgree, "I agree to the Minecraft EULA").Label("I agree to the Minecraft EULA")
					ui.Row().Style(rowGap).Children(func() {
						ui.Text("Accepting lets CommandBlock start the server once to generate default configs and test startup. You can also accept it later when you first press Start in Play here.").Style(smallMuted, sty.Grow(1), sty.MinWidth(0))
						ui.Button("Open EULA").OnClick(func() { _ = mygo.Shell.OpenExternal("https://aka.ms/MinecraftEULA") })
					})
				})
				ui.Row().Style(rowWrap).Children(func() {
					ui.PrimaryButton("Approve & build").Disabled(func() bool { return s.busy.Get() }).OnClick(s.startBuild)
					ui.Button("Back to chat").OnClick(func() { s.step.Set("chat") }).Disabled(func() bool { return s.busy.Get() })
				})
			})
		})
	})
}

func specSummaryLine(sp model.ServerSpec) string {
	parts := []string{
		loaderLabel(sp.Loader) + " " + sp.MCVersion,
		fmt.Sprintf("up to %d players", sp.MaxPlayers),
		fmt.Sprintf("%d MB RAM", sp.MemoryMB),
		sp.Difficulty + " difficulty",
		sp.Gamemode,
	}
	if sp.PvP {
		parts = append(parts, "PvP on")
	} else {
		parts = append(parts, "PvP off")
	}
	if sp.MOTD != "" {
		parts = append(parts, "MOTD “"+oneLine(sp.MOTD, 40)+"”")
	}
	return strings.Join(parts, " · ")
}

func (s *serverUI) progressCard() {
	ui.Column().Style(cardStyle, sty.Width(sty.Fill), sty.MinWidth(0), sty.Gap(14)).Children(func() {
		ui.Row().Style(rowGap).Children(func() {
			ui.Column().Style(sty.Grow(1), sty.MinWidth(0)).Children(func() {
				ui.Text(func() string {
					if s.step.Get() == "planning" {
						return "Planning your server"
					}
					return "Building your server"
				}).Style(h3Style)
				ui.Show(func() bool { _, _, total := s.runProgress(); return total > 2 }, func() {
					ui.Text(func() string {
						_, number, total := s.runProgress()
						return fmt.Sprintf("Step %d of %d", number, total)
					}).Style(mutedStyle)
				})
			})
			ui.Button("Stop").Disabled(func() bool { return s.stopping.Get() }).OnClick(func() {
				s.stopping.Set(true)
				s.cancelCurrent()
			})
		})
		ui.Show(func() bool { _, _, total := s.runProgress(); return total > 2 }, func() {
			ui.ProgressBar(func() float64 { frac, _, _ := s.runProgress(); return frac }).Style(sty.Width(sty.Fill)).Label("Build progress")
		})
		s.stepsView()
	})
}

func (s *serverUI) readyCard() {
	ui.Column().Style(cardStyle, sty.Width(sty.Fill), sty.BorderColor(sty.Palette.Accent)).Children(func() {
		ui.Text("Your server is ready").Style(h2Style)
		ui.Text("Start it on this computer, or connect a host. You can keep asking for changes below — after approval, CommandBlock syncs only the changed files.").Style(mutedStyle)
		ui.Row().Style(rowWrap).Children(func() {
			ui.PrimaryButton("Play on this computer").OnClick(func() { s.tab.Set(1) })
			ui.Button("Put it on a host").OnClick(func() { s.tab.Set(2) })
			ui.Button("Export server ZIP").OnClick(func() { s.exportZip() })
		})
	})
}

func (s *serverUI) exportZip() {
	go func() {
		path, err := mygo.Dialog.Save(mygo.SaveDialogOptions{Title: "Export server ZIP", DefaultPath: "commandblock-server.zip"})
		if err != nil || path == "" {
			return
		}
		includeLibs := false
		var sw model.SoftwareState
		if err := s.a.Store.ReadStateJSON(s.id, "software.json", &sw); err == nil && sw.Loader == model.LoaderNeoForge {
			includeLibs = true
		}
		rels, err := s.a.Store.ExportWorkspaceZip(s.id, path, includeLibs)
		s.c.Post(func() {
			if err != nil {
				s.errMsg.Set("Export failed: " + err.Error())
				return
			}
			s.c.Toast(fmt.Sprintf("Exported %d files to %s", len(rels), filepath.Base(path)))
		})
	}()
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

func (s *serverUI) appendChat(role, content string) {
	content = strings.TrimSpace(content)
	if content == "" {
		return
	}
	item := chatItem{ID: s.nextID, Role: role, Content: content}
	s.nextID++
	s.msgs.Update(func(items []chatItem) []chatItem { return append(items, item) })
	s.saveChat()
	s.scrollChatToEnd()
}

func (s *serverUI) saveChat() {
	items := s.msgs.Peek()
	out := make([]model.ChatMessage, 0, len(items))
	for _, it := range items {
		out = append(out, model.ChatMessage{Role: it.Role, Content: it.Content, Time: time.Now().UTC()})
	}
	_ = s.a.Store.SaveChat(s.id, out)
}

func (s *serverUI) appendActivity(act model.Activity) {
	if act.Time.IsZero() {
		act.Time = time.Now().UTC()
	}
	s.activities.Update(func(list []model.Activity) []model.Activity {
		list = append(list, act)
		if len(list) > 80 {
			list = list[len(list)-80:]
		}
		return list
	})
}

func (s *serverUI) toModelMessages() []model.ChatMessage {
	items := s.msgs.Peek()
	out := make([]model.ChatMessage, 0, len(items))
	for _, it := range items {
		out = append(out, model.ChatMessage{Role: it.Role, Content: it.Content, Time: time.Now().UTC()})
	}
	return out
}

func (s *serverUI) reloadMeta() {
	if meta, err := s.a.Store.LoadMeta(s.id); err == nil && meta.ID != "" {
		s.name.Set(meta.Name)
		s.loader.Set(string(meta.Loader))
		s.mcVersion.Set(meta.MCVersion)
	}
	s.a.refreshProjects()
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

var _ = os.Stat
var _ = filepath.Join
var _ = strconv.Itoa
