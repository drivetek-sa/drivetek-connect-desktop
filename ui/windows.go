package ui

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
)

const (
	// A click on the tray icon that also made the popup lose focus should not reopen it.
	trayReopenGuard = 300 * time.Millisecond
	// trayHeadroom is spare window height kept beside the menu while it is open,
	// so size changes animate inside the window instead of resizing it. Moving
	// or resizing the window makes WebView2 draw one misplaced frame.
	trayHeadroom = 240
	// trayHideWait bounds how long hiding waits for the popup to paint itself
	// transparent, so the next show doesn't flash the menu as it was.
	trayHideWait = 100 * time.Millisecond
	// trayOpenWait bounds how long opening waits, with the window off screen,
	// for the popup to draw the current menu before moving it into place.
	trayOpenWait = 250 * time.Millisecond
	// trayOffscreen is where the window waits while the popup draws.
	trayOffscreen = -32000
	// trayPrimeDelay lets the page mount after loading before the popup is
	// primed, and trayPrimeWait bounds how long priming waits for it to draw.
	trayPrimeDelay = 300 * time.Millisecond
	trayPrimeWait  = time.Second
)

var (
	trayWindow  *application.WebviewWindow
	trayMu      sync.Mutex
	trayHeight  = 400 // window content height
	trayNeeded  = 400 // height the menu needs, as last reported by the popup
	trayBounds  application.Rect
	trayHiding  bool
	trayHideAck chan struct{}
	// trayOpening is true from Show until the window is moved into place.
	trayOpening   bool
	trayOpenGen   int
	trayOpenAck   chan struct{}
	trayNoAnimate sync.Once
	// trayPriming is true while the popup is shown off screen once at startup.
	trayPrimed     bool
	trayPriming    bool
	trayPrimeHide  bool
	trayCursor     application.Point
	trayLayout     = TrayLayout{SubmenuSide: "left", Anchor: "bottom", PanelWidth: trayPanelWidth, Padding: trayShadowPadding}
	trayLastHidden time.Time

	settingsWindow     *application.WebviewWindow
	settingsWindowMu   sync.Mutex
	settingsWindowTab  int
	settingsWindowOpen bool
	// settingsLogin is the login request waiting for the Accounts tab.
	settingsLogin *LoginRequest
	// settingsWindowVisible mirrors settingsWindowOpen for readers that must not
	// take settingsWindowMu.
	settingsWindowVisible atomic.Bool
	settingsLoginID       int
)

// trayWindowTitle is the tray popup's window title, which no other window
// has; on Hyprland it is how the app finds its popup (hyprland_linux.go).
const trayWindowTitle = "Drivetek Connect"

func createTrayWindow() {
	opts := application.WebviewWindowOptions{
		Name:                       "tray",
		Title:                      trayWindowTitle,
		URL:                        "/#/tray",
		Width:                      trayWindowWidth,
		Height:                     trayHeight,
		Frameless:                  true,
		AlwaysOnTop:                true,
		Hidden:                     true,
		HideOnEscape:               true,
		DefaultContextMenuDisabled: true,
		BackgroundType:             application.BackgroundTypeTransparent,
	}
	setTrayWindowOptions(&opts)
	trayWindow = app.Window.NewWithOptions(opts)
	trayWindow.OnWindowEvent(events.Common.WindowLostFocus, func(*application.WindowEvent) {
		hideTrayPopup()
	})
	trayWindow.OnWindowEvent(events.Common.WindowHide, func(*application.WindowEvent) {
		trayMu.Lock()
		if trayPrimeHide {
			// Hiding after priming shouldn't block the first click.
			trayPrimeHide = false
		} else {
			trayLastHidden = time.Now()
		}
		trayMu.Unlock()
	})
	onTrayWindowCreated()
}

func toggleTrayPopup() {
	if trayWindow == nil {
		return
	}
	trayMu.Lock()
	priming := trayPriming
	trayMu.Unlock()
	if priming {
		// Take over the off-screen window instead of closing it.
		showTrayPopup()
		return
	}
	if trayWindow.IsVisible() {
		hideTrayPopup()
		return
	}
	trayMu.Lock()
	recentlyHidden := time.Since(trayLastHidden) < trayReopenGuard
	trayMu.Unlock()
	if recentlyHidden {
		return
	}
	showTrayPopup()
}

