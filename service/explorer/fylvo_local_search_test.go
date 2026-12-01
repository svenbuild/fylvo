package explorer

import (
	"testing"

	"github.com/cloudreve/Cloudreve/v4/ent/setting"
	"github.com/cloudreve/Cloudreve/v4/pkg/serializer"
	settings "github.com/cloudreve/Cloudreve/v4/pkg/setting"
	"github.com/stretchr/testify/require"
)

// Fylvo: the task that rebuilds the other search index does not touch the files for the one of the server.
func TestLocalSearchIsNotRebuiltByATask(t *testing.T) {
	e := newConnectedEnv(t)
	require.NoError(t, e.client.User.UpdateOne(e.alex).SetGroupID(1).Exec(e.ctx))
	admin := e.reload(e.alex.ID)
	for indexType, refused := range map[string]bool{"sqlite": true, "meilisearch": false} {
		require.NoError(t, e.client.Setting.Update().Where(setting.Name("fts_index_type")).SetValue(indexType).Exec(e.ctx))
		require.NoError(t, e.dep.KV().Delete(settings.KvSettingPrefix, "fts_index_type"))
		_, err := (&RebuildFTSIndexWorkflowService{}).CreateRebuildFTSIndexTask(e.as(admin))
		require.Equal(t, refused, err != nil && serializer.Err(e.ctx, err).Code == serializer.CodeParamErr, "%s: %v", indexType, err)
	}
}
