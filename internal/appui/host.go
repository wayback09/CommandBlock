package appui

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"dev.servebuilder.app/internal/deploy"
	"dev.servebuilder.app/internal/hosting"
	"dev.servebuilder.app/internal/model"
	"dev.servebuilder.app/internal/server"
)

type hostingUI struct {
	a  *App
	c  *ui.Context
	id string

	profileNames []string
	profiles     []hosting.Profile

	targets    *ui.Signal[[]model.HostTarget]
	active     *ui.Signal[*model.HostTarget]
	state      *ui.Signal[*deploy.State]
	journal    *ui.Signal[*deploy.Journal]
	showWizard *ui.Signal[bool]

	profileName *ui.Signal[string]
	name        *ui.Signal[string]
	panelURL    *ui.Signal[string]
	serverID    *ui.Signal[string]
	apiKey      *ui.Signal[string]
	sftpHost    *ui.Signal[string]
	sftpPort    *ui.Signal[string]
	sftpUser    *ui.Signal[string]
	sftpPass    *ui.Signal[string]
	keyPath     *ui.Signal[string]
	sftpRoot    *ui.Signal[string]
	restartURL  *ui.Signal[string]
	exportDir   *ui.Signal[string]

	wizardErr  *ui.Signal[string]
	wizardBusy *ui.Signal[bool]

	syncBusy     *ui.Signal[bool]
	syncProgress *ui.Signal[string]
	syncFrac     *ui.Signal[float64]
	syncErr      *ui.Signal[string]
	actionMsg    *ui.Signal[string]
	rollbackZip  *ui.Signal[string]
	syncCancel   context.CancelFunc

	driftOpen   *ui.Signal[bool]
	driftPrompt *ui.Signal[*driftPrompt]
	driftReply  chan bool
}

func newHostingUI(a *App, id string) *hostingUI {
	profiles := hosting.Profiles()
	names := make([]string, 0, len(profiles))
	for _, p := range profiles {
		names = append(names, p.Name)
	}
	targets, _ := a.Deploy.ListTargets(id)
	var initialActive *model.HostTarget
	var initialState *deploy.State
	var initialJournal *deploy.Journal
	if len(targets) > 0 {
		t := targets[0]
		initialActive = &t
		if st, err := a.Deploy.LoadState(id, t.ID); err == nil {
			initialState = st
		}
		if j, err := a.Deploy.LoadJournal(id, t.ID); err == nil {
			initialJournal = j
		}
	}
	h := &hostingUI{
		a:            a,
		c:            ui.Current(),
		id:           id,
		profiles:     profiles,
		profileNames: names,
		targets:      ui.NewSignalFunc(targets, slices.Equal),
		active:       ui.NewSignal(initialActive),
		state:        ui.NewSignal(initialState),
		journal:      ui.NewSignal(initialJournal),
		showWizard:   ui.NewSignal(len(targets) == 0),
		profileName:  ui.NewSignal(names[0]),
		name:         ui.NewSignal(""),
		panelURL:     ui.NewSignal(""),
		serverID:     ui.NewSignal(""),
		apiKey:       ui.NewSignal(""),
		sftpHost:     ui.NewSignal(""),
		sftpPort:     ui.NewSignal("22"),
		sftpUser:     ui.NewSignal(""),
		sftpPass:     ui.NewSignal(""),
		keyPath:      ui.NewSignal(""),
		sftpRoot:     ui.NewSignal("/"),
		restartURL:   ui.NewSignal(""),
		exportDir:    ui.NewSignal(a.exportDirDefault()),
		wizardErr:    ui.NewSignal(""),
		wizardBusy:   ui.NewSignal(false),
		syncBusy:     ui.NewSignal(false),
		syncProgress: ui.NewSignal(""),
		syncFrac:     ui.NewSignal(-1.0),
		syncErr:      ui.NewSignal(""),
		actionMsg:    ui.NewSignal(""),
		rollbackZip:  ui.NewSignal(""),
		driftOpen:    ui.NewSignal(false),
		driftPrompt:  ui.NewSignal[*driftPrompt](nil),
	}
	return h
}

func (h *hostingUI) adapterFor(t model.HostTarget) (hosting.Adapter, error) {
	return hosting.NewAdapter(t, h.a.hostingSecrets(), hosting.AdapterOptions{
		HTTPClient:        server.HTTPClient(),
		KnownHostsPath:    filepath.Join(h.a.Store.StateDir(h.id), "hosts", t.ID+"-known-hosts"),
		ExportDirFallback: h.a.exportDirDefault(),
		ReadyTimeout:      5 * time.Minute,
	})
}

func (h *hostingUI) profileForTarget(t *model.HostTarget) hosting.Profile {
	if p, ok := hosting.FindProfile(h.activeProfileID()); ok {
		return p
	}
	if p, ok := hosting.FindProfile(t.ProfileID); ok {
		return p
	}
	return hosting.Profile{Name: t.Kind.Label()}
}

