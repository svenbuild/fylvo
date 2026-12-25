package inventory

import (
	"cmp"
	"context"
	"fmt"

	"entgo.io/ent/dialect/sql"
	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/predicate"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
)

// fylvoIndexes are indexes of the SQLite database besides those of the schema, for lookups that read a
// whole table or folder without them. They hold no data of their own: an older version of the server
// works with them there and keeps them up to date, and they can be dropped at any time.
var fylvoIndexes = []struct{ name, on string }{
	// Names in other case, for every new name in a folder (caseTwinCandidates).
	{"fylvo_file_name_nocase", "files (file_children, name COLLATE NOCASE)"},
	// Folders by name: the index on parent and name has all files of the folder between them.
	{"fylvo_file_type_name", "files (file_children, type, name)"},
	// What belongs to a deleted row. SQLite looks for it for each foreign key and each row, and has no
	// index of its own for them. The primary key of file_entities starts with the file.
	{"fylvo_file_entities_entity", "file_entities (entity_id)"},
	{"fylvo_shares_file", "shares (file_shares)"},
	{"fylvo_direct_links_file", "direct_links (file_id)"},
	// Tags, few among all metadata. Only taken by a query that has IsTag as well.
	{"fylvo_metadata_tags", "metadata (name, file_id) WHERE " + isTag},
	// "Shared with me", the few shortcuts among all files.
	{"fylvo_files_shortcuts", "files (owner_id, type) WHERE is_symbolic"},
	// Sign-ins and changes of the password of an account, among all that happened to its files. Only
	// taken by a query that has aboutAccount as well.
	{"fylvo_activities_account", "activities (owner_id, type) WHERE " + aboutAccount},
	// For the clean-ups that run all day, the few among all entities: what no file has any more, only taken
	// by a query that has isStale as well, and uploads that are not finished.
	{"fylvo_entities_stale", "entities (id) WHERE " + noReference},
	{"fylvo_entities_uploading", "entities (id) WHERE upload_session_id IS NOT NULL"},
}

const (
	// TagPrefix starts the name of the metadata a tag is stored in.
	TagPrefix = "tag:"
	isTag     = "name LIKE '" + TagPrefix + "%'"

	// firstAccountType is the lowest type of the entries about an account itself, see pkg/activity.
	firstAccountType = 30
	aboutAccount     = "type >= 30"

	noReference = "reference_count <= 0"
)

// IsTag matches the tags among the metadata.
func IsTag() predicate.Metadata {
	return func(s *sql.Selector) { s.Where(sql.ExprP(isTag)) }
}

// isStale matches the entities that no file has any more.
func isStale() predicate.Entity {
	return func(s *sql.Selector) { s.Where(sql.ExprP(noReference)) }
}

// ensureIndexes adds the indexes above. It runs on every start, because the schema migration only runs
// when the database version changes and Fylvo keeps the version of Cloudreve. Other databases than
// SQLite are left as they are.
func ensureIndexes(l logging.Logger, client *ent.Client, ctx context.Context) error {
	rows, err := client.QueryContext(ctx, "SELECT name FROM sqlite_master WHERE type = 'index'")
	if err != nil {
		return nil // not SQLite
	}
	present := make(map[string]bool)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			_ = rows.Close()
			return fmt.Errorf("failed to read the indexes: %w", err)
		}
		present[name] = true
	}
	if err := cmp.Or(rows.Err(), rows.Close()); err != nil {
		return fmt.Errorf("failed to read the indexes: %w", err)
	}

	for _, index := range fylvoIndexes {
		if present[index.name] {
			continue
		}
		l.Info("Adding the index %q, this can take a moment.", index.name)
		if _, err := client.ExecContext(ctx, "CREATE INDEX IF NOT EXISTS "+index.name+" ON "+index.on); err != nil {
			// Such as a full disk. Without it the server is slower, but works.
			l.Warning("Failed to add the index %q: %s", index.name, err)
		}
	}
	return nil
}
