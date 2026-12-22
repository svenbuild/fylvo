package inventory

import (
	"context"
	"fmt"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/file"
	"github.com/cloudreve/Cloudreve/v4/ent/metadata"
	"github.com/cloudreve/Cloudreve/v4/ent/schema"
	"github.com/samber/lo"
)

// Fylvo: what a request with many files reads and writes at once.

// metadataStep is how many rows one statement writes.
const metadataStep = 1000

func (f *fileClient) GetChildFilesByName(ctx context.Context, root *ent.File, ownerID int, names []string) ([]*ent.File, error) {
	return withFileEagerLoading(ctx, f.childFileQuery(ownerID, false, root)).Where(file.NameIn(names...)).All(ctx)
}

func (f *fileClient) UpsertMetadataOfFiles(ctx context.Context, data map[int]map[string]string, privateMask map[string]bool) error {
	var rows []*ent.MetadataCreate
	for id, values := range data {
		for name, value := range values {
			if len(value) > MaxMetadataLen {
				return fmt.Errorf("metadata value of key %s is too long", name)
			}
			_, isPrivate := privateMask[name]
			rows = append(rows, f.client.Metadata.Create().SetName(name).SetValue(value).SetFileID(id).SetIsPublic(!isPrivate))
		}
	}
	for _, some := range lo.Chunk(rows, metadataStep) {
		if err := f.upsertMetadata(ctx, some); err != nil {
			return err
		}
	}
	return nil
}

func (f *fileClient) RemoveMetadataOfFiles(ctx context.Context, files []int, names []string) error {
	for _, some := range lo.Chunk(files, metadataStep) {
		_, err := f.client.Metadata.Delete().Where(metadata.FileIDIn(some...), metadata.NameIn(names...)).Exec(schema.SkipSoftDelete(ctx))
		if err != nil {
			return fmt.Errorf("failed to remove metadata: %w", err)
		}
	}
	return nil
}
