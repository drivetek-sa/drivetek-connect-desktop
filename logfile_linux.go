package main

import (
	"os"
	"syscall"
)

// openLogFile opens the log for appending, creating it if needed, and never
// through a symbolic link planted under its name.
func openLogFile(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND|syscall.O_NOFOLLOW, 0666)
}
