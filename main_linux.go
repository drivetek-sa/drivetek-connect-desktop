package main

import (
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"

	"github.com/fosrl/newt/logger"
	"github.com/t1nk333r/drivetek-connect-desktop/config"
	"github.com/t1nk333r/drivetek-connect-desktop/managers"
	"github.com/t1nk333r/drivetek-connect-desktop/ui"
	"github.com/t1nk333r/drivetek-connect-desktop/version"
)

const usage = `Usage: drivetek-connect-client [--autostart]
       drivetek-connect-client --keepalive [status|pause|resume]
       drivetek-connect-client --daemon
       drivetek-connect-client --tunnel <config.json>

SSH to a resource with the CLI: drivetek-connect ssh <resource>
`

// daemonUnavailableWarning is shown when the UI can't reach the daemon, with
// the command to start the service under this system's init: systemd for the
// packages, OpenRC or neither for the tar.gz's install.sh.
func daemonUnavailableWarning() string {
	start := "sudo systemctl enable --now drivetek-connect-client"
	if _, err := os.Stat("/run/systemd/system"); err != nil {
		if _, err := os.Stat("/etc/init.d/drivetek-connect-client"); err == nil {
			start = "sudo rc-update add drivetek-connect-client default\nsudo rc-service drivetek-connect-client start"
		} else {
			start = "sudo drivetek-connect-client --daemon"
		}
	}
	return "The Drivetek Connect background service isn't running, so Drivetek Connect can't connect " +
		"or remember your sign-in.\n\nStart it with:\n\n" + start
}

func main() {
	// --keepalive is a quick shell command: it only talks to the daemon, so
	// it doesn't open the UI's log file.
	if len(os.Args) >= 2 && os.Args[1] == "--keepalive" {
		os.Exit(managers.KeepAliveCommand(os.Args[2:]))
	}

	args := os.Args[1:]

	// Move what an earlier version saved under the old names before the log
	// opens, since the logs move too: the daemon moves the system's files,
	// the UI the user's own.
	var migrated config.MigrationNotes
	switch {
	case len(args) == 1 && args[0] == "--daemon" && os.Geteuid() == 0:
		migrated = config.MigrateSystemNames()
	case len(args) == 0 || (len(args) == 1 && args[0] == "--autostart"):
		migrated = config.MigrateUserNames()
	}

	setupLogging()
	logger.Info("Drivetek Connect version %s starting", version.Display())
	for _, note := range migrated {
		logger.Info("Migration to the new names: %s", note)
	}

	switch {
	case len(args) == 1 && args[0] == "--daemon":
		// Run by the drivetek-connect-client systemd or OpenRC service.
		if err := managers.Run(); err != nil {
			logger.Fatal("Daemon failed: %v", err)
		}
		return

	case len(args) == 2 && args[0] == "--tunnel":
		// Run by the daemon, one process per tunnel.
		configJSON, err := os.ReadFile(args[1])
		if err != nil {
			logger.Fatal("Failed to read tunnel config: %v", err)
		}
		if err := managers.RunTunnelService(string(configJSON)); err != nil {
			logger.Fatal("Tunnel failed: %v", err)
		}
		return

	case len(args) == 1 && args[0] == "--uninstall-cleanup":
		// Run as root by the package removal scripts; not in the usage text.
		if err := uninstallCleanup(); err != nil {
			os.Exit(1)
		}
		return

	case len(args) == 1 && args[0] == "--autostart":
		// Run from the XDG autostart entry at sign-in: only open the UI if
		// the user asked for it, as the Windows service does at logon.
		if !config.LaunchUIAtLoginEnabledIn(config.UserDataDir()) {
			logger.Info("Open at login is off; exiting")
			return
		}

	case len(args) > 0:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}

	var warning string
	reader, writer, events, err := managers.AttachUI()
	switch {
	case errors.Is(err, managers.ErrUIAlreadyRunning) &&
		(os.Getenv(managers.KeepAliveLaunchEnv) != "" || (len(args) == 1 && args[0] == "--autostart")):
		// Started by the daemon's Always-On or at sign-in, not by the user:
		// don't pop up the running copy's window.
		logger.Info("Drivetek Connect is already running; exiting")
		return
	case errors.Is(err, managers.ErrUIAlreadyRunning):
		logger.Info("Drivetek Connect is already running; asking it to show itself")
		managers.RequestUIAction(managers.UIActionShow)
		return
	case errors.Is(err, managers.ErrUpdateInstalling):
		logger.Info("The daemon is installing an update; waiting for it")
		if err := ui.RunInstallingUpdate(waitForUpdateThenRestart); err != nil {
			logger.Error("Failed to run UI: %v", err)
			os.Exit(1)
		}
		return
	case err != nil:
		logger.Error("Failed to connect to the Drivetek Connect daemon: %v", err)
		warning = daemonUnavailableWarning()
		// Without the daemon this UI can't save sign-ins, and it never gets
		// the IPC connection later. Restart it once the daemon is back. The
		// env var stops a restart loop if the daemon is up but keeps
		// refusing the attach.
		if os.Getenv(reconnectedEnv) == "" {
			go restartWhenDaemonReturns()
		}
	default:
		managers.InitializeIPCClient(reader, writer, events)
		logger.Info("Connected to the Drivetek Connect daemon")
	}

	if err := runUI(warning); err != nil {
		logger.Error("Failed to run UI: %v", err)
		os.Exit(1)
	}
}

// updateInstallTimeout bounds how long a UI waits for the daemon to install
// an update before starting anyway.
const updateInstallTimeout = 15 * time.Minute

// waitForUpdateThenRestart waits for the daemon's update install to finish,
// then starts this program again in place of this process, so the UI that
// opens is the new version.
func waitForUpdateThenRestart() {
	if !managers.WaitForUpdateInstall(updateInstallTimeout) {
		logger.Error("Timed out waiting for the update to install")
	}
	restartSelf("Update finished")
}

// reconnectedEnv marks a UI restarted by restartWhenDaemonReturns.
const reconnectedEnv = "DRIVETEK_CONNECT_UI_RECONNECTED"

// restartWhenDaemonReturns waits for the daemon to become reachable, then
// starts this program again in place of this process so it attaches normally.
func restartWhenDaemonReturns() {
	managers.WaitForDaemon(nil)
	os.Setenv(reconnectedEnv, "1")
	restartSelf("The Drivetek Connect daemon is back")
}

// restartSelf replaces this process with a fresh copy of the program.
func restartSelf(reason string) {
	exe, err := os.Executable()
	if err != nil {
		logger.Error("Failed to restart: %v", err)
		return
	}
	logger.Info("%s; starting %s again", reason, exe)
	if err := syscall.Exec(exe, os.Args, os.Environ()); err != nil {
		logger.Error("Failed to restart: %v", err)
	}
}
