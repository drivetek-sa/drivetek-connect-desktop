package ui

import (
	"context"
	"strings"
	"time"

	"github.com/t1nk333r/drivetek-connect-desktop/version"
	"github.com/wailsapp/wails/v3/pkg/application"
)

// Services bound to the frontend. Each method runs on its own goroutine, so
// methods may block on dialogs or IPC.

// MenuService backs the tray popup.
type MenuService struct{}

func (MenuService) State() MenuState   { return currentMenuState() }
func (MenuService) Layout() TrayLayout { return currentTrayLayout() }
func (MenuService) Invoke(id string)   { invokeMenuItem(id) }
func (MenuService) Resize(height int)  { resizeTrayWindow(height) }
func (MenuService) Hide()              { hideTrayPopup() }

// HideReady is called once the popup has painted itself transparent for hiding.
func (MenuService) HideReady() { trayHideReady() }

// OpenReady is called once the popup has drawn the menu while opening, with
// the window height it needs.
func (MenuService) OpenReady(height int) { trayOpenReady(height) }

// SetSitesVisible is called when the sites submenu opens or closes, so site
// status is only polled while it is on screen.
func (MenuService) SetSitesVisible(visible bool) { setMenuSitesVisible(visible) }

// ResourcesService backs the tray popup's Resources section.
type ResourcesService struct{}

// List loads one page of the current org's private resources matching query.
func (ResourcesService) List(query string, page int) ResourcesPage { return listResources(query, page) }

// Refresh drops the server's cached results, before the popup reloads.
func (ResourcesService) Refresh() { refreshResources() }

// SetCollapsed folds or unfolds the section, and remembers it.
func (ResourcesService) SetCollapsed(collapsed bool) { setResourcesCollapsed(collapsed) }

// SettingsService backs the General and Connection tabs of the settings window.
type SettingsService struct{}

func (SettingsService) Opened() SettingsOpened {
	settingsWindowMu.Lock()
	defer settingsWindowMu.Unlock()
	return currentSettingsOpened()
}

// Update saves the form. Its tunnel settings go to the current org's own
// settings if it has them, otherwise to the ones for all organizations.
func (SettingsService) Update(form Settings) SettingsResult {
	return applySettings(form)
}

// UseOwnSettings gives the current org its own settings, starting as a copy of
// the ones it uses now.
func (SettingsService) UseOwnSettings() Settings { return useOwnOrgSettings() }

// ResetOrg makes the current org use the settings for all organizations again.
func (SettingsService) ResetOrg() Settings { return resetOrgSettings() }

// Refresh re-fetches the server's settings and returns the settings to show.
func (SettingsService) Refresh() Settings { return refreshServerSettings() }

// SetSettingsActive is called when the Connection tab is selected or left, so
// the server's settings are only polled while it is on screen.
func (SettingsService) SetSettingsActive(active bool) { setConnectionTabActive(active) }

// StatusService backs the Status tab.
type StatusService struct{}

func (StatusService) Current() StatusView { return currentStatusView() }

// LogsService backs the Logs tab.
type LogsService struct{}

func (LogsService) Snapshot() LogsSnapshot { return currentLogsSnapshot() }
func (LogsService) Clear()                 { clearLogs() }
func (LogsService) Copy(seqs []uint64)     { copyLogLines(seqs) }
func (LogsService) Export()                { exportLogs() }

// LoginService backs the add-account sheet in Settings > Accounts.
type LoginService struct{}

func (LoginService) State() LoginView { return currentLoginView() }

// Open starts a session for a newly shown sheet; renewHostname is the server
// of an account to log in to again, or "" to add an account.
func (LoginService) Open(renewHostname string) LoginView { return loginOpen(renewHostname) }
func (LoginService) Start(hostname string)               { loginStart(hostname) }
func (LoginService) Back()                               { loginBack() }

// Close ends the sheet's session, cancelling a login that hasn't finished.
func (LoginService) Close(session int) { loginClose(session) }
func (LoginService) CopyCode()         { loginCopyCode() }
func (LoginService) OpenBrowser()      { loginOpenBrowser() }

// OnboardingService backs the setup window.
type OnboardingService struct{}

func (OnboardingService) State() OnboardingState   { return currentOnboardingState() }
func (OnboardingService) MarkWelcomeSeen()         { markOnboardingWelcomeSeen() }
func (OnboardingService) MarkPrivacyAcknowledged() { markOnboardingPrivacyAcknowledged() }
func (OnboardingService) Close()                   { closeOnboardingWindow() }

// AccountsService backs Settings > Accounts.
type AccountsService struct{}

func (AccountsService) State() AccountsView  { return currentAccountsView() }
func (AccountsService) Switch(userID string) { switchAccount(userID) }
func (AccountsService) Remove(userID string) { deleteAccount(userID) }

// AppInfo is static information shown in the About tab.
type AppInfo struct {
	Version string `json:"version"`
	Year    int    `json:"year"`
}

// AppService holds small helpers shared by all windows.
type AppService struct{}

func (AppService) Info() AppInfo { return AppInfo{Version: version.Display(), Year: time.Now().Year()} }

// PixelRatio is called by each window when its page loads and whenever its
// devicePixelRatio changes, so content is scaled once (see windowPixelRatio).
func (AppService) PixelRatio(ctx context.Context, ratio float64) {
	w, _ := ctx.Value(application.WindowKey).(application.Window)
	windowPixelRatio(w, ratio)
}
func (AppService) OpenURL(url string) {
	// Only the fixed docs and legal links are opened from the frontend.
	if strings.HasPrefix(url, "https://docs.pangolin.net/") || strings.HasPrefix(url, "https://pangolin.net/") {
		openURL(url)
	}
}
