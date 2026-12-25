package appui

import (
	"strings"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// keyGuide walks someone without an AI key through getting a free one.
type keyGuide struct {
	open               *ui.Signal[bool]
	base, key, model   *ui.Signal[string]
	loading, testing   *ui.Signal[bool]
	modelsMsg, status  *ui.Signal[string]
	use                func(base string)
	keyChanged, finish func()
}

type freeKey struct {
	name, baseURL    string
	page, openButton string
	about            string
	signIn, create   string
	goodToKnow       string
}

var freeKeys = []freeKey{
	{
		name: "Gemini", baseURL: "https://generativelanguage.googleapis.com/v1beta/openai",
		page: "https://aistudio.google.com/apikey", openButton: "Open Google AI Studio",
		about:      "From Google. Start with this one.",
		signIn:     "Sign in with your Google account and accept the terms.",
		create:     "Copy the key that is already there, or press “Create API key” and copy the new one.",
		goodToKnow: "On the free plan, Google uses what you send to improve its products. There is a daily limit. When you reach it, wait until the next day or switch to OpenRouter.",
	},
	{
		name: "OpenRouter", baseURL: "https://openrouter.ai/api/v1",
		page: "https://openrouter.ai/keys", openButton: "Open OpenRouter",
		about:      "Has free models from several companies. Use it if Gemini does not work for you.",
		signIn:     "Make an account or sign in.",
		create:     "Create a new API key and copy it. OpenRouter shows it only once.",
		goodToKnow: "You get 50 free requests a day, and building one server can use many of them. Models with “:free” in their name cost nothing. The others need credits.",
	},
}

// start switches to a provider from the guide, unless one is chosen already.
func (g keyGuide) start() {
	for _, f := range freeKeys {
		if sameProvider(g.base.Peek(), f.baseURL) {
			return
		}
	}
	g.use(freeKeys[0].baseURL)
}

func (g keyGuide) view() {
	step := func(n string, fn func()) {
		ui.Row().Style(s.Gap(12), s.Align(s.Center), s.Width(s.Fill), s.MinWidth(0)).Children(func() {
			ui.Text(n).Style(s.FontSize(17), s.FontWeight(s.Bold), s.TextColor(s.Palette.Accent), s.Width(14), s.Shrink(0))
			fn()
		})
	}
	ui.Column().Style(launchCardStyle, s.Width(s.Fill), s.MinWidth(0), s.Padding(24), s.Gap(14)).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Gap(16), s.Align(s.Start), s.MinWidth(0)).Children(func() {
			ui.Column().Style(s.Gap(4), s.Grow(1), s.MinWidth(0)).Children(func() {
				ui.Text("Get a free AI key").Style(s.FontSize(17), s.FontWeight(s.Bold), s.TextColor(s.Palette.Text))
				ui.Text("A key is like a password that lets CommandBlock use an AI. Keep it to yourself.").Style(mutedStyle)
				ui.Text("Google and OpenRouter only allow people who are 18 or older. Ollama runs an AI on your own PC without an account, but needs a strong PC.").Style(mutedStyle)
			})
			ui.Button("Close").Label("Close the guide").Style(cardSecondaryButtonStyle).OnClick(func() { g.open.Set(false) })
		})
		ui.Row().Style(s.Gap(8)).Children(func() {
			for _, f := range freeKeys {
				ui.Button(f.name).Label("Free key from "+f.name).Style(cardSecondaryButtonStyle, s.Dynamic(func() s.Attr {
					if sameProvider(g.base.Get(), f.baseURL) {
						return s.BorderColor(s.Palette.Accent)
					}
					return s.BorderColor(s.Palette.Border)
				})).OnClick(func() { g.use(f.baseURL) })
			}
		})
		for _, f := range freeKeys {
			ui.Show(func() bool { return sameProvider(g.base.Get(), f.baseURL) }, func() {
				ui.Column().Style(s.Gap(12), s.Width(s.Fill), s.MinWidth(0)).Children(func() {
					ui.Text(f.about).Style(bodyStyle)
					step("1", func() {
						ui.Text(f.signIn).Style(bodyStyle, s.Grow(1), s.MinWidth(0))
						ui.Button(f.openButton).Style(cardPrimaryButtonStyle).OnClick(func() {
							if err := mygo.Shell.OpenExternal(f.page); err != nil {
								g.status.Set("Your browser did not open. Go to " + f.page)
							}
						})
					})
					step("2", func() { ui.Text(f.create).Style(bodyStyle, s.Grow(1), s.MinWidth(0)) })
					step("3", func() {
						ui.TextInput(g.key).Password(func() bool { return true }).Placeholder("Paste the key here").OnChange(g.keyChanged).
							Label("Paste the key here").Style(mintInputStyle, s.Grow(1), s.Basis(0), s.MinWidth(0))
						ui.Button("Save and test").Style(cardPrimaryButtonStyle).Disabled(func() bool {
							return g.loading.Get() || g.testing.Get() || strings.TrimSpace(g.key.Get()) == "" || strings.TrimSpace(g.model.Get()) == ""
						}).OnClick(g.finish)
					})
					ui.Text(func() string {
						if g.status.Get() != "" {
							return g.status.Get()
						}
						return g.modelsMsg.Get()
					}).Style(s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(s.Palette.Accent))
					ui.Text(f.goodToKnow).Style(mutedStyle)
				})
			})
		}
	})
}
