//go:build !windows

package server

import "syscall"

// freeBytes is the free space on the disk a folder is on (0 when unknown).
func freeBytes(dir string) int64 {
	var st syscall.Statfs_t
	if syscall.Statfs(dir, &st) != nil {
		return 0
	}
	return int64(st.Bavail) * int64(st.Bsize)
}
