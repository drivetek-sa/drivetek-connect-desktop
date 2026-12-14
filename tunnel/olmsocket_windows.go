package tunnel

import (
	"context"
	"errors"
	"fmt"
	"net"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

// OLMSocketPath is the named pipe OLM serves its API on. It is under
// ProtectedPrefix\Administrators, where only SYSTEM and administrators can
// create pipes, so no user can create it before the tunnel starts. It starts
// with `\\`, so olm uses it as it is.
const OLMSocketPath = `\\.\pipe\ProtectedPrefix\Administrators\DrivetekConnect\olm`

// dialOLM connects to the tunnel's API pipe and makes sure the tunnel
// service (SYSTEM) serves it. The protected name already keeps users from
// creating it; this also refuses a pipe an administrator's process (not the
// tunnel service) created, whose answers the UI would otherwise show.
func dialOLM(ctx context.Context) (net.Conn, error) {
	conn, err := winio.DialPipeContext(ctx, OLMSocketPath)
	if err != nil {
		return nil, err
	}
	if err := checkOLMPipeServer(conn); err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

// checkOLMPipeServer returns an error unless the process serving conn runs
// as SYSTEM.
func checkOLMPipeServer(conn net.Conn) error {
	fd, ok := conn.(interface{ Fd() uintptr })
	if !ok {
		return errors.New("OLM pipe: can't check who serves it")
	}
	h := windows.Handle(fd.Fd())
	var pid uint32
	if err := windows.GetNamedPipeServerProcessId(h, &pid); err != nil {
		return fmt.Errorf("OLM pipe: finding the server process: %w", err)
	}
	user, err := processUser(pid)
	if err == nil {
		if !user.IsWellKnown(windows.WinLocalSystemSid) {
			return fmt.Errorf("OLM pipe is served by process %d, which doesn't run as SYSTEM", pid)
		}
		return nil
	}
	if !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		return fmt.Errorf("OLM pipe: checking server process %d: %w", pid, err)
	}
	// A standard user may not read a SYSTEM process's token (nor another
	// user's). Then the pipe's owner decides: whoever creates a pipe owns
	// it, and nobody but SYSTEM or an elevated administrator can make SYSTEM
	// or Administrators the owner.
	sd, err := windows.GetSecurityInfo(h, windows.SE_KERNEL_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("OLM pipe: reading its owner: %w", err)
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil {
		return errors.New("OLM pipe has no owner")
	}
	if owner.IsWellKnown(windows.WinLocalSystemSid) || owner.IsWellKnown(windows.WinBuiltinAdministratorsSid) {
		return nil
	}
	return fmt.Errorf("OLM pipe is owned by %s, not SYSTEM", owner.String())
}

// processUser returns the user process pid runs as.
func processUser(pid uint32) (*windows.SID, error) {
	p, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(p)
	var token windows.Token
	if err := windows.OpenProcessToken(p, windows.TOKEN_QUERY, &token); err != nil {
		return nil, err
	}
	defer token.Close()
	tu, err := token.GetTokenUser()
	if err != nil {
		return nil, err
	}
	return tu.User.Sid.Copy()
}
