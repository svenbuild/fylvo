package inventory

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/entity"
	"github.com/cloudreve/Cloudreve/v4/ent/file"
	"github.com/cloudreve/Cloudreve/v4/ent/schema"
	"github.com/cloudreve/Cloudreve/v4/ent/setting"
	"github.com/cloudreve/Cloudreve/v4/ent/storagepolicy"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/samber/lo"
)

// LocalSearchPausedSetting stops the indexing of the search without other services (Fylvo); what is
// in the index can still be found.
const LocalSearchPausedSetting = "fts_paused"

// SearchableFile is a file whose content may be in the index of the search without other services
// (Fylvo): finished, not encrypted, on a local storage policy.
type SearchableFile struct {
	ID      int
	OwnerID int
	Name    string
	Source  string
	// Root is the folder of the storage, above the parts of it that differ from file to file.
	Root     string
	PolicyID int
	// Version is another one whenever the content is. It also tells files apart that got the same
	// id, after an older backup of the database was restored.
	Version string
}

// SearchableFiles returns the searchable ones of the next files with an id above after, up to and
// including to, in the order of their ids. last is the highest id that was looked at, 0 if there
// were none.
func (f *fileClient) SearchableFiles(ctx context.Context, after, to, limit int) (res []SearchableFile, last int, err error) {
	files, err := f.client.File.Query().
		Where(file.Type(int(types.FileTypeFile)), file.IDGT(after), file.IDLTE(to)).
		Order(ent.Asc(file.FieldID)).
		Limit(limit).
		All(ctx)
	if err != nil || len(files) == 0 {
		return nil, 0, err
	}
	res, err = f.searchable(ctx, files)
	return res, files[len(files)-1].ID, err
}

// SearchableFilesByID returns those of the files with the given ids that belong to the owner, are
// searchable and not in the trash.
func (f *fileClient) SearchableFilesByID(ctx context.Context, ownerID int, ids []int) ([]SearchableFile, error) {
	files, err := f.client.File.Query().
		Where(file.Type(int(types.FileTypeFile)), file.OwnerID(ownerID), file.IDIn(ids...)).
		All(ctx)
	if err != nil {
		return nil, err
	}
	if files, err = f.withoutTrash(ctx, files); err != nil {
		return nil, err
	}
	return f.searchable(ctx, files)
}

// withoutTrash returns the files whose folders lead up to the one of their owner. Those of what is in
// the trash end before.
func (f *fileClient) withoutTrash(ctx context.Context, files []*ent.File) ([]*ent.File, error) {
	above, err := WithFoldersAbove(ctx, f.client, lo.FilterMap(files, func(item *ent.File, _ int) (int, bool) {
		return item.FileChildren, item.FileChildren != 0
	}))
	if err != nil {
		return nil, err
	}

	return lo.Filter(files, func(item *ent.File, _ int) bool {
		top := item
		for range len(above) {
			if next := above[top.FileChildren]; next != nil {
				top = next
			}
		}
		return top != item && top.FileChildren == 0 && top.Name == RootFolderName
	}), nil
}

// filesPerStatement is how many files WithFoldersAbove reads with one statement.
const filesPerStatement = 1000

// WithFoldersAbove returns the files with the given ids and all folders above them by id, with only their
// name and folder. It reads them level by level.
func WithFoldersAbove(ctx context.Context, client *ent.Client, ids []int) (map[int]*ent.File, error) {
	known := make(map[int]*ent.File)
	for level := lo.Uniq(ids); len(level) > 0; {
		var parents []int
		for _, chunk := range lo.Chunk(level, filesPerStatement) {
			found, err := client.File.Query().Where(file.IDIn(chunk...)).Select(file.FieldName, file.FieldFileChildren).All(ctx)
			if err != nil {
				return nil, err
			}
			for _, item := range found {
				known[item.ID] = item
				parents = append(parents, item.FileChildren)
			}
		}
		level = lo.Filter(lo.Uniq(parents), func(id int, _ int) bool { return id != 0 && known[id] == nil })
	}
	return known, nil
}

func (f *fileClient) searchable(ctx context.Context, files []*ent.File) ([]SearchableFile, error) {
	entities, err := f.client.Entity.Query().
		Where(
			entity.IDIn(lo.Map(files, func(item *ent.File, _ int) int { return item.PrimaryEntity })...),
			entity.Type(int(types.EntityTypeVersion)),
			entity.UploadSessionIDIsNil(),
			entity.HasStoragePolicyWith(storagepolicy.Type(types.PolicyTypeLocal)),
		).
		WithStoragePolicy().
		All(ctx)
	if err != nil {
		return nil, err
	}
	byID := lo.KeyBy(entities, func(item *ent.Entity) int { return item.ID })

	res := make([]SearchableFile, 0, len(files))
	for _, item := range files {
		e, ok := byID[item.PrimaryEntity]
		if !ok || item.IsSymbolic || e.Edges.StoragePolicy == nil || e.Size == 0 || e.Props != nil && e.Props.EncryptMetadata != nil {
			continue
		}
		res = append(res, SearchableFile{
			ID: item.ID, OwnerID: item.OwnerID, PolicyID: e.Edges.StoragePolicy.ID, Name: item.Name, Source: e.Source,
			Root:    storageRoot(e.Edges.StoragePolicy.DirNameRule),
			Version: fmt.Sprintf("%d.%d.%d", e.ID, e.Size, e.CreatedAt.UnixNano()),
		})
	}
	return res, nil
}

// storageRoot returns the part of a naming rule before the first folder with a variable in it.
func storageRoot(rule string) string {
	rule, _, variable := strings.Cut(filepath.ToSlash(rule), "{")
	if !variable {
		return rule
	}
	return rule[:strings.LastIndex(rule, "/")+1]
}

// ensureLocalSearch adds the setting to installations from before it.
func ensureLocalSearch(l logging.Logger, client *ent.Client, ctx context.Context) error {
	// A soft-deleted row still takes the name (unique index): it counts as present.
	n, err := client.Setting.Query().Where(setting.Name(LocalSearchPausedSetting)).Count(schema.SkipSoftDelete(ctx))
	if err != nil {
		return fmt.Errorf("failed to query setting %q: %w", LocalSearchPausedSetting, err)
	}
	if n == 0 {
		l.Info("Adding the setting %q.", LocalSearchPausedSetting)
		// Another instance with the same database may have added it just now.
		if err := client.Setting.Create().SetName(LocalSearchPausedSetting).SetValue("0").Exec(ctx); err != nil && !ent.IsConstraintError(err) {
			return fmt.Errorf("failed to add setting %q: %w", LocalSearchPausedSetting, err)
		}
	}
	return nil
}
