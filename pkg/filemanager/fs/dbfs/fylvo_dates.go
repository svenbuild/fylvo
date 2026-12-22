package dbfs

import (
	"context"
	"fmt"
	"time"

	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/samber/lo"
)

// Fylvo: "last changed" of a file changes only with its content. In the trash it tells when
// the file was deleted, as the apps show it that way; the file's own date waits in this
// metadata and comes back when the file is restored.
const MetadataRestoreModifiedAt = MetadataSysPrefix + "restore_modified_at"

// keptModifiedAt reads the dates of the files, by id, as they are now, after the lock is held, so
// that a new version saved just before the delete is not missed.
func keptModifiedAt(ctx context.Context, fc inventory.FileClient, files []*File) (map[int]string, error) {
	ids := lo.Uniq(lo.Map(files, func(file *File, _ int) int { return file.ID() }))
	dates := make(map[int]string, len(ids))
	for page := 0; page >= 0 && len(ids) > 0; {
		current, next, err := fc.GetByIDs(ctx, ids, page)
		if err != nil {
			return nil, err
		}
		for _, file := range current {
			dates[file.ID] = file.UpdatedAt.Format(time.RFC3339Nano)
		}
		page = next
	}
	if len(dates) < len(ids) {
		return nil, fmt.Errorf("%d of the files are gone", len(ids)-len(dates))
	}

	return dates, nil
}

// restoreModifiedAt gives a file back from the trash its own date. Files deleted before Fylvo
// kept the date have none and keep the date of their deletion.
func restoreModifiedAt(ctx context.Context, fc inventory.FileClient, file *File) error {
	kept, ok := file.Metadata()[MetadataRestoreModifiedAt]
	if !ok {
		return nil
	}

	modifiedAt, err := time.Parse(time.RFC3339Nano, kept)
	if err != nil {
		return nil
	}

	// In the time zone of the server, as every other date is written: SQLite keeps dates as
	// text with the name of the zone and sorts them as text, and the driver cannot read back a
	// zone without a name, which a parsed offset that the server does not know would get.
	return fc.UpdateModifiedAt(ctx, file.Model, modifiedAt.Local())
}
