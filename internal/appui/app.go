package appui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"dev.servebuilder.app/internal/applog"
	"dev.servebuilder.app/internal/agent"
	"dev.servebuilder.app/internal/catalog"
	"dev.servebuilder.app/internal/deploy"
	"dev.servebuilder.app/internal/generator"
	"dev.servebuilder.app/internal/hosting"
	"dev.servebuilder.app/internal/model"
	"dev.servebuilder.app/internal/server"
	"dev.servebuilder.app/internal/workspace"
)

const aiKeySecret = "commandblock.ai.api-key"

type Settings struct {
	AIBaseURL      string `json:"ai_base_url"`
	AIModel        string `json:"ai_model"`
	AllowGenerated bool   `json:"allow_generated"`
	ExportDir      string `json:"export_dir,omitempty"`
}

type App struct {
	Store     *workspace.Store
	Catalog   *catalog.Service
	Runtime   *server.Runtime
	Server    *server.Manager
	Generator *generator.Builder
	Deploy    *deploy.Manager
	Secrets   hosting.Secrets

	Root      string
	CacheRoot string

	settingsMu sync.RWMutex
	settings   Settings

	secretMu   sync.Mutex
	memSecrets map[string]string
	keyCache   map[string]string

	aiConfigured *ui.Signal[bool]
	projects     *ui.Signal[[]model.ProjectMeta]
	router       *ui.Router
	win          *mygo.Window
	closing      atomic.Bool
	running      map[string]*serverUI // servers with an AI run in progress; UI thread only

	localMu sync.Mutex
	local   map[string]*localSession
	runs    sync.WaitGroup // AI runs and builds, which may have a test server open
	quit    context.Context
	quitNow context.CancelFunc
	held    map[string]int // servers in use by background work; see hold

	deleteOpen *ui.Signal[bool]
	deleting   *ui.Signal[*model.ProjectMeta]
	deleteErr  *ui.Signal[string]
	trash      func(path string) error
}

func New() (*App, error) {
	root, err := mygo.App.Path(mygo.PathUserData)
	if err != nil {
		return nil, fmt.Errorf("find app data folder: %w", err)
	}
	cacheRoot, err := mygo.App.Path(mygo.PathCache)
	if err != nil || cacheRoot == "" {
		cacheRoot = filepath.Join(root, "cache")
	}
	if err := applog.Init(filepath.Join(root, "logs")); err != nil {
		fmt.Fprintln(os.Stderr, "CommandBlock: no log file:", err)
	}
	applog.Info("app", "started", "os", runtime.GOOS+"/"+runtime.GOARCH, "go", runtime.Version(), "data", root)
	a := NewApp(root, cacheRoot, hosting.MyGoSecrets{})
	st := a.currentSettings()
	applog.Info("app", "settings", "provider", st.AIBaseURL, "model", st.AIModel, "has_key", a.aiKey(st.AIBaseURL) != "", "servers", len(a.projects.Peek()))
	return a, nil
}

func NewApp(root, cacheRoot string, secrets hosting.Secrets) *App {
	if secrets == nil {
		secrets = hosting.NewMemorySecrets()
	}
	if cacheRoot == "" {
		cacheRoot = filepath.Join(root, "cache")
	}
	store := workspace.NewStore(root)
	rt := server.NewRuntime(filepath.Join(root, "runtime"), server.HTTPClient())
	srv := server.NewManager(rt, server.HTTPClient())
	gen := generator.NewBuilder(rt, filepath.Join(cacheRoot, "build"))
	cat := catalog.NewService(nil)
	dep := deploy.NewManager(store)
	a := &App{
		Store:       store,
		Catalog:     cat,
		Runtime:     rt,
		Server:      srv,
		Generator:   gen,
		Deploy:      dep,
		Secrets:     secrets,
		Root:        root,
		CacheRoot:   cacheRoot,
		memSecrets:  map[string]string{},
		keyCache:    map[string]string{},
		router:      ui.NewRouter("/"),
		local:       map[string]*localSession{},
		aiConfigured: ui.NewSignal(false),
	}
	a.settings = a.loadSettings()
	a.reloadKeyCache()
	a.quit, a.quitNow = context.WithCancel(context.Background())
	a.deleteOpen = ui.NewSignal(false)
	a.deleting = ui.NewSignal[*model.ProjectMeta](nil)
	a.deleteErr = ui.NewSignal("")
	a.trash = mygo.Shell.TrashItem
	projects, _ := store.ListProjects()
	a.projects = ui.NewSignalFunc(projects, nil)
	a.aiConfigured.Set(a.aiReady())
	return a
}

