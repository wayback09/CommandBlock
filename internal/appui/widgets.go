package appui

import (
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"dev.servebuilder.app/internal/model"
)

var (
	pageStyle = s.Of(s.Width(s.Fill), s.Height(s.Fill), s.Padding(26), s.Gap(16), s.MinWidth(0), s.MinHeight(0))
	colGap    = s.Of(s.Gap(10), s.MinWidth(0))
	rowGap    = s.Of(s.Direction(s.Horizontal), s.Gap(10), s.Align(s.Center), s.MinWidth(0))
	rowTop    = s.Of(s.Direction(s.Horizontal), s.Gap(12), s.Align(s.Start), s.MinWidth(0))
	rowWrap   = s.Of(s.Direction(s.Horizontal), s.Gap(14), s.Wrap(true), s.Align(s.Start), s.MinWidth(0))

	cardStyle = s.Of(
		s.Padding(20), s.Gap(12), s.Radius(16), s.MinWidth(0),
		s.Background(s.Palette.Surface), s.BorderWidth(1), s.BorderColor(s.Palette.Border),
		s.Shadow(s.BoxShadow{Y: 1, Blur: 2, Color: s.RGBA(0, 0, 0, 0.05)}),
	)

	titleStyle = s.Of(s.FontSize(26), s.FontWeight(s.Bold), s.TextColor(s.Palette.Text))
	h2Style    = s.Of(s.FontSize(17), s.FontWeight(s.Bold), s.TextColor(s.Palette.Text))
	h3Style    = s.Of(s.FontSize(15), s.FontWeight(s.Bold), s.TextColor(s.Palette.Text))
	bodyStyle  = s.Of(s.FontSize(14), s.LineHeight(1.35), s.TextColor(s.Palette.Text))
	mutedStyle = s.Of(s.FontSize(13), s.LineHeight(1.35), s.TextColor(s.Palette.TextMuted))
	smallMuted = s.Of(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
	leadStyle  = s.Of(s.FontSize(14), s.LineHeight(1.4), s.TextColor(s.Palette.TextMuted))
	monoMeta   = s.Of(s.Font("monospace"), s.FontSize(12), s.TextColor(s.Palette.TextMuted))
	monoSmall  = s.Of(s.Font("monospace"), s.FontSize(11), s.TextColor(s.Palette.TextMuted))

	indigoInk = s.LightDark(s.Hex("#4338CA"), s.Hex("#9AA7FF"))

	heroCardStyle = s.Of(
		s.Padding(24), s.Gap(18), s.Radius(16), s.MinWidth(0),
		s.Background(s.Palette.Accent), s.TextColor(s.Palette.AccentText),
		s.Shadow(s.BoxShadow{Y: 1, Blur: 2, Color: s.RGBA(0, 0, 0, 0.05)}),
	)
	launchCardStyle = s.Of(
		s.Padding(24), s.Gap(16), s.Radius(16), s.MinWidth(0),
		s.Background(s.Palette.Surface), s.BorderWidth(1), s.BorderColor(s.Palette.Border),
		s.Shadow(s.BoxShadow{Y: 1, Blur: 2, Color: s.RGBA(0, 0, 0, 0.05)}),
	)
	mintInputStyle = s.Of(
		s.Width(s.Fill), s.MinWidth(0), s.Padding(8, 12), s.MinHeight(36), s.Radius(12),
		s.Background(s.Palette.Background), s.BorderColor(s.Palette.Border),
		s.FontSize(13), s.Font("monospace"), s.TextColor(s.Palette.Text),
	)

	noticeStyle = s.Of(
		s.Padding(12, 14), s.Radius(12), s.Gap(6), s.MinWidth(0),
		s.Background(s.Palette.Surface), s.BorderWidth(1), s.BorderColor(s.Palette.Warning),
	)
	warnCardStyle  = s.Of(cardStyle, s.BorderColor(s.Palette.Warning))
	errBannerStyle = s.Of(
		s.Padding(10, 12), s.Radius(12), s.Gap(4), s.MinWidth(0),
		s.Background(s.Palette.Surface), s.BorderWidth(1), s.BorderColor(s.Palette.Danger),
	)
	userBubbleStyle = s.Of(
		s.Padding(10, 12), s.Radius(12), s.MaxWidth(s.Percent(85)), s.Gap(2),
		s.Background(s.Palette.Accent), s.TextColor(s.Palette.AccentText),
	)
	assistantBubbleStyle = s.Of(
		s.Padding(10, 12), s.Radius(12), s.MaxWidth(s.Percent(85)), s.Gap(2), s.MinWidth(0),
		s.Background(s.Palette.Surface), s.BorderWidth(1), s.BorderColor(s.Palette.Border),
	)
	codeBlockStyle = s.Of(
		s.Padding(10, 12), s.Radius(10), s.MinWidth(0),
		s.Background(s.Palette.Background), s.BorderWidth(1), s.BorderColor(s.Palette.Border),
		s.FontSize(12),
	)
	badgeStyle = s.Of(
		s.Padding(2, 8), s.Radius(999), s.Background(s.Palette.SurfaceHover),
		s.BorderWidth(1), s.BorderColor(s.Palette.Border),
		s.TextColor(s.Palette.TextMuted), s.FontSize(11), s.FontWeight(s.Semibold),
	)
	accentBadgeStyle = s.Of(
		s.Padding(2, 8), s.Radius(999), s.Background(s.Palette.Accent),
		s.TextColor(s.Palette.AccentText), s.FontSize(11), s.FontWeight(s.Semibold),
	)
	dangerBadgeStyle = s.Of(
		s.Padding(2, 8), s.Radius(999), s.Background(s.Palette.SurfaceHover),
		s.BorderWidth(1), s.BorderColor(s.Palette.Danger),
		s.TextColor(s.Palette.Danger), s.FontSize(11), s.FontWeight(s.Semibold),
	)
	amberBadgeStyle = s.Of(
		s.Padding(2, 8), s.Radius(999), s.Background(s.Palette.Warning),
		s.TextColor(s.LightDark(s.Hex("#FFFFFF"), s.Hex("#1F1300"))), s.FontSize(11), s.FontWeight(s.Semibold),
	)
	headerPrimaryButtonStyle = s.Of(
		s.Radius(999), s.Background(s.Palette.Accent), s.TextColor(s.Palette.AccentText),
		s.BorderWidth(0), s.Padding(8, 16), s.FontSize(13), s.FontWeight(s.Semibold),
		s.Hover(s.Background(s.Palette.AccentHover)), s.Pressed(s.Background(s.Palette.AccentPressed)),
		s.Shadow(s.BoxShadow{Y: 1, Blur: 2, Color: s.RGBA(0, 0, 0, 0.08)}),
	)
	heroLightButtonStyle = s.Of(
		s.Background(s.Palette.Surface), s.TextColor(s.Palette.Accent), s.BorderWidth(0),
		s.Radius(12), s.Padding(8, 16), s.FontSize(13), s.FontWeight(s.Semibold),
		s.Hover(s.Background(s.Palette.SurfaceHover)), s.Pressed(s.Background(s.Palette.SurfacePressed)),
	)
	heroDarkButtonStyle = s.Of(
		s.Background(s.Palette.AccentPressed), s.TextColor(s.Palette.AccentText),
		s.BorderWidth(1), s.BorderColor(s.Palette.AccentHover),
		s.Radius(12), s.Padding(8, 16), s.FontSize(13), s.FontWeight(s.Medium),
		s.Hover(s.Background(s.Palette.AccentHover)), s.Pressed(s.Background(s.Palette.AccentPressed)),
	)
	recipeButtonStyle = s.Of(
		s.Width(s.Fill), s.Background(s.Palette.SurfaceHover), s.BorderWidth(1), s.BorderColor(s.Palette.Border),
		s.Radius(12), s.Padding(10, 14), s.Justify(s.Start), s.FontSize(13),
		s.Hover(s.Background(s.Palette.SurfacePressed)),
	)
	cardPrimaryButtonStyle = s.Of(
		s.Background(s.Palette.Accent), s.TextColor(s.Palette.AccentText), s.BorderWidth(0),
		s.Radius(8), s.Padding(6, 12), s.FontSize(13), s.FontWeight(s.Semibold),
		s.Hover(s.Background(s.Palette.AccentHover)), s.Pressed(s.Background(s.Palette.AccentPressed)),
	)
	cardDangerButtonStyle = s.Of(
		s.Background(s.Transparent), s.BorderWidth(1), s.BorderColor(s.Palette.Border),
		s.Radius(8), s.Padding(6, 12), s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(s.Palette.Danger),
		s.Hover(s.Background(s.Palette.SurfaceHover), s.BorderColor(s.Palette.Danger)),
	)
	dangerButtonStyle        = s.Of(cardDangerButtonStyle, s.BorderColor(s.Palette.Danger), s.FontWeight(s.Semibold))
	cardSecondaryButtonStyle = s.Of(
		s.Background(s.Transparent), s.BorderWidth(1), s.BorderColor(s.Palette.Border),
		s.Radius(8), s.Padding(6, 12), s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text),
		s.Hover(s.Background(s.Palette.SurfaceHover)),
	)
)

