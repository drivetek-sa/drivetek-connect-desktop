//go:build linux

package config

import (
	"os"
	"syscall"
)

// openConfigFile opens path for reading. O_NONBLOCK keeps a FIFO swapped in
// after readConfigFile's first check from blocking the open; readConfigFile
// then refuses it as not regular. A symlink at path is followed only if
// followLinks.
func openConfigFile(path string, followLinks bool) (*os.File, error) {
	flags := os.O_RDONLY | syscall.O_NONBLOCK
	if !followLinks {
		flags |= syscall.O_NOFOLLOW
	}
	return os.OpenFile(path, flags, 0)
}
