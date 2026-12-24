package model

import (
	"strings"
	"time"
)

type Loader string

const (
	LoaderPaper    Loader = "paper"
	LoaderFabric   Loader = "fabric"
	LoaderNeoForge Loader = "neoforge"
)

func (l Loader) Valid() bool {
	switch l {
	case LoaderPaper, LoaderFabric, LoaderNeoForge:
		return true
	}
	return false
}

func (l Loader) Label() string {
	switch l {
	case LoaderPaper:
		return "Paper"
	case LoaderFabric:
		return "Fabric"
	case LoaderNeoForge:
		return "NeoForge"
	}
	return string(l)
}

func (l Loader) IsPlugin() bool { return l == LoaderPaper }

func (l Loader) TargetDir() string {
	if l.IsPlugin() {
		return "plugins"
	}
	return "mods"
}

func (l Loader) KindLabel() string {
	if l.IsPlugin() {
		return "plugin"
	}
	return "mod"
}

type Source string

const (
	SourceModrinth  Source = "modrinth"
	SourceHangar    Source = "hangar"
	SourceGenerated Source = "generated"
)

func (s Source) Valid() bool {
	return s == SourceModrinth || s == SourceHangar || s == SourceGenerated
}

// Retired reports a saved download that points at PaperMC's v2 API, which was shut down.
func (s ServerSoftware) Retired() bool {
	return strings.Contains(s.URL, "api.papermc.io/v2")
}

type ServerSpec struct {
	Name       string   `json:"name"`
	MCVersion  string   `json:"mc_version"`
	Loader     Loader   `json:"loader"`
	MaxPlayers int      `json:"max_players"`
	MemoryMB   int      `json:"memory_mb"`
	Difficulty string   `json:"difficulty"`
	Gamemode   string   `json:"gamemode"`
	PvP        bool     `json:"pvp"`
	OnlineMode bool     `json:"online_mode"`
	MOTD       string   `json:"motd"`
	Port       int      `json:"port"`
	Features   []string `json:"features"`
	Notes      string   `json:"notes"`
	HostIntent string   `json:"host_intent"`
}

func (s *ServerSpec) ApplyDefaults() {
	if s.Name == "" {
		s.Name = "My Server"
	}
	if s.Loader == "" {
		s.Loader = LoaderPaper
	}
	if s.MCVersion == "" {
		s.MCVersion = "latest"
	}
	if s.MaxPlayers <= 0 {
		s.MaxPlayers = 20
	}
	if s.MemoryMB <= 0 {
		s.MemoryMB = 2048
	}
	switch s.Difficulty {
	case "peaceful", "easy", "normal", "hard":
	default:
		s.Difficulty = "normal"
	}
	switch s.Gamemode {
	case "survival", "creative", "adventure", "spectator":
	default:
		s.Gamemode = "survival"
	}
	if s.MOTD == "" {
		s.MOTD = s.Name
	}
	if s.Port <= 0 {
		s.Port = 25565
	}
	if s.HostIntent == "" {
		s.HostIntent = "unknown"
	}
}

type Candidate struct {
	ID              string       `json:"id"`
	Source          Source       `json:"source"`
	ProjectID       string       `json:"project_id"`
	Slug            string       `json:"slug"`
	Title           string       `json:"title"`
	Description     string       `json:"description"`
	Author          string       `json:"author"`
	Downloads       int64        `json:"downloads"`
	Follows         int64        `json:"follows"`
	Updated         time.Time    `json:"updated"`
	License         string       `json:"license"`
	ServerSide      bool         `json:"server_side"`
	Loaders         []string     `json:"loaders"`
	GameVersions    []string     `json:"game_versions"`
	LatestVersionID string       `json:"latest_version_id"`
	LatestVersion   string       `json:"latest_version"`
	DownloadURL     string       `json:"download_url,omitempty"`
	SHA512          string       `json:"sha512,omitempty"`
	Dependencies    []Dependency `json:"dependencies,omitempty"`
	Score           float64      `json:"score"`
}

