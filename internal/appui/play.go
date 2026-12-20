package appui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"dev.servebuilder.app/internal/model"
	"dev.servebuilder.app/internal/server"
)

type localSession struct {
	a      *App
	id     string
	runner *server.Runner
	status *ui.Signal[server.ServerStatus]
	lines  *ui.Signal[[]string]
	errMsg *ui.Signal[string]
}

func (a *App) localSessionFor(id string) *localSession {
	a.localMu.Lock()
	defer a.localMu.Unlock()
	if s, ok := a.local[id]; ok {
		return s
	}
	s := &localSession{
		a:      a,
		id:     id,
		status: ui.NewSignal(server.ServerStatus{}),
		lines:  ui.NewSignalFunc([]string{}, nil),
		errMsg: ui.NewSignal(""),
	}
	s.runner = server.NewRunner(
		func(line string) {
			a.post(func() { s.lines.Set(s.runner.Lines(300)) })
		},
		func(st server.ServerStatus) {
			a.post(func() {
				s.status.Set(st)
				if st.ExitCode != nil && !st.Running {
					s.lines.Set(s.runner.Lines(300))
				}
			})
		},
	)
	a.local[id] = s
	return s
}

func (a *App) Shutdown() {
	a.localMu.Lock()
	sessions := make([]*localSession, 0, len(a.local))
	for _, s := range a.local {
		sessions = append(sessions, s)
	}
	a.localMu.Unlock()
	for _, s := range sessions {
		if s.runner != nil {
			s.runner.Kill()
		}
	}
}

type localUI struct {
	a         *App
	id        string
	tab       *ui.Signal[int]
	session   *localSession
	eulaOpen  *ui.Signal[bool]
	accepted  *ui.Signal[bool]
	launching *ui.Signal[bool]
	stopping  *ui.Signal[bool]
	progress  *ui.Signal[string]
	cmd       *ui.Signal[string]
}

func newLocalUI(a *App, id string, tab *ui.Signal[int]) *localUI {
	return &localUI{
		a:         a,
		id:        id,
		tab:       tab,
		session:   a.localSessionFor(id),
		eulaOpen:  ui.NewSignal(false),
		accepted:  ui.NewSignal(server.EulaAccepted(a.Store, id)),
		launching: ui.NewSignal(false),
		stopping:  ui.NewSignal(false),
		progress:  ui.NewSignal(""),
		cmd:       ui.NewSignal(""),
	}
}

