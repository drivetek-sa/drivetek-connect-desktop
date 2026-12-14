package olm

// Drivetek: a connect or sync dropped by the websocket limits becomes a
// status error with its own code.

import (
	"strings"
	"testing"
)

func TestRejectedMessageError(t *testing.T) {
	code, msg := rejectedMessageError("olm/wg/connect", "data is 9 bytes, over the 8 byte limit")
	if code != ErrCodeConnectTooLarge || !strings.Contains(msg, "can't connect") || !strings.Contains(msg, "over the 8 byte limit") {
		t.Errorf("connect: %q %q", code, msg)
	}
	code, msg = rejectedMessageError("olm/sync", "over 500000 values")
	if code != ErrCodeSyncTooLarge || !strings.Contains(msg, "over 500000 values") {
		t.Errorf("sync: %q %q", code, msg)
	}
}
