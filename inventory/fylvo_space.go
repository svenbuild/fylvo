package inventory

import (
	"context"
	"fmt"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/entity"
	"github.com/cloudreve/Cloudreve/v4/ent/file"
)

// SpaceStep is how many entries one statement reads for "What needs space?". Small: with SQLite all
// requests share one connection, and each statement holds up everybody.
const SpaceStep = 10

// SpaceChildren returns the first entries of a folder with a name above after, with all that counts
// towards the capacity. Folder 0 is the trash of all accounts.
func SpaceChildren(ctx context.Context, client *ent.Client, folder int, after string) ([]*ent.File, error) {
	parent := file.FileChildren(folder)
	if folder == 0 {
		parent = file.FileChildrenIsNil()
	}
	// Read by the unique index on folder and name, so also the order costs nothing.
	entries, err := client.File.Query().Where(parent, file.NameGT(after)).Order(ent.Asc(file.FieldName)).Limit(SpaceStep).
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
