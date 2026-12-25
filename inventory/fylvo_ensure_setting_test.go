package inventory

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/enttest"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/stretchr/testify/require"
)

// Two servers on one database start at the same time: the other one adds the row between the look
// and the insert. Both start.
func TestSettingsAddedByAnotherInstance(t *testing.T) {
	ctx := context.Background()
	logger := logging.NewConsoleLogger(logging.LevelError)
	client := enttest.Open(t, "sqlite3", filepath.Join(t.TempDir(), "fylvo.db"))
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	other := false
	client.Setting.Use(func(next ent.Mutator) ent.Mutator {
		return ent.MutateFunc(func(ctx context.Context, m ent.Mutation) (ent.Value, error) {
			if name, _ := m.(*ent.SettingMutation).Name(); !other {
				other = true
				client.Setting.Create().SetName(name).SetValue("theirs").ExecX(ctx)
				other = false
			}
			return next.Mutate(ctx, m)
		})
	})

	require.NoError(t, ensureChecksumsSetting(client, ctx))
	require.NoError(t, ensureAdminAlertsSetting(client, ctx))
	require.NoError(t, ensureActivityLog(logger, client, ctx))
	require.NoError(t, ensureConnectedStorages(logger, client, ctx))
	require.Equal(t, 4+2*len(ConnectedProviders), client.Setting.Query().CountX(ctx))
}
