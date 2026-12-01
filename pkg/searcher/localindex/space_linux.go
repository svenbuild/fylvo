package localindex

import (
	"math"
	"syscall"
)

// FreeSpace returns how many bytes can still be written to the disk of dir.
func FreeSpace(dir string) int64 {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(dir, &stat); err != nil {
		return math.MaxInt64
	}
	return int64(stat.Bavail) * int64(stat.Bsize)
}
