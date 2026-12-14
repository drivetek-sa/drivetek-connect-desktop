package managers

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/Microsoft/go-winio"
	"github.com/fosrl/newt/logger"
	"github.com/fosrl/olm/blockpage"
	"github.com/t1nk333r/drivetek-connect-desktop/config"
	"github.com/t1nk333r/drivetek-connect-desktop/tunnel"
	"github.com/t1nk333r/drivetek-connect-desktop/updater"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
)

type managerService struct{}

func (service *managerService) Execute(args []string, r <-chan svc.ChangeRequest, changes chan<- svc.Status) (svcSpecificEC bool, exitCode uint32) {
	changes <- svc.Status{State: svc.StartPending}

	var err error

	defer func() {
		if err != nil {
			logger.Error("Manager service error: %v", err)
		}
		changes <- svc.Status{State: svc.StopPending}
	}()

	logger.Info("Drivetek Connect Manager service starting")

	// An MSI-installed service starts with Windows' default permissions,
	// which let any user open it (see RestrictManagerService).
	if err := RestrictManagerService(); err != nil {
		logger.Error("Restricting the manager service's permissions failed: %v", err)
	}

	// A tunnel that crashed before a reboot leaves an NRPT rule that breaks
	// all DNS until it is removed.
	removeStaleDNSOverride()
	stopDNSWatch := make(chan struct{})
	defer close(stopDNSWatch)
	go watchDNSOverride(stopDNSWatch)

	// WTSQueryUserToken requires SeTcbPrivilege (act as part of OS); enable it for this process.
	// Without it, WTSQueryUserToken returns error 1314 on some systems even when running as LocalSystem.
	if err := enableSeTcbPrivilege(); err != nil {
		logger.Error("Failed to enable SeTcbPrivilege (WTSQueryUserToken may fail): %v", err)
	}

	path, err := os.Executable()
	if err != nil {
		logger.Error("Failed to determine executable path: %v", err)
		return false, 1
	}

	procs := make(map[uint32]*uiProcess)
	aliveSessions := make(map[uint32]bool)
	procsLock := sync.Mutex{}
	stoppingManager := false
	// launchAfterFailedInstall launches the UIs held back by a background update install that failed.
	var launchAfterFailedInstall func(sessions []uint32)
	// operatorGroupSid, _ := windows.CreateWellKnownSid(windows.WinBuiltinNetworkConfigurationOperatorsSid) // TODO: Use when LimitedOperatorUI is implemented

	startProcess := func(session uint32) {
		defer func() {
			runtime.UnlockOSThread()
			procsLock.Lock()
			delete(aliveSessions, session)
			procsLock.Unlock()
		}()

		logger.Debug("UI launch (service): startProcess called for session %d", session)
		var userToken windows.Token
		err := windows.WTSQueryUserToken(session, &userToken)
		if err != nil {
			logger.Error("UI launch (service): startProcess WTSQueryUserToken(session %d) failed: %v", session, err)
			var errno syscall.Errno
			if errors.As(err, &errno) {
				logger.Error("UI launch (service): Windows error code %d (1314=privilege not held, 1008=token does not exist)", uint32(errno))
			}
			return
		}
		logger.Debug("UI launch (service): startProcess WTSQueryUserToken(session %d) succeeded", session)
		// Check if token is elevated
		isAdmin := userToken.IsElevated()
		// Also check if it can be elevated via UAC
		if !isAdmin {
			// Try to get linked token (UAC elevation token)
			// This works for users in Administrators group
			linkedToken, err := userToken.GetLinkedToken()
			if err == nil {
				isAdmin = linkedToken.IsElevated()
				linkedToken.Close()
			}

			// If still not elevated, check if user is in Administrators group
			// (can be elevated via UAC, even if not currently elevated)
			if !isAdmin {
				adminGroupSid, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
				if err == nil {
					isAdminMember, err := userToken.IsMember(adminGroupSid)
					isAdmin = isAdminMember && err == nil
				}
			}
		}
		// TODO: Implement LimitedOperatorUI support when config management is added
		// isOperator := false
		// if !isAdmin && conf.AdminBool("LimitedOperatorUI") && operatorGroupSid != nil {
		// 	linkedToken, err := userToken.GetLinkedToken()
		// 	var impersonationToken windows.Token
		// 	if err == nil {
		// 		err = windows.DuplicateTokenEx(linkedToken, windows.TOKEN_QUERY, nil, windows.SecurityImpersonation, windows.TokenImpersonation, &impersonationToken)
		// 		linkedToken.Close()
		// 	} else {
		// 		err = windows.DuplicateTokenEx(userToken, windows.TOKEN_QUERY, nil, windows.SecurityImpersonation, windows.TokenImpersonation, &impersonationToken)
		// 	}
		// 	if err == nil {
		// 		isOperator, err = impersonationToken.IsMember(operatorGroupSid)
		// 		isOperator = isOperator && err == nil
		// 		impersonationToken.Close()
		// 	}
		// }
		// Allow all logged-in users to run the UI
		// The manager service is already running (installed/started with elevation),
		// so it can handle privileged operations. The UI runs in user context.
		// Standard users who can elevate via UAC (enter admin password) should be able to use the app.
		// if !isAdmin && !isOperator {
		// 	userToken.Close()
		// 	return
		// }
		user, err := userToken.GetTokenUser()
		if err != nil {
			logger.Error("Unable to lookup user from token: %v", err)
			userToken.Close()
			return
		}
		username, domain, accType, err := user.User.Sid.LookupAccount("")
		if err != nil {
			logger.Error("Unable to lookup username from sid: %v", err)
			userToken.Close()
			return
		}
		if accType != windows.SidTypeUser {
			userToken.Close()
			return
		}
		userProfileDirectory, _ := userToken.GetUserProfileDirectory()
		var elevatedToken, runToken windows.Token
		if isAdmin {
			if userToken.IsElevated() {
				elevatedToken = userToken
				runToken = elevatedToken
			} else {
				// Try to get linked token (UAC elevation token)
				linkedToken, err := userToken.GetLinkedToken()
				if err == nil && linkedToken.IsElevated() {
					// The service keeps the elevated token to authorize the
					// UI's admin actions over IPC, but the UI itself runs
					// with the user's filtered token. Run elevated, it would
					// take its environment and WebView2 settings from places
					// the unelevated user controls (HKCU\Environment, the
					// WebView2 profile), so any program in the session could
					// get code running at high integrity without a UAC prompt.
					elevatedToken = linkedToken
					runToken = userToken
					defer elevatedToken.Close()
				} else {
					if linkedToken != 0 {
						linkedToken.Close()
					}
					// User is in Administrators group but not currently elevated
					// Allow UI to start with non-elevated token, use zero token for IPC
					// (IPC server can handle zero token for operations that don't require elevation)
					elevatedToken = 0
					runToken = userToken
				}
			}
		} else {
			runToken = userToken
		}
		defer runToken.Close()
		userToken = 0

		// Keep the UI process running while Always-On is enabled for this user.
		// A normal exit stays down so the user can start the app again themselves.
		clientWindowsSID := user.User.Sid.String()
		for {
			procsLock.Lock()
			alive := aliveSessions[session]
			procsLock.Unlock()
			if !alive {
				setUserAlwaysOn(clientWindowsSID, false, keepAliveSourceSignOut)
				return
			}
			if stoppingManager {
				return
			}

			ourReader, theirWriter, err := os.Pipe()
			if err != nil {
				logger.Error("Unable to create pipe: %v", err)
				return
			}
			theirReader, ourWriter, err := os.Pipe()
			if err != nil {
				logger.Error("Unable to create pipe: %v", err)
				return
			}
			theirEvents, ourEvents, err := os.Pipe()
			if err != nil {
				logger.Error("Unable to create pipe: %v", err)
				return
			}
			IPCServerListen(ourReader, ourWriter, ourEvents, elevatedToken, clientWindowsSID, session)

			logger.Info("Starting UI process for user '%s@%s' for session %d", username, domain, session)
			procsLock.Lock()
			var proc *uiProcess
			if alive := aliveSessions[session]; alive {
				proc, err = launchUIProcess(path, []string{
					path,
					"/ui",
					strconv.FormatUint(uint64(theirReader.Fd()), 10),
					strconv.FormatUint(uint64(theirWriter.Fd()), 10),
					strconv.FormatUint(uint64(theirEvents.Fd()), 10),
				}, userProfileDirectory, []windows.Handle{
					windows.Handle(theirReader.Fd()),
					windows.Handle(theirWriter.Fd()),
					windows.Handle(theirEvents.Fd()),
				}, runToken)
			} else {
				err = errors.New("Session has logged out")
			}
			procsLock.Unlock()
			theirReader.Close()
			theirWriter.Close()
			theirEvents.Close()
			if err != nil {
				ourReader.Close()
				ourWriter.Close()
				ourEvents.Close()
				logger.Error("Unable to start manager UI process for user '%s@%s' for session %d: %v", username, domain, session, err)
				procsLock.Lock()
				stillAlive := aliveSessions[session]
				procsLock.Unlock()
				if stoppingManager || !stillAlive || !userAlwaysOn(clientWindowsSID) {
					return
				}
				time.Sleep(time.Second)
				continue
			}

			procsLock.Lock()
			procs[session] = proc
			procsLock.Unlock()

			if exitCode, waitErr := proc.Wait(); waitErr == nil {
				logger.Info("Exited UI process for user '%s@%s' for session %d with status %x", username, domain, session, exitCode)
			} else {
				logger.Error("Unable to wait for UI process for user '%s@%s' for session %d: %v", username, domain, session, waitErr)
			}

			procsLock.Lock()
			delete(procs, session)
			stillAlive := aliveSessions[session]
			procsLock.Unlock()
			ourReader.Close()
			ourWriter.Close()
			ourEvents.Close()

			if stoppingManager || !stillAlive || !userAlwaysOn(clientWindowsSID) {
				if !stillAlive {
					setUserAlwaysOn(clientWindowsSID, false, keepAliveSourceSignOut)
				}
				// The user quit Drivetek Connect (not a logoff or manager stop): install a
				// silently downloaded update once no other session's UI is running.
				if !stoppingManager && stillAlive {
					procsLock.Lock()
					uiRunning := len(procs) > 0
					procsLock.Unlock()
					if !uiRunning {
						installStagedUpdate(session, false, launchAfterFailedInstall)
					}
				}
				return
			}
			procsLock.Lock()
			uiRunning := len(procs) > 0
			procsLock.Unlock()
			if !uiRunning && installStagedUpdate(session, true, launchAfterFailedInstall) {
				return
			}
			logger.Info("Always-On: restarting UI process for user '%s@%s' for session %d", username, domain, session)
			time.Sleep(time.Second)
		}
	}
	procsGroup := sync.WaitGroup{}
	// goStartProcess launches the UI in session; the caller holds procsLock. With
	// automatic downloads on, a staged update is installed first unless another
	// session's UI is running, and the upgraded manager launches the UI instead.
	goStartProcess := func(session uint32) {
		if len(procs) == 0 && installStagedUpdate(session, true, launchAfterFailedInstall) {
			return
		}
		procsGroup.Add(1)
		go func() {
			startProcess(session)
			procsGroup.Done()
		}()
	}
	launchAfterFailedInstall = func(sessions []uint32) {
		procsLock.Lock()
		defer procsLock.Unlock()
		for _, session := range sessions {
			if _, ok := procs[session]; !ok && !stoppingManager {
				aliveSessions[session] = true
				goStartProcess(session)
			}
		}
	}

	loadStagedUpdate()
	go checkForUpdates()
	// A tunnel an earlier version started has no owner, so no UI could
	// reach or stop it; one with an owner is judged by it, so the owner's
	// sign-out stops it.
	stopUnownedTunnels()
	adoptRunningTunnel()
	removeOldBlockPageCA()

	// TODO: Add driver cleanup when driver package is implemented
	// go driver.UninstallLegacyWintun()

	// UI starts when the user runs the exe, after an update, or at session logon
	// when that user has open-at-login or connect-at-start enabled. Launches at
	// logon wait for the user's shell so the tray icon can be added.
	onSessionLogon := func(sessionID uint32) {
		procsLock.Lock()
		alreadyAlive := aliveSessions[sessionID]
		if !alreadyAlive {
			aliveSessions[sessionID] = true
		}
		procsLock.Unlock()
		if alreadyAlive {
			return
		}
		go func() {
			if !launchUIAtLoginForSession(sessionID) {
				return
			}
			waitForSessionExplorer(sessionID, 60*time.Second)
			procsLock.Lock()
			if !stoppingManager {
				if _, ok := procs[sessionID]; !ok && aliveSessions[sessionID] {
					goStartProcess(sessionID)
				}
			}
			procsLock.Unlock()
		}()
	}

	// Listen for UI launch requests from standard users (named pipe).
	requestUILaunchChan := make(chan uint32)
	var pipeListener net.Listener
	var cliSecretsPipeListener net.Listener
	// Everyone may connect (read and write), but only SYSTEM and
	// Administrators may change the pipe's permissions or owner or create
	// another instance of it (managerPipeSDDL). The names are under
	// ProtectedPrefix\Administrators, where only SYSTEM and administrators
	// can create pipes, so no user can take a name first.
	pipeConfig := &winio.PipeConfig{
		SecurityDescriptor: managerPipeSDDL,
	}
	listener, listenErr := winio.ListenPipe(uiLaunchPipePath, pipeConfig)
	if listenErr != nil {
		logger.Error("Failed to create UI launch pipe listener: %v", listenErr)
	} else {
		pipeListener = listener
		go runUILaunchPipeListener(listener, requestUILaunchChan, procs, aliveSessions, &procsLock)
	}

	var uiActionPipeListener net.Listener
	if l, err := winio.ListenPipe(uiActionPipePath, pipeConfig); err != nil {
		logger.Error("Failed to create UI action pipe listener: %v", err)
	} else {
		uiActionPipeListener = l
		go runUIActionPipeListener(l, procs, &procsLock)
	}

	cliSecretsListener, cliSecretsErr := winio.ListenPipe(cliSecretsPipePath, pipeConfig)
	if cliSecretsErr != nil {
		logger.Error("Failed to create CLI secrets pipe listener: %v", cliSecretsErr)
	} else {
		cliSecretsPipeListener = cliSecretsListener
		go runCLISecretsPipeListener(cliSecretsListener)
	}

	changes <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptSessionChange}

	// After an update, launch the UI in the sessions it was closed or held back in
	// (the active console session when none were recorded).
	restartUIAfterUpdate := func() {
		sessions, requested := updater.TakeUIRelaunchAfterUpdate()
		if !requested {
			return
		}
		if len(sessions) == 0 {
			sessionID := windows.WTSGetActiveConsoleSessionId()
			if sessionID == 0 || sessionID == 0xFFFFFFFF {
				logger.Info("Restart-ui flag present but no active console session")
				return
			}
			sessions = []uint32{sessionID}
		}
		for _, sessionID := range sessions {
			procsLock.Lock()
			aliveSessions[sessionID] = true
			procsLock.Unlock()
			requestUILaunchChan <- sessionID
			logger.Info("Launched UI for session %d after update", sessionID)
		}
	}
	launchAtStart := func() {
		restartUIAfterUpdate()
		for _, sessionID := range signedInSessions() {
			logger.Info("Session %d was signed in before the manager started", sessionID)
			onSessionLogon(sessionID)
		}
	}
	go func() {
		// With automatic downloads on, an update staged before the manager last stopped
		// is installed before any UI starts.
		if installStagedUpdate(0, false, func(sessions []uint32) {
			launchAtStart()
			launchAfterFailedInstall(sessions)
		}) {
			return
		}
		launchAtStart()
	}()

	uninstall := false
