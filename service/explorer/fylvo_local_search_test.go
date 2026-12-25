package explorer

import (
	"testing"

	"github.com/cloudreve/Cloudreve/v4/pkg/serializer"
	"github.com/stretchr/testify/require"
)

// Fylvo: the task that rebuilds the other search index does not touch the files for the one of the server.
func TestLocalSearchIsNotRebuiltByATask(t *testing.T) {
	e := newConnectedEnv(t)
	require.NoError(t, e.client.User.UpdateOne(e.alex).SetGroupID(1).Exec(e.ctx))
	admin := e.reload(e.alex.ID)
	for indexType, refused := range map[string]bool{"sqlite": true, "meilisearch": false} {
		e.set(t, "fts_index_type", indexType)
		_, err := (&RebuildFTSIndexWorkflowService{}).CreateRebuildFTSIndexTask(e.as(admin))
		require.Equal(t, refused, err != nil && serializer.Err(e.ctx, err).Code == serializer.CodeParamErr, "%s: %v", indexType, err)
	}
}
