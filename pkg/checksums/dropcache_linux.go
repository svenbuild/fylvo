//go:build amd64 || arm64

package checksums

import (
	"os"
	"syscall"
)

// dropFileCache makes the next read of the file come from the disk. Only a hint to the kernel.
func dropFileCache(f *os.File) {
	const dontNeed = 4
	_, _, _ = syscall.Syscall6(syscall.SYS_FADVISE64, f.Fd(), 0, 0, dontNeed, 0, 0)
}
