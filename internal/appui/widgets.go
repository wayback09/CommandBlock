package appui

import (
	"fmt"
	"net"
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
		s.Padding(16), s.Gap(10), s.Radius(12), s.MinWidth(0),
		s.Background(s.Palette.Surface), s.BorderWidth(1), s.BorderColor(s.Palette.Border),
	)

	titleStyle = s.Of(s.FontSize(26), s.FontWeight(s.Bold))
	h2Style    = s.Of(s.FontSize(17), s.FontWeight(s.Semibold))
	h3Style    = s.Of(s.FontSize(15), s.FontWeight(s.Semibold))
	bodyStyle  = s.Of(s.FontSize(14), s.LineHeight(1.35))
	mutedStyle = s.Of(s.FontSize(13), s.LineHeight(1.35), s.TextColor(s.Palette.TextMuted))
	smallMuted = s.Of(s.FontSize(12), s.TextColor(s.Palette.TextMuted))

	noticeStyle = s.Of(
		s.Padding(12, 14), s.Radius(10), s.Gap(6), s.MinWidth(0),
		s.Background(s.Palette.Surface), s.BorderWidth(1), s.BorderColor(s.Palette.Warning),
	)
	warnCardStyle = s.Of(cardStyle, s.BorderColor(s.Palette.Warning))
	errBannerStyle = s.Of(
		s.Padding(10, 12), s.Radius(8), s.Gap(4), s.MinWidth(0),
		s.Background(s.Palette.Surface), s.BorderWidth(1), s.BorderColor(s.Palette.Danger),
	)
	userBubbleStyle = s.Of(
		s.Padding(10, 12), s.Radius(10), s.MaxWidth(s.Percent(85)), s.Gap(2),
		s.Background(s.Palette.Accent), s.TextColor(s.Palette.AccentText),
	)
	assistantBubbleStyle = s.Of(
		s.Padding(10, 12), s.Radius(10), s.MaxWidth(s.Percent(85)), s.Gap(2), s.MinWidth(0),
		s.Background(s.Palette.Surface), s.BorderWidth(1), s.BorderColor(s.Palette.Border),
	)
	codeBlockStyle = s.Of(
		s.Padding(10, 12), s.Radius(8), s.MinWidth(0),
		s.Background(s.Palette.Background), s.BorderWidth(1), s.BorderColor(s.Palette.Border),
		s.FontSize(12),
	)
	badgeStyle = s.Of(
		s.Padding(3, 9), s.Radius(999), s.Background(s.Palette.SurfacePressed),
		s.TextColor(s.Palette.Text), s.FontSize(12),
	)
	accentBadgeStyle = s.Of(
		s.Padding(3, 9), s.Radius(999), s.Background(s.Palette.Accent),
		s.TextColor(s.Palette.AccentText), s.FontSize(12),
	)
	dangerBadgeStyle = s.Of(
		s.Padding(3, 9), s.Radius(999), s.Background(s.Palette.SurfacePressed),
		s.TextColor(s.Palette.Danger), s.FontSize(12),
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

func phaseLabel(phase string) string {
	switch phase {
	case model.PhaseDraft:
		return "Describing"
	case model.PhasePlanned:
		return "Plan ready"
	case model.PhaseReady:
		return "Ready"
	}
	return "In progress"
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

func monoText(text string) ui.Element {
	return ui.Text(text).Style(bodyStyle, s.LineHeight(1.3))
}

func pickPreferredModel(list []string) string {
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
