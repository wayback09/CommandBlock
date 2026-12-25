package appui

import (
	"fmt"
	"strings"
	"time"

	"dev.servebuilder.app/internal/applog"
	"dev.servebuilder.app/internal/history"
	"dev.servebuilder.app/internal/model"
	sty "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	historyTab   = 3
	maxDiffLines = 300 // shown for one version
)

// historyView lists the versions of the server, newest first.
func (s *serverUI) historyView() {
	open := ui.NewSignal(0)                     // the version whose changes are shown
	target := ui.NewSignal[*history.Entry](nil) // the version to go back to
	confirm := ui.NewSignal(false)
	problem := ui.NewSignal("")
	logText("ui", problem)

	scroll := ui.ScrollView()
	scroll.Style(sty.Grow(1), sty.Padding(4), sty.Gap(14), sty.MinWidth(0), sty.MinHeight(0)).Children(func() {
		sectionHeading("History", "Every change the AI makes is saved here, so you can always go back. Your worlds and player data are not touched.")
		ui.Dynamic(func() {
			if s.tab.Get() != historyTab {
				return // read it again each time the tab opens
			}
			s.local.rev.Get()
			l := history.For(s.a.Store, s.id)
			entries, err := l.List()
			if err == nil && len(entries) == 0 && s.a.deleteBlocked(s.id) == "" {
				// A server from before the app had a history.
				if err = l.Baseline(); err == nil {
					entries, err = l.List()
				}
			}
			if err != nil {
				ui.Text("The history could not be read: "+err.Error()).Style(bodyStyle, sty.TextColor(sty.Palette.Danger))
				return
			}
			if len(entries) == 0 {
				ui.Column().Style(cardStyle, sty.Width(sty.Fill)).Children(func() {
					ui.Text("Nothing here yet").Style(h3Style)
					ui.Text("The first version is saved when the AI builds your server.").Style(mutedStyle)
				})
				return
			}
			goBack := func(e history.Entry) func() {
				return func() {
					problem.Set(s.a.deleteBlocked(s.id))
					target.Set(&e)
					confirm.Set(true)
				}
			}
			ui.Column().Style(sty.Gap(10), sty.Width(sty.Fill), sty.MinWidth(0)).Children(func() {
				for i := len(entries) - 1; i >= 0; i-- {
					e, newest := entries[i], i == len(entries)-1
					changes := l.Changes(entries, i)
					ui.Column().Style(cardStyle, sty.Width(sty.Fill), sty.Gap(8)).Children(func() {
						ui.Row().Style(rowGap, sty.Width(sty.Fill)).Children(func() {
							ui.Text(e.Title).Style(h3Style, sty.Grow(1), sty.MinWidth(0))
							if newest {
								accentBadgeEl("Now")
							}
							switch e.Check {
							case history.Works:
								badgeEl("Starts")
							case history.Broken:
								dangerBadgeEl("Did not start")
							}
						})
						about := e.Time.Local().Format("Jan 2, 15:04")
						if i > 0 {
							about += " · " + describeChanges(changes)
						}
						ui.Text(about).Style(mutedStyle)
						ui.Row().Style(rowGap).Children(func() {
							if len(changes) > 0 {
								ui.Button(func() string {
									if open.Get() == e.ID {
										return "Hide changes"
									}
									return "What changed"
								}).Style(cardSecondaryButtonStyle).OnClick(func() {
									if open.Peek() == e.ID {
										open.Set(0)
									} else {
										open.Set(e.ID)
									}
								})
							}
							if newest && i > 0 {
								ui.Button("Undo").Style(cardPrimaryButtonStyle).OnClick(goBack(entries[i-1]))
							} else if !newest {
								ui.Button("Go back to this").Style(cardSecondaryButtonStyle).OnClick(goBack(e))
							}
						})
						ui.Show(func() bool { return open.Get() == e.ID }, func() { showChanges(l, changes) })
					})
				}
			})
		})
	})

	ui.Dialog(confirm, func(panel ui.Element) {
		panel.Label("Go back")
		ui.Dynamic(func() {
			e := target.Get()
			if e == nil {
				return
			}
			ui.Column().Style(sty.Gap(12), sty.Width(sty.Fill), sty.MinWidth(0)).Children(func() {
				ui.Text("Go back to “" + e.Title + "”?").Style(h3Style)
				ui.Text("Settings, plugins and AI-written code return to how they were on " + e.Time.Local().Format("Jan 2 at 15:04") + ". Your worlds and player data stay as they are.").Style(bodyStyle)
				if e.Check == history.Broken {
					ui.Text("The server did not start with that version.").Style(bodyStyle, sty.TextColor(sty.Palette.Danger))
				}
				ui.Text("You can undo this too. If the server is also on a host, sync it again afterwards.").Style(mutedStyle)
				ui.Show(func() bool { return problem.Get() != "" }, func() {
					ui.Text(problem).Style(bodyStyle, sty.TextColor(sty.Palette.Danger))
				})
				ui.Row().Style(rowGap, sty.Justify(sty.End)).Children(func() {
					ui.Button("Cancel").OnClick(func() { confirm.Set(false) })
					ui.PrimaryButton("Go back").OnClick(func() {
						if err := s.goBackTo(e.ID); err != nil {
							problem.Set(err.Error())
							return
						}
						confirm.Set(false)
						open.Set(0)
						s.c.Toast("Done. Your server is back to that version")
					})
				})
			})
		})
	})
}

