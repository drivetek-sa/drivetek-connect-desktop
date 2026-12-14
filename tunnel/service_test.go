package tunnel

import (
	"encoding/json"
	"testing"
)

// The config is logged at debug level, so redacted must drop the credentials
// and the device posture (the fingerprint carries the serial number).
func TestRedactedDropsCredentialsAndPosture(t *testing.T) {
	c := Config{
		Secret:             "secret",
		UserToken:          "token",
		InitialFingerprint: json.RawMessage(`{"serialNumber":"ABC123"}`),
		InitialPostures:    json.RawMessage(`{"firewall":true}`),
	}.redacted()
	if c.Secret != "<redacted>" || c.UserToken != "<redacted>" {
		t.Errorf("credentials kept: %q, %q", c.Secret, c.UserToken)
	}
	if c.InitialFingerprint != nil || c.InitialPostures != nil {
		t.Errorf("posture kept: %s, %s", c.InitialFingerprint, c.InitialPostures)
	}
}