loop:
	for {
		select {
		case sessionID := <-requestUILaunchChan:
			procsLock.Lock()
			if _, ok := procs[sessionID]; !ok && aliveSessions[sessionID] {
				goStartProcess(sessionID)
			}
			procsLock.Unlock()
		case <-quitManagersChan:
			uninstall = true
			// Set stoppingManager immediately to prevent startProcess goroutines
			// from restarting UI processes after they exit
			procsLock.Lock()
			stoppingManager = true
			procsLock.Unlock()
			break loop
		case c := <-r:
			switch c.Cmd {
			case svc.Stop:
				break loop
			case svc.Interrogate:
				changes <- c.CurrentStatus
			case svc.SessionChange:
				sessionNotification := (*windows.WTSSESSION_NOTIFICATION)(unsafe.Pointer(c.EventData))
				if uintptr(sessionNotification.Size) != unsafe.Sizeof(*sessionNotification) {
					logger.Error("Unexpected size of WTSSESSION_NOTIFICATION: %d", sessionNotification.Size)
					continue
				}
				switch c.EventType {
				case windows.WTS_SESSION_LOGOFF:
					procsLock.Lock()
					delete(aliveSessions, sessionNotification.SessionID)
					if proc, ok := procs[sessionNotification.SessionID]; ok {
						proc.Kill()
					}
					procsLock.Unlock()
					go func(session uint32) {
						stopSessionTunnels(session)
						// Also a tunnel the manager has no session for (one
						// started before it restarted) whose owner signed out.
						stopTunnelOfSignedOutOwner(session)
					}(sessionNotification.SessionID)
				case windows.WTS_SESSION_LOGON:
					onSessionLogon(sessionNotification.SessionID)
				default:
					// Ignore other session change events
					continue
				}

			default:
				logger.Error("Unexpected service control request #%d", c)
			}
		}
	}

	changes <- svc.Status{State: svc.StopPending}
	procsLock.Lock()
	stoppingManager = true
	IPCServerNotifyManagerStopping()
	for _, proc := range procs {
		proc.Kill()
	}
	procsLock.Unlock()
	if pipeListener != nil {
		_ = pipeListener.Close()
	}
	if uiActionPipeListener != nil {
		_ = uiActionPipeListener.Close()
	}
	if cliSecretsPipeListener != nil {
		_ = cliSecretsPipeListener.Close()
	}
	procsGroup.Wait()
	if uninstall {
		err = UninstallManager()
		if err != nil {
			logger.Error("Unable to uninstall manager when quitting: %v", err)
		}
	}
	return false, 0
}

