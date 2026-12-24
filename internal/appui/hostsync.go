package appui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"dev.servebuilder.app/internal/applog"
	"dev.servebuilder.app/internal/deploy"
	"dev.servebuilder.app/internal/hosting"
	"dev.servebuilder.app/internal/model"
)

type driftPrompt struct {
	Drift []deploy.Drift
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
