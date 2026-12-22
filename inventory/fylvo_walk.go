package inventory

import (
	"context"

	"entgo.io/ent/dialect/sql"
	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/entity"
	"github.com/cloudreve/Cloudreve/v4/ent/file"
	"github.com/cloudreve/Cloudreve/v4/ent/predicate"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/samber/lo"
)

func (f *fileClient) ListChildIDs(ctx context.Context, folders []*ent.File, after int) ([]int, error) {
	return f.client.File.Query().
		Where(
			file.FileChildrenIn(lo.Map(folders, func(item *ent.File, _ int) int { return item.ID })...),
			file.IDGT(after),
		).
		Order(ent.Asc(file.FieldID)).
		IDs(ctx)
}

func (f *fileClient) GetSortedByIDs(ctx context.Context, ids []int) ([]*ent.File, error) {
	return withFileEagerLoading(ctx, f.client.File.Query().Where(file.IDIn(ids...))).
		Order(ent.Asc(file.FieldID)).
		All(ctx)
}

// Below is what lies below a folder.
type Below struct {
	Files, Folders int
	// Size is what all versions and thumbnails take.
	Size int64
}

// belowStep is about how many files one statement adds up. With SQLite all requests share one
// connection, and each statement holds up everybody.
const belowStep = 5000

// CountBelow adds up what is below a folder in the database, level by level, instead of loading each
// file with its versions. ok is false when there are more than limit entries.
func (f *fileClient) CountBelow(ctx context.Context, folder *ent.File, limit int) (res Below, ok bool, err error) {
	if folder.IsSymbolic {
		return res, limit >= 0, nil
	}
	for level := []int{folder.ID}; len(level) > 0; {
		var next []int
		for _, folders := range lo.Chunk(level, belowStep) {
			var counts []struct {
				Parent int `json:"file_children"`
				Type   int `json:"type"`
				Count  int `json:"count"`
			}
			err := f.client.File.Query().Where(file.FileChildrenIn(folders...)).
				GroupBy(file.FieldFileChildren, file.FieldType).Aggregate(ent.Count()).Scan(ctx, &counts)
			if err != nil {
				return res, false, err
			}

			entries := make(map[int]int, len(counts))
			var withFolders []int
			for _, c := range counts {
				entries[c.Parent] += c.Count
				if c.Type == int(types.FileTypeFile) {
					res.Files += c.Count
				} else {
					res.Folders += c.Count
					withFolders = append(withFolders, c.Parent)
				}
			}
			if res.Files+res.Folders > limit {
				return res, false, nil
			}

			// The folders in groups of about belowStep entries.
			group, size := []int{}, 0
			for _, parent := range append(lo.Keys(entries), 0) {
				if size > 0 && (parent == 0 || size+entries[parent] > belowStep) {
					stored, err := storedOf(ctx, f.client, file.FileChildrenIn(group...))
					if err != nil {
						return res, false, err
					}
					res.Size += stored
					group, size = nil, 0
				}
				group = append(group, parent)
				size += entries[parent]
			}

			if len(withFolders) > 0 {
				found, err := f.client.File.Query().
					Where(file.FileChildrenIn(withFolders...), file.Type(int(types.FileTypeFolder)), file.IsSymbolic(false)).
					IDs(ctx)
				if err != nil {
					return res, false, err
				}
				next = append(next, found...)
			}
		}
		level = next
	}
	return res, true, nil
}

// storedOf returns what the files take, a version once for each file it belongs to.
func storedOf(ctx context.Context, client *ent.Client, which ...predicate.File) (int64, error) {
	stored, err := client.File.Query().Where(which...).
		Aggregate(func(s *sql.Selector) string {
			link, e := sql.Table(file.EntitiesTable), sql.Table(entity.Table)
			s.Join(link).On(s.C(file.FieldID), link.C(file.EntitiesPrimaryKey[0])).
				Join(e).On(link.C(file.EntitiesPrimaryKey[1]), e.C(entity.FieldID)).
				Where(sql.IsNull(e.C(entity.FieldDeletedAt)))
			return "COALESCE(SUM(" + e.C(entity.FieldSize) + "), 0)"
		}).Int(ctx)
	return int64(stored), err
}