// stopUnownedTunnels stops and removes every running tunnel service whose
// config names no owner. Only versions before tunnels had owners start one
// like that, and such a tunnel survives an upgrade: no UI can reach its API
// pipe or stop it (it shows Disconnected), while its routes and DNS stay.
func stopUnownedTunnels() {
	m, err := serviceManager()
	if err != nil {
		logger.Error("Checking for tunnels without an owner: %v", err)
		return
	}
	names, err := m.ListServices()
	if err != nil {
		logger.Error("Checking for tunnels without an owner: %v", err)
		return
	}
	prefix := config.AppID + "Tunnel$"
	for _, name := range names {
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		service, err := m.OpenService(name)
		if err != nil {
			continue
		}
		status, err := service.Query()
		if err != nil || status.State == svc.Stopped {
			service.Close()
			continue
		}
		configPath := ""
		if cfg, err := service.Config(); err == nil {
			configPath = tunnelServiceConfigPath(cfg.BinaryPathName)
		}
		service.Close()
		if configPath != "" && tunnelOwnerIn(configPath) != "" {
			continue
		}
		logger.Warn("Tunnel service %s is running with a config that names no owner (%q), from an earlier version; stopping it", name, configPath)
		if _, err := removeTunnelService(m, name); err != nil {
			logger.Error("Stopping tunnel service %s: %v", name, err)
			continue
		}
		removeStaleDNSOverride()
		// Its config, when it is in the folder the manager writes them to.
		if configPath != "" && strings.EqualFold(filepath.Dir(configPath), config.TunnelConfigDir()) {
			os.Remove(configPath)
		}
	}
}

