package localindex

import (
	"math"
	"syscall"
)

func init() {
	FreeSpace = freeSpace
}

func freeSpace(dir string) int64 {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(dir, &stat); err != nil {
		return math.MaxInt64
	}
	return int64(stat.Bavail) * int64(stat.Bsize)
}