type Dependency struct {
	Source    Source `json:"source"`
	ProjectID string `json:"project_id"`
	VersionID string `json:"version_id,omitempty"`
	Required  bool   `json:"required"`
}

type InstallItem struct {
	Name         string        `json:"name"`
	Source       Source        `json:"source"`
	ProjectID    string        `json:"project_id"`
	VersionID    string        `json:"version_id,omitempty"`
	Version      string        `json:"version,omitempty"`
	DownloadURL  string        `json:"download_url,omitempty"`
	SHA512       string        `json:"sha512,omitempty"`
	SHA256       string        `json:"sha256,omitempty"`
	FileName     string        `json:"filename,omitempty"`
	Reason       string        `json:"reason"`
	Target       string        `json:"target"`
	RequiredBy   string        `json:"required_by,omitempty"`
	Dependencies []InstallItem `json:"dependencies,omitempty"`
}

type GeneratedItem struct {
	Slug     string `json:"slug"`
	Name     string `json:"name"`
	Platform Loader `json:"platform"`
	Spec     string `json:"spec"`
	Target   string `json:"target"`
	Reason   string `json:"reason"`
}

type ConfigIntent struct {
	File   string `json:"file"`
	Change string `json:"change"`
}

type Alternative struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

type ServerSoftware struct {
	Loader        Loader `json:"loader"`
	MCVersion     string `json:"mc_version"`
	LoaderVersion string `json:"loader_version,omitempty"`
	Build         string `json:"build,omitempty"`
	URL           string `json:"url,omitempty"`
	Checksum      string `json:"checksum,omitempty"`
	JavaMajor     int    `json:"java_major"`
}

type SoftwareState struct {
	Loader        Loader `json:"loader"`
	MCVersion     string `json:"mc_version"`
	LoaderVersion string `json:"loader_version,omitempty"`
	JavaMajor     int    `json:"java_major"`
	LaunchKind    string `json:"launch_kind"`
	LaunchFile    string `json:"launch_file"`
}

const (
	LaunchJar    = "jar"
	LaunchScript = "script"
)

type Plan struct {
	ID             string          `json:"id"`
	Revision       int             `json:"revision"`
	Spec           ServerSpec      `json:"spec"`
	ServerSoftware ServerSoftware  `json:"server_software"`
	Installs       []InstallItem   `json:"installs"`
	Generated      []GeneratedItem `json:"generated"`
	ConfigIntents  []ConfigIntent  `json:"config_intents"`
	Notes          []string        `json:"notes"`
	Alternatives   []Alternative   `json:"alternatives,omitempty"`
	CreatedAt      time.Time       `json:"created_at"`
	ApprovedAt     *time.Time      `json:"approved_at,omitempty"`
}

func (p *Plan) ItemCount() int {
	return len(p.Installs) + len(p.Generated)
}

type ManagedFile struct {
	Path    string `json:"path"`
	SHA256  string `json:"sha256"`
	Size    int64  `json:"size"`
	ModTime int64  `json:"mod_time"`
	Kind    string `json:"kind"`
	Owner   string `json:"owner,omitempty"`
}

type Manifest map[string]ManagedFile