// tunnelServiceConfigPath returns the config path in a tunnel service's
// command line (InstallTunnel: <exe> /tunnelservice <config>), or "".
func tunnelServiceConfigPath(commandLine string) string {
	args, err := windows.DecomposeCommandLine(commandLine)
	if err != nil {
		return ""
	}
	for i, arg := range args {
		if strings.EqualFold(arg, "/tunnelservice") && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

// oldBlockPageCAMarker, in the block page folder, records that
// removeOldBlockPageCA has run.
const oldBlockPageCAMarker = "old-ca-removed"

// removeOldBlockPageCA takes the block page CA of versions before 1.7 out of
// the trusted roots, once. They kept its key in %ProgramData%\olm\blockpage,
// a tree any user could create entries in, so it may not be secret.
//
// blockpage.Uninstall removes every block page CA olm made from the trusted
// roots (it finds them by subject), the current one in the data folder's
// blockpage\ca too, and deletes the key in the old folder unless SYSTEM or
// Administrators don't own it. The current CA's files stay, and the next
// tunnel to start finds it untrusted and adds it again. Only installing a CA
// removes the others (keeping itself), and that never happens while the
// current CA is trusted, so the old one would otherwise stay trusted. To
// leave a connected tunnel's block page alone, it waits for a manager start
// with no tunnel running.
func removeOldBlockPageCA() {
	dir := tunnel.BlockPageDir()
	old := blockpage.DefaultDir()
	if dir == "" || old == "" {
		return
	}
	marker := filepath.Join(filepath.Dir(dir), oldBlockPageCAMarker)
	if _, err := os.Lstat(marker); err == nil {
		return
	}
	if active, err := anyTunnelServiceActive(); err != nil || active {
		logger.Info("Removing the old block page CA waits for a start with no tunnel running")
		return
	}
	if err := blockpage.Uninstall(old); err != nil {
		logger.Warn("Removing the old block page CA in %s: %v", old, err)
		// Its files may be what failed; the trusted roots are what matter.
		if err := blockpage.Uninstall(""); err != nil {
			logger.Error("Removing the old block page CA from the trusted roots: %v", err)
			return
		}
	}
	logger.Info("Removed the old block page CA (%s) from the trusted roots", old)
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		logger.Error("Recording that the old block page CA is removed: %v", err)
	}
}

// runUILaunchPipeListener accepts connections on the named pipe and handles UI launch requests.
func runUILaunchPipeListener(listener net.Listener, requestCh chan<- uint32, procs map[uint32]*uiProcess, aliveSessions map[uint32]bool, procsLock *sync.Mutex) {
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		go handleUILaunchConn(conn, requestCh, procs, aliveSessions, procsLock)
	}
}

