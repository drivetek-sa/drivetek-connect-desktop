package managers

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fosrl/newt/logger"
	"github.com/t1nk333r/drivetek-connect-desktop/config"
	"github.com/t1nk333r/drivetek-connect-desktop/tunnel"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

var (
	cachedServiceManager     *mgr.Mgr
	cachedServiceManagerLock sync.Mutex
)

// serviceManager returns a shared SCM connection. The DNS watch goroutine
// calls it alongside the IPC handlers.
func serviceManager() (*mgr.Mgr, error) {
	cachedServiceManagerLock.Lock()
	defer cachedServiceManagerLock.Unlock()
	if cachedServiceManager != nil {
		return cachedServiceManager, nil
	}
	m, err := mgr.Connect()
	if err != nil {
		return nil, err
	}
	cachedServiceManager = m
	return cachedServiceManager, nil
}

var ErrManagerAlreadyRunning = errors.New("Manager already installed and running")

// ErrManagerLocation is returned by InstallManager when this executable is
// not inside Program Files, so ordinary users could replace it.
var ErrManagerLocation = errors.New("Drivetek Connect must be installed in Program Files to set up its service; install it with the Drivetek Connect installer")

// programFilesDirs returns the Program Files folders, which only
// administrators can write to.
func programFilesDirs() []string {
	var dirs []string
	for _, id := range []*windows.KNOWNFOLDERID{windows.FOLDERID_ProgramFiles, windows.FOLDERID_ProgramFilesX64, windows.FOLDERID_ProgramFilesX86} {
		// FOLDERID_ProgramFilesX64 fails in a 32-bit process; skip it.
		if dir, err := windows.KnownFolderPath(id, windows.KF_FLAG_DEFAULT); err == nil && dir != "" {
			dirs = append(dirs, dir)
		}
	}
	if len(dirs) == 0 {
		for _, name := range []string{"ProgramFiles", "ProgramFiles(x86)", "ProgramW6432"} {
			if dir := os.Getenv(name); dir != "" {
				dirs = append(dirs, dir)
			}
		}
	}
	return dirs
}

// normalizeDir cleans an absolute path for a case-insensitive prefix check,
// ending it in a separator so C:\Program Files Evil doesn't match
// C:\Program Files.
func normalizeDir(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		// Also expands 8.3 short names such as PROGRA~1.
		path = resolved
	}
	path = strings.ToLower(filepath.Clean(path))
	if !strings.HasSuffix(path, string(filepath.Separator)) {
		path += string(filepath.Separator)
	}
	return path
}

// CheckManagerLocation fails with ErrManagerLocation unless the running
// executable is inside Program Files. The manager service runs it as SYSTEM,
// so it must be somewhere users can't write: a copy in Downloads that an
// administrator installed the service for once could later be replaced.
func CheckManagerLocation() error {
	_, err := checkedManagerPath()
	return err
}

// checkedManagerPath returns this executable's final path
// (executableFinalPath) when it is inside Program Files, the path the
// service must be registered with: the one checked, with no junction or
// link left in it that could later be pointed elsewhere.
func checkedManagerPath() (string, error) {
	path, err := executableFinalPath()
	if err != nil {
		return "", fmt.Errorf("finding this executable: %w", err)
	}
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("%w (running from %s)", ErrManagerLocation, path)
	}
	dir := normalizeDir(filepath.Dir(path))
	for _, pf := range programFilesDirs() {
		if !filepath.IsAbs(pf) {
			continue
		}
		if strings.HasPrefix(dir, normalizeDir(pf)) {
			return path, nil
		}
	}
	return "", fmt.Errorf("%w (running from %s)", ErrManagerLocation, path)
}