// showTrayPopup opens the popup. WebView2 stops rendering while its window
// is hidden, so a freshly shown window would first draw a stale frame at the
// wrong size. Instead the window is shown off screen at its final size, the
// popup draws the current menu (still transparent) and reports back, and only
// then is the window moved into place and the menu faded in. Where windows
// can't be shown off screen (trayOpensOffscreen is false) the window opens in
// place, still transparent, and the menu fades in once drawn.
func showTrayPopup() {
	handleMenuOpen()
	disableTrayTransitions()

	cursor, ok := trayClickPoint()
	trayMu.Lock()
	if ok {
		trayCursor = cursor
	}
	trayHeight = trayNeeded + trayHeadroom
	trayMu.Unlock()

	bounds, layout := trayPlacement()
	trayMu.Lock()
	trayLayout = layout
	trayPriming = false
	trayOpening = true
	trayOpenGen++
	gen := trayOpenGen
	ack := make(chan struct{}, 1)
	trayOpenAck = ack
	trayMu.Unlock()

	openBounds := bounds
	if trayOpensOffscreen {
		openBounds.X, openBounds.Y = trayOffscreen, trayOffscreen
	}
	setTrayBounds(openBounds)

	app.Event.Emit(eventMenuState, currentMenuState())
	trayWindow.EmitEvent("tray:open", layout)
	beforeTrayShow()
	trayWindow.Show()
	focusTrayWindow()

	// This may run on the main thread, which the popup needs to report back.
	go func() {
		select {
		case <-ack:
		case <-time.After(trayOpenWait):
		}
		trayMu.Lock()
		if gen != trayOpenGen || !trayOpening {
			// Hidden, or opened again, in the meantime.
			trayMu.Unlock()
			return
		}
		trayOpening = false
		trayOpenAck = nil
		trayMu.Unlock()
		positionTrayWindow()
		trayWindow.EmitEvent("tray:shown")
	}()
}

// trayOpenReady is called by the popup once it has drawn the menu while
// opening, with the window height the menu needs.
func trayOpenReady(needed int) {
	trayMu.Lock()
	defer trayMu.Unlock()
	if needed > 0 {
		trayNeeded = needed
		if needed > trayHeight {
			trayHeight = needed + trayHeadroom
		}
	}
	if trayOpenAck != nil {
		select {
		case trayOpenAck <- struct{}{}:
		default:
		}
	}
}

// hideTrayPopup asks the popup to paint itself transparent, then hides the
// window. It returns at once; this may run on the main thread.
func hideTrayPopup() {
	// Stop polling site status.
	go setMenuSitesVisible(false)
	if trayWindow == nil || !trayWindow.IsVisible() {
		return
	}
	trayMu.Lock()
	if trayPriming {
		// Focus leaving the off-screen window while priming; it hides itself.
		trayMu.Unlock()
		return
	}
	// Cancel an open still waiting off screen.
	trayOpening = false
	trayOpenAck = nil
	trayOpenGen++
	if trayHiding {
		trayMu.Unlock()
		return
	}
	trayHiding = true
	ack := make(chan struct{}, 1)
	trayHideAck = ack
	trayMu.Unlock()

	go func() {
		trayWindow.EmitEvent("tray:hide")
		select {
		case <-ack:
		case <-time.After(trayHideWait):
		}
		trayWindow.Hide()
		afterTrayHide()
		trayMu.Lock()
		trayHiding = false
		trayHideAck = nil
		trayMu.Unlock()
	}()
}

// trayHideReady is called by the popup once it has painted itself transparent.
func trayHideReady() {
	trayMu.Lock()
	defer trayMu.Unlock()
	if trayHideAck != nil {
		select {
		case trayHideAck <- struct{}{}:
		default:
		}
	}
}

func currentTrayLayout() TrayLayout {
	trayMu.Lock()
	defer trayMu.Unlock()
	return trayLayout
}

