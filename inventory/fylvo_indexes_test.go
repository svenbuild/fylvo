package inventory

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/ent/enttest"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/stretchr/testify/require"
)

// The queries that every new name, every deleted file and every search make take the indexes, also in a
// database without statistics. This is what makes them fast; what they find is tested elsewhere.
func TestQueriesTakeTheIndexes(t *testing.T) {
	ctx := context.Background()
	client := enttest.Open(t, "sqlite3", filepath.Join(t.TempDir(), "plan.db"))
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	l := logging.NewConsoleLogger(logging.LevelError)
	require.NoError(t, ensureIndexes(l, client, ctx))
	require.NoError(t, ensureIndexes(l, client, ctx)) // nothing to do on the next start

	const names = "SELECT name FROM files WHERE file_children = 1 AND name COLLATE NOCASE "
	const listed = "SELECT * FROM files WHERE file_children IN (SELECT id FROM files WHERE id IN (1, 2)) AND name >= '' AND name LIKE '%a%' AND type IN (1, 0) ORDER BY id"
	for query, want := range map[string][]string{
		names + "= 'a' UNION ALL " + names + ">= 'b' AND name COLLATE NOCASE < 'c'": {
			"fylvo_file_name_nocase (file_children=? AND name=?)", "fylvo_file_name_nocase (file_children=? AND name>? AND name<?)"},
		listed: {"fylvo_file_type_name (file_children=? AND type=? AND name>?)"},
		"SELECT * FROM files WHERE file_children = 1 AND type = 1 ORDER BY name, id LIMIT 101":                                     {"fylvo_file_type_name (file_children=? AND type=?)"},
		"SELECT * FROM files WHERE owner_id = 1 AND file_children IS NULL AND name = '' LIMIT 1":                                   {"file_file_children_name (file_children=? AND name=?)"},
		"SELECT * FROM files WHERE owner_id = 1 AND file_children IS NULL AND name <> '' AND type = 0 ORDER BY created_at LIMIT 9": {"file_file_children_type_created_at (file_children=? AND type=?)"},
		"SELECT 1 FROM file_entities WHERE entity_id = 1":                                                                          {"fylvo_file_entities_entity (entity_id=?)"},
	} {
		plan := ""
		rows, err := client.QueryContext(ctx, "EXPLAIN QUERY PLAN "+query)
		require.NoError(t, err, query)
		for rows.Next() {
			var id, parent, unused int
			var detail string
			require.NoError(t, rows.Scan(&id, &parent, &unused, &detail))
			plan += detail + "\n"
		}
		require.NoError(t, rows.Close())
		for _, part := range want {
			require.Contains(t, plan, part, query)
		}
	}
}

// The schema migration of a later version leaves the indexes as they are, or they are made again after it.
func TestIndexesAndTheSchemaMigrationGetAlong(t *testing.T) {
	ctx := context.Background()
	client := enttest.Open(t, "sqlite3", filepath.Join(t.TempDir(), "migrate.db"))
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	l := logging.NewConsoleLogger(logging.LevelError)
	require.NoError(t, ensureIndexes(l, client, ctx))
	require.NoError(t, client.Schema.Create(ctx))
	require.NoError(t, ensureIndexes(l, client, ctx))

	rows, err := client.QueryContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name LIKE 'fylvo%'")
	require.NoError(t, err)
	defer rows.Close()
	require.True(t, rows.Next())
	count := 0
	require.NoError(t, rows.Scan(&count))
	require.Equal(t, len(fylvoIndexes), count)
}