func (h *hostingUI) activeProfileID() string {
	if t := h.active.Peek(); t != nil {
		return t.ProfileID
	}
	return ""
}

func (h *hostingUI) refreshTargets() {
	targets, err := h.a.Deploy.ListTargets(h.id)
	if err == nil {
		h.targets.Set(targets)
	}
}

func (h *hostingUI) selectTarget(t *model.HostTarget) {
	cp := *t
	h.active.Set(&cp)
	h.syncErr.Set("")
	h.actionMsg.Set("")
	h.rollbackZip.Set("")
	if st, err := h.a.Deploy.LoadState(h.id, cp.ID); err == nil {
		h.state.Set(st)
	} else {
		h.state.Set(nil)
	}
	if j, err := h.a.Deploy.LoadJournal(h.id, cp.ID); err == nil {
		h.journal.Set(j)
	} else {
		h.journal.Set(nil)
	}
}

func (h *hostingUI) reloadActive(id string) {
	if st, err := h.a.Deploy.LoadState(h.id, id); err == nil {
		h.state.Set(st)
	}
	if j, err := h.a.Deploy.LoadJournal(h.id, id); err == nil {
		h.journal.Set(j)
	}
}

func (h *hostingUI) view() {
	for _, sig := range []*ui.Signal[string]{h.wizardErr, h.syncErr, h.actionMsg, h.syncProgress} {
		logText("host", sig)
	}
	ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Gap(12), s.MinWidth(0), s.MinHeight(0)).Children(func() {
		ui.ScrollView().Style(s.Grow(1), s.Gap(14), s.MinWidth(0), s.MinHeight(0)).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(12)).Children(func() {
				ui.Column().Style(s.Grow(1), s.Gap(3), s.MinWidth(0)).Children(func() {
					ui.Text("Hosting").Style(h2Style)
					ui.Text("Connect a host once, then use Sync changes. CommandBlock uploads only changed files, restarts when it can, checks startup, and keeps a rollback copy.").Style(mutedStyle)
				})
				ui.Button(func() string {
					if h.showWizard.Get() {
						return "Close connection form"
					}
					return "Add host connection"
				}).OnClick(func() { h.showWizard.Update(func(b bool) bool { return !b }) })
			})
			ui.Show(h.showWizard, func() { h.wizard() })
			ui.Dynamic(func() {
				targets := h.targets.Get()
				if len(targets) == 0 {
					ui.Column().Style(cardStyle).Children(func() {
						ui.Text("No host connected yet").Style(h3Style)
						ui.Text("Choose your hosting provider above. Calagopus panels and SFTP hosts sync and restart automatically; other hosts get a small update ZIP with exact steps.").Style(mutedStyle)
					})
					return
				}
				ui.Column().Style(s.Gap(8)).Children(func() {
					ui.Text("Your host connections").Style(h3Style)
					ui.Row().Style(rowWrap).Children(func() {
						for i := range targets {
							t := targets[i]
							selected := false
							if cur := h.active.Peek(); cur != nil && cur.ID == t.ID {
								selected = true
							}
							ui.Column().Style(cardStyle, s.Width(280), s.When(selected, s.BorderColor(s.Palette.Accent))).Children(func() {
								ui.Row().Style(rowGap).Children(func() {
									ui.Text(t.Name).Style(s.FontWeight(s.Semibold), s.Grow(1), s.MinWidth(0), s.SingleLine(true))
									badgeEl(t.Kind.Label())
								})
								ui.Text("Profile: " + h.profileNameFor(t)).Style(smallMuted)
								ui.Button(func() string {
									if selected {
										return "Selected"
									}
									return "Manage"
								}).OnClick(func() { tc := t; h.selectTarget(&tc) })
							})
						}
					})
				})
			})
			ui.Dynamic(func() {
				t := h.active.Get()
				if t == nil {
					return
				}
				h.targetPanel(t)
			})
		})
		ui.Show(func() bool { return h.syncBusy.Get() }, func() {
			ui.Column().Style(cardStyle).Children(func() {
				ui.Row().Style(rowGap).Children(func() {
					ui.Spinner().Label("Syncing")
					ui.Text(func() string {
						if m := h.syncProgress.Get(); m != "" {
							return m
						}
						return "Syncing…"
					}).Style(bodyStyle)
				})
				ui.ProgressBar(func() float64 { return h.syncFrac.Get() }).Style(s.Width(s.Fill)).Label("Sync progress")
			})
		})
		ui.Show(func() bool { return h.syncErr.Get() != "" }, func() {
			ui.Row().Style(errBannerStyle).Children(func() {
				ui.Text(h.syncErr).Style(bodyStyle, s.TextColor(s.Palette.Danger), s.Grow(1), s.MinWidth(0))
				ui.Button("Dismiss").OnClick(func() { h.syncErr.Set("") })
			})
		})
		ui.Show(func() bool { return h.actionMsg.Get() != "" }, func() {
			ui.Row().Style(noticeStyle).Children(func() {
				ui.Text(h.actionMsg).Style(bodyStyle, s.Grow(1), s.MinWidth(0))
				ui.Button("Dismiss").OnClick(func() { h.actionMsg.Set("") })
			})
		})
		ui.Show(func() bool { return h.rollbackZip.Get() != "" }, func() {
			ui.Row().Style(noticeStyle).Children(func() {
				ui.Column().Style(s.Grow(1), s.Gap(2), s.MinWidth(0)).Children(func() {
					ui.Text("Rollback package ready").Style(s.FontWeight(s.Semibold))
					ui.Text(h.rollbackZip).Style(smallMuted)
					ui.Text("Upload it to the same server folder, extract it to overwrite the files, and restart the server.").Style(smallMuted)
				})
				ui.Button("Show in folder").OnClick(func() {
					if p := h.rollbackZip.Peek(); p != "" {
						mygo.Shell.ShowItemInFolder(p)
					}
				})
			})
		})
	})
	h.driftDialog()
}

