package tunnel

import (
	"context"
	"net"
)

// OLMSocketPath is the Unix socket OLM serves its API on. OLM gives it mode
// 0600, owned by the user who started the tunnel (root only when it has no
// owner), and also checks each connection's peer credentials, so only root
// and that user reach it: their UI, and the Drivetek Connect CLI run by them
// or under sudo, which shows and stops this app's tunnel.
const OLMSocketPath = "/run/drivetek-connect-client/olm.sock"

func dialOLM(ctx context.Context) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "unix", OLMSocketPath)
}
