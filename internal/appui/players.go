package appui

import (
	"context"
	"slices"
	"strings"

	"dev.servebuilder.app/internal/model"
	"dev.servebuilder.app/internal/server"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// sureAsk is a question before something that is hard to take back.
type sureAsk struct {
	title, text, yes string
	do               func()
}

// change runs a command for the players of this server and shows what came of it.
func (l *localUI) change(do func(ctx context.Context) error, done string) {
	if l.waiting.Peek() {
		return
	}
	l.playerErr.Set("")
	l.waiting.Set(true)
	go func() {
		err := do(l.a.quit)
		l.a.post(func() {
			l.waiting.Set(false)
			l.people.Update(func(n int) int { return n + 1 })
			if err != nil {
				l.playerErr.Set(sentence(err) + ".")
				return
			}
			l.c.Toast(done)
		})
	}()
}

func (l *localUI) act(loader model.Loader, do server.PlayerAction, name, done string) func() {
	return func() {
		l.change(func(ctx context.Context) error { return l.session.runner.Player(ctx, loader, do, name) }, done)
	}
}

func (l *localUI) ask(q sureAsk) func() {
	return func() {
		l.sure.Set(&q)
		l.sureOpen.Set(true)
	}
}

func (l *localUI) makeAdmin(loader model.Loader, name string) func() {
	return l.ask(sureAsk{
		title: "Make " + name + " an admin?",
		text:  "Admins can use every command: change the world, ban people and stop the server. Only do this for someone you trust.",
		yes:   "Make admin", do: l.act(loader, server.MakeAdmin, name, name+" is an admin now"),
	})
}

func (l *localUI) ban(loader model.Loader, name string) func() {
	return l.ask(sureAsk{
		title: "Ban " + name + "?",
		text:  "They are thrown off the server and cannot join again until you unban them.",
		yes:   "Ban", do: l.act(loader, server.Ban, name, name+" is banned"),
	})
}

func (l *localUI) playersPane(loader model.Loader) {
	logText("ui", l.playerErr)
	small := func(label, name string, danger bool, fn func()) {
		style := cardSecondaryButtonStyle
		if danger {
			style = cardDangerButtonStyle
		}
		ui.Button(label).Label(strings.TrimSpace(label + " " + name)).Style(style).Disabled(func() bool {
			return l.waiting.Get() || !l.session.status.Get().Ready || !l.session.status.Get().Running
		}).OnClick(fn)
	}
	row := func(name string, badge string, buttons func()) {
		ui.Row().Style(rowGap, s.Width(s.Fill)).Children(func() {
			ui.Text(name).Style(bodyStyle, s.FontWeight(s.Semibold), s.MinWidth(0))
			if badge != "" {
				accentBadgeEl(badge)
			}
			ui.Box().Style(s.Grow(1))
			buttons()
		})
	}
	card := func(title, about string, fn func()) {
		ui.Column().Style(cardStyle, s.Width(s.Fill), s.Gap(10)).Children(func() {
			ui.Column().Style(s.Gap(2), s.MinWidth(0)).Children(func() {
				ui.Text(title).Style(h3Style)
				if about != "" {
					ui.Text(about).Style(mutedStyle)
				}
			})
			fn()
		})
	}
	ui.ScrollView().Style(s.Grow(1), s.MinHeight(120), s.Padding(4), s.Gap(12), s.MinWidth(0)).Children(func() {
		ui.Show(func() bool { return l.playerErr.Get() != "" }, func() {
			ui.Row().Style(errBannerStyle).Children(func() {
				ui.Text(l.playerErr).Style(bodyStyle, s.TextColor(s.Palette.Danger), s.Grow(1), s.MinWidth(0))
				ui.Button("Dismiss").OnClick(func() { l.playerErr.Set("") })
			})
		})
		ui.Dynamic(func() {
			if l.pane.Get() != 1 {
				return // read the lists again each time they are shown
			}
			l.people.Get()
			online, running := l.session.online.Get(), l.session.status.Get().Running
			p, err := server.LoadPeople(l.a.Store.WorkspaceDir(l.id))
			if err != nil {
				ui.Text("The lists of players could not be read: "+err.Error()).Style(bodyStyle, s.TextColor(s.Palette.Danger))
				return
			}
			has := func(list []string, name string) bool {
				return slices.ContainsFunc(list, func(n string) bool { return strings.EqualFold(n, name) })
			}
			about := ""
			if !running {
				about = "Your server is not running. Start it to see who is playing and to change these lists."
			} else if len(online) == 0 {
				about = "Nobody is playing right now."
			}
			ui.Column().Style(s.Gap(12), s.Width(s.Fill), s.MinWidth(0)).Children(func() {
				card("Playing now", about, func() {
					for _, name := range online {
						badge := ""
						if has(p.Admins, name) {
							badge = "Admin"
						}
						row(name, badge, func() {
							if badge == "" {
								small("Make admin", name, false, l.makeAdmin(loader, name))
							}
							small("Kick", name, false, l.act(loader, server.Kick, name, name+" was kicked"))
							small("Ban", name, true, l.ban(loader, name))
						})
					}
				})
				who, button := "Anyone who has the address can join. The list below only counts once you switch it on.", "Only let my list join"
				if p.OnlyAllowed {
					who, button = "Only admins and the people on this list can join.", "Let everyone join"
				}
				card("Who can join", who, func() {
					for _, name := range p.Allowed {
						row(name, "", func() {
							small("Remove", name, false, l.act(loader, server.Disallow, name, name+" is off the list"))
						})
					}
					add := func() {
						name := strings.TrimSpace(l.addName.Peek())
						if name == "" {
							return
						}
						l.change(func(ctx context.Context) error {
							err := l.session.runner.Player(ctx, loader, server.Allow, name)
							if err == nil {
								l.a.post(func() { l.addName.Set("") })
							}
							return err
						}, name+" is on the list")
					}
					ui.Row().Style(rowGap, s.Width(s.Fill)).Children(func() {
						ui.TextInput(l.addName).Placeholder("Minecraft name").OnSubmit(add).Label("Minecraft name").Style(s.Grow(1), s.MinWidth(0))
						small("Add", "to the list", false, add)
						small(button, "", false, func() {
							on := !p.OnlyAllowed
							l.change(func(ctx context.Context) error { return l.session.runner.OnlyAllowed(ctx, loader, on) }, "Changed who can join")
						})
					})
				})
				if len(p.Admins) > 0 {
					card("Admins", "They can use every command.", func() {
						for _, name := range p.Admins {
							row(name, "", func() {
								small("Remove admin", name, false, l.act(loader, server.DropAdmin, name, name+" is no longer an admin"))
							})
						}
					})
				}
				if len(p.Banned) > 0 {
					card("Banned", "", func() {
						for _, name := range p.Banned {
							row(name, "", func() {
								small("Unban", name, false, l.act(loader, server.Unban, name, name+" can join again"))
							})
						}
					})
				}
			})
		})
	})
}

func (l *localUI) sureDialog() {
	ui.Dialog(l.sureOpen, func(panel ui.Element) {
		panel.Label("Are you sure")
		ui.Dynamic(func() {
			q := l.sure.Get()
			if q == nil {
				return
			}
			ui.Column().Style(s.Gap(12), s.Width(s.Fill), s.MinWidth(0)).Children(func() {
				ui.Text(q.title).Style(h3Style)
				ui.Text(q.text).Style(bodyStyle)
				ui.Row().Style(rowGap, s.Justify(s.End)).Children(func() {
					ui.Button("Cancel").OnClick(func() { l.sureOpen.Set(false) })
					ui.Button(q.yes).Style(dangerButtonStyle).OnClick(func() {
						l.sureOpen.Set(false)
						q.do()
					})
				})
			})
		})
	})
}
