package appui

import (
	"fmt"
	"os"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"dev.servebuilder.app/internal/applog"
	"dev.servebuilder.app/internal/hosting"
	"dev.servebuilder.app/internal/model"
)

// hold marks a server as in use by background work, so it cannot be deleted
// underneath it. Call the returned function when the work is over.
func (a *App) hold(id string) (release func()) {
	a.localMu.Lock()
	defer a.localMu.Unlock()
	if a.held == nil {
		a.held = map[string]int{}
	}
	a.held[id]++
	return func() {
		a.localMu.Lock()
		defer a.localMu.Unlock()
		if a.held[id]--; a.held[id] <= 0 {
			delete(a.held, id)
		}
	}
}

// deleteBlocked says why a server cannot be deleted right now, or "".
func (a *App) deleteBlocked(id string) string {
	if why := a.busy(id); why != "" {
		return why
	}
	a.localMu.Lock()
	defer a.localMu.Unlock()
	if l := a.local[id]; l != nil && l.runner.Status().Running {
		return "This server is running. Stop it in Play here first."
	}
	return ""
}

// busy says what is working with the files of a server right now, or "".
func (a *App) busy(id string) string {
	if a.running[id] != nil {
		return "The AI is still working on this server. Stop it in Chat & Plan first."
	}
	a.localMu.Lock()
	defer a.localMu.Unlock()
	if a.held[id] > 0 {
		return "This server is starting, backing up or syncing with its host. Wait for that to finish first."
	}
	return ""
}

// deleteProject moves a server's whole folder to the system trash.
func (a *App) deleteProject(id string) error {
	if why := a.deleteBlocked(id); why != "" {
		return fmt.Errorf("%s", why)
	}
	if _, err := a.Store.LoadMeta(id); err != nil {
		return fmt.Errorf("this server no longer exists")
	}
	targets, _ := a.Deploy.ListTargets(id)
	err := a.trash(a.Store.ProjectDir(id))
	if err == nil {
		if _, serr := os.Stat(a.Store.ProjectDir(id)); serr == nil {
			err = fmt.Errorf("the folder is still there")
		}
	}
	applog.Result("app", "server moved to trash", err, "server", id)
	if err != nil {
		return fmt.Errorf("could not move it to the trash, so nothing was deleted: %w", err)
	}
	a.localMu.Lock()
	delete(a.local, id)
	a.localMu.Unlock()
	a.forgetHosts(targets)
	a.refreshProjects()
	return nil
}

// forgetHosts removes saved host passwords that no remaining server uses.
func (a *App) forgetHosts(targets []model.HostTarget) {
	if len(targets) == 0 {
		return
	}
	projects, err := a.Store.ListProjects()
	if err != nil {
		return
	}
	used := map[string]bool{}
	for _, p := range projects {
		others, err := a.Deploy.ListTargets(p.ID)
		if err != nil {
			return // unsure who still needs them, so keep them all
		}
		for _, t := range others {
			used[t.ID] = true
		}
	}
	for _, t := range targets {
		if used[t.ID] {
			continue
		}
		for _, field := range []string{hosting.FieldAPIKey, hosting.FieldSFTPPassword, hosting.FieldSFTPPassphrase} {
			_ = a.hostingSecrets().Delete(hosting.SecretKey(t.ID, field))
		}
	}
}

func (a *App) askDelete(id string) {
	meta, err := a.Store.LoadMeta(id)
	if err != nil {
		a.refreshProjects()
		return
	}
	a.deleteErr.Set(a.deleteBlocked(id))
	a.deleting.Set(&meta)
	a.deleteOpen.Set(true)
}

func (a *App) deleteDialog() {
	c := ui.Current()
	ui.Dialog(a.deleteOpen, func(panel ui.Element) {
		panel.Label("Delete server")
		ui.Dynamic(func() {
			p := a.deleting.Get()
			if p == nil {
				return
			}
			ui.Column().Style(s.Gap(12), s.Width(s.Fill), s.MinWidth(0)).Children(func() {
				ui.Text("Delete “" + p.Name + "”?").Style(h3Style)
				ui.Text(a.describeProject(*p)).Style(mutedStyle)
				ui.Text("Its worlds, backups, plugins, chat and settings move to your computer's trash. Files already uploaded to a host stay there.").Style(bodyStyle)
				ui.Show(func() bool { return a.deleteErr.Get() != "" }, func() {
					ui.Text(a.deleteErr).Style(bodyStyle, s.TextColor(s.Palette.Danger))
				})
				ui.Row().Style(rowGap, s.Justify(s.End)).Children(func() {
					ui.Button("Cancel").OnClick(func() { a.deleteOpen.Set(false) })
					ui.Button("Move to trash").Style(dangerButtonStyle).OnClick(func() {
						if err := a.deleteProject(p.ID); err != nil {
							a.deleteErr.Set(err.Error())
							return
						}
						a.deleteOpen.Set(false)
						c.Toast("“" + p.Name + "” moved to the trash")
						if strings.HasPrefix(ui.Untrack(a.router.Path), "/server/") {
							a.router.Push("/")
						}
					})
				})
			})
		})
	})
}

// describeProject tells apart servers that share a name.
func (a *App) describeProject(p model.ProjectMeta) string {
	parts := []string{"Not planned yet"}
	if p.MCVersion != "" {
		parts[0] = loaderLabel(p.Loader) + " " + p.MCVersion
	}
	parts = append(parts, "created "+shortAgo(p.CreatedAt))
	chat, _ := a.Store.LoadChat(p.ID)
	for _, m := range chat {
		if m.Role == "user" {
			text := []rune(strings.Join(strings.Fields(m.Content), " "))
			if len(text) > 60 {
				text = append(text[:60], '…')
			}
			parts = append(parts, "“"+string(text)+"”")
			break
		}
	}
	return strings.Join(parts, " · ")
}

// newServerName returns "New Server", or "New Server 2" and so on when it is taken.
func (a *App) newServerName() string {
	projects, _ := a.Store.ListProjects()
	taken := map[string]bool{}
	for _, p := range projects {
		taken[strings.ToLower(p.Name)] = true
	}
	name := "New Server"
	for n := 2; taken[strings.ToLower(name)]; n++ {
		name = fmt.Sprintf("New Server %d", n)
	}
	return name
}
