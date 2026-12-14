package managers

import (
	"crypto/rand"
	"encoding/hex"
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

// ACE types (winnt.h) with an access mask that allows, not denies.
const (
	accessAllowedCompoundACEType       = 0x4
	accessAllowedObjectACEType         = 0x5
	accessAllowedCallbackACEType       = 0x9
	accessAllowedCallbackObjectACEType = 0xB
)

// checkAdminOnlyPath returns an error unless exe, every other entry in its
// folder (wintun.dll, which the tunnel service loads as SYSTEM, included),
// and every folder above it up to and including the Program Files folder
// pf, is owned by SYSTEM, Administrators or TrustedInstaller and lets no one
// else change it (checkAdminOnlyEntry). Being under Program Files isn't
// enough on its own: an administrator can create a folder there that users
// may write to.
func checkAdminOnlyPath(exe, pf string) error {
	root := normalizeDir(pf)
	paths := []string{exe}
	entries, err := os.ReadDir(filepath.Dir(exe))
	if err != nil {
		return fmt.Errorf("%s cannot be listed: %w", filepath.Dir(exe), err)
	}
	for _, e := range entries {
		if p := filepath.Join(filepath.Dir(exe), e.Name()); !strings.EqualFold(p, exe) {
			paths = append(paths, p)
		}
	}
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
		// An inherit-only entry is only passed on to what is created inside.
		if ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 || ace.Mask&userWriteRights == 0 {
			continue
		}
		switch ace.Header.AceType {
		case windows.ACCESS_ALLOWED_ACE_TYPE, accessAllowedCallbackACEType:
			// Same layout: the SID follows the mask.
			sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
			if !adminOnlyWriter(sid) {
				return fmt.Errorf("%s lets %s change it", path, sid.String())
			}
		case accessAllowedCompoundACEType, accessAllowedObjectACEType, accessAllowedCallbackObjectACEType:
			// Not expected on a file; whom it allows isn't read here.
			return fmt.Errorf("%s has an unusual permission entry (type %d) that allows changing it", path, ace.Header.AceType)
		}
		// Deny entries take nothing away from this check.
	}
	return nil
}

// adminOnlyWriter reports whether sid may hold the right to change the
// program's files: SYSTEM, Administrators, TrustedInstaller, or OWNER
// RIGHTS (the owner, already checked to be one of those).
func adminOnlyWriter(sid *windows.SID) bool {
	return sid.IsWellKnown(windows.WinLocalSystemSid) || sid.IsWellKnown(windows.WinBuiltinAdministratorsSid) ||
		sid.IsWellKnown(windows.WinCreatorOwnerRightsSid) || sid.String() == trustedInstallerSID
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
	// The service also does this itself when it starts (RestrictManagerService).
	if err := restrictService(service); err != nil {
		logger.Warn("Manager service: restricting its permissions failed: %v", err)
	}
	service.Start()
	return service.Close()
}

