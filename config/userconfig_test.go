package config

import "testing"

func TestCheckLocalDrivePath(t *testing.T) {
	good := []string{
		`C:\Users\ana\AppData\Local`,
		`c:\Users\ana\AppData\Local`,
		`D:\Profiles\ana.smith\AppData\Local`,
		`C:/Users/ana/AppData/Local`,
		`C:\Users\ana\AppData\Local\`,
		`C:\Users\console.user\AppData\Local`,
		`C:\Users\Comet\AppData\Local`,
	}
	for _, p := range good {
		if err := CheckLocalDrivePath(p); err != nil {
			t.Errorf("%s refused: %v", p, err)
		}
	}

	bad := []string{
		``,
		`C:`,
		`C:relative`,
		`Users\ana`,
		`\Users\ana`,
		`\\attacker\share\AppData`,
		`//attacker/share/AppData`,
		`\\?\C:\Users\ana\AppData\Local`,
		`\\?\GLOBALROOT\Device\HarddiskVolume1`,
		`\\.\pipe\x`,
		`\??\C:\Users`,
		`1:\Users`,
		`C:\Users\..\Windows`,
		`C:\Users\.\ana`,
		`C:\Users\\ana`,
		`C:\Users\ana\NUL`,
		`C:\Users\ana\con.txt`,
		`C:\Users\COM1\x`,
		`C:\Users\lpt9.json`,
		`C:\Users\COM¹`,
		`C:\Users\CONIN$`,
		`C:\Users\ana:stream`,
		`C:\Users\ana.\x`,
		`C:\Users\ana \x`,
		`C:\Users\a*b`,
		"C:\\Users\\a\x00b",
	}
	for _, p := range bad {
		if err := CheckLocalDrivePath(p); err == nil {
			t.Errorf("%q accepted", p)
		}
	}
}
