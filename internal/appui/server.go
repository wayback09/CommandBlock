package appui

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo"
	sty "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"dev.servebuilder.app/internal/model"
)

type chatItem struct {
	ID      int
	Role    string
	Content string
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

	msgs       *ui.Signal[[]chatItem]
	nextID     int
	streaming  *ui.Signal[string]
	input      *ui.Signal[string]
	step       *ui.Signal[string]
	busy       *ui.Signal[bool]
	errMsg     *ui.Signal[string]
	plan       *ui.Signal[*model.Plan]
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
	case "3", "history":
		initialTab = historyTab
	case "4", "backups":
		initialTab = backupsTab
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
					ui.Text("Connect an AI to plan and build your server. You can get a key for free.").Style(bodyStyle, sty.Grow(1), sty.MinWidth(0))
					ui.Button("Show me how").Style(cardSecondaryButtonStyle).OnClick(func() { a.router.Push("/settings") })
				})
			})
			ui.Box().Style(sty.Padding(0, 24, 0, 24)).Children(func() {
				ui.Tabs(s.tab, "Chat & Plan", "Play here", "Hosting", "History", "Backups")
			})
			ui.Box().Style(sty.Grow(1), sty.Width(sty.Fill), sty.MinWidth(0), sty.MinHeight(0)).Children(func() {
				ui.Column().Style(sty.Width(sty.Fill), sty.Height(sty.Fill), sty.MinWidth(0), sty.MinHeight(0), sty.Padding(20, 24, 18, 24)).
					Hidden(func() bool { return s.tab.Get() != 0 }).Children(func() { s.chatPanel() })
				ui.Column().Style(sty.Width(sty.Fill), sty.Height(sty.Fill), sty.MinWidth(0), sty.MinHeight(0), sty.Padding(20, 24, 18, 24)).
					Hidden(func() bool { return s.tab.Get() != 1 }).Children(func() { s.local.view() })
				ui.Column().Style(sty.Width(sty.Fill), sty.Height(sty.Fill), sty.MinWidth(0), sty.MinHeight(0), sty.Padding(20, 24, 18, 24)).
					Hidden(func() bool { return s.tab.Get() != 2 }).Children(func() { s.hosting.view() })
				ui.Column().Style(sty.Width(sty.Fill), sty.Height(sty.Fill), sty.MinWidth(0), sty.MinHeight(0), sty.Padding(20, 24, 18, 24)).
					Hidden(func() bool { return s.tab.Get() != historyTab }).Children(func() { s.historyView() })
				ui.Column().Style(sty.Width(sty.Fill), sty.Height(sty.Fill), sty.MinWidth(0), sty.MinHeight(0), sty.Padding(20, 24, 18, 24)).
					Hidden(func() bool { return s.tab.Get() != backupsTab }).Children(func() { s.backupsView() })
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
				ui.Text(it.Content).Style(bodyStyle, sty.TextColor(sty.Palette.AccentText))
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