func (h *hostingUI) profileNameFor(t model.HostTarget) string {
	if p, ok := hosting.FindProfile(t.ProfileID); ok {
		return p.Name
	}
	return t.Kind.Label()
}

func (h *hostingUI) targetPanel(t *model.HostTarget) {
	prof := h.profileForTarget(t)
	ui.Column().Style(cardStyle, s.Width(s.Fill), s.MinWidth(0)).Children(func() {
		ui.Row().Style(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(10), s.Wrap(true)).Children(func() {
			ui.Column().Style(s.Grow(1), s.Gap(2), s.MinWidth(0)).Children(func() {
				ui.Text(t.Name).Style(h3Style)
				ui.Text("Profile: " + prof.Name + " · " + t.Kind.Label()).Style(mutedStyle)
			})
			ui.Show(func() bool {
				j := h.journal.Get()
				return j == nil || j.Phase != deploy.PhaseAwaiting
			}, func() {
				ui.PrimaryButton("Sync changes").Disabled(func() bool { return h.syncBusy.Get() }).OnClick(h.startSync)
			})
		})
		ui.Dynamic(func() {
			st := h.state.Get()
			if st == nil || len(st.Deployed) == 0 {
				ui.Text("Nothing has been uploaded to this host yet. Sync changes uploads everything CommandBlock manages (server software, plugins/mods, seeded and edited configs) — never worlds or player data.").Style(mutedStyle)
			} else {
				ui.Text(fmt.Sprintf("%d files are synced to this host. Updates only upload what changed.", len(st.Deployed))).Style(mutedStyle)
			}
		})
		ui.Dynamic(func() {
			j := h.journal.Get()
			if j == nil || j.Phase != deploy.PhaseAwaiting {
				return
			}
			h.pendingCard(t, prof, j)
		})
		ui.Dynamic(func() {
			st := h.state.Get()
			if st == nil || len(st.History) == 0 {
				return
			}
			hist := append([]model.Revision(nil), st.History...)
			sort.Slice(hist, func(i, j int) bool { return hist[i].ID > hist[j].ID })
			if len(hist) > 8 {
				hist = hist[:8]
			}
			ui.Column().Style(s.Gap(6), s.Width(s.Fill), s.MinWidth(0)).Children(func() {
				ui.Text("Sync history").Style(h3Style)
				for _, rev := range hist {
					ui.Column().Style(s.Padding(10, 12), s.Radius(8), s.Background(s.Palette.Background), s.BorderWidth(1), s.BorderColor(s.Palette.Border), s.Gap(3)).Children(func() {
						ui.Row().Style(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(8), s.Wrap(true)).Children(func() {
							ui.Text(fmt.Sprintf("Sync #%d", rev.ID)).Style(s.FontWeight(s.Semibold))
							switch rev.Status {
							case model.StatusVerified:
								accentBadgeEl("Verified")
							case model.StatusAwaiting:
								badgeEl("Needs confirmation")
							case model.StatusRolledBack:
								dangerBadgeEl("Undone")
							case model.StatusFailed:
								dangerBadgeEl("Failed")
							default:
								badgeEl("In progress")
							}
							ui.Text(rev.CreatedAt.Local().Format("Jan 2, 15:04")).Style(smallMuted)
						})
						ui.Text(fmt.Sprintf("%d added · %d updated · %d removed · %s", rev.FilesAdded, rev.FilesUpdated, rev.FilesDeleted, formatBytes(rev.Bytes))).Style(smallMuted)
						if rev.Message != "" {
							ui.Text(rev.Message).Style(mutedStyle)
						}
						if rev.RollbackZip != "" {
							ui.Text("Rollback package: " + rev.RollbackZip).Style(smallMuted)
						}
					})
				}
			})
		})
	})
}
