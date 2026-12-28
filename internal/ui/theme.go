package appui

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// appTheme returns the two themes the window follows. They map Lobe's token
// roles (background, surface, fill, border, text, primary, danger, warning,
// success, radius, spacing, focus ring) onto MyGo's ui.Theme without importing
// lobe-mygo, which targets an older MyGo API. The values are our own and were
// not copied from NanaZip or Lobe source.
func appTheme(dark bool) *ui.Theme {
	if dark {
		t := *ui.DarkTheme()
		t.Background = s.Hex("#101114")
		t.Surface = s.Hex("#1a1c20")
		t.SurfaceHover = s.Hex("#24272c")
		t.SurfacePressed = s.Hex("#2e3238")
		t.Border = s.Hex("#33373e")
		t.BorderStrong = s.Hex("#4a505a")
		t.Text = s.Hex("#eef0f3")
		t.TextMuted = s.Hex("#98a1ae")
		t.Accent = s.Hex("#7c93ff")
		t.AccentHover = s.Hex("#93a6ff")
		t.AccentPressed = s.Hex("#6178e6")
		t.AccentText = s.Hex("#0c1020")
		t.InactiveAccent = s.Hex("#7d8492")
		t.Danger = s.Hex("#ff6369")
		t.Warning = s.Hex("#f5a524")
		t.Success = s.Hex("#3dd68c")
		t.Selection = s.RGBA(124, 147, 255, 0.35)
		t.Focus = s.RGBA(147, 166, 255, 0.85)
		t.FocusRingWidth = 2
		t.FocusRingOffset = 2
		t.Scrollbar = s.RGBA(255, 255, 255, 0.30)
		t.ScrollbarWidth = 6
		t.Radius = 8
		t.Spacing = 4
		return &t
	}
	t := *ui.LightTheme()
	t.Background = s.Hex("#f5f6f8")
	t.Surface = s.Hex("#ffffff")
	t.SurfaceHover = s.Hex("#f0f2f5")
	t.SurfacePressed = s.Hex("#e6e9ee")
	t.Border = s.Hex("#e3e6eb")
	t.BorderStrong = s.Hex("#c3c9d2")
	t.Text = s.Hex("#1f2329")
	t.TextMuted = s.Hex("#6b7280")
	t.Accent = s.Hex("#4f6ef7")
	t.AccentHover = s.Hex("#3f5be6")
	t.AccentPressed = s.Hex("#3449c4")
	t.AccentText = s.Hex("#ffffff")
	t.InactiveAccent = s.Hex("#9aa1ad")
	t.Danger = s.Hex("#e5484d")
	t.Warning = s.Hex("#b45309")
	t.Success = s.Hex("#18794e")
	t.Selection = s.RGBA(79, 110, 247, 0.22)
	t.Focus = s.RGBA(79, 110, 247, 0.80)
	t.FocusRingWidth = 2
	t.FocusRingOffset = 2
	t.Scrollbar = s.RGBA(0, 0, 0, 0.28)
	t.ScrollbarWidth = 6
	t.Radius = 8
	t.Spacing = 4
	return &t
}

// appLightTheme and appDarkTheme are made once and shared.
var (
	appLightTheme = appTheme(false)
	appDarkTheme  = appTheme(true)
)
