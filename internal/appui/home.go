package appui

import (
	"fmt"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"dev.servebuilder.app/internal/applog"
	"dev.servebuilder.app/internal/model"
)

func (a *App) homeView(r *ui.Route) {
	r.Page().Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(0), s.Gap(0), s.Overflow(s.Clip))
	ui.ScrollView().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Justify(s.Center)).Children(func() {
			ui.Column().Style(
				s.Width(s.Fill), s.MaxWidth(1040), s.Padding(14, 24, 28, 24),
				s.Gap(22), s.MinWidth(0),
			).Children(func() {
				a.homeHero(r)
				ui.Show(func() bool { return !a.aiConfigured.Get() }, func() {
					ui.Row().Style(s.Of(warnCardStyle, s.Padding(12, 14), s.Radius(12)), s.Align(s.Center), s.Gap(12), s.Width(s.Fill)).Children(func() {
						ui.Column().Style(s.Grow(1), s.Gap(2), s.MinWidth(0)).Children(func() {
							ui.Text("Connect an AI provider to start").Style(h3Style)
							ui.Text("Bring your own OpenAI-compatible endpoint and key. It is stored in your system keychain.").Style(mutedStyle)
						})
						ui.Button("Open settings").Style(cardSecondaryButtonStyle).OnClick(func() { a.router.Push("/settings") })
					})
				})
				ui.Row().Style(s.Width(s.Fill), s.Justify(s.SpaceBetween), s.Align(s.Center), s.MinWidth(0)).Children(func() {
					ui.Text("All environments").Style(s.FontSize(18), s.FontWeight(s.Bold), s.TextColor(s.Palette.Text))
					ui.Text(func() string {
						n := len(a.projects.Get())
						if n == 1 {
							return "1 server"
						}
						return fmt.Sprintf("%d servers", n)
					}).Style(monoMeta)
				})
				ui.Dynamic(func() {
					ps := a.projects.Get()
					if len(ps) == 0 {
						ui.Column().Style(launchCardStyle, s.Width(s.Fill)).Children(func() {
							ui.Text("No servers yet").Style(s.FontSize(15), s.FontWeight(s.Bold), s.TextColor(s.Palette.Text))
							ui.Text("Click New server and describe what you want, or pick a quick-start recipe above.").Style(mutedStyle)
						})
						return
					}
					ui.Row().Style(s.Width(s.Fill), s.Gap(16), s.Wrap(true), s.Align(s.Start), s.MinWidth(0)).Children(func() {
						for _, p := range ps {
							p := p
							a.projectCard(p)
						}
					})
				})
			})
		})
	})
}

func (a *App) homeHero(r *ui.Route) {
	ui.Row().Style(s.Width(s.Fill), s.Align(s.Stretch), s.Gap(20), s.MinWidth(0)).Children(func() {
		ui.Column().Style(
			heroCardStyle, s.Grow(7), s.Basis(0), s.MinWidth(0),
		).Children(func() {
			ui.Dynamic(func() {
				ps := a.projects.Get()
				if len(ps) == 0 {
					a.heroTop("AI ready to build", "Start your first Minecraft server",
						"Describe the server you want in plain language. CommandBlock plans it, builds it, and keeps it synced with your host.",
						"Paper · Fabric · NeoForge")
					ui.Row().Style(s.Gap(12), s.Align(s.Center)).Children(func() {
						ui.Button("New server").Style(heroLightButtonStyle).OnClick(func() { a.newProjectWithPrompt("") })
						ui.Button("Open settings").Style(heroDarkButtonStyle).OnClick(func() { a.router.Push("/settings") })
					})
					return
				}
				p := ps[0]
				spec, _ := a.Store.LoadSpec(p.ID)
				status := "Draft"
				switch p.Phase {
				case model.PhaseReady:
					status = "Ready"
				case model.PhasePlanned:
					status = "Review"
				}
				meta := loaderLabel(p.Loader)
				if p.MCVersion != "" {
					meta += " " + p.MCVersion
				}
				if spec.MemoryMB > 0 {
					meta += fmt.Sprintf(" · %d MB RAM", spec.MemoryMB)
				}
				if spec.MaxPlayers > 0 {
					meta += fmt.Sprintf(" · up to %d players", spec.MaxPlayers)
				}
				port := spec.Port
				if port == 0 {
					port = 25565
				}
				a.heroTop(status, p.Name, meta, fmt.Sprintf("localhost:%d", port))
				ui.Row().Style(s.Gap(12), s.Align(s.Center)).Children(func() {
					ui.Button("Open server").Style(heroLightButtonStyle).OnClick(func() { a.router.Push("/server/" + p.ID) })
					ui.Button("Ask AI").Style(heroDarkButtonStyle).OnClick(func() { a.router.Push("/server/" + p.ID + "?tab=0") })
				})
			})
		})
		ui.Column().Style(launchCardStyle, s.Grow(5), s.Basis(0), s.MinWidth(0), s.Gap(16)).Children(func() {
			ui.Column().Style(s.Gap(4)).Children(func() {
				ui.Text("Quick-start a server").Style(s.FontSize(17), s.FontWeight(s.Bold), s.TextColor(s.Palette.Text))
				ui.Text("Launch a fresh AI-planned world from a preset.").Style(mutedStyle)
			})
			recipes := []struct {
				name, tag, prompt string
			}{
				{"Cozy Vanilla+ SMP", "Paper 1.21.11", "A cozy vanilla-plus Paper 1.21.11 survival server for 20 friends with land claims and an economy shop"},
				{"Modded Adventure Pack", "Fabric 1.21.11", "A modded adventure Fabric 1.21.11 server for 8 players with exploration and RPG mods"},
			}
			ui.Column().Style(s.Gap(8)).Children(func() {
				for _, rec := range recipes {
					rec := rec
					ui.Button("").Style(recipeButtonStyle).OnClick(func() {
						a.newProjectWithPrompt(rec.prompt)
					}).Children(func() {
						ui.Row().Style(s.Width(s.Fill), s.Justify(s.SpaceBetween), s.Align(s.Center), s.Gap(8), s.MinWidth(0)).Children(func() {
							ui.Text(rec.name).Style(s.FontSize(13), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text), s.Grow(1), s.MinWidth(0), s.SingleLine(true))
							ui.Text(rec.tag).Style(s.Font("monospace"), s.FontSize(11), s.TextColor(indigoInk), s.Shrink(0))
						})
					})
				}
			})
		})
	})
}

