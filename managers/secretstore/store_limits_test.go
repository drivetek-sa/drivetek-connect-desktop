package secretstore

import (
	"strings"
	"testing"
)

func TestSaveRefusesHugeSecrets(t *testing.T) {
	err := NewStore().Save("1000", "user", SecretsUpdate{
		Secrets:         UserSecrets{SessionToken: strings.Repeat("x", maxSecretLen+1)},
		SetSessionToken: true,
	})
	if err == nil || !strings.Contains(err.Error(), "too long") {
		t.Errorf("Save of an oversized token: %v, want a too-long error", err)
	}
}