// resizeTrayWindow is called by the popup whenever the height its menu needs
// changes. While the popup is open the window only grows, with headroom, so
// most changes animate inside it; it is sized to fit again on the next show.
func resizeTrayWindow(needed int) {
	if needed <= 0 || trayWindow == nil {
		return
	}
	visible := trayWindow.IsVisible()
	trayMu.Lock()
	trayNeeded = needed
	if visible && needed > trayHeight {
		trayHeight = needed + trayHeadroom
	}
	trayMu.Unlock()
	// Reposition while showing even when the height is unchanged, in case the
	// window was sized before its frame insets were known. Unchanged bounds
	// are skipped.
	if visible {
		positionTrayWindow()
	}
}

// positionTrayWindow places the popup at the last tray click; see
// placeTrayWindow. While opening or priming, the window stays off screen
// until the popup has drawn, so this does nothing then.
func positionTrayWindow() {
	trayMu.Lock()
	offscreen := trayOpening || trayPriming
	trayMu.Unlock()
	if offscreen {
		return
	}
	bounds, layout := trayPlacement()
	trayMu.Lock()
	layoutChanged := layout != trayLayout
	trayLayout = layout
	trayMu.Unlock()
	setTrayBounds(bounds)
	if layoutChanged {
		trayWindow.EmitEvent("tray:layout", layout)
	}
}

// trayPlacement returns the window bounds and popup layout for the last tray
// click and the current height. The placement is worked out in popup units
// (DIPs on Windows, CSS pixels on Linux) and converted to window bounds.
func trayPlacement() (application.Rect, TrayLayout) {
	trayMu.Lock()
	cursor := trayCursor
	height := trayHeight
	trayMu.Unlock()

	work, scale := trayWorkArea(cursor)
	rect, layout := placeTrayWindow(cursor.X, cursor.Y, height, work)

	// The rect above is where the web content must go. The webview only fills
	// the client area, so grow the window by whatever frame Windows keeps
	// around it; otherwise the bottom-anchored menu is clipped at the top.
	in := trayFrameInsets(scale)
	return trayNativeBounds(application.Rect{
		X:      rect.X - in.left,
		Y:      rect.Y - in.top,
		Width:  trayWindowWidth + in.left + in.right,
		Height: rect.Height + in.top + in.bottom,
	}), layout
}

// setTrayBounds moves the window, skipping bounds it already has.
func setTrayBounds(bounds application.Rect) {
	trayMu.Lock()
	changed := bounds != trayBounds
	trayBounds = bounds
	trayMu.Unlock()
	if changed {
		trayWindow.SetBounds(bounds)
	}
}

// windowBackground matches the page background so windows don't flash white
// in dark mode before the page paints.
func windowBackground() application.RGBA {
	if systemDarkMode() {
		return application.NewRGB(0x1e, 0x1e, 0x1e)
	}
	return application.NewRGB(0xec, 0xec, 0xec)
}

// windowTitleBarTheme paints the title bar in the window background colour so
// it blends into the page instead of showing as a separate strip. Wails picks
// the active or inactive colours once, when the window is created, so both use
// the same ones. Windows only honours caption colours on Windows 11.
func windowTitleBarTheme() application.ThemeSettings {
	light := &application.WindowTheme{
		TitleBarColour:  application.NewRGBPtr(0xec, 0xec, 0xec),
		TitleTextColour: application.NewRGBPtr(0x1d, 0x1d, 0x1f),
	}
	dark := &application.WindowTheme{
		TitleBarColour:  application.NewRGBPtr(0x1e, 0x1e, 0x1e),
		TitleTextColour: application.NewRGBPtr(0xe5, 0xe5, 0xe7),
	}
	return application.ThemeSettings{
		LightModeActive:   light,
		LightModeInactive: light,
		DarkModeActive:    dark,
		DarkModeInactive:  dark,
	}
}

type frameInsets struct{ left, top, right, bottom int }

