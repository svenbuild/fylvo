package inventory

import (
	"context"
	"fmt"
	"strings"
	"time"

	"entgo.io/ent/dialect/sql"
	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/entity"
	"github.com/cloudreve/Cloudreve/v4/ent/file"
)

// SpaceStep is how many entries one statement reads for "What needs space?". Small: with SQLite all
// requests share one connection, and each statement holds up everybody.
const SpaceStep = 10

// SpaceReaderStep is the same through a connection of its own (SpaceReader), which holds up nobody.
const SpaceReaderStep = 100

// SpaceReader opens a read-only connection of its own to the SQLite file of client, so that a count
// does not hold up the requests, which all share the one connection of client. With the write-ahead
// log it reads beside them. Nil, without an error, when client is no SQLite file.
func SpaceReader(ctx context.Context, client *ent.Client) (*ent.Client, error) {
	rows, err := client.QueryContext(ctx, "PRAGMA database_list")
	if err != nil {
		return nil, nil // not SQLite
	}
	defer rows.Close()
	file := ""
	for rows.Next() {
		var seq int
		var name, path string
		if err := rows.Scan(&seq, &name, &path); err != nil {
			return nil, err
		}
		if name == "main" {
			file = path
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if file == "" { // in memory
		return nil, nil
	}
	escape := strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23")
	driver, err := sql.Open("sqlite3", "file:"+escape.Replace(file)+"?mode=ro")
	if err != nil {
		return nil, err
	}
	db := driver.DB()
	db.SetMaxOpenConns(1)
	// Closed when idle, so that it rarely is open when the server stops: the last connection to
	// close writes the log back into the database file, and a read-only one cannot.
	db.SetConnMaxIdleTime(time.Minute)
	if err := db.PingContext(ctx); err != nil {
		_ = driver.Close()
		return nil, err
	}
	return ent.NewClient(ent.Driver(driver)), nil
}

// SpaceChildren returns the first entries of a folder with a name above after, with all that counts
// towards the capacity. Folder 0 is the trash of all accounts.
func SpaceChildren(ctx context.Context, client *ent.Client, folder int, after string, limit int) ([]*ent.File, error) {
	parent := file.FileChildren(folder)
	if folder == 0 {
		parent = file.FileChildrenIsNil()
	}
	// Read by the unique index on folder and name, so also the order costs nothing.
	entries, err := client.File.Query().Where(parent, file.NameGT(after)).Order(ent.Asc(file.FieldName)).Limit(limit).
		Select(file.FieldName, file.FieldType, file.FieldOwnerID, file.FieldFileChildren, file.FieldPrimaryEntity).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to list entries: %w", err)
	}
	return entries, nil
}

// SpaceEntities returns what is stored of the files.
func SpaceEntities(ctx context.Context, client *ent.Client, files []int) (map[int][]*ent.Entity, error) {
	found, err := client.File.Query().Where(file.IDIn(files...)).Select(file.FieldID).
		WithEntities(func(q *ent.EntityQuery) {
			q.Where(entity.DeletedAtIsNil()).
				Select(entity.FieldType, entity.FieldSize, entity.FieldUploadSessionID)
		}).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to list versions: %w", err)
	}
	res := make(map[int][]*ent.Entity, len(found))
	for _, f := range found {
		res[f.ID] = f.Edges.Entities
	}
	return res, nil
}