// goBackTo restores a version. It runs on the interface's own thread, so that
// nothing can start the server or the AI in the middle of it.
func (s *serverUI) goBackTo(id int) error {
	if why := s.a.deleteBlocked(s.id); why != "" {
		return fmt.Errorf("%s", why)
	}
	started := time.Now()
	_, err := history.For(s.a.Store, s.id).Restore(id)
	applog.Result("history", "went back to a version", err, "server", s.id, "version", id, "took", time.Since(started).Round(time.Millisecond))
	if err != nil {
		return fmt.Errorf("could not go back: %w", err)
	}
	if plan, _ := s.a.Store.LoadPlan(s.id); plan != nil {
		s.plan.Set(plan)
	}
	step := "review"
	if meta, _ := s.a.Store.LoadMeta(s.id); meta.Phase == model.PhaseReady {
		step = "ready"
	}
	s.step.Set(step)
	s.errMsg.Set("")
	s.reloadMeta()
	s.local.rev.Update(func(n int) int { return n + 1 })
	return nil
}

// describeChanges says "2 settings files, 1 plugin".
func describeChanges(changes []history.Change) string {
	count := map[string]int{}
	for _, c := range changes {
		count[c.Kind]++
	}
	var parts []string
	for _, k := range []struct{ kind, one, many string }{
		{"config", "settings file", "settings files"},
		{"jar", "plugin or mod file", "plugin or mod files"},
		{"source", "code file", "code files"},
	} {
		switch n := count[k.kind]; n {
		case 0:
		case 1:
			parts = append(parts, "1 "+k.one)
		default:
			parts = append(parts, fmt.Sprintf("%d %s", n, k.many))
		}
	}
	if len(parts) == 0 {
		return "no files changed"
	}
	return strings.Join(parts, ", ") + " changed"
}

func showChanges(l *history.Log, changes []history.Change) {
	left := maxDiffLines
	ui.Column().Style(sty.Gap(10), sty.Width(sty.Fill), sty.MinWidth(0)).Children(func() {
		for _, c := range changes {
			ui.Column().Style(sty.Gap(4), sty.Width(sty.Fill), sty.MinWidth(0)).Children(func() {
				ui.Text(strings.ToUpper(c.How[:1])+c.How[1:]+" "+c.Path).Style(bodyStyle, sty.FontWeight(sty.Semibold), sty.MinWidth(0))
				lines := l.Diff(c)
				if len(lines) == 0 || left <= 0 {
					return
				}
				cut := len(lines) > left
				if cut {
					lines = lines[:left]
				}
				left -= len(lines)
				ui.Column().Style(
					sty.Width(sty.Fill), sty.MinWidth(0), sty.Padding(8, 10), sty.Radius(8),
					sty.Background(sty.Palette.SurfaceHover),
				).Children(func() {
					for _, line := range lines {
						color := sty.Palette.TextMuted
						switch line.Op {
						case '+':
							color = sty.Palette.Success
						case '-':
							color = sty.Palette.Danger
						}
						ui.Text(string(line.Op)+" "+cutLine(line.Text)).Style(sty.FontSize(12), sty.Font("monospace"), sty.TextColor(color), sty.MinWidth(0))
					}
					if cut {
						ui.Text("The rest is not shown.").Style(mutedStyle)
					}
				})
			})
		}
	})
}

func cutLine(t string) string {
	if r := []rune(t); len(r) > 300 {
		return string(r[:300]) + "…"
	}
	return t
}