// runUIActionPipeListener forwards UI action requests (e.g. from a toast click,
// which Windows delivers to a new non-elevated process) to the session's UI.
func runUIActionPipeListener(listener net.Listener, procs map[uint32]*uiProcess, procsLock *sync.Mutex) {
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		acceptedAt := pipeAcceptTime()
		go func() {
			defer conn.Close()
			var req [2]uint32 // session ID, action
			if err := binary.Read(conn, binary.LittleEndian, &req); err != nil {
				logger.Error("UI action pipe: failed to read request: %v", err)
				return
			}
			var response uint32 = 1
			// The pipe is open to everyone, so a request may only act on
			// the caller's own session's UI.
			if callerSession, err := pipeClientSessionID(conn); err != nil || callerSession != req[0] {
				logger.Warn("UI action pipe: refusing action %d for session %d from session %d (err %v)", req[1], req[0], callerSession, err)
				_ = binary.Write(conn, binary.LittleEndian, response)
				return
			}
			// A session can hold more than one user's processes (a program
			// run as another user, a service in it): the caller must also be
			// the session's signed-in user.
			if err := checkPipeClientIsSessionUser(conn, acceptedAt, req[0]); err != nil {
				logger.Warn("UI action pipe: refusing action %d for session %d: %v", req[1], req[0], err)
				_ = binary.Write(conn, binary.LittleEndian, response)
				return
			}
			procsLock.Lock()
			_, running := procs[req[0]]
			procsLock.Unlock()
			if running {
				logger.Info("UI action %d requested for session %d", req[1], req[0])
				IPCServerNotifyUIAction(req[0], UIAction(req[1]))
				response = 0
			}
			if err := binary.Write(conn, binary.LittleEndian, response); err != nil {
				logger.Error("UI action pipe: failed to write response: %v", err)
			}
		}()
	}
}

