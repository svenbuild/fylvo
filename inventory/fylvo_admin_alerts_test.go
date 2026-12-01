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

func TestAdminAlertsSetting(t *testing.T) {
	ctx := context.Background()
	l := logging.NewConsoleLogger(logging.LevelError)
	client := enttest.Open(t, "sqlite3", filepath.Join(t.TempDir(), "fylvo.db"))
	t.Cleanup(func() { _ = client.Close() })
	start := func() string {
		_, err := InitializeDBClient(l, client, cache.NewMemoStore("", l), "4.19.1")
		require.NoError(t, err)
		return client.Setting.Query().Where(setting.Name(AdminAlertsSetting)).OnlyX(ctx).Value
	}
	require.Equal(t, "1", start())

	// An instance from before.
	client.Setting.Delete().Where(setting.Name(AdminAlertsSetting)).ExecX(schema.SkipSoftDelete(ctx))
	require.Equal(t, "1", start())
	client.Setting.Update().Where(setting.Name(AdminAlertsSetting)).SetValue("0").ExecX(ctx)
	require.Equal(t, "0", start(), "switched off stays off")
}