func (l *localUI) view() {
	var sw model.SoftwareState
	swErr := l.a.Store.ReadStateJSON(l.id, "software.json", &sw)
	if swErr != nil {
		ui.Column().Style(cardStyle).Children(func() {
			ui.Text("Not built yet").Style(h3Style)
			ui.Text("Approve a plan in Chat & Plan first. Once the server is built, you can start it here.").Style(mutedStyle)
			ui.Button("Go to Chat & Plan").OnClick(func() {
				if l.tab != nil {
					l.tab.Set(0)
				}
			})
		})
		l.eulaDialog()
		return
	}
	spec, _ := l.a.Store.LoadSpec(l.id)
	st := l.session.status

	ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Gap(12), s.MinWidth(0), s.MinHeight(0)).Children(func() {
		ui.Column().Style(cardStyle).Children(func() {
			ui.Row().Style(s.Direction(s.Horizontal), s.Gap(12), s.Align(s.Center)).Children(func() {
				ui.Box().Style(
					s.Width(12), s.Height(12), s.Radius(6), s.Shrink(0),
					s.Dynamic(func() s.Attr {
						stt := st.Get()
						switch {
						case stt.Running && stt.Ready:
							return s.Background(s.Palette.Success)
						case stt.Running:
							return s.Background(s.Palette.Warning)
						default:
							return s.Background(s.Palette.Border)
						}
					}),
				)
				ui.Column().Style(s.Grow(1), s.Gap(2), s.MinWidth(0)).Children(func() {
					ui.Text(func() string {
						stt := st.Get()
						switch {
						case stt.Running && stt.Ready:
							return "Running — ready for players"
						case stt.Running:
							return "Starting the server…"
						case !stt.StartedAt.IsZero():
							return "Stopped"
						default:
							return "Stopped"
						}
					}).Style(h3Style)
					ui.Text(func() string {
						label := loaderLabel(sw.Loader) + " " + sw.MCVersion
						if sw.LoaderVersion != "" {
							label += " · " + sw.LoaderVersion
						}
						label += fmt.Sprintf(" · Java %d · %d MB RAM", sw.JavaMajor, spec.MemoryMB)
						return label
					}).Style(smallMuted)
				})
				ui.Show(func() bool { return !st.Get().Running }, func() {
					ui.PrimaryButton("Start server").Disabled(func() bool { return l.launching.Get() || l.stopping.Get() }).OnClick(l.start)
				}, func() {
					ui.Button("Stop").Disabled(func() bool { return l.stopping.Get() }).OnClick(l.stop)
				})
			})
			ui.Show(func() bool { return l.launching.Get() || l.progress.Get() != "" }, func() {
				ui.Row().Style(rowGap).Children(func() {
					ui.Spinner().Label("Preparing server")
					ui.Text(func() string {
						if l.progress.Get() != "" {
							return l.progress.Get()
						}
						return "Preparing the Java runtime…"
					}).Style(mutedStyle)
				})
			})
			ui.Show(func() bool { return st.Get().LastError != "" }, func() {
				ui.Text(func() string { return "• " + st.Get().LastError }).Style(bodyStyle, s.TextColor(s.Palette.Danger))
			})
			ui.Show(func() bool { return l.session.errMsg.Get() != "" }, func() {
				ui.Row().Style(errBannerStyle).Children(func() {
					ui.Text(l.session.errMsg).Style(bodyStyle, s.TextColor(s.Palette.Danger), s.Grow(1), s.MinWidth(0))
					ui.Button("Dismiss").OnClick(func() { l.session.errMsg.Set("") })
				})
			})
			ui.Show(func() bool { return !l.accepted.Get() }, func() {
				ui.Text("Before the first start, CommandBlock asks you to accept the Minecraft EULA. You can accept it in the dialog when you press Start, or in the plan review.").Style(smallMuted)
			})
		})
		ui.Show(func() bool { stt := st.Get(); return stt.Running && stt.Ready }, func() {
			ui.Column().Style(cardStyle).Children(func() {
				ui.Text("How to join").Style(h3Style)
				ui.Text(fmt.Sprintf("On this computer:  localhost:%d", spec.Port)).Style(bodyStyle)
				if ip := localIP(); ip != "" {
					ui.Text(fmt.Sprintf("On your local network:  %s:%d", ip, spec.Port)).Style(bodyStyle)
				}
				ui.Text("Friends outside your home network need port forwarding on your router for port " + fmt.Sprintf("%d", spec.Port) + " (and the port open in your firewall). This is only needed for self-hosting; a hosting provider sets this up for you.").Style(smallMuted)
			})
		})
		ui.Column().Style(s.Grow(1), s.MinHeight(0), s.MinWidth(0), s.Gap(6)).Children(func() {
			ui.Text("Console").Style(h3Style)
			ui.ScrollView().FollowEnd().Style(
				s.Grow(1), s.MinHeight(120), s.Padding(10), s.Radius(8), s.Background(s.Palette.Background),
				s.BorderWidth(1), s.BorderColor(s.Palette.Border), s.Gap(2), s.MinWidth(0),
			).Children(func() {
				ui.Dynamic(func() {
					lines := l.session.lines.Get()
					if len(lines) == 0 {
						ui.Text("Server output appears here when it starts.").Style(smallMuted)
						return
					}
					ui.Column().Style(s.Gap(2), s.MinWidth(0)).Children(func() {
						for _, line := range lines {
							ui.Text(line).Style(s.FontSize(12), s.LineHeight(1.3))
						}
					})
				})
			})
			ui.Row().Style(s.Direction(s.Horizontal), s.Gap(8), s.MinWidth(0)).Children(func() {
				ui.TextInput(l.cmd).Placeholder("Type a server command…").OnSubmit(l.sendCommand).Label("Console command").Style(s.Grow(1), s.MinWidth(0))
				ui.Button("Send").Disabled(func() bool { return !st.Get().Running }).OnClick(l.sendCommand)
			})
		})
	})
	l.eulaDialog()
}