// Settings sidebar sections, in order. The frontend uses the same indexes.
const (
	// settingsTabGeneral holds the app-wide settings.
	settingsTabGeneral = iota
	// settingsTabConnection holds the tunnel settings, which can differ per org.
	settingsTabConnection
	settingsTabAccounts
	settingsTabStatus
	settingsTabAbout
)

// LoginRequest asks Settings > Accounts to show the add-account sheet.
type LoginRequest struct {
	// ID tells requests apart, so each one opens a fresh sheet.
	ID int `json:"id"`
	// Hostname is the server of an account to log in to again, or "" to add one.
	Hostname string `json:"hostname"`
}

// currentSettingsOpened must be called with settingsWindowMu held.
func currentSettingsOpened() SettingsOpened {
	return SettingsOpened{Tab: settingsWindowTab, Settings: currentSettings(), Login: settingsLogin}
}

// showSettingsWindow shows the settings window on the given tab,
// creating it on first use.
func showSettingsWindow(tab int, login *LoginRequest) {
	settingsWindowMu.Lock()
	defer settingsWindowMu.Unlock()

	settingsWindowTab = tab
	settingsLogin = nil
	if login != nil {
		// Each request opens a fresh sheet, even for the same server.
		settingsLoginID++
		login.ID = settingsLoginID
		settingsLogin = login
	}
	if settingsWindow == nil {
		opts := application.WebviewWindowOptions{
			Name:             "settings",
			Title:            "Drivetek Connect Settings",
			URL:              "/#/settings",
			Width:            960,
			Height:           600,
			MinWidth:         720,
			MinHeight:        460,
			Hidden:           true,
			BackgroundColour: windowBackground(),
			Windows: application.WindowsWindow{
				CustomTheme: windowTitleBarTheme(),
			},
		}
		scaleWindowOptions(&opts)
		settingsWindow = app.Window.NewWithOptions(opts)
		// Closing only hides the window. Hooks run on the main thread, so the
		// work that takes locks happens on a goroutine.
		settingsWindow.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) {
			e.Cancel()
			go hideSettingsWindow()
		})
	}

	if !settingsWindowOpen {
		settingsWindowOpen = true
		settingsWindowVisible.Store(true)
		startStatusPolling()
		startLogTail()
		updateServerSettingsPolling()
	}
	settingsWindow.EmitEvent("settings:opened", currentSettingsOpened())
	settingsWindow.Show()
	if settingsWindow.IsMinimised() {
		settingsWindow.Restore()
	}
	focusWindow(settingsWindow)
}

func hideSettingsWindow() {
	settingsWindowMu.Lock()
	defer settingsWindowMu.Unlock()
	if settingsWindow == nil {
		return
	}
	settingsWindow.Hide()
	if settingsWindowOpen {
		settingsWindowOpen = false
		settingsWindowVisible.Store(false)
		stopStatusPolling()
		stopLogTail()
		updateServerSettingsPolling()
	}
}

func settingsWindowOrNil() application.Window {
	settingsWindowMu.Lock()
	defer settingsWindowMu.Unlock()
	if settingsWindow == nil {
		return nil
	}
	return settingsWindow
}

// newDialogWindow creates a small fixed-size window for a single task, such as
// installing an update, centered and hidden until shown. Closing it calls
// onClose instead, so the task can keep running and the window be shown again.
func newDialogWindow(name, title, route string, height int, onClose func()) *application.WebviewWindow {
	opts := application.WebviewWindowOptions{
		Name:                name,
		Title:               title,
		URL:                 "/#/" + route,
		Width:               440,
		Height:              height,
		DisableResize:       true,
		MinimiseButtonState: application.ButtonHidden,
		MaximiseButtonState: application.ButtonHidden,
		Hidden:              true,
		BackgroundColour:    windowBackground(),
		Windows: application.WindowsWindow{
			CustomTheme: windowTitleBarTheme(),
		},
	}
	scaleWindowOptions(&opts)
	w := app.Window.NewWithOptions(opts)
	// Hooks run on the main thread, so the work that takes locks happens on a goroutine.
	w.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) {
		e.Cancel()
		go onClose()
	})
	w.Center()
	return w
}
