package appui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"
	"unicode"
	"unicode/utf8"

	"dev.servebuilder.app/internal/applog"
	"dev.servebuilder.app/internal/backup"
	"github.com/egoist/mygo"
	sty "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	backupsTab = 4
	jobRunning = "A backup is being made or put back. Wait for it to finish, or cancel it in Backups."
	dailyEvery = 20 * time.Hour // so that playing at the same time each day counts
)

// dailyBackup saves the world before the first start of the day.
func (l *localUI) dailyBackup() error {
	worlds := backup.For(l.a.Store, l.id)
	list, err := worlds.List()
	if err == nil && (len(list) == 0 || time.Since(list[0].Time) > dailyEvery) {
		_, err = worlds.CreateIfChanged(l.a.quit, backup.Daily, func(done, total int64) {
			l.a.post(func() {
				l.progress.Set("Backing up your world…")
				l.frac.Set(float64(done) / float64(max(total, 1)))
			})
		})
	}
	return err
}

// runJob does backup work in the background. Until it ends, the server can be
// neither started, stopped nor changed.
func (s *serverUI) runJob(title, done string, work func(ctx context.Context, progress backup.Progress) error) {
	l := s.local.session
	ctx, cancel := context.WithCancel(s.a.quit)
	l.cancelJob = cancel
	l.jobErr.Set("")
	l.jobFrac.Set(-1)
	l.job.Set(title)
	release := s.a.hold(s.id)
	s.a.runs.Add(1)
	go func() {
		defer s.a.runs.Done()
		err := work(ctx, func(done, total int64) {
			s.a.post(func() { l.jobFrac.Set(float64(done) / float64(max(total, 1))) })
		})
		cancel()
		release()
		s.a.post(func() {
			l.job.Set("")
			switch {
			case errors.Is(err, context.Canceled):
			case err != nil:
				l.jobErr.Set(sentence(err))
			default:
				s.c.Toast(done)
			}
		})
	}()
}

// sentence starts an error message with a capital letter.
func sentence(err error) string {
	r, n := utf8.DecodeRuneInString(err.Error())
	return string(unicode.ToUpper(r)) + err.Error()[n:]
}

func (s *serverUI) backUpNow() {
	l := s.local.session
	if why := s.a.busy(s.id); why != "" {
		l.jobErr.Set(why)
		return
	}
	applog.Info("ui", "back up now pressed", "server", s.id)
	st := l.runner.Status()
	if st.Running && !st.Ready {
		l.jobErr.Set("Your server is still starting. Try again when it is ready.")
		return
	}
	worlds := backup.For(s.a.Store, s.id)
	s.runJob("Backing up your world…", "Your world is backed up", func(ctx context.Context, progress backup.Progress) error {
		var made backup.Info
		save := func() (err error) {
			made, err = worlds.Create(ctx, backup.ByYou, progress)
			return err
		}
		if !st.Running {
			return save()
		}
		err := l.runner.WhileSaved(ctx, save)
		if err != nil && made.Name != "" { // the server stopped halfway, so it may be mixed up
			_ = worlds.Delete(made, os.Remove)
		}
		return err
	})
}

func (s *serverUI) restoreBackup(b backup.Info) string {
	if why := s.a.deleteBlocked(s.id); why != "" {
		return why
	}
	applog.Info("ui", "go back to a backup pressed", "server", s.id, "name", b.Name)
	s.runJob("Putting your world back…", "Your world is back to that backup", func(ctx context.Context, progress backup.Progress) error {
		return backup.For(s.a.Store, s.id).Restore(ctx, b, progress)
	})
	return ""
}

func describeReason(b backup.Info) string {
	switch b.Reason {
	case backup.ByYou:
		return "Made by you"
	case backup.BeforeChanges:
		return "Before the AI changed the server"
	case backup.BeforeRestore:
		return "Before going back to another backup"
	}
	return "Daily backup"
}

