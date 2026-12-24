package hosting

import (
	"strings"

	"dev.servebuilder.app/internal/model"
)

type Profile struct {
	ID             string         `json:"id"`
	Name           string         `json:"name"`
	Summary        string         `json:"summary"`
	Keywords       []string       `json:"keywords"`
	Adapter        model.HostKind `json:"adapter"`
	APIAvailable   bool           `json:"api_available"`
	SFTPAvailable  bool           `json:"sftp_available"`
	PanelURL       string         `json:"panel_url,omitempty"`
	CredentialHelp string         `json:"credential_help"`
	ConnectSteps   []string       `json:"connect_steps"`
	RestartSteps   []string       `json:"restart_steps"`
	UploadSteps    []string       `json:"upload_steps,omitempty"`
	Notes          []string       `json:"notes,omitempty"`
}

var profiles = []Profile{
	{
		ID:             "calagopus",
		Name:           "Calagopus panel",
		Summary:        "Automatic sync: CommandBlock uploads changed files, restarts the server itself, checks startup, and can roll back.",
		Keywords:       []string{"calagopus", "panel"},
		Adapter:        model.HostCalagopus,
		APIAvailable:   true,
		SFTPAvailable:  true,
		CredentialHelp: "You need the panel address (for example https://panel.example.com), your server UUID (from the server page URL or server settings), and an API key from Dashboard → API Keys. Create the key with file and control permissions (files.read, files.read-content, files.create, files.update, files.delete, files.archive, control.start, control.stop, control.restart, control.read-console).",
		ConnectSteps: []string{
			"Open your Calagopus panel and copy its address from the browser.",
			"Open your Minecraft server in the panel and copy its UUID (the long ID in the server URL or server settings).",
			"Go to Dashboard → API Keys, create a key with the file and control permissions listed above, and paste it here.",
		},
		RestartSteps: []string{"CommandBlock stops the server, uploads the changed files, starts it again, and checks the console for a clean startup."},
		Notes: []string{
			"Only changed files are uploaded: players, worlds, logs and other server data are never touched.",
			"Large files use Calagopus's resumable upload protocol so a dropped connection does not restart the transfer.",
			"If your API key lacks file or control permissions, CommandBlock tells you what is missing; you can also switch this host to SFTP using the SFTP details on the server page.",
		},
	},
	{
		ID:             "sftp",
		Name:           "SFTP (any host)",
		Summary:        "CommandBlock uploads changed files over SFTP. You restart the server from your host panel when asked.",
		Keywords:       []string{"sftp", "file access"},
		Adapter:        model.HostSFTP,
		SFTPAvailable:  true,
		CredentialHelp: "Find the SFTP / File Access details in your host panel: hostname, port (usually 2022 or 22), username, and password (or a private key).",
		ConnectSteps: []string{
			"Open your host panel and find SFTP details or File Access.",
			"Enter the SFTP hostname, port, username, and password or private key.",
			"Enter the server folder if your host does not log you straight into it (often / or /server).",
		},
		RestartSteps: []string{
			"Open your host panel and click Restart (or Stop then Start) on the server.",
			"Wait until the server says it is running, then confirm in CommandBlock.",
		},
		Notes: []string{
			"Only files managed by CommandBlock are uploaded; worlds, logs and player data are never touched.",
			"After each sync, CommandBlock keeps a rollback copy of the files it replaced.",
		},
	},
	{
		ID:             "aternos",
		Name:           "Aternos",
		Summary:        "Aternos has no file API, so CommandBlock gives you a small update ZIP and exact upload steps.",
		Keywords:       []string{"aternos"},
		Adapter:        model.HostManual,
		PanelURL:       "https://aternos.org",
		CredentialHelp: "No credentials needed. CommandBlock packages only the files that changed and tells you where to upload them.",
		ConnectSteps:   []string{"Choose a folder on this computer for update packages."},
		UploadSteps: []string{
			"Open your server on aternos.org and go to Files.",
			"Find the update ZIP file created by CommandBlock and upload it to the server's main folder.",
			"Select the uploaded ZIP and choose Extract/Unzip so its files overwrite the old ones.",
			"Return to the server page and click Start or Restart.",
			"When the server is running again, click “It’s running” in CommandBlock.",
		},
		Notes: []string{
			"Aternos does not offer SFTP or an API, so each sync is a ZIP upload and restart.",
			"If the server will not start, CommandBlock gives you the rollback ZIP and the same steps to restore it.",
		},
	},
	{
		ID:             "shockbyte",
		Name:           "Shockbyte",
		Summary:        "Sync over SFTP and restart from the Shockbyte panel.",
		Keywords:       []string{"shockbyte"},
		Adapter:        model.HostSFTP,
		PanelURL:       "https://www.shockbyte.com",
		SFTPAvailable:  true,
		CredentialHelp: "Open the Shockbyte panel → SFTP / File Access to find the host, port, username and password.",
		ConnectSteps:   []string{"Copy the SFTP details from the Shockbyte panel and paste them here."},
		RestartSteps:   []string{"Open the Shockbyte panel and restart the server, then confirm here."},
		Notes:          []string{"If your Shockbyte control panel is Calagopus-based with API access, choose “Calagopus panel” for automatic restart and checks."},
	},
	{
		ID:             "bisecthosting",
		Name:           "BisectHosting",
		Summary:        "Sync over SFTP and restart from the BisectHosting panel.",
		Keywords:       []string{"bisecthosting", "bisect"},
		Adapter:        model.HostSFTP,
		PanelURL:       "https://www.bisecthosting.com",
		SFTPAvailable:  true,
		CredentialHelp: "In the BisectHosting panel open SFTP Details / File Access to find the host, port, username and password.",
		ConnectSteps:   []string{"Paste the SFTP details from your BisectHosting panel."},
		RestartSteps:   []string{"Restart the server in the BisectHosting panel, then confirm here."},
		Notes:          []string{"Some BisectHosting plans use a modded control panel; if your host offers a Calagopus panel with API access, the Calagopus profile can sync and restart automatically."},
	},
	{
		ID:             "apex",
		Name:           "Apex Hosting",
		Summary:        "Sync over SFTP and restart from the Apex panel.",
		Keywords:       []string{"apex"},
		Adapter:        model.HostSFTP,
		PanelURL:       "https://apexhost.gg",
		SFTPAvailable:  true,
		CredentialHelp: "In the Apex panel open FTP / SFTP Access to find the host, port, username and password.",
		ConnectSteps:   []string{"Paste the SFTP details from the Apex panel."},
		RestartSteps:   []string{"Restart the server in the Apex panel, then confirm here."},
	},
	{
		ID:             "hostinger",
		Name:           "Hostinger",
		Summary:        "Sync over SFTP and restart from the Hostinger panel.",
		Keywords:       []string{"hostinger"},
		Adapter:        model.HostSFTP,
		PanelURL:       "https://www.hostinger.com",
		SFTPAvailable:  true,
		CredentialHelp: "In the Hostinger game server panel open File Access / SFTP details and copy the host, port, username and password.",
		ConnectSteps:   []string{"Paste the SFTP details from the Hostinger panel."},
		RestartSteps:   []string{"Restart the server in the Hostinger panel, then confirm here."},
	},
	{
		ID:             "pebblehost",
		Name:           "PebbleHost",
		Summary:        "Sync over SFTP and restart from the PebbleHost panel.",
		Keywords:       []string{"pebblehost", "pebble"},
		Adapter:        model.HostSFTP,
		PanelURL:       "https://pebblehost.com",
		SFTPAvailable:  true,
		CredentialHelp: "In the PebbleHost panel open SFTP / File Access to find the host, port, username and password.",
		ConnectSteps:   []string{"Paste the SFTP details from the PebbleHost panel."},
		RestartSteps:   []string{"Restart the server in the PebbleHost panel, then confirm here."},
		Notes:          []string{"PebbleHost panels are often panel-based with API access; if your panel is Calagopus, the Calagopus profile gives automatic restarts."},
	},
	{
		ID:             "other",
		Name:           "Other host",
		Summary:        "CommandBlock prepares a small update ZIP with plain instructions you can follow in any host panel.",
		Keywords:       []string{"other", "manual", "zip"},
		Adapter:        model.HostManual,
		CredentialHelp: "No credentials needed. CommandBlock packages only what changed into a ZIP and tells you exactly where to upload it.",
		ConnectSteps:   []string{"Choose a folder on this computer for update packages."},
		UploadSteps: []string{
			"Open your host's file manager and go to the server's main folder (the one with server.jar or server.properties).",
			"Upload the update ZIP created by CommandBlock.",
			"Extract/Unzip it in place so its files overwrite the old files.",
			"Restart the server from your host panel.",
			"When the server is running again, click “It’s running” in CommandBlock.",
		},
		Notes: []string{"If your host offers SFTP, choose the SFTP profile instead for one-click uploads."},
	},
}

func Profiles() []Profile {
	out := make([]Profile, len(profiles))
	copy(out, profiles)
	return out
}

func FindProfile(id string) (Profile, bool) {
	for _, p := range profiles {
		if p.ID == id {
			return p, true
		}
	}
	return Profile{}, false
}

func FindProfileByName(name string) (Profile, bool) {
	name = strings.ToLower(strings.TrimSpace(name))
	for _, p := range profiles {
		if strings.ToLower(p.Name) == name {
			return p, true
		}
		for _, k := range p.Keywords {
			if k == name {
				return p, true
			}
		}
	}
	return Profile{}, false
}