func sectionHeading(title, subtitle string) {
	ui.Column().Style(s.Gap(2), s.MinWidth(0)).Children(func() {
		ui.Text(title).Style(h2Style)
		if subtitle != "" {
			ui.Text(subtitle).Style(mutedStyle)
		}
	})
}

func badgeEl(text string) ui.Element {
	return ui.Badge(text).Style(badgeStyle)
}

func accentBadgeEl(text string) ui.Element {
	return ui.Badge(text).Style(accentBadgeStyle)
}

func dangerBadgeEl(text string) ui.Element {
	return ui.Badge(text).Style(dangerBadgeStyle)
}

func amberBadgeEl(text string) ui.Element {
	return ui.Badge(text).Style(amberBadgeStyle)
}

func nordicMintLightTheme() *ui.Theme {
	t := *ui.LightTheme()
	t.Background = s.Hex("#F2F7F5")
	t.Surface = s.Hex("#FFFFFF")
	t.SurfaceHover = s.Hex("#E4EFEA")
	t.SurfacePressed = s.Hex("#D5E7E0")
	t.Border = s.Hex("#C6DDD4")
	t.BorderStrong = s.Hex("#9FBEB4")
	t.Text = s.Hex("#0F2422")
	t.TextMuted = s.Hex("#44635E")
	t.Accent = s.Hex("#0D4F4B")
	t.AccentHover = s.Hex("#0A3E3B")
	t.AccentPressed = s.Hex("#082F2C")
	t.AccentText = s.Hex("#FFFFFF")
	t.InactiveAccent = s.Hex("#7B9892")
	t.Danger = s.Hex("#B42318")
	t.Warning = s.Hex("#B45309")
	t.Success = s.Hex("#0D4F4B")
	t.Selection = s.RGBA(13, 79, 75, 0.18)
	t.Focus = s.RGBA(13, 79, 75, 0.45)
	t.Scrollbar = s.RGBA(13, 79, 75, 0.30)
	t.Radius = 12
	t.FontSize = 14
	t.Spacing = 4
	return &t
}