func (s *serverUI) backupsView() {
	l := s.local.session
	worlds := backup.For(s.a.Store, s.id)
	target := ui.NewSignal[*backup.Info](nil)
	confirm := ui.NewSignal(false)
	problem := ui.NewSignal("")
	logText("ui", l.jobErr)

	scroll := ui.ScrollView()
	scroll.Style(sty.Grow(1), sty.Padding(4), sty.Gap(14), sty.MinWidth(0), sty.MinHeight(0)).Children(func() {
		sectionHeading("Backups", "Copies of your worlds, and of what plugins remember about players, like homes and money.")
		ui.Column().Style(cardStyle, sty.Width(sty.Fill), sty.Gap(10)).Children(func() {
			ui.Text("The app makes one before the AI changes your server, and at the first start each day. It keeps the last 5 of those. Backups you make yourself stay until you delete them.").Style(bodyStyle)
			ui.Show(func() bool { return l.job.Get() == "" }, func() {
				ui.Row().Style(rowGap).Children(func() {
					ui.PrimaryButton("Back up now").OnClick(s.backUpNow)
					ui.Button("Open folder").Style(cardSecondaryButtonStyle).OnClick(func() {
						if err := openFolder(worlds.Dir()); err != nil {
							l.jobErr.Set("Could not open the folder: " + err.Error())
						}
					})
				})
			}, func() {
				ui.Row().Style(rowGap, sty.Width(sty.Fill)).Children(func() {
					ui.Text(l.job).Style(bodyStyle, sty.Grow(1), sty.MinWidth(0))
					ui.Button("Cancel").Style(cardSecondaryButtonStyle).OnClick(func() { l.cancelJob() })
				})
				ui.ProgressBar(l.jobFrac).Style(sty.Width(sty.Fill)).Label("Backup progress")
			})
			ui.Show(func() bool { return l.jobErr.Get() != "" }, func() {
				ui.Text(l.jobErr).Style(bodyStyle, sty.TextColor(sty.Palette.Danger))
			})
		})
		ui.Dynamic(func() {
			if s.tab.Get() != backupsTab {
				return // read the list again each time the tab opens
			}
			s.local.rev.Get()
			l.job.Get()
			list, err := worlds.List()
			if err != nil {
				ui.Text("The backups could not be read: "+err.Error()).Style(bodyStyle, sty.TextColor(sty.Palette.Danger))
				return
			}
			if len(list) == 0 {
				ui.Text("No backups yet.").Style(mutedStyle)
				return
			}
			ui.Column().Style(sty.Gap(10), sty.Width(sty.Fill), sty.MinWidth(0)).Children(func() {
				for _, b := range list {
					ui.Row().Style(cardStyle, sty.Direction(sty.Horizontal), sty.Align(sty.Center), sty.Width(sty.Fill), sty.Gap(10)).Children(func() {
						ui.Column().Style(sty.Grow(1), sty.Gap(2), sty.MinWidth(0)).Children(func() {
							ui.Text(b.Time.Local().Format("Jan 2, 15:04")).Style(h3Style)
							about := describeReason(b) + " · " + formatBytes(b.ZipBytes)
							if b.MCVersion != "" {
								about += " · Minecraft " + b.MCVersion
							}
							ui.Text(about).Style(mutedStyle)
						})
						ui.Button("Go back to this").Style(cardSecondaryButtonStyle).OnClick(func() {
							problem.Set(s.a.deleteBlocked(s.id))
							target.Set(&b)
							confirm.Set(true)
						})
						ui.Button("Delete").Label("Delete the backup of " + b.Time.Local().Format("Jan 2, 15:04")).Style(cardDangerButtonStyle).OnClick(func() {
							if l.job.Peek() != "" {
								l.jobErr.Set(jobRunning)
								return
							}
							if err := worlds.Delete(b, s.a.trash); err != nil {
								l.jobErr.Set("Could not move the backup to the trash: " + err.Error())
								return
							}
							applog.Info("backup", "moved to the trash", "server", s.id, "name", b.Name)
							s.local.rev.Update(func(n int) int { return n + 1 })
							s.c.Toast("Backup moved to the trash")
						})
					})
				}
			})
		})
	})

	ui.Dialog(confirm, func(panel ui.Element) {
		panel.Label("Go back to a backup")
		ui.Dynamic(func() {
			b := target.Get()
			if b == nil {
				return
			}
			ui.Column().Style(sty.Gap(12), sty.Width(sty.Fill), sty.MinWidth(0)).Children(func() {
				ui.Text("Go back to the world of " + b.Time.Local().Format("Jan 2 at 15:04") + "?").Style(h3Style)
				ui.Text("Everything built and collected on this server since then will be gone from the world. Your world as it is now is backed up first, so you can return to it.").Style(bodyStyle)
				ui.Text("Your plugins, and the settings you see in History, stay as they are now.").Style(mutedStyle)
				ui.Show(func() bool { return problem.Get() != "" }, func() {
					ui.Text(problem).Style(bodyStyle, sty.TextColor(sty.Palette.Danger))
				})
				ui.Row().Style(rowGap, sty.Justify(sty.End)).Children(func() {
					ui.Button("Cancel").OnClick(func() { confirm.Set(false) })
					ui.PrimaryButton("Go back").OnClick(func() {
						if why := s.restoreBackup(*b); why != "" {
							problem.Set(why)
							return
						}
						confirm.Set(false)
					})
				})
			})
		})
	})
}

func openFolder(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("make %s: %w", dir, err)
	}
	return mygo.Shell.OpenPath(dir)
}
