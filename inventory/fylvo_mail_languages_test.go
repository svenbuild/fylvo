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

func TestRemoveMailLanguages(t *testing.T) {
	ctx := context.Background()
	logger := logging.NewConsoleLogger(logging.LevelError)
	kv := cache.NewMemoStore("", logger)
	client := enttest.Open(t, "sqlite3", filepath.Join(t.TempDir(), "fylvo.db"))
	t.Cleanup(func() { _ = client.Close() })

	old := `[{"language":"es-ES","title":"a","body":"b"},{"language":"en-US","title":"c","body":"d"},{"language":"pt-BR","title":"e","body":"f"},{"language":"de-DE","title":"g","body":"h"}]`
	only := `[{"language":"fr-FR","title":"a","body":"b"}]`
	client.Setting.Create().SetName("mail_activation_template").SetValue(old).ExecX(ctx)
	client.Setting.Create().SetName("mail_reset_template").SetValue(only).ExecX(ctx)
	require.NoError(t, kv.Set("setting_mail_activation_template", old, 0))

	require.NoError(t, removeMailLanguages(logger, client, kv, ctx))
	value := func(name string) string { return client.Setting.Query().Where(setting.Name(name)).OnlyX(ctx).Value }
	require.JSONEq(t, `[{"language":"en-US","title":"c","body":"d"},{"language":"de-DE","title":"g","body":"h"}]`, value("mail_activation_template"))
	_, cached := kv.Get("setting_mail_activation_template")
	require.False(t, cached)
	// A list with nothing else stays, so mails still go out.
	require.Equal(t, only, value("mail_reset_template"))
}