// RestrictManagerService gives the manager service serviceSDDL. The manager
// calls it when it starts, so a service the MSI installed (with Windows'
// default permissions, which let every user open it to read its status) is
// restricted too: a handle anyone holds open keeps a deleted service, and so
// its name, around, which a repair or upgrade must be able to reinstall.
// Nothing outside the service opens it as a standard user: the UI and CLI
// reach the manager through its pipes, and only an elevated process uses
// the service control manager (main_windows.go).
func RestrictManagerService() error {
	m, err := serviceManager()
	if err != nil {
		return err
	}
	service, err := m.OpenService(config.AppID + "Manager")
	if err != nil {
		return err
	}
	defer service.Close()
	return restrictService(service)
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

	base := tunnelServiceBaseName(name)

	// Remove every service this tunnel has: the one under its own name, and
	// any under a fresh name (see below).
	names, err := tunnelServiceNames(m, name)
	if err != nil {
		return err
	}
	baseStuck := false
	for _, serviceName := range names {
		wasMarked, err := removeTunnelService(m, serviceName)
		if err != nil {
			return err
		}
		if serviceName != base {
			continue
		}
		if wasMarked {
			// Someone still holds a handle from an earlier removal, and
			// may for as long as they like.
			baseStuck = true
			continue
		}
		// Wait for the service to be fully deleted, which waits for every
		// handle open on it to be closed. Bounded: this runs while every
		// user's tunnel requests wait.
		if err := waitForServiceDeleted(m, serviceName, serviceDeleteWaitTimeout); err != nil {
			logger.Warn("%v", err)
			baseStuck = true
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

	// Create service with /tunnelservice argument and config path. When the
	// old service under the tunnel's own name can't go away because someone
	// holds it open, the new one gets a fresh name instead, so that user
	// can't keep tunnels from starting (tunnelServiceNames finds it).
	var service *mgr.Service
	serviceName := base
	if !baseStuck {
		service, err = m.CreateService(serviceName, path, svcConfig, "/tunnelservice", configPath)
		if err != nil && !serviceNameTaken(err) {
			return err
		}
	}
	for attempt := 0; service == nil && attempt < 5; attempt++ {
		serviceName, err = freshTunnelServiceName(base)
		if err != nil {
			return err
		}
		freshConfig := svcConfig
		// Display names must be unique too, the old service's included.
		freshConfig.DisplayName = svcConfig.DisplayName + " (" + serviceName[len(base)+1:] + ")"
		service, err = m.CreateService(serviceName, path, freshConfig, "/tunnelservice", configPath)
		if err != nil && !serviceNameTaken(err) {
			return err
		}
	}
	if service == nil {
		return fmt.Errorf("creating tunnel service %s: %w", base, err)
	}
	if serviceName != base {
		logger.Warn("Tunnel service %s is still held open by another process; created the tunnel as %s", base, serviceName)
	}
	// Restrict it before anyone else can open it: by default any user may
	// open a service to read its status, and a handle held open keeps a
	// service marked for deletion, and so its name in use, until it closes.
	// CreateService takes no security descriptor, so this is the shortest
	// window there is.
	if err := restrictService(service); err != nil {
		service.Delete()
		service.Close()
		return fmt.Errorf("restricting tunnel service %s: %w", serviceName, err)
	}

	err = service.Start()
	service.Close()
	return err
}

// tunnelServiceBaseName is the service name of the tunnel called name:
// DrivetekConnectTunnel$<name>, at most 80 characters.
func tunnelServiceBaseName(name string) string {
	serviceName := config.AppID + "Tunnel$" + sanitizeServiceName(name)
	if len(serviceName) > 80 {
		serviceName = serviceName[:80]
	}
	return serviceName
}

// freshTunnelServiceSeparator joins a tunnel's service name and the random
// part of a fresh one. sanitizeServiceName never leaves it in a name.
const freshTunnelServiceSeparator = "~"

// freshTunnelServiceName returns base followed by a random suffix.
func freshTunnelServiceName(base string) (string, error) {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base + freshTunnelServiceSeparator + hex.EncodeToString(b[:]), nil
}

// serviceNameTaken reports whether CreateService failed because the name
// (or display name) is in use, by a service that may be marked for deletion.
func serviceNameTaken(err error) bool {
	return errors.Is(err, windows.ERROR_SERVICE_EXISTS) || errors.Is(err, windows.ERROR_DUPLICATE_SERVICE_NAME) ||
		errors.Is(err, windows.ERROR_SERVICE_MARKED_FOR_DELETE)
}

// tunnelServiceNames returns the names of the services of the tunnel called
// name that exist: tunnelServiceBaseName's first, then any fresh ones.
func tunnelServiceNames(m *mgr.Mgr, name string) ([]string, error) {
	all, err := m.ListServices()
	if err != nil {
		return nil, err
	}
	return matchTunnelServiceNames(all, tunnelServiceBaseName(name)), nil
}

// matchTunnelServiceNames returns the names in all that are base or a fresh
// name made from it (freshTunnelServiceName), base first. Service names
// are case-insensitive.
func matchTunnelServiceNames(all []string, base string) []string {
	var names, fresh []string
	for _, serviceName := range all {
		if strings.EqualFold(serviceName, base) {
			names = append(names, serviceName)
			continue
		}
		if len(serviceName) <= len(base)+len(freshTunnelServiceSeparator) || !strings.EqualFold(serviceName[:len(base)], base) {
			continue
		}
		suffix, ok := strings.CutPrefix(serviceName[len(base):], freshTunnelServiceSeparator)
		if _, err := hex.DecodeString(suffix); ok && err == nil && suffix != "" {
			fresh = append(fresh, serviceName)
		}
	}
	return append(names, fresh...)
}

// serviceMarkedForDelete reports whether service has been deleted but is
// held open. Changing nothing in its config fails then.
func serviceMarkedForDelete(service *mgr.Service) bool {
	err := windows.ChangeServiceConfig(service.Handle, windows.SERVICE_NO_CHANGE, windows.SERVICE_NO_CHANGE,
		windows.SERVICE_NO_CHANGE, nil, nil, nil, nil, nil, nil, nil)
	return errors.Is(err, windows.ERROR_SERVICE_MARKED_FOR_DELETE)
}

// openTunnelService opens the service of the tunnel called name that isn't
// marked for deletion: the one under its own name or a fresh one.
func openTunnelService(m *mgr.Mgr, name string) (*mgr.Service, string, error) {
	base := tunnelServiceBaseName(name)
	service, err := m.OpenService(base)
	if err == nil {
		if !serviceMarkedForDelete(service) {
			return service, base, nil
		}
		service.Close()
	}
	names, listErr := tunnelServiceNames(m, name)
	if listErr != nil {
		return nil, "", listErr
	}
	for _, serviceName := range names {
		if strings.EqualFold(serviceName, base) {
			continue
		}
		s, err := m.OpenService(serviceName)
		if err != nil {
			continue
		}
		if !serviceMarkedForDelete(s) {
			return s, serviceName, nil
		}
		s.Close()
	}
	return nil, "", windows.ERROR_SERVICE_DOES_NOT_EXIST
}

// removeTunnelService restricts, stops and deletes the tunnel service
// serviceName. wasMarked reports that it was marked for deletion already.
func removeTunnelService(m *mgr.Mgr, serviceName string) (wasMarked bool, err error) {
	service, err := m.OpenService(serviceName)
	if err != nil {
		if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
			return false, nil
		}
		if errors.Is(err, windows.ERROR_SERVICE_MARKED_FOR_DELETE) {
			return true, nil
		}
		return false, err
	}
	defer service.Close()
	// A service from before tunnel services were restricted, or one someone
	// else created under this name, gets the restricted permissions first,
	// so no new handle can be opened on it.
	if err := restrictService(service); err != nil {
		logger.Warn("Tunnel service %s: restricting its permissions failed: %v", serviceName, err)
	}
	wasMarked = serviceMarkedForDelete(service)
	status, err := service.Query()
	if err != nil && !errors.Is(err, windows.ERROR_SERVICE_MARKED_FOR_DELETE) {
		return wasMarked, err
	}
	if err == nil && status.State != svc.Stopped {
		if stopErr := stopTunnelService(service, serviceName); stopErr != nil {
			return wasMarked, stopErr
		}
	}
	if err := service.Delete(); err != nil && !errors.Is(err, windows.ERROR_SERVICE_MARKED_FOR_DELETE) {
		return wasMarked, err
	}
	return wasMarked, nil
}

// tunnelRunning reports whether the tunnel service called name is running.
func tunnelRunning(name string) bool {
	m, err := serviceManager()
	if err != nil {
		return false
	}
	service, _, err := openTunnelService(m, name)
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

	// The service under the tunnel's own name and any fresh one
	// (InstallTunnel).
	names, err := tunnelServiceNames(m, name)
	if err != nil {
		return err
	}
	if len(names) == 0 {
		return nil // Already uninstalled
	}
	var errs []error
	for _, serviceName := range names {
		service, err := m.OpenService(serviceName)
		if err != nil {
			if !errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) && !errors.Is(err, windows.ERROR_SERVICE_MARKED_FOR_DELETE) {
				errs = append(errs, err)
			}
			continue
		}
		if err := restrictService(service); err != nil {
			logger.Warn("Tunnel service %s: restricting its permissions failed: %v", serviceName, err)
		}
		wasMarked := serviceMarkedForDelete(service)
		// Wait for the service to actually stop, so the tunnel only reads as
		// stopped once another one can be started.
		if stopErr := stopTunnelService(service, serviceName); stopErr != nil {
			logger.Error("Failed to stop tunnel service %s: %v", serviceName, stopErr)
		}
		// A tunnel that had to be terminated could not remove its DNS override.
		removeStaleDNSOverride()
		err = service.Delete()
		service.Close()
		if err != nil && !errors.Is(err, windows.ERROR_SERVICE_MARKED_FOR_DELETE) {
			errs = append(errs, err)
			continue
		}
		if wasMarked {
			continue // held open since an earlier removal; no use waiting
		}
		if err := waitForServiceDeleted(m, serviceName, serviceDeleteTimeout); err != nil {
			logger.Warn("%v", err)
		}
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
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

	// serviceSDDL gives SYSTEM and Administrators full control of a
	// tunnel service and nobody else any access, not even to read its
	// status, so no one else can hold a handle that keeps it from being
	// deleted.
	// Full control must include DC (SERVICE_CHANGE_CONFIG): mgr.OpenService
	// asks for SERVICE_ALL_ACCESS, so without it the manager itself could no
	// longer open, stop or delete the tunnel service. The manager service
	// gets the same (RestrictManagerService).
	serviceSDDL = "D:P(A;;CCDCLCSWRPWPDTLOCRSDRCWDWO;;;SY)(A;;CCDCLCSWRPWPDTLOCRSDRCWDWO;;;BA)"
)

// restrictService gives service the DACL serviceSDDL.
func restrictService(service *mgr.Service) error {
	sd, err := windows.SecurityDescriptorFromString(serviceSDDL)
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