func (a *App) heroTop(status, title, meta, chip string) {
	ui.Row().Style(s.Width(s.Fill), s.Justify(s.SpaceBetween), s.Align(s.Start), s.Gap(16), s.MinWidth(0)).Children(func() {
		ui.Column().Style(s.Grow(1), s.Basis(0), s.MinWidth(0), s.Gap(6)).Children(func() {
			ui.Row().Style(
				s.Direction(s.Horizontal), s.Gap(6), s.Padding(3, 10), s.Radius(999),
				s.Background(s.Palette.Surface), s.TextColor(s.Palette.Accent),
				s.Align(s.Center), s.Shrink(0), s.AlignSelf(s.Start),
			).Children(func() {
				ui.Box().Style(s.Width(8), s.Height(8), s.Radius(4), s.Background(s.Palette.Accent), s.Shrink(0))
				ui.Text(status).Style(s.FontSize(12), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Accent))
			})
			ui.Text(title).Style(s.FontSize(24), s.FontWeight(s.Bold), s.TextColor(s.Palette.AccentText), s.SingleLine(true))
			ui.Text(meta).Style(s.FontSize(13), s.LineHeight(1.4), s.TextColor(s.Palette.AccentText), s.Opacity(0.9))
		})
		ui.Box().Style(
			s.Padding(6, 10), s.Radius(10), s.Background(s.Palette.AccentPressed),
			s.BorderWidth(1), s.BorderColor(s.Palette.AccentHover), s.Shrink(0),
		).Children(func() {
			ui.Text(chip).Style(s.Font("monospace"), s.FontSize(12), s.TextColor(s.Palette.AccentText))
		})
	})
}

func (a *App) projectCard(p model.ProjectMeta) {
	ui.Row().Style(
		launchCardStyle, s.Width(s.Percent(49)), s.Padding(20), s.Gap(16),
		s.Align(s.Center), s.Justify(s.SpaceBetween),
	).Children(func() {
		ui.Column().Style(s.Grow(1), s.Basis(0), s.MinWidth(0), s.Gap(4)).Children(func() {
			ui.Row().Style(s.Gap(8), s.Align(s.Center), s.MinWidth(0)).Children(func() {
				ui.Text(p.Name).Style(s.FontSize(16), s.FontWeight(s.Bold), s.TextColor(s.Palette.Text), s.SingleLine(true), s.MinWidth(0))
				switch p.Phase {
				case model.PhaseReady:
					accentBadgeEl("Ready")
				case model.PhasePlanned:
					amberBadgeEl("Review")
				default:
					badgeEl("Draft")
				}
			})
			meta := loaderLabel(p.Loader)
			if p.MCVersion != "" {
				meta += " " + p.MCVersion
			}
			if !p.UpdatedAt.IsZero() {
				meta += " · Updated " + shortAgo(p.UpdatedAt)
			}
			ui.Text(meta).Style(monoMeta)
		})
		ui.Row().Style(s.Gap(8), s.Align(s.Center), s.Shrink(0)).Children(func() {
			ui.Button("Delete").Label("Delete " + p.Name).Style(cardDangerButtonStyle).OnClick(func() { a.askDelete(p.ID) })
			ui.Button("Chat").Style(cardSecondaryButtonStyle).OnClick(func() { a.router.Push("/server/" + p.ID + "?tab=0") })
			ui.Button("Open").Style(cardPrimaryButtonStyle).OnClick(func() { a.router.Push("/server/" + p.ID) })
		})
	})
}

func shortAgo(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
}

func (a *App) newProject() { a.newProjectWithPrompt("") }

func (a *App) newProjectWithPrompt(prompt string) {
	applog.Info("ui", "new server", "prompt", prompt)
	meta, err := a.Store.CreateProject(a.newServerName())
	if err != nil {
		ui.Current().Toast("Could not create server: " + err.Error())
		return
	}
	a.refreshProjects()
	if prompt == "" {
		a.router.Push("/server/" + meta.ID)
		return
	}
	a.router.Push("/server/" + meta.ID + "?prefill=" + urlQueryEscape(prompt))
}

func urlQueryEscape(sv string) string {
	var b strings.Builder
	for i := 0; i < len(sv); i++ {
		c := sv[i]
		switch {
		case (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' || c == '~':
			b.WriteByte(c)
		case c == ' ':
			b.WriteByte('+')
		default:
			const hex = "0123456789ABCDEF"
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&0xF])
		}
	}
	return b.String()
}
