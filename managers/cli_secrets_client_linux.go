package managers

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/t1nk333r/drivetek-connect-desktop/managers/secretstore"
)

// maxCLISecretsReply bounds the daemon's reply, which is a small JSON object.
const maxCLISecretsReply = 64 << 10

// ErrNoSavedSession is returned by LoadOwnSecrets when the daemon has no
// secrets for the user: they never signed in, or signed out.
var ErrNoSavedSession = errors.New("no saved session")

// LoadOwnSecrets asks the daemon for the calling user's saved secrets for
// Pangolin user userID, with the request the Pangolin CLI's companion mode
// sends (see cli_secrets.go). drivetek-connect ssh signs in with them.
func LoadOwnSecrets(userID string) (secretstore.UserSecrets, error) {
	var secrets secretstore.UserSecrets
	if userID == "" || len(userID) > 256 {
		return secrets, fmt.Errorf("invalid user id %q", userID)
	}

	conn, err := dialDaemon()
	if err != nil {
		return secrets, fmt.Errorf("the Drivetek Connect background service isn't reachable: %w", err)
	}
	defer conn.Close()

	request := []byte{daemonRequestCLISecrets}
	request = binary.LittleEndian.AppendUint32(request, uint32(os.Getuid()))
	request = binary.LittleEndian.AppendUint32(request, uint32(len(userID)))
	request = append(request, userID...)
	if _, err := conn.Write(request); err != nil {
		return secrets, err
	}

	var header [2]uint32
	if err := binary.Read(conn, binary.LittleEndian, &header); err != nil {
		return secrets, fmt.Errorf("read reply: %w", err)
	}
	status, length := header[0], header[1]
	if length > maxCLISecretsReply {
		return secrets, fmt.Errorf("reply too long (%d bytes)", length)
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(conn, payload); err != nil {
		return secrets, fmt.Errorf("read reply: %w", err)
	}

	switch status {
	case cliSecretsStatusOK:
		if err := json.Unmarshal(payload, &secrets); err != nil {
			return secrets, fmt.Errorf("decode secrets: %w", err)
		}
		return secrets, nil
	case cliSecretsStatusNotFound:
		return secrets, ErrNoSavedSession
	default:
		return secrets, fmt.Errorf("the background service refused: %s", payload)
	}
}