// executableFinalPath returns where this executable really is: os.Executable
// opened, and its path read back from the handle (GetFinalPathNameByHandle),
// which resolves every junction, symlink and short name in it. A path on a
// network share is refused.
func executableFinalPath() (string, error) {
	path, err := os.Executable()
	if err != nil {
		return "", err
	}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", err
	}
	h, err := windows.CreateFile(p, windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		return "", fmt.Errorf("open %s: %w", path, err)
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, windows.MAX_PATH)
	for {
		// Flags 0: FILE_NAME_NORMALIZED, VOLUME_NAME_DOS.
		n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), 0)
		if err != nil {
			return "", fmt.Errorf("resolving %s: %w", path, err)
		}
		if int(n) < len(buf) {
			buf = buf[:n]
			break
		}
		if n > 32768 {
			return "", fmt.Errorf("resolving %s: path too long", path)
		}
		buf = make([]uint16, n+1)
	}
	final := windows.UTF16ToString(buf)
	switch {
	case strings.HasPrefix(final, `\\?\UNC\`):
		return "", fmt.Errorf("%w (running from the network share %s)", ErrManagerLocation, final)
	case strings.HasPrefix(final, `\\?\`):
		final = final[len(`\\?\`):]
	}
	return final, nil
}

func InstallManager() error {
	path, err := checkedManagerPath()
	if err != nil {
		logger.Error("Not installing the manager service: %v", err)
		return err
	}
	m, err := serviceManager()
	if err != nil {
		return err
	}

	serviceName := config.AppID + "Manager"
	service, err := m.OpenService(serviceName)
	if err == nil {
		status, err := service.Query()
		if err != nil {
			service.Close()
			return err
		}
		if status.State != svc.Stopped {
			service.Close()
			if status.State == svc.StartPending {
				// We were *just* started by something else, so return success here, assuming the other program
				// starting this does the right thing. This can happen when, e.g., the updater relaunches the
				// manager service and then invokes the executable to raise the UI.
				return nil
			}
			return ErrManagerAlreadyRunning
		}
		err = service.Delete()
		service.Close()
		if err != nil {
			return err
		}
		for {
			service, err = m.OpenService(serviceName)
			if err != nil {
				break
			}
			service.Close()
			time.Sleep(time.Second / 3)
		}
	}

	svcConfig := mgr.Config{
		ServiceType:  windows.SERVICE_WIN32_OWN_PROCESS,
		StartType:    mgr.StartAutomatic,
		ErrorControl: mgr.ErrorNormal,
		DisplayName:  config.AppName + " Manager",
	}

	service, err = m.CreateService(serviceName, path, svcConfig, "/managerservice")
	if err != nil {
		return err
	}
	service.Start()
	return service.Close()
}

func UninstallManager() error {
	m, err := serviceManager()
	if err != nil {
		return err
	}
	serviceName := config.AppID + "Manager"
	service, err := m.OpenService(serviceName)
	if err != nil {
		return err
	}
	service.Control(svc.Stop)
	err = service.Delete()
	err2 := service.Close()
	if err != nil {
		return err
	}
	return err2
}

// InstallTunnel creates a Windows service for a tunnel
func InstallTunnel(configJSON string) error {
	m, err := serviceManager()
	if err != nil {
		return err
	}
	path, err := os.Executable()
	if err != nil {
		return err
	}

	// Parse config to get tunnel name
	var tunnelConfig map[string]interface{}
	if err := json.Unmarshal([]byte(configJSON), &tunnelConfig); err != nil {
		return fmt.Errorf("failed to parse config: %w", err)
	}

	name, ok := tunnelConfig["name"].(string)
	if !ok || name == "" {
		name = tunnel.DefaultTunnelName
	}

	// Create service name (Windows service names have restrictions)
	serviceName := config.AppID + "Tunnel$" + sanitizeServiceName(name)
	if len(serviceName) > 80 {
		serviceName = serviceName[:80]
	}

	// Check if service already exists
	service, err := m.OpenService(serviceName)
	if err == nil {
		status, err := service.Query()
		if err != nil && err != windows.ERROR_SERVICE_MARKED_FOR_DELETE {
			service.Close()
			return err
		}
		if status.State != svc.Stopped && err != windows.ERROR_SERVICE_MARKED_FOR_DELETE {
			if stopErr := stopTunnelService(service, serviceName); stopErr != nil {
				service.Close()
				return stopErr
			}
		}
		err = service.Delete()
		service.Close()
		if err != nil && err != windows.ERROR_SERVICE_MARKED_FOR_DELETE {
			return err
		}
		// Wait for service to be fully deleted
		for {
			service, err = m.OpenService(serviceName)
			if err != nil && err != windows.ERROR_SERVICE_MARKED_FOR_DELETE {
				break
			}
			if service != nil {
				service.Close()
			}
			time.Sleep(time.Second / 3)
		}
	}

	// Save config to a file only SYSTEM and administrators can read, to pass
	// to the service. The name is sanitized so it can't leave the folder.
	configDir, notes, err := config.EnsureTunnelConfigDir()
	for _, note := range notes {
		logger.Warn("Tunnel config folder: %s", note)
	}
	if err != nil {
		return fmt.Errorf("failed to prepare config directory: %w", err)
	}
	configPath := filepath.Join(configDir, sanitizeServiceName(name)+".json")
	if err := os.WriteFile(configPath, []byte(configJSON), 0600); err != nil {
		return fmt.Errorf("failed to write config file: %w", err)
	}

	svcConfig := mgr.Config{
		ServiceType:  windows.SERVICE_WIN32_OWN_PROCESS,
		StartType:    mgr.StartManual,
		ErrorControl: mgr.ErrorNormal,
		Dependencies: []string{"Nsi", "TcpIp"},
		DisplayName:  config.AppName + " Tunnel: " + name,
		SidType:      windows.SERVICE_SID_TYPE_UNRESTRICTED,
	}

	// Create service with /tunnelservice argument and config path
	service, err = m.CreateService(serviceName, path, svcConfig, "/tunnelservice", configPath)
	if err != nil {
		return err
	}

	err = service.Start()
	service.Close()
	return err
}

// tunnelRunning reports whether the tunnel service called name is running.
func tunnelRunning(name string) bool {
	m, err := serviceManager()
	if err != nil {
		return false
	}
	serviceName := config.AppID + "Tunnel$" + sanitizeServiceName(name)
	if len(serviceName) > 80 {
		serviceName = serviceName[:80]
	}
	service, err := m.OpenService(serviceName)
	if err != nil {
		return false
	}
	defer service.Close()
	status, err := service.Query()
	return err == nil && status.State != svc.Stopped
}

// runningTunnelOwner returns the Owner in the tunnel's config file, or ""
// when it can't be read.
func runningTunnelOwner(name string) string {
	return tunnelOwnerIn(filepath.Join(config.TunnelConfigDir(), sanitizeServiceName(name)+".json"))
}

// UninstallTunnel removes a Windows service for a tunnel
func UninstallTunnel(name string) error {
	m, err := serviceManager()
	if err != nil {
		return err
	}

	serviceName := config.AppID + "Tunnel$" + sanitizeServiceName(name)
	if len(serviceName) > 80 {
		serviceName = serviceName[:80]
	}

	service, err := m.OpenService(serviceName)
	if err != nil {
		if err == windows.ERROR_SERVICE_DOES_NOT_EXIST {
			return nil // Already uninstalled
		}
		return err
	}
	// Wait for the service to actually stop, so the tunnel only reads as
	// stopped once another one can be started.
	if stopErr := stopTunnelService(service, serviceName); stopErr != nil {
		logger.Error("Failed to stop tunnel service %s: %v", serviceName, stopErr)
	}
	// A tunnel that had to be terminated could not remove its DNS override.
	removeStaleDNSOverride()
	err = service.Delete()
	service.Close()
	if err != nil && err != windows.ERROR_SERVICE_MARKED_FOR_DELETE {
		return err
	}
	waitForServiceDeleted(m, serviceName, serviceDeleteTimeout)

	// Clean up config file
	configPath := filepath.Join(config.TunnelConfigDir(), sanitizeServiceName(name)+".json")
	os.Remove(configPath) // Best effort cleanup

	return nil
}

const (
	serviceStopTimeout      = 30 * time.Second
	serviceTerminateTimeout = 10 * time.Second
	serviceDeleteTimeout    = 10 * time.Second
)

// stopTunnelService stops a tunnel service and waits until it is stopped. If
// the service does not stop in time, its process is terminated.
func stopTunnelService(service *mgr.Service, serviceName string) error {
	status, err := service.Query()
	if err != nil {
		return fmt.Errorf("failed to query tunnel service: %w", err)
	}
	if status.State == svc.Stopped {
		return nil
	}
	pid := status.ProcessId
	logger.Info("Stopping tunnel service %s (state %d, pid %d)", serviceName, status.State, pid)
	started := time.Now()

	// A service that is already stopping can't take another Stop; just wait
	// for it to finish.
	// A service that doesn't answer the Stop (ERROR_SERVICE_REQUEST_TIMEOUT)
	// is hung, so it is terminated below like one that never finishes stopping.
	stopped := false
	if status.State != svc.StopPending {
		_, ctrlErr := service.Control(svc.Stop)
		switch {
		case ctrlErr == nil || stopInProgress(ctrlErr):
			stopped = waitForServiceStopped(service, serviceStopTimeout)
		case errors.Is(ctrlErr, windows.ERROR_SERVICE_REQUEST_TIMEOUT):
			logger.Error("Tunnel service %s did not respond to Stop", serviceName)
		default:
			return fmt.Errorf("failed to stop running tunnel service: %w", ctrlErr)
		}
	} else {
		stopped = waitForServiceStopped(service, serviceStopTimeout)
	}
	if stopped {
		logger.Info("Tunnel service %s stopped after %v", serviceName, time.Since(started).Round(time.Millisecond))
		return nil
	}

	if status, err := service.Query(); err == nil {
		if status.ProcessId != 0 {
			pid = status.ProcessId
		}
		logger.Error("Tunnel service %s did not stop after %v (state %d, pid %d); terminating its process",
			serviceName, time.Since(started).Round(time.Millisecond), status.State, pid)
	} else {
		logger.Error("Tunnel service %s did not stop after %v (query failed: %v); terminating its process",
			serviceName, time.Since(started).Round(time.Millisecond), err)
	}
	if err := terminateServiceProcess(pid); err != nil {
		logger.Error("Failed to terminate tunnel service process %d: %v", pid, err)
	}
	if !waitForServiceStopped(service, serviceTerminateTimeout) {
		return errors.New("timed out waiting for tunnel service to stop")
	}
	logger.Info("Tunnel service %s stopped after terminating its process", serviceName)
	return nil
}

// terminateServiceProcess ends a service process that did not stop on request
// and waits for it to exit.
func terminateServiceProcess(pid uint32) error {
	if pid == 0 || pid == windows.GetCurrentProcessId() {
		return fmt.Errorf("refusing to terminate process %d", pid)
	}
	process, err := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, pid)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(process)
	if err := windows.TerminateProcess(process, 1); err != nil {
		return err
	}
	if _, err := windows.WaitForSingleObject(process, uint32(serviceTerminateTimeout/time.Millisecond)); err != nil {
		return err
	}
	return nil
}

// stopInProgress reports whether a Stop control failed only because the
// service is already stopping or stopped.
func stopInProgress(err error) bool {
	return errors.Is(err, windows.ERROR_SERVICE_CANNOT_ACCEPT_CTRL) || errors.Is(err, windows.ERROR_SERVICE_NOT_ACTIVE)
}

// waitForServiceDeleted waits until a service marked for deletion is gone.
func waitForServiceDeleted(m *mgr.Mgr, name string, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		service, err := m.OpenService(name)
		if err != nil && err != windows.ERROR_SERVICE_MARKED_FOR_DELETE {
			return
		}
		if service != nil {
			service.Close()
		}
		time.Sleep(time.Second / 3)
	}
}

func waitForServiceStopped(service *mgr.Service, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		status, err := service.Query()
		if err != nil {
			return false
		}
		if status.State == svc.Stopped {
			return true
		}
		time.Sleep(time.Second / 3)
	}
	return false
}

// sanitizeServiceName removes invalid characters from service name
func sanitizeServiceName(name string) string {
	// Windows service names can only contain: letters, numbers, and: -_()[]{}
	var result strings.Builder
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == '-' || r == '_' || r == '(' || r == ')' || r == '[' || r == ']' || r == '{' || r == '}' {
			result.WriteRune(r)
		} else {
			result.WriteRune('_')
		}
	}
	return result.String()
}
