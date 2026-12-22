package inventory

import (
	"context"

	entsqlschema "entgo.io/ent/dialect/sql/schema"
	"github.com/cloudreve/Cloudreve/v4/ent"
	entmigrate "github.com/cloudreve/Cloudreve/v4/ent/migrate"
)

// ensureTable creates a table of Fylvo, or adds what is missing in it. The migration of a single table
// checks the foreign keys of the whole SQLite database twice, also when there is nothing to do: with many
// files that was most of the time a start took. So it only runs when a column or an index is missing.
func ensureTable(ctx context.Context, client *ent.Client, table *entsqlschema.Table) error {
	if hasTable(ctx, client, table) {
		return nil
	}
	return entmigrate.Create(ctx, client.Schema, []*entsqlschema.Table{table})
}

// hasTable reports whether the SQLite database has the table with all its columns and indexes, by their
// names: a column that changes its type needs a migration of its own. For any other database, or when it
// cannot be told, it is false.
func hasTable(ctx context.Context, client *ent.Client, table *entsqlschema.Table) bool {
	rows, err := client.QueryContext(ctx, "SELECT 'column ' || name FROM pragma_table_info('"+table.Name+"') "+
		"UNION ALL SELECT 'index ' || name FROM pragma_index_list('"+table.Name+"')")
	if err != nil {
		return false
	}
	defer rows.Close()
	present := make(map[string]bool)
	for rows.Next() {
		var name string
		if rows.Scan(&name) != nil {
			return false
		}
		present[name] = true
	}
	if rows.Err() != nil {
		return false
	}

	for _, column := range table.Columns {
		if !present["column "+column.Name] {
			return false
		}
	}
	for _, index := range table.Indexes {
		if !present["index "+index.Name] {
			return false
		}
	}
	return true
}