func (a *App) AttachWindow(win *mygo.Window) { a.win = win }

func (a *App) View() {
	c := ui.Current()
	c.SetThemes(nordicMintLightTheme(), nordicMintDarkTheme())
	ui.Watch(a.router.Path, func(p, _ string) {
		applog.Info("ui", "opened "+p)
		if p == "/" || strings.HasPrefix(p, "/server/") {
			a.refreshProjects()
		}
	})
	a.deleteDialog()
	ui.Column().Style(
		s.Width(s.Fill), s.Height(s.Fill), s.MinWidth(0), s.MinHeight(0),
		s.Background(s.Palette.Background),
	).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Justify(s.Center), s.Shrink(0)).Children(func() {
			ui.Row().Style(
				s.Width(s.Fill), s.MaxWidth(1040), s.Padding(24, 24, 14, 24),
				s.Gap(16), s.Align(s.Center), s.Justify(s.SpaceBetween), s.MinWidth(0),
			).Children(func() {
				ui.Row().Style(s.Direction(s.Horizontal), s.Gap(10), s.Align(s.Center), s.Shrink(0)).Children(func() {
					ui.Box().Style(
						s.Width(32), s.Height(32), s.Radius(8), s.Background(s.Palette.Accent),
						s.Align(s.Center), s.Justify(s.Center), s.Shrink(0),
					).Children(func() {
						ui.Text("CB").Style(s.FontSize(15), s.FontWeight(s.Bold), s.TextColor(s.Palette.AccentText))
					})
					ui.Text("CommandBlock").Style(s.FontSize(18), s.FontWeight(s.Bold), s.TextColor(s.Palette.Text))
				})
				ui.Row().Style(
					s.Direction(s.Horizontal), s.Gap(2), s.Padding(4), s.Radius(999),
					s.BorderWidth(1), s.BorderColor(s.Palette.Border), s.Background(s.Palette.Surface),
					s.Align(s.Center), s.Shrink(0),
				).Children(func() {
					a.navButton("Servers", func() bool {
						p := a.router.Path()
						return p == "/" || strings.HasPrefix(p, "/server/")
					}, "/")
					a.navButton("Settings", func() bool { return a.router.Path() == "/settings" }, "/settings")
				})
				ui.Button("New server").Style(headerPrimaryButtonStyle).OnClick(a.newProject)
			})
		})
		ui.Box().Style(s.Grow(1), s.Width(s.Fill), s.MinWidth(0), s.MinHeight(0), s.Overflow(s.Clip)).Children(func() {
			a.router.View(func(r *ui.Route) {
				switch {
				case r.Match("/"):
					r.Title("Servers")
					a.homeView(r)
				case r.Match("/server/{id}"):
					r.Title("Server")
					a.serverView(r, r.Param("id"))
				case r.Match("/settings"):
					r.Title("Settings")
					a.settingsView(r)
				default:
					ui.Column().Style(pageStyle).Children(func() {
						ui.Text("Page not found").Style(h2Style)
						ui.Button("Go home").OnClick(func() { a.router.Push("/") })
					})
				}
			})
		})
	})
}

func (a *App) navButton(label string, active func() bool, target string) {
	ui.Button(label).Style(
		s.Radius(999), s.Background(s.Transparent), s.BorderWidth(0), s.Padding(6, 16), s.FontSize(13),
		s.Dynamic(func() s.Attr {
			if active() {
				return s.Of(
					s.Background(s.Palette.Accent), s.TextColor(s.Palette.AccentText),
					s.FontWeight(s.Semibold), s.Hover(s.Background(s.Palette.Accent)),
				)
			}
			return s.Of(
				s.Background(s.Transparent), s.TextColor(s.Palette.TextMuted), s.FontWeight(s.Medium),
				s.Hover(s.Background(s.Palette.SurfaceHover), s.TextColor(s.Palette.Text)),
			)
		}),
	).OnClick(func() { a.router.Push(target) })
}

