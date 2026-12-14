package secretstore

import "testing"

func TestValidateUserID(t *testing.T) {
	for _, id := range []string{
		"abcdefghij12345", // Pangolin's shape
		"u",
		"User_1-x",
		"user@example.com",
		"a+b",
		"console",
		"com10",
		"nul1",
	} {
		if err := ValidateUserID(id); err != nil {
			t.Errorf("ValidateUserID(%q) = %v, want ok", id, err)
		}
	}
	for _, id := range []string{
		"",
		".", "..",
		"a/b", `a\b`,
		"user:stream", "user:$DATA",
		"CON", "con", "NUL", "nul.txt", "Com1", "LPT9", "aux.secrets", "CONIN$",
		"user.", ".user", "user ", " user", "us er",
		"a\x00b", "a\nb",
		"a*b", "a?b", `a"b`, "a<b", "a>b", "a|b",
		"usér", "user‮",
		string(make([]byte, 129)),
	} {
		if err := ValidateUserID(id); err == nil {
			t.Errorf("ValidateUserID(%q) = nil, want an error", id)
		}
	}
}
