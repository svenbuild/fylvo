package inventory

import (
	"context"
	"path/filepath"
	"testing"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"
	entsqlschema "entgo.io/ent/dialect/sql/schema"
	"github.com/cloudreve/Cloudreve/v4/ent"
	entmigrate "github.com/cloudreve/Cloudreve/v4/ent/migrate"
	"github.com/stretchr/testify/require"
)

// The tables of Fylvo are made when they are missing, get what is missing in them, and are left alone when
// they are complete.
func TestTablesAreCompleted(t *testing.T) {
	ctx := context.Background()
	driver, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "tables.db"))
	require.NoError(t, err)
	require.Equal(t, dialect.SQLite, driver.Dialect())
	client := ent.NewClient(ent.Driver(driver))
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	require.NoError(t, client.Schema.Create(ctx))
	exec := func(query string) {
		_, err := client.ExecContext(ctx, query)
		require.NoError(t, err, query)
	}

	for _, table := range []*entsqlschema.Table{entmigrate.ActivitiesTable, entmigrate.ConnectedStoragesTable} {
		require.NotEmpty(t, table.Indexes)
		require.True(t, hasTable(ctx, client, table), table.Name)

		exec("DROP INDEX " + table.Indexes[0].Name)
		require.False(t, hasTable(ctx, client, table), table.Name)
		require.NoError(t, ensureTable(ctx, client, table))
		require.True(t, hasTable(ctx, client, table), table.Name)

		exec("DROP TABLE " + table.Name)
		require.False(t, hasTable(ctx, client, table), table.Name)
		require.NoError(t, ensureTable(ctx, client, table))
		require.True(t, hasTable(ctx, client, table), table.Name)
	}

	// A table of an older version, with a row in it.
	exec("ALTER TABLE activities DROP COLUMN via")
	exec("INSERT INTO activities (created_at, type) VALUES ('2026-01-01 00:00:00+00:00', 1)")
	require.False(t, hasTable(ctx, client, entmigrate.ActivitiesTable))
	require.NoError(t, ensureTable(ctx, client, entmigrate.ActivitiesTable))
	require.True(t, hasTable(ctx, client, entmigrate.ActivitiesTable))
	require.Equal(t, 1, client.Activity.Query().CountX(ctx))
}