func (a *App) refreshProjects() {
	projects, err := a.Store.ListProjects()
	if err != nil {
		return
	}
	a.projects.Set(projects)
}

func (a *App) post(fn func()) {
	if a.closing.Load() {
		return // the window is waiting for servers to stop
	}
	if a.win != nil {
		a.win.Update(fn)
		return
	}
	fn()
}

func (a *App) loadSettings() Settings {
	s := Settings{AIBaseURL: "https://api.openai.com/v1", AllowGenerated: true}
	data, err := os.ReadFile(filepath.Join(a.Root, "settings.json"))
	if err == nil {
		_ = json.Unmarshal(data, &s)
	}
	if strings.TrimSpace(s.AIBaseURL) == "" {
		s.AIBaseURL = "https://api.openai.com/v1"
	}
	return s
}

func (a *App) saveSettings(s Settings) error {
	a.settingsMu.Lock()
	a.settings = s
	a.settingsMu.Unlock()
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	err = workspace.WriteFileAtomic(filepath.Join(a.Root, "settings.json"), data, 0o644)
	applog.Result("app", "settings saved", err, "provider", s.AIBaseURL, "model", s.AIModel, "allow_generated", s.AllowGenerated)
	return err
}

func (a *App) currentSettings() Settings {
	a.settingsMu.RLock()
	defer a.settingsMu.RUnlock()
	return a.settings
}

func (a *App) reloadKeyCache() {
	keys := []string{aiKeySecret}
	if a.Secrets == nil {
		return
	}
	a.secretMu.Lock()
	defer a.secretMu.Unlock()
	for _, k := range keys {
		if v, err := a.Secrets.Get(k); err == nil && v != "" {
			a.keyCache[k] = v
			applog.Secret(v)
		}
	}
}

func (a *App) secretGet(key string) (string, error) {
	a.secretMu.Lock()
	if v, ok := a.keyCache[key]; ok && v != "" {
		a.secretMu.Unlock()
		return v, nil
	}
	a.secretMu.Unlock()
	if a.Secrets != nil {
		if v, err := a.Secrets.Get(key); err == nil {
			a.secretMu.Lock()
			a.keyCache[key] = v
			if a.memSecrets == nil {
				a.memSecrets = map[string]string{}
			}
			a.memSecrets[key] = v
			a.secretMu.Unlock()
			applog.Secret(v)
			return v, nil
		}
	}
	a.secretMu.Lock()
	defer a.secretMu.Unlock()
	if v, ok := a.memSecrets[key]; ok && v != "" {
		return v, nil
	}
	return "", hosting.ErrSecretNotFound
}

func (a *App) secretSet(key, value string) error {
	a.secretMu.Lock()
	if a.memSecrets == nil {
		a.memSecrets = map[string]string{}
	}
	if a.keyCache == nil {
		a.keyCache = map[string]string{}
	}
	applog.Secret(value)
	applog.Info("app", "secret changed", "name", key, "removed", value == "")
	if value == "" {
		delete(a.memSecrets, key)
		delete(a.keyCache, key)
	} else {
		a.memSecrets[key] = value
		a.keyCache[key] = value
	}
	a.secretMu.Unlock()
	if a.Secrets == nil {
		return nil
	}
	if value == "" {
		return a.Secrets.Delete(key)
	}
	return a.Secrets.Set(key, value)
}

func (a *App) aiReady() bool {
	s := a.currentSettings()
	return strings.TrimSpace(s.AIBaseURL) != "" && strings.TrimSpace(s.AIModel) != ""
}

func (a *App) updateAIStatus() {
	a.aiConfigured.Set(a.aiReady())
}

func (a *App) newRunner() (*agent.Runner, error) {
	s := a.currentSettings()
	cfg := agent.Config{
		BaseURL: strings.TrimSpace(s.AIBaseURL),
		Model:   strings.TrimSpace(s.AIModel),
	}
	cfg.APIKey = a.aiKey(cfg.BaseURL)
	client := agent.NewClient(cfg)
	if err := client.Validate(); err != nil {
		return nil, errors.New("Set up your AI provider in Settings first (" + err.Error() + ")")
	}
	runner := agent.NewRunner(client, a.Store, a.Catalog, a.Server, a.Runtime, a.Generator)
	runner.AllowGenerated = s.AllowGenerated
	return runner, nil
}

