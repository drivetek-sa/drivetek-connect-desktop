package managers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/fosrl/newt/logger"
	"github.com/t1nk333r/drivetek-connect-desktop/config"
)

// On Linux each tunnel runs as a child process of the daemon,
// "drivetek-connect-client --tunnel <config>", in place of a Windows service.

const tunnelStopTimeout = 30 * time.Second

// errNotImplemented marks features that aren't available on Linux yet.
var errNotImplemented = errors.New("not implemented on Linux yet")

type tunnelProcess struct {
	cmd        *exec.Cmd
	configPath string
	exited     chan struct{}
}

var (
	tunnelProcs     = make(map[string]*tunnelProcess)
	tunnelProcsLock sync.Mutex
)

func tunnelConfigDir() string {
	return filepath.Join(config.RuntimeDir(), "tunnels")
}

// InstallTunnel starts a tunnel process for configJSON, replacing any running
// tunnel of the same name.
func InstallTunnel(configJSON string) error {
	var tunnelConfig struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal([]byte(configJSON), &tunnelConfig); err != nil {
		return fmt.Errorf("failed to parse config: %w", err)
	}
	name := tunnelConfig.Name
	if name == "" {
		name = "drivetek-connect-tunnel"
	}
	if err := UninstallTunnel(name); err != nil {
		return fmt.Errorf("failed to stop running tunnel: %w", err)
	}

	exe, err := os.Executable()
	if err != nil {
		return err
	}
	dir := tunnelConfigDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("failed to create config directory: %w", err)
	}
	configPath := filepath.Join(dir, sanitizeTunnelName(name)+".json")
	if err := os.WriteFile(configPath, []byte(configJSON), 0o600); err != nil {
		return fmt.Errorf("failed to write config file: %w", err)
	}

	cmd := exec.Command(exe, "--tunnel", configPath)
	// The tunnel runs as root; never pass down variables that weaken its TLS
	// from whoever started the daemon (e.g. sudo -E without an init system).
	cmd.Env = tunnelEnv(os.Environ())
	cmd.SysProcAttr = &syscall.SysProcAttr{
		// Tear the tunnel down if the daemon dies without stopping it.
		Pdeathsig: syscall.SIGTERM,
	}
	if err := cmd.Start(); err != nil {
		os.Remove(configPath)
		return fmt.Errorf("failed to start tunnel process: %w", err)
	}
	proc := &tunnelProcess{cmd: cmd, configPath: configPath, exited: make(chan struct{})}
	go func() {
		err := cmd.Wait()
		logger.Info("Tunnel process %q (pid %d) exited: %v", name, cmd.Process.Pid, err)
		// The config and the record go before exited is closed: a new tunnel
		// of the same name waits for exited (UninstallTunnel), then writes the
		// same path, so a later remove would delete the new tunnel's config.
		os.Remove(configPath)
		tunnelProcsLock.Lock()
		if tunnelProcs[name] == proc {
			delete(tunnelProcs, name)
		}
		tunnelProcsLock.Unlock()
		close(proc.exited)
	}()

	tunnelProcsLock.Lock()
	tunnelProcs[name] = proc
	tunnelProcsLock.Unlock()
	logger.Info("Started tunnel process %q (pid %d)", name, cmd.Process.Pid)
	return nil
}

// UninstallTunnel stops the tunnel process called name and waits for it to
// exit, so the tunnel only reads as stopped once another can start.
func UninstallTunnel(name string) error {
	tunnelProcsLock.Lock()
	proc := tunnelProcs[name]
	tunnelProcsLock.Unlock()
	if proc == nil {
		return nil
	}
	if err := proc.cmd.Process.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
		logger.Error("Failed to signal tunnel process %q: %v", name, err)
	}
	select {
	case <-proc.exited:
	case <-time.After(tunnelStopTimeout):
		logger.Error("Timed out waiting for tunnel process %q to stop, killing it", name)
		_ = proc.cmd.Process.Kill()
		<-proc.exited
	}
	return nil
}

// tunnelEnv is env without variables that weaken the tunnel's security.
func tunnelEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		switch strings.ToUpper(name) {
		case "SKIP_TLS_VERIFY", // olm's websocket client
			"SSL_CERT_FILE", "SSL_CERT_DIR", // which roots Go trusts
			"GODEBUG": // can switch off TLS and x509 checks
			continue
		}
		out = append(out, kv)
	}
	return out
}

// tunnelRunning reports whether the tunnel process called name is running.
func tunnelRunning(name string) bool {
	tunnelProcsLock.Lock()
	defer tunnelProcsLock.Unlock()
	return tunnelProcs[name] != nil
}