func (l *localUI) start() {
	st := l.session.status.Peek()
	if st.Running || l.launching.Peek() {
		return
	}
	if !server.EulaAccepted(l.a.Store, l.id) {
		l.eulaOpen.Set(true)
		return
	}
	l.launch()
}

func (l *localUI) launch() {
	l.session.errMsg.Set("")
	l.launching.Set(true)
	l.progress.Set("Checking the Java runtime…")
	spec, err := l.a.Store.LoadSpec(l.id)
	if err != nil {
		l.launching.Set(false)
		l.progress.Set("")
		l.session.errMsg.Set("Could not read server preferences: " + err.Error())
		return
	}
	var sw model.SoftwareState
	if err := l.a.Store.ReadStateJSON(l.id, "software.json", &sw); err != nil {
		l.launching.Set(false)
		l.progress.Set("")
		l.session.errMsg.Set("The server is not built yet.")
		return
	}
	if sw.JavaMajor == 0 {
		sw.JavaMajor = server.JavaMajorFor(sw.MCVersion)
	}
	ws := l.a.Store.WorkspaceDir(l.id)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		jr, err := l.a.Runtime.EnsureJava(ctx, sw.JavaMajor, func(msg string) {
			l.a.post(func() { l.progress.Set(msg) })
		})
		if err != nil {
			l.a.post(func() {
				l.launching.Set(false)
				l.progress.Set("")
				l.session.errMsg.Set("Could not prepare Java: " + err.Error())
			})
			return
		}
		err = l.session.runner.Start(ws, jr.JavaPath, sw, spec.MemoryMB)
		l.a.post(func() {
			l.launching.Set(false)
			l.progress.Set("")
			if err != nil {
				l.session.errMsg.Set("Could not start the server: " + err.Error())
			}
		})
	}()
}

func (l *localUI) stop() {
	if l.stopping.Peek() {
		return
	}
	l.stopping.Set(true)
	l.session.errMsg.Set("")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		err := l.session.runner.Stop(ctx)
		cancel()
		if err != nil {
			l.session.runner.Kill()
		}
		l.a.post(func() {
			l.stopping.Set(false)
			l.session.lines.Set(l.session.runner.Lines(300))
			if err != nil {
				l.session.errMsg.Set("The server did not stop cleanly; it was stopped forcefully.")
			}
		})
	}()
}

func (l *localUI) sendCommand() {
	text := strings.TrimSpace(l.cmd.Peek())
	if text == "" {
		return
	}
	if err := l.session.runner.Send(text); err != nil {
		l.session.errMsg.Set("Could not send command: " + err.Error())
		return
	}
	l.cmd.Set("")
}

func (l *localUI) eulaDialog() {
	ui.Dialog(l.eulaOpen, func(panel ui.Element) {
		panel.Label("Minecraft EULA")
		ui.Column().Style(s.Gap(12), s.Width(s.Fill), s.MinWidth(0)).Children(func() {
			ui.Text("Accept the Minecraft EULA?").Style(h3Style)
			ui.Text("Minecraft servers require you to agree to the Minecraft End User License Agreement before they can start. CommandBlock never accepts it for you.").Style(bodyStyle)
			ui.Row().Style(rowGap).Children(func() {
				ui.Button("Open EULA").OnClick(func() { _ = mygo.Shell.OpenExternal("https://aka.ms/MinecraftEULA") })
			})
			ui.Row().Style(rowGap, s.Justify(s.End)).Children(func() {
				ui.Button("Cancel").OnClick(func() { l.eulaOpen.Set(false) })
				ui.PrimaryButton("I agree and start the server").OnClick(func() {
					if err := server.AcceptEula(l.a.Store, l.id); err != nil {
						l.session.errMsg.Set("Could not save the EULA acceptance: " + err.Error())
						l.eulaOpen.Set(false)
						return
					}
					l.accepted.Set(true)
					l.eulaOpen.Set(false)
					l.launch()
				})
			})
		})
	})
}
