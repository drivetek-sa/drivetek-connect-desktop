package peers

import (
	"encoding/hex"
	"fmt"
	"net/netip"
	"strings"

	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"
)

// Drivetek: WireGuard public keys come from the server. Upstream passed them
// to newt's util.FixKey, which calls logger.Fatal (os.Exit) on bad base64, so
// one malformed key in a message killed the root/SYSTEM tunnel process and
// left its routes and DNS settings behind, then crash-looped on reconnect.
// Keys are now checked where the message arrives (ValidateKey) and converted
// with FixKey, which returns an error instead.

// ValidateKey reports whether key is a base64 WireGuard key (32 bytes).
func ValidateKey(key string) error {
	_, err := FixKey(key)
	return err
}

// FixKey converts a base64 WireGuard key to the hex form the UAPI expects.
func FixKey(key string) (string, error) {
	k, err := wgtypes.ParseKey(strings.TrimSpace(key))
	if err != nil {
		return "", fmt.Errorf("invalid WireGuard public key %q: %w", truncateKey(key), err)
	}
	return hex.EncodeToString(k[:]), nil
}

// keyHex is FixKey for a key that is already parsed (this device's own).
func keyHex(k wgtypes.Key) string {
	return hex.EncodeToString(k[:])
}

// truncateKey bounds how much of a bad key goes into a log line.
func truncateKey(key string) string {
	if len(key) > 64 {
		return key[:64] + "..."
	}
	return key
}

// Drivetek: allowed IPs and endpoints also come from the server and are
// written into WireGuard's line-based UAPI config. A newline in one would add
// lines of the server's choosing (another peer, a new private key), so each
// value is checked before it is written.

// CheckUAPIValue refuses a value that could break out of its UAPI line.
func CheckUAPIValue(v string) error {
	if v == "" || len(v) > 512 {
		return fmt.Errorf("invalid WireGuard config value %q", truncateKey(v))
	}
	for _, r := range v {
		if r < 0x21 || r == 0x7f || r == '=' {
			return fmt.Errorf("invalid WireGuard config value %q", truncateKey(v))
		}
	}
	return nil
}

// CheckEndpoint refuses a resolved endpoint that is not ip:port (Drivetek).
// CheckUAPIValue lets through values such as host:99999, which WireGuard
// refuses only part way through IpcSet, after it has added the peer and its
// allowed IPs.
func CheckEndpoint(v string) error {
	if _, err := netip.ParseAddrPort(v); err != nil {
		return fmt.Errorf("invalid endpoint %q: %w", truncateKey(v), err)
	}
	return nil
}

// CheckAllowedIP refuses an allowed IP that is not a CIDR prefix.
func CheckAllowedIP(v string) error {
	if _, err := netip.ParsePrefix(v); err != nil {
		return fmt.Errorf("invalid allowed IP %q: %w", truncateKey(v), err)
	}
	return nil
}