// checkPipeClientIsSessionUser returns an error unless the process on the
// other end of conn runs as the user signed in to session. acceptedAt is
// pipeAcceptTime, taken when conn was accepted.
func checkPipeClientIsSessionUser(conn net.Conn, acceptedAt windows.Filetime, session uint32) error {
	caller, err := pipeClientWindowsSID(conn, acceptedAt)
	if err != nil {
		return fmt.Errorf("identifying the caller: %w", err)
	}
	owner := userKeyForSession(session)
	if owner == "" {
		return fmt.Errorf("session %d's user can't be found", session)
	}
	if caller != owner {
		return fmt.Errorf("caller %s is not session %d's user %s", caller, session, owner)
	}
	return nil
}

// handleUILaunchConn reads a session ID from the client, validates it, and either responds with
// 0 (launching), 1 (already running), or 2 (session not found).
func handleUILaunchConn(conn net.Conn, requestCh chan<- uint32, procs map[uint32]*uiProcess, aliveSessions map[uint32]bool, procsLock *sync.Mutex) {
	defer conn.Close()

	var sessionID uint32
	if err := binary.Read(conn, binary.LittleEndian, &sessionID); err != nil {
		logger.Error("UI launch pipe: failed to read session ID: %v", err)
		return
	}
	// The pipe is open to everyone: a caller may only launch its own
	// session's UI.
	if callerSession, err := pipeClientSessionID(conn); err != nil || callerSession != sessionID {
		logger.Warn("UI launch pipe: refusing a launch for session %d from session %d (err %v)", sessionID, callerSession, err)
		_ = binary.Write(conn, binary.LittleEndian, uint32(2))
		return
	}
	logger.Debug("UI launch (service): request received for session %d", sessionID)

	var response uint32
	procsLock.Lock()
	if _, ok := procs[sessionID]; ok {
		response = 1 // already running
		procsLock.Unlock()
		logger.Debug("UI launch (service): session %d already has UI process, responding 1", sessionID)
	} else {
		// Validate session is active (e.g. user is logged in).
		logger.Debug("UI launch (service): calling WTSQueryUserToken(session %d)", sessionID)
		var token windows.Token
		if err := windows.WTSQueryUserToken(sessionID, &token); err != nil {
			logger.Error("UI launch pipe: WTSQueryUserToken(session %d) failed: %v", sessionID, err)
			var errno syscall.Errno
			if errors.As(err, &errno) {
				logger.Error("UI launch (service): Windows error code %d (1314=privilege not held, 1008=token does not exist)", uint32(errno))
			}
			response = 2 // session not found or not active
			procsLock.Unlock()
		} else {
			token.Close()
			aliveSessions[sessionID] = true
			procsLock.Unlock()
			logger.Debug("UI launch (service): WTSQueryUserToken(session %d) succeeded", sessionID)
			select {
			case requestCh <- sessionID:
				response = 0 // success
				logger.Debug("UI launch (service): responding 0 (launching UI for session %d)", sessionID)
			default:
				response = 2 // channel full or service shutting down
				logger.Debug("UI launch (service): request channel full or service shutting down, responding 2")
			}
		}
	}

	if err := binary.Write(conn, binary.LittleEndian, response); err != nil {
		logger.Error("UI launch pipe: failed to write response: %v", err)
	}
}

