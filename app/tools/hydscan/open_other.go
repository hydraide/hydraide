//go:build !linux

package main

import "os"

// openReadOnly opens path O_RDONLY.
func openReadOnly(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY, 0)
}
