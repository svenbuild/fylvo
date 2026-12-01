//go:build linux || darwin || freebsd

package application

import (
	"os"
	"syscall"
)

// writable tells whether files can be written in dir and the disk has room for any, without a
// write that would wake it.
func writable(dir string) error {
	const writeAndEnter = 2 | 1
	if err := syscall.Access(dir, writeAndEnter); err != nil {
		return err
	}
	var s syscall.Statfs_t
	if err := syscall.Statfs(dir, &s); err != nil {
		return err
	}
	return room(s, os.Geteuid() == 0)
}

// room: root may also use the blocks reserved for it. Some file systems know no sizes.
func room(s syscall.Statfs_t, root bool) error {
	if s.Blocks > 0 && (root && s.Bfree == 0 || !root && s.Bavail <= 0) {
		return syscall.ENOSPC
	}
	return nil
}
