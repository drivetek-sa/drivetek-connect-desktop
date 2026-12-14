package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadConfigBytes(t *testing.T) {
	dir := t.TempDir()

	if data, err := readConfigBytes(filepath.Join(dir, "missing.json")); data != nil || err != nil {
		t.Errorf("missing file: %q, %v; want nil, nil", data, err)
	}

	ok := filepath.Join(dir, "ok.json")
	if err := os.WriteFile(ok, []byte(`{"logLevel":"info"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if data, err := readConfigBytes(ok); err != nil || string(data) != `{"logLevel":"info"}` {
		t.Errorf("regular file: %q, %v", data, err)
	}

	// A huge sparse file must be refused without being read.
	big := filepath.Join(dir, "big.json")
	f, err := os.Create(big)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(1 << 40); err != nil {
		t.Skipf("can't make a sparse file: %v", err)
	}
	f.Close()
	if data, err := readConfigBytes(big); err == nil || data != nil {
		t.Error("a 1 TiB file was accepted")
	}

	if _, err := readConfigBytes(dir); err == nil {
		t.Error("a directory was accepted")
	}
}
