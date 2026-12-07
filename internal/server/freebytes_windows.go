//go:build windows

package server

// freeBytes: not measured on Windows (0, as for a disk it can't read).
func freeBytes(dir string) int64 { return 0 }
