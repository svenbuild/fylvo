package admin

import (
	"context"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/node"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/boolset"
	"github.com/cloudreve/Cloudreve/v4/pkg/cluster"
	"github.com/stretchr/testify/require"
)

// Fylvo: the settings of the downloader stay in the row of the server in the table of nodes.
func TestNodeSettings(t *testing.T) {
	e := newInviteEnv(t)
	ctx := context.Background()
	pool, err := e.dep.NodePool(ctx)
	require.NoError(t, err)
	before, err := GetNode(e.request())
	require.NoError(t, err)
	_, err = pool.Get(ctx, types.NodeCapabilityRemoteDownload)
	require.NoError(t, err)

	capabilities := &boolset.BooleanSet{}
	boolset.Set(types.NodeCapabilityExtractArchive, true, capabilities)
	settings := &types.NodeSetting{
		Provider:           types.DownloaderProviderQBittorrent,
		QBittorrentSetting: &types.QBittorrentSetting{Server: "http://127.0.0.1:8080", User: "me", TempPath: "/tmp/qb"},
		Aria2Setting:       &types.Aria2Setting{Server: "http://127.0.0.1:6800", Token: "secret"},
		Interval:           3,
		WaitForSeeding:     true,
		URLValidation:      &types.URLValidationSetting{AllowedHosts: []string{"nas.lan"}},
	}

	// A page that could not load the settings has no ID. It must not replace them.
	for _, id := range []int{0, before.ID + 1} {
		_, err = (&NodeService{Node: &ent.Node{ID: id, Settings: &types.NodeSetting{}, Capabilities: capabilities}}).Update(e.request())
		require.Error(t, err)
	}
	stored, err := GetNode(e.request())
	require.NoError(t, err)
	require.Equal(t, before.Settings, stored.Settings)
	require.Equal(t, before.Capabilities, stored.Capabilities)

	// Only the settings and capabilities are taken over.
	saved, err := (&NodeService{Node: &ent.Node{ID: before.ID, Name: "x", Settings: settings, Capabilities: capabilities}}).Update(e.request())
	require.NoError(t, err)
	require.Equal(t, before.ID, saved.ID)
	require.Equal(t, before.Name, saved.Name)
	require.Equal(t, 1, e.client.Node.Query().CountX(ctx))
	stored, err = GetNode(e.request())
	require.NoError(t, err)
	require.Equal(t, settings, stored.Settings)

	// Tasks use them at once.
	n, err := pool.Get(ctx, types.NodeCapabilityExtractArchive)
	require.NoError(t, err)
	require.Equal(t, before.ID, n.ID())
	require.Equal(t, settings, n.Settings(ctx))
	_, err = pool.Get(ctx, types.NodeCapabilityRemoteDownload)
	require.ErrorIs(t, err, cluster.ErrNoAvailableNode)

	_, err = (&NodeService{Node: &ent.Node{ID: before.ID, Settings: settings}}).Update(e.request())
	require.Error(t, err)
	_, err = (&NodeService{Node: &ent.Node{}}).TestDownloader(e.request())
	require.Error(t, err)
}

// Older versions could suspend the node of the server, which nothing but saving it can undo now.
func TestSavingASuspendedNodeActivatesIt(t *testing.T) {
	e := newInviteEnv(t)
	ctx := context.Background()
	e.client.Node.Update().SetStatus(node.StatusSuspended).ExecX(ctx)
	pool, err := e.dep.NodePool(ctx)
	require.NoError(t, err)
	_, err = pool.Get(ctx, types.NodeCapabilityRemoteDownload)
	require.ErrorIs(t, err, cluster.ErrNoAvailableNode)

	n, err := GetNode(e.request())
	require.NoError(t, err)
	_, err = (&NodeService{Node: n}).Update(e.request())
	require.NoError(t, err)
	_, err = pool.Get(ctx, types.NodeCapabilityRemoteDownload)
	require.NoError(t, err)
}
