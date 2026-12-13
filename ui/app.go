package ui

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"runtime/debug"

	"github.com/fosrl/newt/logger"
	"github.com/t1nk333r/drivetek-connect-desktop/auth"
	"github.com/t1nk333r/drivetek-connect-desktop/config"
	"github.com/t1nk333r/drivetek-connect-desktop/icons"
	"github.com/t1nk333r/drivetek-connect-desktop/api"
	"github.com/t1nk333r/drivetek-connect-desktop/managers"
	"github.com/t1nk333r/drivetek-connect-desktop/secrets"
	"github.com/t1nk333r/drivetek-connect-desktop/tunnel"
	"github.com/t1nk333r/drivetek-connect-desktop/version"
	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
	"github.com/wailsapp/wails/v3/pkg/services/notifications"
)

//go:embed all:frontend/dist
var frontendDist embed.FS

// ErrWebView2Missing is returned by Run when the WebView2 Runtime is not installed.
var ErrWebView2Missing = errors.New("the Microsoft Edge WebView2 Runtime is not installed")

var app *application.App

// Deps are the managers the UI works with.
type Deps struct {
	Auth     *auth.AuthManager
	Config   *config.ConfigManager
	Accounts *config.AccountManager
	API      *api.APIClient
	Secrets  *secrets.SecretManager

	// StartupWarning, if set, is shown once the UI has started; for example
	// when the background service can't be reached.
	StartupWarning string
}

var startupWarning string

// Run starts the tray UI and blocks until the UI quits.
func Run(d Deps) error {
	if err := checkWebView(); err != nil {
		return err
	}

	authManager = d.Auth
	configManager = d.Config
	startupWarning = d.StartupWarning
	accountManager = d.Accounts
	apiClient = d.API
	tunnelManager = tunnel.NewManager(d.Auth, d.Config, d.Accounts, d.Secrets, managers.NewIPCAdapter())
	tunnelManager.SetGatewayResolver(resolveSavedExitNode)
	tunnelManager.SetServerSettingsFetcher(fetchServerSettings)
	skipOnboardingForUsedInstall()

	assets, err := fs.Sub(frontendDist, "frontend/dist")
	if err != nil {
		return fmt.Errorf("frontend assets: %w", err)
	}

	beforeAppStart()

	notifier = notifications.New()
	opts := appOptions(assets, []application.Service{
			application.NewService(&MenuService{}),
			application.NewService(&ResourcesService{}),
			application.NewService(&SettingsService{}),
			application.NewService(&StatusService{}),
			application.NewService(&LogsService{}),
			application.NewService(&LoginService{}),
			application.NewService(&AccountsService{}),
			application.NewService(&OnboardingService{}),
			application.NewService(&AppService{}),
			application.NewService(&UpdateService{}),
			application.NewService(&CLIService{}),
			application.NewService(&notifierService{}),
	})
	app = application.New(opts)

	setupSystemTray()
	registerIPCCallbacks()
	startDrop()

	app.Event.OnApplicationEvent(events.Common.ApplicationStarted, func(*application.ApplicationEvent) {
		go onStarted()
	})

	return app.Run()
}

// appOptions are the Wails options shared by Run and RunInstallingUpdate.
func appOptions(assets fs.FS, services []application.Service) application.Options {
	opts := application.Options{
		Name:        config.AppName,
		Description: "Drivetek Connect client",
		Icon:        icons.Teal,
		Services:    services,
		Assets: application.AssetOptions{
			Handler:        application.BundledAssetFileServer(assets),
			DisableLogging: true,
		},
		Logger:   slog.New(newtLogHandler{}),
		LogLevel: slog.LevelWarn,
		ErrorHandler: func(err error) {
			logger.Error("wails: %v", err)
		},
		PanicHandler: func(p *application.PanicDetails) {
			logger.Error("UI panic: %v\n%s", p.Error, p.StackTrace)
		},
	}
	setPlatformOptions(&opts)
	return opts
}

// RunInstallingUpdate shows only the update window, saying that Drivetek Connect is
// being updated, and runs wait. It is for a UI that starts while the Linux
// daemon installs an update: wait returns once the install is over, normally
// by starting the new version in place of this process.
func RunInstallingUpdate(wait func()) error {
	assets, err := fs.Sub(frontendDist, "frontend/dist")
	if err != nil {
		return fmt.Errorf("frontend assets: %w", err)
	}
	beforeAppStart()
	updateInfo = UpdateInfo{Phase: updatePhaseInstalling, CurrentVersion: version.Display()}
	app = application.New(appOptions(assets, []application.Service{
		application.NewService(&UpdateService{}),
		application.NewService(&AppService{}),
	}))
	app.Event.OnApplicationEvent(events.Common.ApplicationStarted, func(*application.ApplicationEvent) {
		go func() {
			presentUpdateWindow()
			wait()
			app.Quit()
		}()
	})
	return app.Run()
}

func onStarted() {
	defer func() {
		if r := recover(); r != nil {
			logger.Error("Panic during UI startup: %v\n%s", r, debug.Stack())
		}
	}()

	if startupWarning != "" {
		go showWarning(nil, config.AppName, startupWarning)
	}
	updateTrayForState(currentTunnelState())
	refreshCLIInstallState()
	go checkStartupUpdate()
	go watchAuthState()

	adoptRunningTunnel(authManager)

	if onboardingNeeded() {
		// Nothing connects until setup is finished.
		go autoOpenOnboarding()
	} else if managers.IPCClientAlwaysOn() {
		go resumeAlwaysOn(authManager)
	} else if configManager != nil && configManager.GetAutoConnectAtLogin() {
		go autoConnect(authManager)
	}
	publish()
}

// newtLogHandler forwards Wails' slog output to the shared app log.
type newtLogHandler struct {
	attrs []slog.Attr
}

func (h newtLogHandler) Enabled(_ context.Context, level slog.Level) bool {
	return level >= slog.LevelWarn
}

func (h newtLogHandler) Handle(_ context.Context, r slog.Record) error {
	msg := r.Message
	appendAttr := func(a slog.Attr) bool {
		msg += fmt.Sprintf(" %s=%v", a.Key, a.Value)
		return true
	}
	for _, a := range h.attrs {
		appendAttr(a)
	}
	r.Attrs(appendAttr)
	if r.Level >= slog.LevelError {
		logger.Error("wails: %s", msg)
	} else {
		logger.Warn("wails: %s", msg)
	}
	return nil
}

func (h newtLogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return newtLogHandler{attrs: append(append([]slog.Attr{}, h.attrs...), attrs...)}
}

func (h newtLogHandler) WithGroup(string) slog.Handler { return h }
