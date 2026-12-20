package appui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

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

	localMu sync.Mutex
	local   map[string]*localSession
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
	return NewApp(root, cacheRoot, hosting.MyGoSecrets{}), nil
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
	projects, _ := store.ListProjects()
	a.projects = ui.NewSignalFunc(projects, nil)
	a.aiConfigured.Set(a.aiReady())
	return a
}

func (a *App) AttachWindow(win *mygo.Window) { a.win = win }

func (a *App) View() {
	nav := ui.NewSignal(ui.Untrack(a.router.Path))
	ui.Watch(a.router.Path, func(p, _ string) {
		if p != "" {
			nav.Set(p)
		}
		if p == "/" || strings.HasPrefix(p, "/server/") {
			a.refreshProjects()
		}
	})
	ui.Watch(nav.Get, func(p, prev string) {
		if p != "" && p != ui.Untrack(a.router.Path) {
			a.router.Push(p)
		}
	})
	ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill), s.Align(s.Stretch)).Children(func() {
		ui.Sidebar(nav, func() {
			ui.SidebarSection("CommandBlock", nil, func() {
				ui.SidebarItem("/", nil, "Servers")
				ui.SidebarItem("/settings", nil, "Settings")
			})
		}).Label("Navigation").Style(
			s.Width(200), s.MinWidth(200), s.Height(s.Fill), s.Shrink(0),
			s.BorderWidth(0, 1, 0, 0), s.BorderColor(s.Palette.Border),
		)
		ui.Box().Style(s.Grow(1), s.Height(s.Fill), s.MinWidth(0), s.MinHeight(0), s.Overflow(s.Clip)).Children(func() {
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

func (a *App) refreshProjects() {
	projects, err := a.Store.ListProjects()
	if err != nil {
		return
	}
	a.projects.Set(projects)
}

func (a *App) post(fn func()) {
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
	return workspace.WriteFileAtomic(filepath.Join(a.Root, "settings.json"), data, 0o644)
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
	if key, err := a.secretGet(aiKeySecret); err == nil {
		cfg.APIKey = key
	}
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
	r.Page().Style(pageStyle, s.Overflow(s.Scroll))
	ui.Column().Style(s.Gap(18), s.Width(s.Fill), s.MinWidth(0)).Children(func() {
		ui.Row().Style(s.Align(s.Center), s.Gap(12)).Children(func() {
			ui.Column().Style(s.Gap(4), s.Grow(1), s.MinWidth(0)).Children(func() {
				ui.Text("CommandBlock").Style(titleStyle)
				ui.Text("Describe a Minecraft server in plain language. The AI weighs plugins on Modrinth and Hangar, builds anything missing, configures everything, and keeps it synced with your host.").Style(mutedStyle)
			})
			ui.PrimaryButton("New server").OnClick(func() { a.newProject(r) })
		})
		ui.Show(func() bool { return !a.aiConfigured.Get() }, func() {
			ui.Row().Style(warnCardStyle).Children(func() {
				ui.Column().Style(s.Grow(1), s.Gap(2), s.MinWidth(0)).Children(func() {
					ui.Text("Connect an AI provider to start").Style(h3Style)
					ui.Text("Bring your own OpenAI-compatible endpoint and key. It is stored in your system keychain.").Style(mutedStyle)
				})
				ui.Button("Open settings").OnClick(func() { a.router.Push("/settings") })
			})
		})
		ui.Show(func() bool { return len(a.projects.Get()) == 0 }, func() {
			ui.Column().Style(cardStyle).Children(func() {
				ui.Text("No servers yet").Style(h3Style)
				ui.Text("Click New server and describe what you want, for example:").Style(mutedStyle)
				examples := []string{
					"A friendly 1.21.4 Paper survival server for 20 friends with land claims and an economy shop",
					"Hardcore modded 1.21.1 Fabric server with a modded RPG feel and 10 players",
					"A small creative building server with WorldEdit and plots",
				}
				for _, ex := range examples {
					prompt := ex
					ui.Button(prompt).OnClick(func() { a.newProjectWithPrompt(r, prompt) })
				}
			})
		}, func() {
			ui.Column().Style(s.Gap(10)).Children(func() {
				ui.Text("Your servers").Style(h2Style)
				ui.Row().Style(rowWrap).Children(func() {
					ui.For(a.projects, func(p model.ProjectMeta) string { return p.ID }, func(p model.ProjectMeta) {
						a.projectCard(p)
					})
				})
			})
		})
	})
}

func (a *App) projectCard(p model.ProjectMeta) {
	ui.Column().Style(cardStyle, s.Width(320)).Children(func() {
		ui.Row().Style(rowGap).Children(func() {
			ui.Text(p.Name).Style(h3Style, s.Grow(1), s.MinWidth(0), s.SingleLine(true))
			switch p.Phase {
			case model.PhaseReady:
				accentBadgeEl(phaseLabel(p.Phase))
			default:
				badgeEl(phaseLabel(p.Phase))
			}
		})
		ui.Row().Style(s.Direction(s.Horizontal), s.Gap(6), s.Wrap(true)).Children(func() {
			badgeEl(loaderLabel(p.Loader))
			if p.MCVersion != "" {
				badgeEl(p.MCVersion)
			}
		})
		if !p.UpdatedAt.IsZero() {
			ui.Text("Updated " + p.UpdatedAt.Local().Format("Jan 2, 15:04")).Style(smallMuted)
		}
		ui.Row().Style(rowGap).Children(func() {
			ui.PrimaryButton("Open").OnClick(func() { a.router.Push("/server/" + p.ID) })
			ui.Button("Chat").OnClick(func() { a.router.Push("/server/" + p.ID + "?tab=0") })
		})
	})
}

func (a *App) newProject(r *ui.Route) {
	meta, err := a.Store.CreateProject("New Server")
	if err != nil {
		ui.Current().Toast("Could not create server: " + err.Error())
		return
	}
	a.refreshProjects()
	a.router.Push("/server/" + meta.ID)
}

func (a *App) newProjectWithPrompt(r *ui.Route, prompt string) {
	meta, err := a.Store.CreateProject("New Server")
	if err != nil {
		ui.Current().Toast("Could not create server: " + err.Error())
		return
	}
	a.refreshProjects()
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
	curKey := ""
	if key, err := a.secretGet(aiKeySecret); err == nil {
		curKey = key
	}
	keySig := ui.NewSignal(curKey)
	showKey := ui.NewSignal(false)
	allowGen := ui.NewSignal(cur.AllowGenerated)
	exportDir := ui.NewSignal(cur.ExportDir)
	status := ui.NewSignal("")
	testing := ui.NewSignal(false)
	models := ui.NewSignalFunc([]string(nil), nil)
	modelsBusy := ui.NewSignal(false)
	modelsMsg := ui.NewSignal("")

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
		if key == "" {
			modelsMsg.Set("Paste your API key first to load models.")
			return
		}
		if modelsCancel != nil {
			modelsCancel()
		}
		mySeq := modelSeq.Add(1)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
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
					modelsMsg.Set("Could not list models: " + err.Error() + " You can still type a model name manually.")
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
			if strings.TrimSpace(keySig.Peek()) != "" && strings.TrimSpace(baseURL.Peek()) != "" {
				loadModels()
			}
		})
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

	ui.Column().Style(s.Gap(18), s.Width(s.Fill), s.MinWidth(0)).Children(func() {
		ui.Column().Style(s.Gap(3)).Children(func() {
			ui.Text("Settings").Style(titleStyle)
			ui.Text("CommandBlock keeps your keys in the operating system's credential store, not in server folders.").Style(mutedStyle)
		})
		ui.Column().Style(cardStyle, s.Width(s.Fill)).Children(func() {
			sectionHeading("AI provider", "Any OpenAI-compatible chat API with tool calling. Use a gateway URL if you do not use OpenAI directly.")
			ui.Form(func() {
				ui.Field("Base URL", func() {
					ui.TextInput(baseURL).Placeholder("https://api.openai.com/v1").OnChange(scheduleModels).Label("Base URL")
				}).Description("Include /v1 if your provider expects it.")
				ui.Field("API key", func() {
					ui.Row().Style(rowGap).Children(func() {
						ui.TextInput(keySig).Password(func() bool { return !showKey.Get() }).Placeholder("sk-…").OnChange(scheduleModels).Label("API key").Style(s.Grow(1), s.MinWidth(0))
						ui.Button(func() string {
							if showKey.Get() {
								return "Hide"
							}
							return "Show"
						}).OnClick(func() { showKey.Update(func(b bool) bool { return !b }) })
					})
				}).Description("Leave empty if your provider does not need a key (for example a local server). Models load automatically after you paste a key.")
				ui.Field("Model", func() {
					ui.TextInput(modelSig).Placeholder("e.g. gpt-4o-mini").Label("Model")
				}).Description("Type any model name your provider supports, or pick one from the selector that appears after models load.")
				ui.Show(func() bool { return len(models.Get()) > 0 }, func() {
					ui.Field("Choose from provider models", func() {
						ui.Select(modelSig, models).Label("Choose from provider models")
					}).Description(fmt.Sprintf("Loaded from your provider's /models endpoint. Choosing one fills the Model field above."))
				})
				ui.Field("Custom plugins/mods", func() {
					ui.Switch(allowGen, "Allow the AI to generate a new plugin or mod when nothing in the catalog fits")
				}).Description("Generated code is always shown in the plan for your approval before it runs.")
				ui.Field("Update packages folder", func() {
					ui.TextInput(exportDir).Placeholder(a.exportDirDefault()).Label("Update packages folder")
				}).Description("Where ZIP update packages are saved for hosts without API or SFTP access.")
			})
			ui.Row().Style(s.Direction(s.Horizontal), s.Gap(8), s.Align(s.Center), s.MinWidth(0)).Children(func() {
				ui.Button(func() string {
					if modelsBusy.Get() {
						return "Loading models…"
					}
					return "Load models"
				}).Disabled(func() bool { return modelsBusy.Get() }).OnClick(loadModels)
				ui.Show(func() bool { return modelsBusy.Get() }, func() { ui.Spinner().Label("Loading models") })
				ui.Show(func() bool { return modelsMsg.Get() != "" }, func() {
					ui.Text(modelsMsg).Style(smallMuted, s.Grow(1), s.MinWidth(0))
				})
			})
			ui.Row().Style(rowGap).Children(func() {
				ui.PrimaryButton("Save settings").OnClick(func() {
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
						keyErr = a.secretSet(aiKeySecret, k)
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
				}).Disabled(func() bool { return testing.Get() }).OnClick(func() {
					clearCtxBase := strings.TrimSpace(baseURL.Peek())
					clearCtxModel := strings.TrimSpace(modelSig.Peek())
					key := strings.TrimSpace(keySig.Peek())
					if key == "" {
						if v, err := a.secretGet(aiKeySecret); err == nil {
							key = v
						}
					}
					testing.Set(true)
					status.Set("Testing connection…")
					cl := agent.NewClient(agent.Config{BaseURL: clearCtxBase, Model: clearCtxModel, APIKey: key})
					go func() {
						ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
						defer cancel()
						err := cl.TestConnection(ctx)
						a.post(func() {
							testing.Set(false)
							if err != nil {
								status.Set("Connection failed: " + err.Error())
							} else {
								status.Set("Connected successfully.")
							}
						})
					}()
				})
				ui.Show(func() bool { return testing.Get() }, func() { ui.Spinner().Label("Testing connection") })
				ui.Show(func() bool { return status.Get() != "" }, func() {
					ui.Text(status).Style(mutedStyle)
				})
			})
		})
		ui.Column().Style(cardStyle, s.Width(s.Fill)).Children(func() {
			sectionHeading("How CommandBlock works", "")
			ui.Text("1. You describe the server in the Chat tab. The AI looks up plugins on Modrinth and Hangar, compares compatibility, freshness, popularity and license, and chooses the best fit. If nothing matches your request it can generate a plugin or mod, which you approve first.").Style(bodyStyle)
			ui.Text("2. The app downloads the server software and plugins, then the AI edits server.properties and plugin configs and compiles generated code. Heavy work is done by the app, not the model, to keep AI costs low. A test start verifies the server loads cleanly.").Style(bodyStyle)
			ui.Text("3. Play on this computer, or connect a host. With a Calagopus panel or SFTP, Sync sends only changed files, restarts the server, checks startup, and rolls back automatically if it breaks. For other hosts, CommandBlock prepares a small ZIP and exact steps.").Style(bodyStyle)
			ui.Text("Supported platforms: Paper (plugins), Fabric and NeoForge (mods). Minecraft Java Edition only.").Style(mutedStyle)
		})
	})
}
