//go:build linux

package config

import (
	"os"
	"syscall"
)

// openConfigFile opens path for reading. O_NONBLOCK keeps a FIFO swapped in
// after readConfigBytes's first check from blocking the open; readConfigBytes
// then refuses it as not regular. Symlinks are followed, since only the
// user's own UI reads these on Linux.
func openConfigFile(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
}