// enableSeTcbPrivilege enables SeTcbPrivilege (act as part of the operating system) on the
// current process token. WTSQueryUserToken requires this privilege; without it, it returns
// error 1314 (required privilege not held) on some systems even when the service runs as LocalSystem.
func enableSeTcbPrivilege() error {
	logger.Debug("UI launch (service): enabling SeTcbPrivilege on process token")
	var h windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_QUERY|windows.TOKEN_ADJUST_PRIVILEGES, &h); err != nil {
		return err
	}
	defer h.Close()
	var privileges windows.Tokenprivileges
	privileges.PrivilegeCount = 1
	privileges.Privileges[0].Attributes = windows.SE_PRIVILEGE_ENABLED
	if err := windows.LookupPrivilegeValue(nil, windows.StringToUTF16Ptr("SeTcbPrivilege"), &privileges.Privileges[0].Luid); err != nil {
		return err
	}
	err := windows.AdjustTokenPrivileges(h, false, &privileges, uint32(unsafe.Sizeof(privileges)), nil, nil)
	if err != nil {
		return err
	}
	logger.Debug("UI launch (service): SeTcbPrivilege enabled successfully")
	return nil
}

// signedInSessions returns the active sessions that have a user signed in.
func signedInSessions() []uint32 {
	var sessions *windows.WTS_SESSION_INFO
	var count uint32
	if err := windows.WTSEnumerateSessions(0, 0, 1, &sessions, &count); err != nil {
		logger.Error("WTSEnumerateSessions failed: %v", err)
		return nil
	}
	defer windows.WTSFreeMemory(uintptr(unsafe.Pointer(sessions)))

	var ids []uint32
	for _, session := range unsafe.Slice(sessions, count) {
		if session.SessionID == 0 || session.State != windows.WTSActive {
			continue
		}
		var token windows.Token
		if err := windows.WTSQueryUserToken(session.SessionID, &token); err != nil {
			continue
		}
		token.Close()
		ids = append(ids, session.SessionID)
	}
	return ids
}

// launchUIAtLoginForSession reports whether the user logged into sessionID
// should have the UI opened at sign-in. The manager runs as LocalSystem, so
// the setting is read from that user's own config (sessionUserConfig) rather
// than the process environment. If it can't be read, only the machine config
// counts.
func launchUIAtLoginForSession(sessionID uint32) bool {
	data, err := sessionUserConfig(sessionID)
	if err != nil {
		logger.Error("Open at login: %v", err)
	}
	enabled := config.LaunchUIAtLoginEnabledWithUserConfig(data)
	logger.Info("Open UI at login for session %d: %v", sessionID, enabled)
	return enabled
}

