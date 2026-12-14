package managers

import (
	"errors"
	"net"
	"syscall"
	"unsafe"

	"github.com/fosrl/newt/logger"
	"golang.org/x/sys/windows"
)

// cliSecretsPipePath is the CLI's pipe to the manager, under
// ProtectedPrefix\Administrators like the UI's (see uiLaunchPipePath). The
// CLI fork dials the same name.
const cliSecretsPipePath = `\\.\pipe\ProtectedPrefix\Administrators\DrivetekConnect\manager-cli-secrets`

var (
	modKernel32                     = windows.NewLazySystemDLL("kernel32.dll")
	procGetNamedPipeClientProcessId = modKernel32.NewProc("GetNamedPipeClientProcessId")
	procGetNamedPipeClientSessionId = modKernel32.NewProc("GetNamedPipeClientSessionId")
)

func runCLISecretsPipeListener(listener net.Listener) {
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		go handleCLISecretsConn(conn)
	}
}

func handleCLISecretsConn(conn net.Conn) {
	defer conn.Close()

	windowsSID, err := pipeClientWindowsSID(conn)
	if err != nil {
		logger.Error("CLI secrets pipe: resolve caller SID failed: %v", err)
		writeCLISecretsResponse(conn, cliSecretsStatusError, []byte("failed to resolve caller identity"))
		return
	}

	serveCLISecrets(conn, windowsSID)
}

// pipeClientSessionID returns the Windows session of the process on the other
// end of a named pipe, which the client can't choose.
func pipeClientSessionID(conn net.Conn) (uint32, error) {
	handleProvider, ok := conn.(interface{ Fd() uintptr })
	if !ok {
		return 0, syscall.EINVAL
	}
	var session uint32
	r0, _, err := procGetNamedPipeClientSessionId.Call(handleProvider.Fd(), uintptr(unsafe.Pointer(&session)))
	if r0 == 0 {
		if err != nil && err != syscall.Errno(0) {
			return 0, err
		}
		return 0, syscall.EINVAL
	}
	return session, nil
}

func pipeClientWindowsSID(conn net.Conn) (string, error) {
	handleProvider, ok := conn.(interface{ Fd() uintptr })
	if !ok {
		return "", syscall.EINVAL
	}
	// The client is identified by process ID. If it exited and its ID went
	// to a new process before OpenProcess below, that process's user would be
	// answered on this connection. A process that took over the ID was
	// created after the client connected, so anything created after now is
	// refused. (Impersonating the client would be simpler, but the CLI dials
	// at the anonymous impersonation level.)
	// The precise clock, so a client that started moments ago isn't
	// mistaken for a newer process (the coarse one lags by up to a tick).
	var connectedBy windows.Filetime
	windows.GetSystemTimePreciseAsFileTime(&connectedBy)

	pipeHandle := windows.Handle(handleProvider.Fd())
	var pid uint32
	r0, _, err := procGetNamedPipeClientProcessId.Call(uintptr(pipeHandle), uintptr(unsafe.Pointer(&pid)))
	if r0 == 0 {
		if err != nil && err != syscall.Errno(0) {
			return "", err
		}
		return "", syscall.EINVAL
	}

	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(process)
	var created, exited, kernelTime, userTime windows.Filetime
	if err := windows.GetProcessTimes(process, &created, &exited, &kernelTime, &userTime); err != nil {
		return "", err
	}
	if created.Nanoseconds() > connectedBy.Nanoseconds() {
		return "", errors.New("pipe client process ID was reused")
	}

	var token windows.Token
	if err := windows.OpenProcessToken(process, windows.TOKEN_QUERY, &token); err != nil {
		return "", err
	}
	defer token.Close()

	user, err := token.GetTokenUser()
	if err != nil {
		return "", err
	}
	return user.User.Sid.String(), nil
}
