package appui

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"dev.servebuilder.app/internal/applog"
	"dev.servebuilder.app/internal/hosting"
	"dev.servebuilder.app/internal/model"
)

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
