package config

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestReadConfigBytesFIFO(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "fifo.json")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("can't make a FIFO: %v", err)
	}
	if data, err := readConfigBytes(fifo); err == nil || data != nil {
		t.Error("a FIFO was accepted")
	}

	// A FIFO swapped in after readConfigBytes's path check must not block
	// the open; the check on the opened file then refuses it.
	done := make(chan error, 1)
	go func() {
		f, err := openConfigFile(fifo, true)
		if err == nil {
			f.Close()
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("open FIFO: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("opening a FIFO blocked")
	}
}
