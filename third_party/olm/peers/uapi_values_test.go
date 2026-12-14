package peers

// Drivetek: tests for the UAPI value checks in wgkey.go.

import "testing"

func TestCheckUAPIValue(t *testing.T) {
	for _, ok := range []string{"203.0.113.5:51820", "[2001:db8::1]:51820", "site.example:443"} {
		if err := CheckUAPIValue(ok); err != nil {
			t.Errorf("%q refused: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "1.2.3.4:51820\npublic_key=abc", "a b", "x\r", "k=v", "\x00"} {
		if CheckUAPIValue(bad) == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestCheckAllowedIP(t *testing.T) {
	if err := CheckAllowedIP("10.0.0.0/24"); err != nil {
		t.Error(err)
	}
	for _, bad := range []string{"10.0.0.1", "10.0.0.0/24\nendpoint=1.2.3.4:1", "x/8"} {
		if CheckAllowedIP(bad) == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
