package gui

import (
	_ "embed"
	"image/color"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/theme"
)

//go:embed assets/AIRemoteSans-Regular.ttf
var fontRegularTTF []byte

//go:embed assets/AIRemoteSans-Bold.ttf
var fontBoldTTF []byte

//go:embed assets/app_icon.png
var appIconPNG []byte

var (
	resRegular = fyne.NewStaticResource("AIRemoteSans-Regular.ttf", fontRegularTTF)
	resBold    = fyne.NewStaticResource("AIRemoteSans-Bold.ttf", fontBoldTTF)
	appIconRes = fyne.NewStaticResource("ai-remote-icon.png", appIconPNG)
)

// AIRemoteTheme provides an AnyDesk/RustDesk-inspired clean dark slate & cyan native desktop theme with embedded Thai typography.
type AIRemoteTheme struct{}

var _ fyne.Theme = (*AIRemoteTheme)(nil)

func (t *AIRemoteTheme) Font(style fyne.TextStyle) fyne.Resource {
	if style.Bold {
		return resBold
	}
	return resRegular
}

func (t *AIRemoteTheme) Color(name fyne.ThemeColorName, variant fyne.ThemeVariant) color.Color {
	switch name {
	case theme.ColorNameBackground:
		return color.NRGBA{R: 15, G: 22, B: 32, A: 255}
	case theme.ColorNameButton:
		return color.NRGBA{R: 29, G: 41, B: 57, A: 255}
	case theme.ColorNameDisabledButton:
		return color.NRGBA{R: 24, G: 32, B: 44, A: 255}
	case theme.ColorNamePrimary:
		return color.NRGBA{R: 14, G: 165, B: 233, A: 255}
	case theme.ColorNameHover:
		return color.NRGBA{R: 38, G: 54, B: 74, A: 255}
	case theme.ColorNameFocus:
		return color.NRGBA{R: 14, G: 165, B: 233, A: 90}
	case theme.ColorNameInputBackground:
		return color.NRGBA{R: 11, G: 16, B: 24, A: 255}
	case theme.ColorNameInputBorder:
		return color.NRGBA{R: 52, G: 71, B: 95, A: 255}
	case theme.ColorNameMenuBackground, theme.ColorNameOverlayBackground:
		return color.NRGBA{R: 21, G: 30, B: 43, A: 255}
	case theme.ColorNameHeaderBackground:
		return color.NRGBA{R: 23, G: 33, B: 47, A: 255}
	case theme.ColorNameForeground:
		return color.NRGBA{R: 241, G: 245, B: 249, A: 255}
	case theme.ColorNamePlaceHolder:
		return color.NRGBA{R: 115, G: 132, B: 154, A: 255}
	case theme.ColorNameSeparator:
		return color.NRGBA{R: 38, G: 52, B: 70, A: 255}
	case theme.ColorNameSuccess:
		return color.NRGBA{R: 16, G: 185, B: 129, A: 255}
	case theme.ColorNameError:
		return color.NRGBA{R: 239, G: 68, B: 68, A: 255}
	default:
		return theme.DarkTheme().Color(name, theme.VariantDark)
	}
}

func (t *AIRemoteTheme) Icon(name fyne.ThemeIconName) fyne.Resource {
	return theme.DarkTheme().Icon(name)
}

func (t *AIRemoteTheme) Size(name fyne.ThemeSizeName) float32 {
	switch name {
	case theme.SizeNameText:
		return 14.5
	case theme.SizeNameHeadingText:
		return 21
	case theme.SizeNameSubHeadingText:
		return 16.5
	case theme.SizeNamePadding:
		return 6
	case theme.SizeNameInnerPadding:
		return 10
	case theme.SizeNameInputRadius, theme.SizeNameSelectionRadius:
		return 7
	default:
		return theme.DarkTheme().Size(name)
	}
}

// AppIcon returns the embedded 256x256 PNG application & system-tray icon.
func AppIcon() fyne.Resource {
	return appIconRes
}

func uiDo(fn func()) {
	if fn != nil {
		fn()
	}
}
