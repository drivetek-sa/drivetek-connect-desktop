package managers

import (
	"encoding/json"
	"testing"

	"github.com/t1nk333r/drivetek-connect-desktop/managers/secretstore"
)

func TestCLISecretsReplyOlmHost(t *testing.T) {
	// Bound credentials go out with their server, for the CLI to check.
	status, payload := cliSecretsReply(secretstore.UserSecrets{
		SessionToken: "s", OlmId: "o", OlmSecret: "x", OlmHost: "https://vpn.example.com",
	}, "u")
	var got secretstore.UserSecrets
	if status != cliSecretsStatusOK || json.Unmarshal(payload, &got) != nil {
		t.Fatalf("status %d, payload %s", status, payload)
	}
	if got.OlmId != "o" || got.OlmSecret != "x" || got.OlmHost != "https://vpn.example.com" {
		t.Errorf("bound credentials = %+v", got)
	}

	// Unbound credentials are left out; the session still goes.
	status, payload = cliSecretsReply(secretstore.UserSecrets{
		SessionToken: "s", OlmId: "o", OlmSecret: "x",
	}, "u")
	got = secretstore.UserSecrets{}
	if status != cliSecretsStatusOK || json.Unmarshal(payload, &got) != nil {
		t.Fatalf("status %d, payload %s", status, payload)
	}
	if got.OlmId != "" || got.OlmSecret != "" || got.SessionToken != "s" {
		t.Errorf("unbound credentials were sent: %+v", got)
	}

	// Nothing left to send.
	if status, _ := cliSecretsReply(secretstore.UserSecrets{OlmId: "o", OlmSecret: "x"}, "u"); status != cliSecretsStatusNotFound {
		t.Errorf("only unbound credentials: status %d, want not found", status)
	}
}
