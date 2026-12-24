package appui

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"dev.servebuilder.app/internal/applog"
	"dev.servebuilder.app/internal/deploy"
	"dev.servebuilder.app/internal/hosting"
	"dev.servebuilder.app/internal/model"
	"dev.servebuilder.app/internal/server"
)

type driftPrompt struct {
	Drift []deploy.Drift
}

type hostingUI struct {
	a  *App
	c  *ui.Context
	id string

	profileNames []string
	profiles     []hosting.Profile

	targets   *ui.Signal[[]model.HostTarget]
	active    *ui.Signal[*model.HostTarget]
	state     *ui.Signal[*deploy.State]
	journal   *ui.Signal[*deploy.Journal]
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

func (h *hostingUI) wizard() {
	ui.Column().Style(cardStyle, s.Width(s.Fill)).Children(func() {
		sectionHeading("Connect your host", "Pick your hosting provider. We show exactly where to find the details and test the connection before saving.")
		ui.Field("Hosting provider", func() {
			ui.Select(h.profileName, h.profileNames).Label("Hosting provider")
		}).Description("Calagopus panel and SFTP give one-click sync and automatic restart where supported. Other hosts get a ZIP and clear steps.")
		ui.Dynamic(func() {
			prof, ok := hosting.FindProfileByName(h.profileName.Get())
			if !ok {
				return
			}
			ui.Column().Style(s.Gap(10), s.Width(s.Fill), s.MinWidth(0)).Children(func() {
				ui.Column().Style(noticeStyle).Children(func() {
					ui.Text(prof.Name).Style(h3Style)
					ui.Text(prof.Summary).Style(mutedStyle)
					ui.Text(prof.CredentialHelp).Style(smallMuted)
					for i, step := range prof.ConnectSteps {
						ui.Text(fmt.Sprintf("%d. %s", i+1, step)).Style(smallMuted)
					}
				})
				h.textField("Connection name", "A name you recognize, for example My Survival Server", prof.Name, h.name, false)
				switch prof.Adapter {
				case model.HostCalagopus:
					h.textField("Panel address", "For example https://panel.example.com", "https://…", h.panelURL, false)
					h.textField("Server UUID", "The long server ID in the Calagopus server URL or server settings", "123e4567-…", h.serverID, false)
					h.textField("API key", "Dashboard → API Keys. Needs files.read, files.read-content, files.create, files.update, files.delete, files.archive, control.start, control.stop, control.restart, control.read-console.", "Calagopus API key", h.apiKey, true)
				case model.HostSFTP:
					h.textField("SFTP host", "From SFTP / File Access in your host panel", "sftp.example.com", h.sftpHost, false)
					h.textField("SFTP port", "Usually 22 or 2022", "22", h.sftpPort, false)
					h.textField("SFTP username", "From SFTP / File Access", "user", h.sftpUser, false)
					h.textField("SFTP password", "Leave empty if you use a private key file", "Password", h.sftpPass, true)
					h.textField("Private key file (optional)", "Path to an SSH private key on this computer", "/home/you/.ssh/id_ed25519", h.keyPath, false)
					h.textField("Server folder", "The folder that contains server.jar or server.properties; usually /", "/", h.sftpRoot, false)
					h.textField("Host panel link (optional)", "Where you click Restart after a sync", "https://panel.example.com/server/…", h.restartURL, false)
				case model.HostManual:
					h.textField("Update packages folder", "Where CommandBlock saves update and rollback ZIP files", h.a.exportDirDefault(), h.exportDir, false)
				}
				ui.Row().Style(rowWrap).Children(func() {
					ui.PrimaryButton(func() string {
						if h.wizardBusy.Get() {
							return "Connecting…"
						}
						return "Save & connect"
					}).Disabled(func() bool { return h.wizardBusy.Get() }).OnClick(h.connect)
					ui.Button("Cancel").Disabled(func() bool { return h.wizardBusy.Get() }).OnClick(func() {
						h.wizardErr.Set("")
						h.showWizard.Set(false)
					})
					ui.Show(func() bool { return h.wizardBusy.Get() }, func() { ui.Spinner().Label("Testing connection") })
				})
			})
		})
		ui.Show(func() bool { return h.wizardErr.Get() != "" }, func() {
			ui.Text(h.wizardErr).Style(bodyStyle, s.TextColor(s.Palette.Danger))
		})
	})
}

func (h *hostingUI) textField(label, desc, placeholder string, sig *ui.Signal[string], password bool) {
	ui.Field(label, func() {
		ui.TextInput(sig).Password(password).Placeholder(placeholder).Label(label)
	}).Description(desc)
}

func (h *hostingUI) connect() {
	if h.wizardBusy.Peek() {
		return
	}
	prof, ok := hosting.FindProfileByName(h.profileName.Peek())
	if !ok {
		h.wizardErr.Set("Choose a hosting provider first.")
		return
	}
	name := strings.TrimSpace(h.name.Peek())
	if name == "" {
		name = prof.Name
	}
	target := model.HostTarget{Name: name, ProfileID: prof.ID, Kind: prof.Adapter}
	secrets := map[string]string{}
	switch prof.Adapter {
	case model.HostCalagopus:
		panel := strings.TrimSpace(h.panelURL.Peek())
		serverID := strings.TrimSpace(h.serverID.Peek())
		key := strings.TrimSpace(h.apiKey.Peek())
		if panel == "" || serverID == "" || key == "" {
			h.wizardErr.Set("Panel address, server UUID and API key are all required for a Calagopus panel.")
			return
		}
		if !strings.HasPrefix(panel, "http://") && !strings.HasPrefix(panel, "https://") {
			h.wizardErr.Set("Panel address must start with http:// or https://")
			return
		}
		target.PanelURL = strings.TrimRight(panel, "/")
		target.ServerID = serverID
		secrets[hosting.FieldAPIKey] = key
	case model.HostSFTP:
		host := strings.TrimSpace(h.sftpHost.Peek())
		portStr := strings.TrimSpace(h.sftpPort.Peek())
		user := strings.TrimSpace(h.sftpUser.Peek())
		pass := h.sftpPass.Peek()
		keyPath := strings.TrimSpace(h.keyPath.Peek())
		if host == "" || user == "" {
			h.wizardErr.Set("SFTP host and username are required.")
			return
		}
		port, err := strconv.Atoi(portStr)
		if err != nil || port < 1 || port > 65535 {
			h.wizardErr.Set("SFTP port must be a number between 1 and 65535.")
			return
		}
		if pass == "" && keyPath == "" {
			h.wizardErr.Set("Enter an SFTP password or the path to a private key file.")
			return
		}
		root := strings.TrimSpace(h.sftpRoot.Peek())
		if root == "" {
			root = "/"
		}
		restart := strings.TrimSpace(h.restartURL.Peek())
		if restart != "" && !strings.HasPrefix(restart, "http://") && !strings.HasPrefix(restart, "https://") {
			h.wizardErr.Set("Host panel link must start with http:// or https://")
			return
		}
		target.SFTPHost = host
		target.SFTPPort = port
		target.SFTPUser = user
		target.SFTPRoot = root
		target.PrivateKeyPath = keyPath
		target.RestartURL = restart
		if pass != "" {
			secrets[hosting.FieldSFTPPassword] = pass
		}
	case model.HostManual:
		dir := strings.TrimSpace(h.exportDir.Peek())
		if dir == "" {
			dir = h.a.exportDirDefault()
		}
		target.ExportDir = dir
		target.PanelURL = prof.PanelURL
	}
	existing := h.targets.Peek()
	existingID := ""
	for _, t := range existing {
		if strings.EqualFold(t.Name, name) && t.ProfileID == prof.ID {
			existingID = t.ID
			break
		}
	}
	if existingID != "" {
		target.ID = existingID
	} else {
		base := model.NormalizeSlug(name)
		id := base
		for n := 2; ; n++ {
			taken := false
			for _, t := range existing {
				if t.ID == id {
					taken = true
					break
				}
			}
			if !taken {
				break
			}
			id = fmt.Sprintf("%s-%d", base, n)
		}
		target.ID = id
	}
	var keyWarn error
	for field, val := range secrets {
		if val == "" {
			continue
		}
		if err := h.a.secretSet(hosting.SecretKey(target.ID, field), val); err != nil {
			keyWarn = err
		}
	}
	applog.Info("host", "connecting", "server", h.id, "host", target.Name, "kind", target.Kind)
	h.wizardBusy.Set(true)
	h.wizardErr.Set("")
	h.c.Toast("Testing connection to " + target.Name + "…")
	release := h.a.hold(h.id)
	go func() {
		defer release()
		adapter, err := h.adapterFor(target)
		if err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			err = adapter.Test(ctx)
			cancel()
			_ = adapter.Close()
		}
		h.c.Post(func() {
			h.wizardBusy.Set(false)
			if err != nil {
				h.wizardErr.Set("Connection failed: " + err.Error())
				return
			}
			if err := h.a.Deploy.SaveTarget(h.id, target); err != nil {
				h.wizardErr.Set("Connected, but could not save the connection: " + err.Error())
				return
			}
			h.refreshTargets()
			h.selectTarget(&target)
			h.showWizard.Set(false)
			h.wizardErr.Set("")
			msg := "Connected to " + target.Name
			if keyWarn != nil {
				msg += " (secret saved for this session only: system keychain unavailable)"
			}
			h.c.Toast(msg)
		})
	}()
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

func (h *hostingUI) pendingCard(t *model.HostTarget, prof hosting.Profile, j *deploy.Journal) {
	var rev model.Revision
	if st := h.state.Peek(); st != nil {
		for _, r := range st.History {
			if r.ID == j.Revision {
				rev = r
				break
			}
		}
	}
	ui.Column().Style(noticeStyle, s.Width(s.Fill)).Children(func() {
		ui.Row().Style(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(8)).Children(func() {
			ui.Text(fmt.Sprintf("Sync #%d is waiting for you", j.Revision)).Style(s.FontWeight(s.Semibold), s.Grow(1), s.MinWidth(0))
			badgeEl("Needs confirmation")
		})
		if j.Adapter == model.HostManual {
			zipPath := j.Message
			if zipPath == "" && rev.BundlePath != "" {
				zipPath = rev.BundlePath
			}
			ui.Text("Update package ready: " + zipPath).Style(bodyStyle)
			steps := prof.UploadSteps
			if len(steps) == 0 {
				steps = prof.RestartSteps
			}
			for i, step := range steps {
				ui.Text(fmt.Sprintf("%d. %s", i+1, step)).Style(mutedStyle)
			}
			if len(j.Diff.Delete) > 0 {
				var delz []string
				for _, c := range j.Diff.Delete {
					delz = append(delz, c.Path)
				}
				ui.Text("Also remove these files from the server folder: " + strings.Join(delz, ", ")).Style(smallMuted)
			}
			ui.Row().Style(rowWrap).Children(func() {
				ui.Show(func() bool { return zipPath != "" }, func() {
					ui.Button("Show update ZIP in folder").OnClick(func() {
						if p := j.Message; p != "" {
							mygo.Shell.ShowItemInFolder(p)
						}
					})
				})
				ui.Show(func() bool { return rev.RollbackZip != "" }, func() {
					ui.Button("Show rollback ZIP in folder").OnClick(func() {
						if p := rev.RollbackZip; p != "" {
							mygo.Shell.ShowItemInFolder(p)
						}
					})
				})
			})
		} else {
			ui.Text("The changed files are on your server. Restart the server in your host panel, then confirm below.").Style(bodyStyle)
			for i, step := range prof.RestartSteps {
				ui.Text(fmt.Sprintf("%d. %s", i+1, step)).Style(mutedStyle)
			}
			panel := t.RestartURL
			if panel == "" {
				panel = t.PanelURL
			}
			ui.Show(func() bool { return panel != "" }, func() {
				ui.Button("Open host panel").OnClick(func() { _ = mygo.Shell.OpenExternal(panel) })
			})
		}
		ui.Row().Style(rowWrap).Children(func() {
			ui.PrimaryButton("It’s running — confirm").Disabled(func() bool { return h.syncBusy.Get() }).OnClick(h.confirm)
			ui.Button("It didn’t start — undo").Disabled(func() bool { return h.syncBusy.Get() }).OnClick(h.rollback)
		})
	})
}

func (h *hostingUI) startSync() {
	if h.syncBusy.Peek() {
		return
	}
	t := h.active.Peek()
	if t == nil {
		return
	}
	tt := *t
	j := h.journal.Peek()
	if j != nil && j.Phase == deploy.PhaseAwaiting {
		h.syncErr.Set("Confirm or undo the previous sync first.")
		return
	}
	adapter, err := h.adapterFor(tt)
	if err != nil {
		h.syncErr.Set(err.Error())
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	h.syncCancel = cancel
	h.syncBusy.Set(true)
	h.syncErr.Set("")
	h.actionMsg.Set("")
	h.rollbackZip.Set("")
	h.syncProgress.Set("Checking what changed…")
	h.syncFrac.Set(-1)
	askDrift := func(ctx context.Context, drift []deploy.Drift) (bool, error) {
		replyCh := make(chan bool, 1)
		h.c.Post(func() {
			h.driftReply = replyCh
			h.driftPrompt.Set(&driftPrompt{Drift: drift})
			h.driftOpen.Set(true)
		})
		select {
		case ok := <-replyCh:
			return ok, nil
		case <-ctx.Done():
			h.c.Post(func() {
				h.driftOpen.Set(false)
				h.driftPrompt.Set(nil)
			})
			return false, ctx.Err()
		}
	}
	release := h.a.hold(h.id)
	go func() {
		defer release()
		defer adapter.Close()
		defer cancel()
		applog.Info("host", "sync started", "server", h.id, "host", tt.Name)
		res, err := h.a.Deploy.Sync(ctx, h.id, tt, adapter, deploy.SyncOptions{
			Emit: func(p hosting.Progress) {
				h.c.Post(func() {
					if p.Message != "" {
						h.syncProgress.Set(p.Message)
					} else if p.Stage != "" {
						h.syncProgress.Set(p.Stage)
					}
					if p.Total > 0 {
						frac := float64(p.Done) / float64(p.Total)
						if frac < 0 {
							frac = 0
						}
						if frac > 1 {
							frac = 1
						}
						h.syncFrac.Set(frac)
					} else {
						h.syncFrac.Set(-1)
					}
				})
			},
			ConfirmDrift: askDrift,
			ReadyTimeout: 5 * time.Minute,
		})
		stopped := ctx.Err() != nil // before the deferred cancel
		h.c.Post(func() {
			h.syncBusy.Set(false)
			h.syncProgress.Set("")
			h.syncFrac.Set(-1)
			h.syncCancel = nil
			h.reloadActive(tt.ID)
			if err != nil {
				if stopped {
					h.syncErr.Set("Sync canceled. Check the host before trying again.")
					return
				}
				if errors.Is(err, deploy.ErrAwaitingConfirmation) {
					h.syncErr.Set("Confirm or undo the previous sync first.")
					return
				}
				h.syncErr.Set("Sync failed: " + err.Error())
				return
			}
			if res != nil && !res.NeedsConfirmation && res.Message != "" {
				h.actionMsg.Set(res.Message)
				h.c.Toast(res.Message)
			}
		})
	}()
}

func (h *hostingUI) confirm() {
	t := h.active.Peek()
	if t == nil {
		return
	}
	rev, err := h.a.Deploy.Confirm(h.id, t.ID)
	if err != nil {
		h.syncErr.Set("Could not confirm: " + err.Error())
		return
	}
	h.reloadActive(t.ID)
	h.actionMsg.Set(fmt.Sprintf("Sync #%d confirmed — the server is up to date.", rev.ID))
	h.c.Toast("Confirmed. Server is up to date.")
}

func (h *hostingUI) rollback() {
	t := h.active.Peek()
	if t == nil || h.syncBusy.Peek() {
		return
	}
	tt := *t
	adapter, err := h.adapterFor(tt)
	if err != nil {
		h.syncErr.Set(err.Error())
		return
	}
	h.syncBusy.Set(true)
	h.syncErr.Set("")
	h.actionMsg.Set("")
	h.rollbackZip.Set("")
	h.syncProgress.Set("Restoring the previous server files…")
	h.syncFrac.Set(-1)
	release := h.a.hold(h.id)
	go func() {
		defer release()
		defer adapter.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
		defer cancel()
		applog.Info("host", "undo started", "server", h.id, "host", tt.Name)
		rev, err := h.a.Deploy.Rollback(ctx, h.id, tt.ID, adapter, func(p hosting.Progress) {
			h.c.Post(func() {
				if p.Message != "" {
					h.syncProgress.Set(p.Message)
				} else if p.Stage != "" {
					h.syncProgress.Set(p.Stage)
				}
			})
		})
		h.c.Post(func() {
			h.syncBusy.Set(false)
			h.syncProgress.Set("")
			h.syncFrac.Set(-1)
			h.reloadActive(tt.ID)
			if err != nil {
				h.syncErr.Set("Could not undo the sync: " + err.Error())
				return
			}
			if rev.RollbackZip != "" {
				h.rollbackZip.Set(rev.RollbackZip)
				h.actionMsg.Set(fmt.Sprintf("Sync #%d was undone. Upload the rollback ZIP shown below to the server, extract it, and restart.", rev.ID))
			} else {
				h.actionMsg.Set(fmt.Sprintf("Sync #%d was undone — the host has the previous files back. Restart the server in your host panel.", rev.ID))
			}
			h.c.Toast("Previous files restored")
		})
	}()
}

func (h *hostingUI) driftDialog() {
	ui.Dialog(h.driftOpen, func(panel ui.Element) {
		panel.Label("Server files changed on the host")
		ui.Column().Style(s.Gap(12), s.Width(s.Fill), s.MinWidth(0)).Children(func() {
			ui.Text("Some files on the server changed outside CommandBlock").Style(h3Style)
			ui.Dynamic(func() {
				p := h.driftPrompt.Get()
				if p == nil {
					return
				}
				ui.Text(fmt.Sprintf("%d file(s) differ from the last upload, for example someone edited them in the host panel. CommandBlock will back them up first, then upload your version.", len(p.Drift))).Style(bodyStyle)
				var samples []string
				for i, d := range p.Drift {
					if i >= 5 {
						break
					}
					samples = append(samples, fmt.Sprintf("• %s (%s on the server, %s locally)", d.Path, formatBytes(d.RemoteSize), formatBytes(d.LocalSize)))
				}
				if len(samples) > 0 {
					ui.Column().Style(codeBlockStyle).Children(func() {
						for _, sm := range samples {
							ui.Text(sm).Style(smallMuted)
						}
					})
				}
			})
			ui.Row().Style(rowWrap, s.Justify(s.End)).Children(func() {
				ui.Button("Cancel sync").OnClick(func() {
					h.driftOpen.Set(false)
					h.driftPrompt.Set(nil)
					if ch := h.driftReply; ch != nil {
						h.driftReply = nil
						ch <- false
					}
				})
				ui.PrimaryButton("Back up & use my version").OnClick(func() {
					h.driftOpen.Set(false)
					h.driftPrompt.Set(nil)
					if ch := h.driftReply; ch != nil {
						h.driftReply = nil
						ch <- true
					}
				})
			})
		})
	})
}