// sessionUserConfig reads the config file of the user logged into
// sessionID, or returns nil and no error when they have none.
//
// The user controls everything under their profile, so the file is opened
// while impersonating them: whatever a junction or link there leads to, the
// service gets only the user's own access, never SYSTEM's, and any network
// authentication is theirs, not the computer account's. The folder comes
// from the profile directory (localAppDataForToken), not the user's
// environment, and must be a plain local path (config.CheckLocalDrivePath).
func sessionUserConfig(sessionID uint32) ([]byte, error) {
	var token windows.Token
	if err := windows.WTSQueryUserToken(sessionID, &token); err != nil {
		return nil, fmt.Errorf("WTSQueryUserToken(session %d) failed: %w", sessionID, err)
	}
	defer token.Close()

	localAppData, err := localAppDataForToken(token)
	if err != nil {
		return nil, fmt.Errorf("session %d: %w", sessionID, err)
	}

	var data []byte
	err = asSessionUser(token, func() error {
		var err error
		data, err = config.ReadUserConfigIn(localAppData)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("session %d: reading the user's config: %w", sessionID, err)
	}
	return data, nil
}

// localAppDataForToken returns <profile>\AppData\Local for token's user. The
// profile directory comes from the machine's profile list, which only
// administrators can change; LOCALAPPDATA in the user's environment comes from
// their own registry hive, so they could point it anywhere, a UNC path
// included. The result must be a plain local path.
func localAppDataForToken(token windows.Token) (string, error) {
	profile, err := token.GetUserProfileDirectory()
	if err != nil {
		return "", fmt.Errorf("finding the user's profile folder: %w", err)
	}
	if err := config.CheckLocalDrivePath(profile); err != nil {
		return "", fmt.Errorf("user's profile folder: %w", err)
	}
	return filepath.Join(profile, "AppData", "Local"), nil
}

// asSessionUser runs fn on this goroutine's OS thread while impersonating
// token's user. If reverting fails, the thread stays locked, so Go ends it
// with the goroutine rather than run other code as that user.
func asSessionUser(token windows.Token, fn func() error) error {
	var imp windows.Token
	if err := windows.DuplicateTokenEx(token, windows.TOKEN_QUERY|windows.TOKEN_IMPERSONATE, nil,
		windows.SecurityImpersonation, windows.TokenImpersonation, &imp); err != nil {
		return fmt.Errorf("duplicating the user's token: %w", err)
	}
	defer imp.Close()

	runtime.LockOSThread()
	if err := windows.SetThreadToken(nil, imp); err != nil {
		runtime.UnlockOSThread()
		return fmt.Errorf("impersonating the user: %w", err)
	}
	defer func() {
		if err := windows.RevertToSelf(); err != nil {
			logger.Error("Could not stop impersonating a user, ending this thread: %v", err)
			return
		}
		runtime.UnlockOSThread()
	}()
	return fn()
}

// waitForSessionExplorer polls until explorer.exe is running in the session.
// Launching the tray before the shell is ready leaves a UI process with no icon.
func waitForSessionExplorer(sessionID uint32, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for {
		if sessionHasExplorer(sessionID) {
			logger.Debug("Auto-connect: explorer.exe is running in session %d", sessionID)
			return
		}
		if time.Now().After(deadline) {
			logger.Info("Auto-connect: explorer.exe not seen in session %d after %v, launching UI anyway", sessionID, timeout)
			return
		}
		time.Sleep(time.Second)
	}
}

func sessionHasExplorer(sessionID uint32) bool {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		logger.Error("Auto-connect: process snapshot failed: %v", err)
		return false
	}
	defer windows.CloseHandle(snapshot)

	processEntry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snapshot, &processEntry); err == nil; err = windows.Process32Next(snapshot, &processEntry) {
		if !strings.EqualFold(windows.UTF16ToString(processEntry.ExeFile[:]), "explorer.exe") {
			continue
		}
		var processSession uint32
		if err := windows.ProcessIdToSessionId(processEntry.ProcessID, &processSession); err != nil {
			continue
		}
		if processSession == sessionID {
			return true
		}
	}
	return false
}

func Run() error {
	return svc.Run(config.AppID+"Manager", &managerService{})
}

// userKeySessions returns the sessions, other than except, that the user
// whose SID is key is signed in to, connected or not. ok is false when the
// sessions can't be listed.
func userKeySessions(key string, except uint32) (sessions []uint32, ok bool) {
	var infos *windows.WTS_SESSION_INFO
	var count uint32
	if err := windows.WTSEnumerateSessions(0, 0, 1, &infos, &count); err != nil {
		logger.Error("WTSEnumerateSessions failed: %v", err)
		return nil, false
	}
	defer windows.WTSFreeMemory(uintptr(unsafe.Pointer(infos)))

	for _, info := range unsafe.Slice(infos, count) {
		if info.SessionID == 0 || info.SessionID == except {
			continue
		}
		var token windows.Token
		if err := windows.WTSQueryUserToken(info.SessionID, &token); err != nil {
			continue // no user signed in to it
		}
		user, err := token.GetTokenUser()
		if err == nil && user.User.Sid.String() == key {
			sessions = append(sessions, info.SessionID)
		}
		token.Close()
	}
	return sessions, true
}

// userKeyForSession returns the SID of the user signed in to session, or ""
// when there is none or it can't be read.
func userKeyForSession(session uint32) string {
	var token windows.Token
	if err := windows.WTSQueryUserToken(session, &token); err != nil {
		return ""
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	if err != nil {
		return ""
	}
	return user.User.Sid.String()
}

// holdUpdateToken returns a token for an update to run msiexec with: a
// duplicate of the UI's elevated token, closed by release once the update
// is done. The UI's own token is closed when its UI process exits, which may
// be while the update is still running.
func holdUpdateToken(token userToken) (held uintptr, release func(), err error) {
	if token == 0 {
		return 0, func() {}, nil
	}
	var dup windows.Token
	// Access 0 asks for the same access as the UI's token.
	if err := windows.DuplicateTokenEx(token, 0, nil, windows.SecurityImpersonation, windows.TokenPrimary, &dup); err != nil {
		return 0, func() {}, fmt.Errorf("duplicate the administrator's token: %w", err)
	}
	return uintptr(dup), func() { dup.Close() }, nil
}
