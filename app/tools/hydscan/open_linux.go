//go:build linux

package main

import (
	"os"
	"syscall"
)

// openReadOnly opens path O_RDONLY. It asks for O_NOATIME so the scan does
// not even update access times; the kernel allows that only to the file
// owner (or CAP_FOWNER), so it falls back to a plain O_RDONLY open.
func openReadOnly(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOATIME, 0)
	if err == nil {
		return f, nil
	}
	return os.OpenFile(path, os.O_RDONLY, 0)
}
