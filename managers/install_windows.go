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
	"unsafe"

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
			if err := checkAdminOnlyPath(path, pf); err != nil {
				return "", fmt.Errorf("%w (%v)", ErrManagerLocation, err)
			}
			return path, nil
		}
	}
	return "", fmt.Errorf("%w (running from %s)", ErrManagerLocation, path)
}

// fileDeleteChild is FILE_DELETE_CHILD, which x/sys/windows doesn't define.
const fileDeleteChild = 0x40

// trustedInstallerSID is NT SERVICE\TrustedInstaller, which owns Program
// Files.
const trustedInstallerSID = "S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464"

// userWriteRights are the rights that would let whoever holds them replace
// a file or what a folder holds, or change who may: write or append (in a
// folder, add files or folders), delete, delete what a folder holds, and
// change the permissions or owner.
const userWriteRights = windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA | fileDeleteChild |
	windows.DELETE | windows.WRITE_DAC | windows.WRITE_OWNER | windows.GENERIC_WRITE | windows.GENERIC_ALL

// checkAdminOnlyPath returns an error unless exe and every folder above it,
// up to and including the Program Files folder pf, is owned by SYSTEM,
// Administrators or TrustedInstaller and gives Users, Authenticated Users,
// Everyone and INTERACTIVE no right to change it (userWriteRights). Being
// under Program Files isn't enough on its own: an administrator can create a
// folder there that users may write to.
func checkAdminOnlyPath(exe, pf string) error {
	root := normalizeDir(pf)
	paths := []string{exe}
	for dir := filepath.Dir(exe); ; {
		paths = append(paths, dir)
		if normalizeDir(dir) == root {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return fmt.Errorf("%s is not inside %s", exe, pf)
		}
		dir = parent
	}
	for _, p := range paths {
		if err := checkAdminOnlyEntry(p); err != nil {
			return err
		}
	}
	return nil
}

// checkAdminOnlyEntry checks one file or folder for checkAdminOnlyPath,
// through a handle opened on it (not on what it links to).
func checkAdminOnlyEntry(path string) error {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(p, windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return fmt.Errorf("%s cannot be checked: %w", path, err)
	}
	defer windows.CloseHandle(h)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return fmt.Errorf("%s cannot be checked: %w", path, err)
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("%s is a reparse point", path)
	}
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("%s: reading its permissions: %w", path, err)
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil {
		return fmt.Errorf("%s has no owner", path)
	}
	if !owner.IsWellKnown(windows.WinLocalSystemSid) && !owner.IsWellKnown(windows.WinBuiltinAdministratorsSid) &&
		owner.String() != trustedInstallerSID {
		return fmt.Errorf("%s is owned by %s, not SYSTEM, Administrators or TrustedInstaller", path, owner.String())
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		// No DACL gives everyone full access.
		return fmt.Errorf("%s has no permissions set, so anyone may change it", path)
	}
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return fmt.Errorf("%s: reading its permissions: %w", path, err)
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 {
			continue
		}
		if ace.Mask&userWriteRights == 0 {
			continue
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		for _, wk := range []windows.WELL_KNOWN_SID_TYPE{windows.WinBuiltinUsersSid, windows.WinAuthenticatedUserSid, windows.WinWorldSid, windows.WinInteractiveSid} {
			if sid.IsWellKnown(wk) {
				return fmt.Errorf("%s lets %s change it", path, sid.String())
			}
		}
	}
	return nil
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
		if err := waitForServiceDeleted(m, serviceName, serviceDeleteWaitTimeout); err != nil {
			return err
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
		// A service from before tunnel services were restricted, or one
		// someone else created under this name, gets the restricted
		// permissions first, so no new handle can be opened on it.
		if err := restrictTunnelService(service); err != nil {
			logger.Warn("Tunnel service %s: restricting its permissions failed: %v", serviceName, err)
		}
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
		// Wait for the service to be fully deleted, which waits for every
		// handle open on it to be closed. Bounded: this runs while every
		// user's tunnel requests wait.
		if err := waitForServiceDeleted(m, serviceName, serviceDeleteWaitTimeout); err != nil {
			return err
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
	// Restrict it before anyone else can open it: by default any user may
	// open a service to read its status, and a handle held open keeps a
	// service marked for deletion, and so its name in use, until it closes.
	if err := restrictTunnelService(service); err != nil {
		service.Delete()
		service.Close()
		return fmt.Errorf("restricting tunnel service %s: %w", serviceName, err)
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
	if err := restrictTunnelService(service); err != nil {
		logger.Warn("Tunnel service %s: restricting its permissions failed: %v", serviceName, err)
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
	if err := waitForServiceDeleted(m, serviceName, serviceDeleteTimeout); err != nil {
		logger.Warn("%v", err)
	}

	// Clean up config file
	configPath := filepath.Join(config.TunnelConfigDir(), sanitizeServiceName(name)+".json")
	os.Remove(configPath) // Best effort cleanup

	return nil
}

const (
	serviceStopTimeout      = 30 * time.Second
	serviceTerminateTimeout = 10 * time.Second
	serviceDeleteTimeout    = 10 * time.Second
	// serviceDeleteWaitTimeout bounds the wait for a service to go away
	// before one of the same name is created again.
	serviceDeleteWaitTimeout = 30 * time.Second

	// tunnelServiceSDDL gives SYSTEM and Administrators full control of a
	// tunnel service and nobody else any access, not even to read its
	// status, so no one else can hold a handle that keeps it from being
	// deleted.
	// Full control must include DC (SERVICE_CHANGE_CONFIG): mgr.OpenService
	// asks for SERVICE_ALL_ACCESS, so without it the manager itself could no
	// longer open, stop or delete the tunnel service.
	tunnelServiceSDDL = "D:P(A;;CCDCLCSWRPWPDTLOCRSDRCWDWO;;;SY)(A;;CCDCLCSWRPWPDTLOCRSDRCWDWO;;;BA)"
)

// restrictTunnelService gives service the DACL tunnelServiceSDDL.
func restrictTunnelService(service *mgr.Service) error {
	sd, err := windows.SecurityDescriptorFromString(tunnelServiceSDDL)
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	return windows.SetSecurityInfo(service.Handle, windows.SE_SERVICE,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
}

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

// waitForServiceDeleted waits until a service marked for deletion is gone,
// and returns an error if it is still there after timeout.
func waitForServiceDeleted(m *mgr.Mgr, name string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		service, err := m.OpenService(name)
		if err != nil && err != windows.ERROR_SERVICE_MARKED_FOR_DELETE {
			return nil
		}
		if service != nil {
			service.Close()
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("service %s is still marked for deletion after %v; a process holds it open", name, timeout)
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