func (a *App) exportDirDefault() string {
	s := a.currentSettings()
	if strings.TrimSpace(s.ExportDir) != "" {
		return strings.TrimSpace(s.ExportDir)
	}
	return filepath.Join(a.Root, "exports")
}

// hostingSecrets exposes the app's secret cache as a hosting.Secrets store.
type hostingSecrets struct{ a *App }

func (h hostingSecrets) Get(key string) (string, error) { return h.a.secretGet(key) }
func (h hostingSecrets) Set(key, value string) error   { return h.a.secretSet(key, value) }
func (h hostingSecrets) Delete(key string) error {
	if h.a.Secrets != nil {
		_ = h.a.Secrets.Delete(key)
	}
	h.a.secretMu.Lock()
	defer h.a.secretMu.Unlock()
	delete(h.a.memSecrets, key)
	delete(h.a.keyCache, key)
	return nil
}

func (a *App) hostingSecrets() hosting.Secrets { return hostingSecrets{a: a} }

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
			ui.Button("Delete").Label("Delete "+p.Name).Style(cardDangerButtonStyle).OnClick(func() { a.askDelete(p.ID) })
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

func (a *App) settingsView(r *ui.Route) {
	r.Page().Style(pageStyle, s.Overflow(s.Scroll))
	cur := a.currentSettings()
	baseURL := ui.NewSignal(cur.AIBaseURL)
	modelSig := ui.NewSignal(cur.AIModel)
	keySig := ui.NewSignal(a.aiKey(cur.AIBaseURL))
	showKey := ui.NewSignal(false)
	allowGen := ui.NewSignal(cur.AllowGenerated)
	exportDir := ui.NewSignal(cur.ExportDir)
	status := ui.NewSignal("")
	testing := ui.NewSignal(false)
	models := ui.NewSignalFunc([]string(nil), nil)
	modelsBusy := ui.NewSignal(false)
	modelsMsg := ui.NewSignal("")

	logText("settings", status)
	logText("settings", modelsMsg)

	c := ui.Current()
	var modelsCancel context.CancelFunc
	var pendingTimer func()
	var modelSeq atomic.Int64
	loadModels := func() {
		if pendingTimer != nil {
			pendingTimer()
			pendingTimer = nil
		}
		base := strings.TrimSpace(baseURL.Peek())
		key := strings.TrimSpace(keySig.Peek())
		if base == "" {
			modelsMsg.Set("Enter the Base URL first.")
			return
		}
		if key == "" && !isLocalURL(base) {
			modelsMsg.Set("Paste your API key first to load models.")
			return
		}
		if modelsCancel != nil {
			modelsCancel()
		}
		mySeq := modelSeq.Add(1)
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Second)
		modelsCancel = cancel
		modelsBusy.Set(true)
		modelsMsg.Set("Loading models…")
		models.Set(nil)
		cl := agent.NewClient(agent.Config{BaseURL: base, APIKey: key})
		go func() {
			list, err := cl.ListModels(ctx)
			cancel()
			c.Post(func() {
				if modelSeq.Load() != mySeq {
					return
				}
				modelsBusy.Set(false)
				if err != nil {
					modelsMsg.Set("Could not list models. " + agent.FriendlyError(err))
					return
				}
				models.Set(list)
				msg := fmt.Sprintf("Loaded %d models. Choose one or type your own.", len(list))
				if strings.TrimSpace(modelSig.Peek()) == "" {
					if pick := pickPreferredModel(list); pick != "" {
						modelSig.Set(pick)
						msg = fmt.Sprintf("Loaded %d models and chose %s. You can pick another.", len(list), pick)
					}
				}
				modelsMsg.Set(msg)
			})
		}()
	}
	scheduleModels := func() {
		if pendingTimer != nil {
			pendingTimer()
			pendingTimer = nil
		}
		pendingTimer = c.After(500*time.Millisecond, func() {
			pendingTimer = nil
			if base := strings.TrimSpace(baseURL.Peek()); base != "" && (strings.TrimSpace(keySig.Peek()) != "" || isLocalURL(base)) {
				loadModels()
			}
		})
	}
	// Each provider keeps its own key; a model name from one means nothing to another.
	useProvider := func(base string) {
		if sameProvider(base, baseURL.Peek()) {
			return
		}
		baseURL.Set(base)
		keySig.Set(a.aiKey(base))
		modelSig.Set("")
		models.Set(nil)
		status.Set("")
		modelsMsg.Set("Paste your API key for this provider to load its models.")
		scheduleModels()
	}
	ui.Watch(func() string {
		if strings.TrimSpace(keySig.Get()) == "" || strings.TrimSpace(baseURL.Get()) == "" {
			return ""
		}
		return "ready"
	}, func(ready, prev string) {
		if ready == "ready" && prev == "" && len(models.Peek()) == 0 && !modelsBusy.Peek() {
			scheduleModels()
		}
	})

	ui.ScrollView().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Justify(s.Center)).Children(func() {
			ui.Column().Style(
				s.Width(s.Fill), s.MaxWidth(1040), s.Padding(14, 24, 28, 24),
				s.Gap(24), s.MinWidth(0),
			).Children(func() {
				ui.Column().Style(s.Gap(4)).Children(func() {
					ui.Text("Settings").Style(titleStyle)
					ui.Text("Configure your AI provider, model defaults, and local package paths.").Style(leadStyle)
				})
				ui.Row().Style(s.Width(s.Fill), s.Gap(24), s.Align(s.Start), s.MinWidth(0)).Children(func() {
					ui.Column().Style(
						launchCardStyle, s.Grow(1), s.Basis(0), s.MinWidth(0), s.Padding(24), s.Gap(20),
					).Children(func() {
						ui.Row().Style(
							s.Width(s.Fill), s.Justify(s.SpaceBetween), s.Gap(16), s.Align(s.Start),
							s.Padding(0, 0, 16, 0), s.BorderWidth(0, 0, 1, 0), s.BorderColor(s.Palette.Border),
						).Children(func() {
							ui.Column().Style(s.Gap(4), s.MinWidth(0)).Children(func() {
								ui.Text("AI provider").Style(s.FontSize(17), s.FontWeight(s.Bold), s.TextColor(s.Palette.Text))
								ui.Text("Connect any OpenAI-compatible endpoint to plan worlds and configure plugins.").Style(mutedStyle)
							})
							ui.Row().Style(
								s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(6), s.Padding(4, 10),
								s.Radius(999), s.Background(s.Palette.SurfaceHover),
								s.BorderWidth(1), s.BorderColor(s.Palette.Border), s.Shrink(0),
							).Children(func() {
								ui.Box().Style(
									s.Width(8), s.Height(8), s.Radius(4), s.Shrink(0),
									s.Dynamic(func() s.Attr {
										if a.aiConfigured.Get() {
											return s.Background(s.Palette.Accent)
										}
										return s.Background(s.Palette.TextMuted)
									}),
								)
								ui.Text(func() string {
									if a.aiConfigured.Get() {
										return "Configured"
									}
									return "Not configured"
								}).Style(s.FontSize(12), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Accent))
							})
						})
						ui.Form(func() {
							ui.Field("Provider", func() {
								ui.Row().Style(s.Direction(s.Horizontal), s.Gap(8), s.Wrap(true), s.MinWidth(0)).Children(func() {
									for _, p := range aiProviders {
										ui.Button(p.name).Style(cardSecondaryButtonStyle, s.Padding(6, 12), s.Radius(12), s.FontSize(13),
											s.Dynamic(func() s.Attr {
												if sameProvider(baseURL.Get(), p.baseURL) {
													return s.BorderColor(s.Palette.Accent)
												}
												return s.BorderColor(s.Palette.Border)
											})).OnClick(func() { useProvider(p.baseURL) })
									}
								})
							}).Description("Pick one to fill in its address. Your key is remembered separately for each provider.")
							ui.Field("Base URL", func() {
								ui.TextInput(baseURL).Placeholder("https://api.openai.com/v1").OnChange(scheduleModels).Label("Base URL").Style(mintInputStyle)
							}).Description("Filled in by the buttons above. Change it only for another OpenAI-compatible provider.")
							ui.Field("API key", func() {
								ui.Row().Style(s.Direction(s.Horizontal), s.Gap(8), s.Align(s.Center), s.MinWidth(0)).Children(func() {
									ui.TextInput(keySig).Password(func() bool { return !showKey.Get() }).Placeholder("sk-…").OnChange(scheduleModels).Label("API key").Style(mintInputStyle, s.Grow(1), s.Basis(0))
									ui.Button(func() string {
										if showKey.Get() {
											return "Hide"
										}
										return "Show"
									}).Style(cardSecondaryButtonStyle, s.Padding(8, 12), s.Radius(12), s.FontSize(13)).OnClick(func() {
										showKey.Update(func(b bool) bool { return !b })
									})
								})
							}).Description("Stored locally on your machine. Used to authenticate requests and load models.")
							ui.Field("Model", func() {
								ui.TextInput(modelSig).Placeholder("e.g. gpt-4o-mini").Label("Model").Style(mintInputStyle)
							}).Description("Type a model ID directly or pick one from the selector below.")
							ui.Show(func() bool { return len(models.Get()) > 0 }, func() {
								ui.Field("Choose from provider models", func() {
									ui.Select(modelSig, models).Label("Choose from provider models").Style(mintInputStyle, s.Font("sans-serif"))
								}).Description("Loaded from your provider's /models endpoint.")
							})
							ui.Field("Custom plugins/mods", func() {
								ui.Row().Style(
									s.Width(s.Fill), s.Justify(s.SpaceBetween), s.Align(s.Center), s.Gap(12),
									s.Padding(10, 14), s.Radius(12), s.Background(s.Palette.SurfaceHover),
									s.BorderWidth(1), s.BorderColor(s.Palette.Border),
								).Children(func() {
									ui.Text("Allow the AI to generate a new plugin or mod when the catalog has no match").
										Style(s.FontSize(13), s.LineHeight(1.35), s.TextColor(s.Palette.Text), s.Grow(1), s.MinWidth(0))
									ui.Switch(allowGen, "").Label("Allow generated plugins/mods")
								})
							}).Description("Generated code is always shown in the plan for your approval before it runs.")
							ui.Field("Update packages folder", func() {
								ui.TextInput(exportDir).Placeholder(a.exportDirDefault()).Label("Update packages folder").Style(mintInputStyle)
							}).Description("Directory for custom packages, datapacks, and ZIP exports.")
							ui.Field("Activity log", func() {
								ui.Row().Style(s.Direction(s.Horizontal), s.Gap(8), s.MinWidth(0)).Children(func() {
									ui.Button("Open log").Style(cardSecondaryButtonStyle, s.Padding(6, 12), s.Radius(12), s.FontSize(13)).OnClick(func() {
										if err := mygo.Shell.OpenPath(applog.Path()); err != nil {
											c.Toast("Could not open the log: " + err.Error())
										}
									})
									ui.Button("Show in folder").Style(cardSecondaryButtonStyle, s.Padding(6, 12), s.Radius(12), s.FontSize(13)).OnClick(func() {
										mygo.Shell.ShowItemInFolder(applog.Path())
									})
								})
							}).Description("Everything the app does, kept only on this computer. API keys and passwords are left out, but chats and server output are included, so check it before sharing.")
						})
						ui.Column().Style(
							s.Width(s.Fill), s.Gap(12), s.Padding(16, 0, 0, 0),
							s.BorderWidth(1, 0, 0, 0), s.BorderColor(s.Palette.Border),
						).Children(func() {
							ui.Row().Style(s.Direction(s.Horizontal), s.Gap(12), s.Align(s.Center), s.MinWidth(0)).Children(func() {
								ui.Button(func() string {
									if modelsBusy.Get() {
										return "Loading models…"
									}
									return "Load models"
								}).Style(cardSecondaryButtonStyle, s.Padding(6, 14), s.Radius(12), s.FontSize(13)).
									Disabled(func() bool { return modelsBusy.Get() }).OnClick(loadModels)
								ui.Show(func() bool { return modelsBusy.Get() }, func() { ui.Spinner().Label("Loading models") })
								ui.Show(func() bool { return modelsMsg.Get() != "" }, func() {
									ui.Text(modelsMsg).Style(smallMuted, s.Grow(1), s.MinWidth(0))
								})
							})
							ui.Row().Style(s.Direction(s.Horizontal), s.Gap(12), s.Align(s.Center), s.MinWidth(0)).Children(func() {
								ui.Button("Save settings").Style(cardPrimaryButtonStyle, s.Padding(8, 16), s.Radius(12), s.FontSize(13)).OnClick(func() {
									next := Settings{
										AIBaseURL:      strings.TrimSpace(baseURL.Peek()),
										AIModel:        strings.TrimSpace(modelSig.Peek()),
										AllowGenerated: allowGen.Peek(),
										ExportDir:      strings.TrimSpace(exportDir.Peek()),
									}
									if err := a.saveSettings(next); err != nil {
										status.Set("Could not save settings: " + err.Error())
										return
									}
									var keyErr error
									if k := strings.TrimSpace(keySig.Peek()); k != "" {
										keyErr = a.secretSet(aiKeyName(next.AIBaseURL), k)
									}
									a.updateAIStatus()
									if keyErr != nil {
										status.Set("Saved for this session, but the system keychain refused the key: " + keyErr.Error())
									} else {
										status.Set("Settings saved.")
									}
									ui.Current().Toast("Settings saved")
								})
								ui.Button(func() string {
									if testing.Get() {
										return "Testing…"
									}
									return "Test connection"
								}).Style(cardSecondaryButtonStyle, s.Padding(8, 16), s.Radius(12), s.FontSize(13)).
									Disabled(func() bool { return testing.Get() }).OnClick(func() {
									clearCtxBase := strings.TrimSpace(baseURL.Peek())
									clearCtxModel := strings.TrimSpace(modelSig.Peek())
									key := strings.TrimSpace(keySig.Peek())
									if key == "" {
										key = a.aiKey(clearCtxBase)
									}
									testing.Set(true)
									status.Set("Testing connection…")
									cl := agent.NewClient(agent.Config{BaseURL: clearCtxBase, Model: clearCtxModel, APIKey: key})
									go func() {
										ctx, cancel := context.WithTimeout(context.Background(), 95*time.Second)
										defer cancel()
										err := cl.TestConnection(ctx)
										a.post(func() {
											testing.Set(false)
											if err != nil {
												status.Set("Connection failed. " + agent.FriendlyError(err))
											} else {
												status.Set("Connected successfully.")
											}
										})
									}()
								})
								ui.Show(func() bool { return testing.Get() }, func() { ui.Spinner().Label("Testing connection") })
								ui.Show(func() bool { return status.Get() != "" }, func() {
									ui.Text(status).Style(s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(s.Palette.Accent))
								})
							})
						})
					})
					ui.Column().Style(launchCardStyle, s.Width(320), s.MinWidth(0), s.Padding(24), s.Gap(16)).Children(func() {
						ui.Row().Style(s.Direction(s.Horizontal), s.Gap(10), s.Align(s.Center), s.MinWidth(0)).Children(func() {
							ui.Box().Style(
								s.Width(32), s.Height(32), s.Radius(12), s.Background(s.Palette.SurfaceHover),
								s.BorderWidth(1), s.BorderColor(s.Palette.Border),
								s.Align(s.Center), s.Justify(s.Center), s.Shrink(0),
							).Children(func() {
								ui.Text("i").Style(s.FontSize(15), s.FontWeight(s.Bold), s.TextColor(s.Palette.Accent))
							})
							ui.Text("How CommandBlock works").Style(s.FontSize(17), s.FontWeight(s.Bold), s.TextColor(s.Palette.Text), s.Grow(1), s.MinWidth(0))
						})
						for _, paragraph := range []string{
							"Describe the Minecraft server you want in plain language. CommandBlock chooses the loader, version, plugins or mods, and server.properties.",
							"Before any file is downloaded or written to disk, you review the full plan, config changes, and the Mojang EULA notice.",
							"Once built, launch locally to play on localhost or configure external hosting from the server workspace.",
						} {
							ui.Text(paragraph).Style(s.FontSize(13), s.LineHeight(1.55), s.TextColor(s.Palette.Text))
						}
						ui.Column().Style(s.Width(s.Fill), s.Padding(12, 0, 0, 0), s.BorderWidth(1, 0, 0, 0), s.BorderColor(s.Palette.Border)).Children(func() {
							ui.Text("API keys and server files stay on your machine.").Style(s.FontSize(12), s.LineHeight(1.4), s.TextColor(s.Palette.TextMuted))
						})
					})
				})
			})
		})
	})
}
