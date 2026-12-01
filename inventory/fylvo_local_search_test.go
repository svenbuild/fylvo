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

// An installation from before gets the setting on the next start, and the search stays off.
func TestLocalSearchComesToExistingInstallations(t *testing.T) {
	logger := logging.NewConsoleLogger(logging.LevelError)
	kv := cache.NewMemoStore("", logger)
	ctx := context.Background()
	client := enttest.Open(t, "sqlite3", filepath.Join(t.TempDir(), "fylvo.db"))
	t.Cleanup(func() { _ = client.Close() })
	client, err := InitializeDBClient(logger, client, kv, "4.19.1")
	require.NoError(t, err)
	_, err = client.Setting.Delete().Where(setting.Name(LocalSearchPausedSetting)).Exec(schema.SkipSoftDelete(ctx))
	require.NoError(t, err)

	client, err = InitializeDBClient(logger, client, kv, "4.19.1")
	require.NoError(t, err)
	settings := NewSettingClient(client, kv)
	values, err := settings.Gets(ctx, []string{LocalSearchPausedSetting, "fts_enabled", "fts_index_type"})
	require.NoError(t, err)
	require.Equal(t, map[string]string{LocalSearchPausedSetting: "0", "fts_enabled": "0", "fts_index_type": "meilisearch"}, values)

	require.NoError(t, settings.Set(ctx, map[string]string{LocalSearchPausedSetting: "1"}))
	client, err = InitializeDBClient(logger, client, kv, "4.19.1")
	require.NoError(t, err)
	value, err := NewSettingClient(client, kv).Get(ctx, LocalSearchPausedSetting)
	require.NoError(t, err)
	require.Equal(t, "1", value)
}

func TestStorageRoot(t *testing.T) {
	for rule, want := range map[string]string{
		"/opt/fylvo/data/uploads/{uid}/{path}": "/opt/fylvo/data/uploads/",
		"uploads/{uid}/{path}":                 "uploads/",
		"data/user_{uid}":                      "data/",
		"{uid}/{path}":                         "",
		"/{uid}":                               "/",
		"/srv/files":                           "/srv/files",
	} {
		require.Equal(t, want, storageRoot(rule), rule)
	}
}
