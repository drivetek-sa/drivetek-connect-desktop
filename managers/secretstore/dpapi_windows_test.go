//go:build windows

package secretstore

import "testing"

// Secrets written before 1.5 carry the old DPAPI description; they must still
// decrypt, and be reported so Load writes them again.
func TestDecryptLegacyDescription(t *testing.T) {
	const sid, user = "S-1-5-21-1", "user1"
	plain := []byte(`{"sessionToken":"t"}`)

	current, err := encrypt(plain, sid, user)
	if err != nil {
		t.Fatal(err)
	}
	if got, legacy, err := decrypt(current, sid, user); err != nil || legacy || string(got) != string(plain) {
		t.Fatalf("current: %q, legacy %v, err %v", got, legacy, err)
	}

	old, err := encryptWithDescription(plain, legacyDPAPIDescription(sid, user))
	if err != nil {
		t.Fatal(err)
	}
	if got, legacy, err := decrypt(old, sid, user); err != nil || !legacy || string(got) != string(plain) {
		t.Fatalf("legacy: %q, legacy %v, err %v", got, legacy, err)
	}

	other, err := encryptWithDescription(plain, dpapiDescription(sid, "user2"))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := decrypt(other, sid, user); err == nil {
		t.Fatal("another user's file decrypted")
	}
}
