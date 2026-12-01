package inventory

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/enttest"
	"github.com/cloudreve/Cloudreve/v4/ent/setting"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/cache"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/stretchr/testify/require"
)

func TestRaiseSessionTTL(t *testing.T) {
	ctx := context.Background()
	logger := logging.NewConsoleLogger(logging.LevelError)
	start := func(stored string) (*ent.Client, cache.Driver, func() string) {
		kv := cache.NewMemoStore("", logger)
		client := enttest.Open(t, "sqlite3", filepath.Join(t.TempDir(), "fylvo.db"))
		t.Cleanup(func() { _ = client.Close() })
		require.NoError(t, client.Setting.Create().SetName(refreshTTLSetting).SetValue(stored).Exec(ctx))
		require.NoError(t, kv.Set("setting_"+refreshTTLSetting, stored, 0))
		return client, kv, func() string {
			return client.Setting.Query().Where(setting.Name(refreshTTLSetting)).OnlyX(ctx).Value
		}
	}

	client, kv, value := start("1209600")
	require.NoError(t, raiseSessionTTL(logger, client, kv, ctx))
	require.Equal(t, "7776000", value())
	_, cached := kv.Get("setting_" + refreshTTLSetting)
	require.False(t, cached)

	// An admin who goes back to 2 weeks keeps them.
	client.Setting.Update().Where(setting.Name(refreshTTLSetting)).SetValue("1209600").ExecX(ctx)
	require.NoError(t, raiseSessionTTL(logger, client, kv, ctx))
	require.Equal(t, "1209600", value())

	client, kv, value = start("86400")
	require.NoError(t, raiseSessionTTL(logger, client, kv, ctx))
	require.Equal(t, "86400", value(), "what the admin chose stays")

	t.Setenv(EnvDefaultOverwritePrefix+refreshTTLSetting, "1209600")
	client, kv, value = start("1209600")
	require.NoError(t, raiseSessionTTL(logger, client, kv, ctx))
	require.Equal(t, "1209600", value())
}

func TestNewInstallationDefaults(t *testing.T) {
	ctx := context.Background()
	logger := logging.NewConsoleLogger(logging.LevelError)
	kv := cache.NewMemoStore("", logger)
	client := enttest.Open(t, "sqlite3", filepath.Join(t.TempDir(), "fylvo.db"))
	t.Cleanup(func() { _ = client.Close() })
	client, err := InitializeDBClient(logger, client, kv, "4.19.1")
	require.NoError(t, err)
	require.Equal(t, "7776000", client.Setting.Query().Where(setting.Name(refreshTTLSetting)).OnlyX(ctx).Value)
	require.EqualValues(t, 100<<30, client.Group.GetX(ctx, 2).MaxStorage)
	require.True(t, client.Group.GetX(ctx, 2).Permissions.Enabled(int(types.GroupPermissionArchiveDownload)))
}
