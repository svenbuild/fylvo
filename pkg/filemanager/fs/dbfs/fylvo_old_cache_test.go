package dbfs

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/pkg/cache"
	"github.com/stretchr/testify/require"
)

// The cache that 1.4.2 saved at its end, with a share somebody had just looked into, is read after an update.
func TestCacheOfAnOlderVersionIsRead(t *testing.T) {
	saved, err := os.ReadFile("testdata/cache-1.4.2.bin")
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "cache.bin")
	require.NoError(t, os.WriteFile(path, saved, 0o600))

	require.NoError(t, cache.NewMemoStore("", nil).Restore(path))
}