func nordicMintDarkTheme() *ui.Theme {
	t := *ui.DarkTheme()
	t.Background = s.Hex("#0B1A18")
	t.Surface = s.Hex("#122623")
	t.SurfaceHover = s.Hex("#18332F")
	t.SurfacePressed = s.Hex("#21433E")
	t.Border = s.Hex("#2A504A")
	t.BorderStrong = s.Hex("#3B6B63")
	t.Text = s.Hex("#E8F4F0")
	t.TextMuted = s.Hex("#9BB8B1")
	t.Accent = s.Hex("#6FC7B5")
	t.AccentHover = s.Hex("#8AD9C9")
	t.AccentPressed = s.Hex("#5BB5A4")
	t.AccentText = s.Hex("#05211D")
	t.InactiveAccent = s.Hex("#5C7B75")
	t.Danger = s.Hex("#F87171")
	t.Warning = s.Hex("#E0A43A")
	t.Success = s.Hex("#4CC38A")
	t.Selection = s.RGBA(111, 199, 181, 0.25)
	t.Focus = s.RGBA(111, 199, 181, 0.55)
	t.Scrollbar = s.RGBA(232, 244, 240, 0.30)
	t.Radius = 12
	t.FontSize = 14
	t.Spacing = 4
	return &t
}

func loaderLabel(l model.Loader) string {
	if l.Valid() {
		return l.Label()
	}
	return "Server"
}

func formatBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/float64(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/float64(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/float64(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

func oneLine(text string, max int) string {
	text = strings.TrimSpace(strings.Join(strings.Fields(text), " "))
	if max > 0 && len(text) > max {
		text = text[:max] + "…"
	}
	return text
}

func localIP() string {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return ""
	}
	for _, a := range addrs {
		ipnet, ok := a.(*net.IPNet)
		if !ok || ipnet.IP.IsLoopback() {
			continue
		}
		if v4 := ipnet.IP.To4(); v4 != nil {
			return v4.String()
		}
	}
	return ""
}

func pickPreferredModel(list []string) string {
	if pick := newestGeminiFlash(list); pick != "" {
		return pick
	}
	// OpenRouter marks its free models; never pick one that costs money there.
	free := func(want string) string {
		for _, id := range list {
			if strings.HasSuffix(id, ":free") && !strings.HasPrefix(id, "~") && strings.Contains(id, want) {
				return id
			}
		}
		return ""
	}
	for _, want := range []string{"/glm-", "nemotron-3-ultra", "/gemma-", ""} {
		if pick := free(want); pick != "" {
			return pick
		}
	}
	preferred := []string{
		"gpt-4o-mini", "gpt-4.1-mini", "gpt-4o", "gpt-4.1",
		"claude-3-5-sonnet", "claude-sonnet", "claude-3-5-haiku",
		"gemini-2.0-flash", "gemini-1.5-flash", "llama3", "qwen", "mistral",
	}
	for _, want := range preferred {
		for _, id := range list {
			if strings.EqualFold(id, want) {
				return id
			}
		}
	}
	for _, want := range preferred {
		for _, id := range list {
			if strings.Contains(strings.ToLower(id), want) {
				return id
			}
		}
	}
	if len(list) == 1 {
		return list[0]
	}
	return ""
}

var geminiFlash = regexp.MustCompile(`^(?:models/)?gemini-(\d+(?:\.\d+)?)-flash$`)

// newestGeminiFlash returns Google's latest Flash model, which its free plan has.
func newestGeminiFlash(list []string) string {
	pick, newest := "", 0.0
	for _, id := range list {
		if m := geminiFlash.FindStringSubmatch(id); m != nil {
			if v, err := strconv.ParseFloat(m[1], 64); err == nil && v > newest {
				pick, newest = id, v
			}
		}
	}
	return pick
}
