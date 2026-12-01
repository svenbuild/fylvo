package inventory

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/ent/enttest"
	"github.com/cloudreve/Cloudreve/v4/ent/schema"
	"github.com/cloudreve/Cloudreve/v4/ent/setting"
	"github.com/cloudreve/Cloudreve/v4/pkg/cache"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/stretchr/testify/require"
)

func TestChecksumsAreOffInExistingInstallations(t *testing.T) {
	logger := logging.NewConsoleLogger(logging.LevelError)
	kv := cache.NewMemoStore("", logger)
	ctx := context.Background()
	client := enttest.Open(t, "sqlite3", filepath.Join(t.TempDir(), "fylvo.db"))
	t.Cleanup(func() { _ = client.Close() })
	client, err := InitializeDBClient(logger, client, kv, "4.19.1")
	require.NoError(t, err)
	settings := NewSettingClient(client, kv)
	value, err := settings.Get(ctx, ChecksumsSetting)
	require.NoError(t, err)
	require.Equal(t, "0", value)

	_, err = client.Setting.Delete().Where(setting.Name(ChecksumsSetting)).Exec(schema.SkipSoftDelete(ctx))
	require.NoError(t, err)
	for _, want := range []string{"0", "1"} {
		client, err = InitializeDBClient(logger, client, kv, "4.19.1")
		require.NoError(t, err)
		values, err := NewSettingClient(client, kv).Gets(ctx, []string{ChecksumsSetting})
		require.NoError(t, err)
		require.Equal(t, want, values[ChecksumsSetting])
		require.NoError(t, settings.Set(ctx, map[string]string{ChecksumsSetting: "1"}))
	}
}
