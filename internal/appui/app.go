package appui

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"dev.servebuilder.app/internal/agent"
	"dev.servebuilder.app/internal/applog"
	"dev.servebuilder.app/internal/catalog"
	"dev.servebuilder.app/internal/deploy"
	"dev.servebuilder.app/internal/generator"
	"dev.servebuilder.app/internal/hosting"
	"dev.servebuilder.app/internal/model"
	"dev.servebuilder.app/internal/server"
	"dev.servebuilder.app/internal/workspace"
)

//go:embed logo.svg
var logoSVG []byte

var logo = ui.MustParseSVG(logoSVG)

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
	root         atomic.Pointer[ui.Context]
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
		Store:        store,
		Catalog:      cat,
		Runtime:      rt,
		Server:       srv,
		Generator:    gen,
		Deploy:       dep,
		Secrets:      secrets,
		Root:         root,
		CacheRoot:    cacheRoot,
		memSecrets:   map[string]string{},
		keyCache:     map[string]string{},
		router:       ui.NewRouter("/"),
		local:        map[string]*localSession{},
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
	a.root.Store(c)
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
					ui.Image(logo).Style(s.Width(32), s.Height(32), s.Shrink(0))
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
	if root := a.root.Load(); root != nil { // a test, which has no window
		root.Post(fn)
		return
	}
	fn()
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
