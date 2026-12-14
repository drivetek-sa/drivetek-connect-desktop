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
	if err := CheckPipeServedBySystem(conn, "OLM pipe"); err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

// CheckPipeServedBySystem returns an error unless the process serving conn,
// a named pipe client connection, runs as SYSTEM. name is the pipe's name
// for errors. The manager's pipe clients use it too.
func CheckPipeServedBySystem(conn net.Conn, name string) error {
	fd, ok := conn.(interface{ Fd() uintptr })
	if !ok {
		return fmt.Errorf("%s: can't check who serves it", name)
	}
	h := windows.Handle(fd.Fd())
	var pid uint32
	if err := windows.GetNamedPipeServerProcessId(h, &pid); err != nil {
		return fmt.Errorf("%s: finding the server process: %w", name, err)
	}
	user, err := processUser(pid)
	if err == nil {
		if !user.IsWellKnown(windows.WinLocalSystemSid) {
			return fmt.Errorf("%s is served by process %d, which doesn't run as SYSTEM", name, pid)
		}
		return nil
	}
	if !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		return fmt.Errorf("%s: checking server process %d: %w", name, pid, err)
	}
	// A standard user may not read a SYSTEM process's token (nor another
	// user's). Then the pipe's owner decides: whoever creates a pipe owns
	// it, and nobody but SYSTEM or an elevated administrator can make SYSTEM
	// or Administrators the owner.
	sd, err := windows.GetSecurityInfo(h, windows.SE_KERNEL_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("%s: reading its owner: %w", name, err)
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil {
		return fmt.Errorf("%s has no owner", name)
	}
	if owner.IsWellKnown(windows.WinLocalSystemSid) || owner.IsWellKnown(windows.WinBuiltinAdministratorsSid) {
		return nil
	}
	return fmt.Errorf("%s is owned by %s, not SYSTEM", name, owner.String())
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