// runningTunnelOwner returns the Owner in the running tunnel's config file,
// or "" when it can't be read.
func runningTunnelOwner(name string) string {
	tunnelProcsLock.Lock()
	proc := tunnelProcs[name]
	tunnelProcsLock.Unlock()
	if proc == nil {
		return ""
	}
	return tunnelOwnerIn(proc.configPath)
}

// userKeySessions returns the sessions of the user key names, a UID: the UID
// itself (a session is a UID on Linux) while logind has a signed-in session
// for them, none once they signed out. ok is false when logind can't be
// asked, so the caller counts them as signed in. except is only used on
// Windows. A key that is not a UID names no one.
func userKeySessions(key string, except uint32) (sessions []uint32, ok bool) {
	uid, err := strconv.ParseUint(key, 10, 32)
	if err != nil {
		return nil, true
	}
	signedIn, ok := uidSignedIn(uint32(uid))
	if !ok {
		return nil, false
	}
	if signedIn {
		return []uint32{uint32(uid)}, true
	}
	return nil, true
}

// uidSignedIn reports whether uid has a logind session that a person signed
// in to (Class=user, graphical, or local and on a seat; see
// logindSessionSignedIn) and that is active or online, not closing. Neither
// /run/user/<uid> nor the user's own State counts: both stay while the user
// lingers (loginctl enable-linger, which any user may turn on for
// themselves) or while processes keep a closed session around
// (KillUserProcesses=no), and a signed-out user's tunnel must still be
// freed. ok is false when logind can't be asked. Replaced in tests.
var uidSignedIn = logindUIDSignedIn

func logindUIDSignedIn(uid uint32) (signedIn, ok bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "loginctl", "list-sessions", "--no-legend", "--no-pager").Output()
	if err != nil {
		logger.Error("Listing logind sessions failed: %v", err)
		return false, false
	}
	for _, id := range logindSessionsOf(string(out), uid) {
		props := loginctlProperties("show-session", id, "Class", "State", "Remote", "Type", "Seat")
		if props["Class"] == "" || props["State"] == "" || props["Remote"] == "" {
			// logind didn't answer, or the session just ended: ask again
			// later rather than free the tunnel on a guess.
			return false, false
		}
		if logindSessionSignedIn(logindSession{
			class: props["Class"], state: props["State"], remote: props["Remote"],
			kind: props["Type"], seat: props["Seat"],
		}) {
			return true, true
		}
	}
	return false, true
}

// logindSessionsOf returns the IDs of uid's sessions in the output of
// `loginctl list-sessions --no-legend`, whose first two columns are the
// session ID and the UID in every systemd version.
func logindSessionsOf(listing string, uid uint32) []string {
	var ids []string
	for line := range strings.SplitSeq(listing, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		if u, err := strconv.ParseUint(fields[1], 10, 32); err == nil && uint32(u) == uid {
			ids = append(ids, fields[0])
		}
	}
	return ids
}

// logindSession holds the logind properties of a session that
// logindSessionSignedIn looks at.
type logindSession struct {
	class, state, remote, kind, seat string
}

// logindSessionSignedIn reports whether a session is a person's desktop
// that is still signed in. The user's service manager (Class=manager), a
// greeter or a background session doesn't count. A graphical session
// (Type x11 or wayland) counts whether it is local or remote (Remote=yes:
// xrdp, GNOME Remote Login), since those users run the UI there too. A
// non-graphical one counts only when it is local and on a seat (a console
// login at this computer): SSH (Type tty, also `ssh localhost`) or a
// seatless one such as a forwarded port doesn't, or the user (or anyone
// who has their SSH key) could keep one open to keep a signed-out owner's
// tunnel up.
func logindSessionSignedIn(s logindSession) bool {
	if s.class != "user" || (s.state != "active" && s.state != "online") {
		return false
	}
	if s.kind == "x11" || s.kind == "wayland" {
		return true
	}
	return s.remote == "no" && s.seat != ""
}

// stopAllTunnelProcesses stops every tunnel, for daemon shutdown.
func stopAllTunnelProcesses() {
	tunnelProcsLock.Lock()
	names := make([]string, 0, len(tunnelProcs))
	for name := range tunnelProcs {
		names = append(names, name)
	}
	tunnelProcsLock.Unlock()
	var wg sync.WaitGroup
	for _, name := range names {
		wg.Go(func() { _ = UninstallTunnel(name) })
	}
	wg.Wait()
}

func sanitizeTunnelName(name string) string {
	return strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, name)
}
