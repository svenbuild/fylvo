package inventory

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/ent/enttest"
	"github.com/cloudreve/Cloudreve/v4/ent/setting"
	"github.com/cloudreve/Cloudreve/v4/pkg/cache"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/stretchr/testify/require"
)

func TestLowerEventDelay(t *testing.T) {
	ctx := context.Background()
	logger := logging.NewConsoleLogger(logging.LevelError)
	for stored, want := range map[string]string{"5": "1", "30": "30"} {
		client := enttest.Open(t, "sqlite3", filepath.Join(t.TempDir(), "fylvo.db"))
		t.Cleanup(func() { _ = client.Close() })
		require.NoError(t, client.Setting.Create().SetName(eventDelaySetting).SetValue(stored).Exec(ctx))
		require.NoError(t, lowerEventDelay(logger, client, cache.NewMemoStore("", logger), ctx))
		require.Equal(t, want, client.Setting.Query().Where(setting.Name(eventDelaySetting)).OnlyX(ctx).Value)
	}
}
