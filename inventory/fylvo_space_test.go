package inventory

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/ent/enttest"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/boolset"
	"github.com/stretchr/testify/require"
)

// Reading a folder uses the unique index on folder and name and sorts nothing, however big it is.
func TestSpaceQueryPlan(t *testing.T) {
	ctx := context.Background()
	client := enttest.Open(t, "sqlite3", filepath.Join(t.TempDir(), "space.db"))
	t.Cleanup(func() { require.NoError(t, client.Close()) })

	for _, parent := range []string{"= 5", "IS NULL"} {
		rows, err := client.QueryContext(ctx, "EXPLAIN QUERY PLAN SELECT id, owner_id FROM files WHERE file_children "+parent+
			" AND name > 'a' ORDER BY name LIMIT 50")
		require.NoError(t, err)
		var plans []string
		for rows.Next() {
			var id, above, unused int
			var plan string
			require.NoError(t, rows.Scan(&id, &above, &unused, &plan))
			plans = append(plans, plan)
		}
		require.NoError(t, rows.Close())
		require.Equal(t, []string{"SEARCH files USING INDEX file_file_children_name (file_children=? AND name>?)"}, plans)
	}
}

func TestSpaceRows(t *testing.T) {
	ctx := context.Background()
	client := enttest.Open(t, "sqlite3", filepath.Join(t.TempDir(), "space.db"))
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	group := client.Group.Create().SetName("G").SetPermissions(&boolset.BooleanSet{}).SaveX(ctx)
	user := client.User.Create().SetEmail("a@example.com").SetNick("a").SetGroupUsers(group.ID).SaveX(ctx)
	root := client.File.Create().SetName("").SetOwnerID(user.ID).SetType(int(types.FileTypeFolder)).SaveX(ctx)
	trashed := client.File.Create().SetName("t").SetOwnerID(user.ID).SetType(int(types.FileTypeFile)).SaveX(ctx)
	for i := range SpaceStep + 1 {
		client.File.Create().SetName(fmt.Sprintf("%03d", i)).SetOwnerID(user.ID).SetParent(root).SetType(int(types.FileTypeFile)).SaveX(ctx)
	}

	page, err := SpaceChildren(ctx, client, root.ID, "", SpaceStep)
	require.NoError(t, err)
	require.Len(t, page, SpaceStep)
	page, err = SpaceChildren(ctx, client, root.ID, page[SpaceStep-1].Name, SpaceStep)
	require.NoError(t, err)
	require.Len(t, page, 1)
	trash, err := SpaceChildren(ctx, client, 0, "", SpaceStep)
	require.NoError(t, err)
	require.Len(t, trash, 1, "without the root folders")
	require.Equal(t, trashed.ID, trash[0].ID)
}
