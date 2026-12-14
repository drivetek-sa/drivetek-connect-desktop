package managers

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"os"
	"time"

	"github.com/Microsoft/go-winio"
	"github.com/fosrl/newt/logger"
	"github.com/t1nk333r/drivetek-connect-desktop/tunnel"
	"golang.org/x/sys/windows"
)

// The manager's pipes are under ProtectedPrefix\Administrators: only SYSTEM
// and administrators can create a pipe there, so a user can't create one of
// these names before the service does and answer the UI's requests.
const (
	uiLaunchPipePath = `\\.\pipe\ProtectedPrefix\Administrators\DrivetekConnect\manager-ui-launch`
	uiActionPipePath = `\\.\pipe\ProtectedPrefix\Administrators\DrivetekConnect\manager-ui-action`

	// managerPipeSDDL is the manager pipes' DACL: SYSTEM and Administrators
	// full control; Everyone 0x12019b, which is FILE_GENERIC_READ plus
	// FILE_WRITE_DATA, FILE_WRITE_EA and FILE_WRITE_ATTRIBUTES. Not GW: for a
	// pipe that includes FILE_APPEND_DATA, which is the right to create
	// another instance of it, so a user could add an instance of their own
	// and answer the next client. Nor WRITE_DAC or WRITE_OWNER.
	managerPipeSDDL = "D:P(A;;GA;;;SY)(A;;GA;;;BA)(A;;0x12019b;;;WD)"

	// managerPipeClientAccess is the access clients dial the manager pipes
	// with: GENERIC_READ|FILE_WRITE_DATA (0x80000002), inside what
	// managerPipeSDDL gives Everyone. The default GENERIC_READ|GENERIC_WRITE
	// asks for FILE_APPEND_DATA, which that DACL no longer grants. The CLI
	// fork dials manager-cli-secrets with the same mask.
	managerPipeClientAccess = windows.GENERIC_READ | windows.FILE_WRITE_DATA

	managerPipeDialTimeout = 2 * time.Second
)

// dialManagerPipe connects to one of the manager's pipes with
// managerPipeClientAccess and makes sure the manager service (SYSTEM)
// serves it.
func dialManagerPipe(path string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), managerPipeDialTimeout)
	defer cancel()
	conn, err := winio.DialPipeAccess(ctx, path, managerPipeClientAccess)
	if err != nil {
		return nil, err
	}
	if err := tunnel.CheckPipeServedBySystem(conn, path); err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

// currentSessionID returns the Windows session of this process, or 0 if unknown.
func currentSessionID() uint32 {
	pid := uint32(os.Getpid())
	var sessionID uint32
	if err := windows.ProcessIdToSessionId(pid, &sessionID); err != nil {
		logger.Error("UI launch: ProcessIdToSessionId(%d) failed: %v", pid, err)
		sessionID = windows.WTSGetActiveConsoleSessionId()
		logger.Debug("UI launch: falling back to WTSGetActiveConsoleSessionId() which returned session %d", sessionID)
	} else {
		logger.Debug("UI launch: ProcessIdToSessionId(%d) returned session %d", pid, sessionID)
	}
	return sessionID
}

// RequestUIAction asks the manager service to have the UI in this session
// perform action. Returns false if the manager could not be reached or no UI
// is running in this session.
func RequestUIAction(action UIAction) bool {
	sessionID := currentSessionID()
	if sessionID == 0 {
		return false
	}
	conn, err := dialManagerPipe(uiActionPipePath)
	if err != nil {
		logger.Error("Failed to connect to manager service UI action pipe: %v", err)
		return false
	}
	defer conn.Close()
	if err := binary.Write(conn, binary.LittleEndian, [2]uint32{sessionID, uint32(action)}); err != nil {
		logger.Error("Failed to send UI action to manager service: %v", err)
		return false
	}
	// Response: 0 = delivered, 1 = no UI running in the session
	var response uint32
	if err := binary.Read(conn, binary.LittleEndian, &response); err != nil {
		logger.Error("Failed to read UI action response from manager service: %v", err)
		return false
	}
	return response == 0
}

// RequestUILaunch connects to the manager service via named pipe and requests
// a UI launch for the current session. Returns true if the UI was successfully
// launched (or already running), false otherwise.
func RequestUILaunch() bool {
	sessionID := currentSessionID()
	if sessionID == 0 {
		logger.Error("Failed to get current session ID (got 0)")
		return false
	}

	// Connect to named pipe
	logger.Debug("UI launch: connecting to named pipe %s", uiLaunchPipePath)
	conn, err := dialManagerPipe(uiLaunchPipePath)
	if err != nil {
		logger.Error("Failed to connect to manager service named pipe: %v", err)
		return false
	}
	defer conn.Close()
	logger.Debug("UI launch: connected to pipe, sending session ID %d", sessionID)

	// Send session ID
	err = binary.Write(conn, binary.LittleEndian, sessionID)
	if err != nil {
		logger.Error("Failed to send session ID to manager service: %v", err)
		return false
	}

	// Read response: 0 = success, 1 = already running, 2 = session not found
	var response uint32
	err = binary.Read(conn, binary.LittleEndian, &response)
	if err != nil {
		if err == io.EOF {
			logger.Error("Manager service closed connection unexpectedly")
		} else {
			logger.Error("Failed to read response from manager service: %v", err)
		}
		return false
	}
	logger.Debug("UI launch: manager response for session %d: %d (0=launching, 1=already running, 2=session not found)", sessionID, response)

	switch response {
	case 0:
		logger.Info("UI launch requested successfully for session %d", sessionID)
		return true
	case 1:
		logger.Info("UI already running for session %d", sessionID)
		RequestUIAction(UIActionShow)
		return true
	case 2:
		logger.Error("Session %d not found or not active", sessionID)
		return false
	default:
		logger.Error("Unexpected response from manager service: %d", response)
		return false
	}
}

// RequestUILaunchWithRetry calls RequestUILaunch repeatedly with exponential backoff until
// it succeeds or the timeout is reached. Backoff: 200ms, 400ms, 800ms, 1600ms, cap at 2s.
func RequestUILaunchWithRetry(timeout time.Duration) bool {
	logger.Debug("UI launch: starting retry loop (timeout %v)", timeout)
	deadline := time.Now().Add(timeout)
	attempt := 0
	for time.Now().Before(deadline) {
		if attempt > 0 {
			logger.Debug("UI launch: retry attempt %d", attempt)
		}
		if RequestUILaunch() {
			return true
		}
		// Exponential backoff: 200*2^attempt ms, cap 2000ms
		backoff := 200 * (1 << attempt)
		if backoff > 2000 {
			backoff = 2000
		}
		sleep := time.Duration(backoff) * time.Millisecond
		if time.Now().Add(sleep).After(deadline) {
			break
		}
		time.Sleep(sleep)
		attempt++
	}
	logger.Debug("UI launch: retry loop gave up after %d attempts (timeout reached)", attempt)
	return false
}