func (m Manifest) Clone() Manifest {
	out := make(Manifest, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

type HostKind string

const (
	HostCalagopus HostKind = "calagopus"
	HostSFTP      HostKind = "sftp"
	HostManual    HostKind = "manual"
)

func (h HostKind) Label() string {
	switch h {
	case HostCalagopus:
		return "Calagopus panel"
	case HostSFTP:
		return "SFTP"
	case HostManual:
		return "ZIP upload"
	}
	return string(h)
}

type HostTarget struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	ProfileID      string   `json:"profile_id"`
	Kind           HostKind `json:"kind"`
	PanelURL       string   `json:"panel_url,omitempty"`
	ServerID       string   `json:"server_id,omitempty"`
	SFTPHost       string   `json:"sftp_host,omitempty"`
	SFTPPort       int      `json:"sftp_port,omitempty"`
	SFTPUser       string   `json:"sftp_user,omitempty"`
	SFTPRoot       string   `json:"sftp_root,omitempty"`
	PrivateKeyPath string   `json:"private_key_path,omitempty"`
	RestartURL     string   `json:"restart_url,omitempty"`
	ExportDir      string   `json:"export_dir,omitempty"`
}

type RemoteFile struct {
	Path    string    `json:"path"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"mod_time,omitempty"`
	SHA256  string    `json:"sha256,omitempty"`
}

type ChangeKind string

const (
	ChangeAdd    ChangeKind = "add"
	ChangeUpdate ChangeKind = "update"
	ChangeDelete ChangeKind = "delete"
)

type Change struct {
	Path string      `json:"path"`
	Kind ChangeKind  `json:"kind"`
	Old  ManagedFile `json:"old,omitempty"`
	New  ManagedFile `json:"new,omitempty"`
	Size int64       `json:"size"`
}

type Diff struct {
	Add    []Change `json:"add,omitempty"`
	Update []Change `json:"update,omitempty"`
	Delete []Change `json:"delete,omitempty"`
	Bytes  int64    `json:"bytes"`
}

func (d Diff) Empty() bool { return len(d.Add) == 0 && len(d.Update) == 0 && len(d.Delete) == 0 }

func (d Diff) Changes() []Change {
	out := make([]Change, 0, len(d.Add)+len(d.Update)+len(d.Delete))
	out = append(out, d.Add...)
	out = append(out, d.Update...)
	out = append(out, d.Delete...)
	return out
}

type Revision struct {
	ID           int       `json:"id"`
	CreatedAt    time.Time `json:"created_at"`
	Status       string    `json:"status"`
	Adapter      HostKind  `json:"adapter"`
	FilesAdded   int       `json:"files_added"`
	FilesUpdated int       `json:"files_updated"`
	FilesDeleted int       `json:"files_deleted"`
	Bytes        int64     `json:"bytes"`
	BeforePath   string    `json:"before_path,omitempty"`
	BundlePath   string    `json:"bundle_path,omitempty"`
	RollbackZip  string    `json:"rollback_zip,omitempty"`
	Message      string    `json:"message,omitempty"`
}

const (
	StatusVerified   = "verified"
	StatusAwaiting   = "awaiting_confirmation"
	StatusRolledBack = "rolled_back"
	StatusFailed     = "failed"
	StatusPending    = "pending"
)

type ProjectMeta struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Loader    Loader    `json:"loader"`
	MCVersion string    `json:"mc_version"`
	Phase     string    `json:"phase"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

const (
	PhaseDraft   = "draft"
	PhasePlanned = "planned"
	PhaseReady   = "ready"
)

type ChatMessage struct {
	Role    string    `json:"role"`
	Content string    `json:"content"`
	Time    time.Time `json:"time"`
}

type Activity struct {
	Time    time.Time `json:"time"`
	Phase   string    `json:"phase"`
	Kind    string    `json:"kind"`
	Message string    `json:"message"`
}

type Question struct {
	ID        string   `json:"id"`
	Prompt    string   `json:"prompt"`
	Options   []string `json:"options,omitempty"`
	AllowText bool     `json:"allow_text"`
}

type Answer struct {
	ID    string `json:"id"`
	Value string `json:"value"`
}

func NormalizeSlug(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	lastDash := false
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			lastDash = false
		default:
			if b.Len() > 0 && !lastDash {
				b.WriteByte('-')
				lastDash = true
			}
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "server"
	}
	return out
}

func ValidSlug(s string) bool {
	if len(s) < 2 || len(s) > 48 {
		return false
	}
	if s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' {
			continue
		}
		return false
	}
	return !strings.HasSuffix(s, "-")
}
