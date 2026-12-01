//go:build linux || darwin || freebsd

package application

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWritable(t *testing.T) {
	require.NoError(t, writable(t.TempDir()))
	require.Error(t, writable(filepath.Join(t.TempDir(), "gone")))
	if os.Geteuid() != 0 {
		dir := t.TempDir()
		require.NoError(t, os.Chmod(dir, 0600))
		require.Error(t, writable(dir), "no file can be made in it")
		require.NoError(t, os.Chmod(dir, 0700))
	}
	require.NoError(t, room(syscall.Statfs_t{Blocks: 10, Bfree: 2, Bavail: 1}, false))
	require.Error(t, room(syscall.Statfs_t{Blocks: 10, Bfree: 1}, false))
	require.NoError(t, room(syscall.Statfs_t{Blocks: 10, Bfree: 1}, true))
	require.Error(t, room(syscall.Statfs_t{Blocks: 10}, true))
	require.NoError(t, room(syscall.Statfs_t{}, false), "a file system without sizes")
}
