package dbfs

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/entity"
	"github.com/cloudreve/Cloudreve/v4/ent/file"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/require"
)

// Fylvo: a copy of a folder has every file with its date, metadata, versions and thumbnails (without
// uploads that are not finished), each version counts its new files, and the used space grows by them.
func TestCopyKeepsWhatBelongsToTheFiles(t *testing.T) {
	e := newSharedFolderEnv(t)
	owner := e.as(e.owner)
	e.mkdir(owner, "cloudreve://my/From")
	e.mkdir(owner, "cloudreve://my/From/Sub")
	e.mkdir(owner, "cloudreve://my/To")
	get := func(path string) int {
		f, err := e.as(e.owner).Get(e.ctx, e.uri(path))
		require.NoError(t, err)
		return f.ID()
	}
	from, sub := get("cloudreve://my/From"), get("cloudreve://my/From/Sub")
	policy := e.client.StoragePolicy.Query().FirstX(e.ctx)
	session := uuid.Must(uuid.NewV4())
	store := func(size int64, kind types.EntityType, upload *uuid.UUID, files ...*ent.File) *ent.Entity {
		return e.client.Entity.Create().SetType(int(kind)).SetSource("x").SetSize(size).SetStoragePolicyID(policy.ID).
			SetNillableUploadSessionID(upload).SetReferenceCount(len(files)).AddFile(files...).SaveX(e.ctx)
	}

	day := time.Date(2020, 1, 1, 12, 0, 0, 0, time.UTC)
	const count = 1203 // more than two statements
	var size int64
	rows := make([]*ent.FileCreate, 0, count)
	for i := range count {
		stm := e.client.File.Create().SetName(fmt.Sprintf("%04d.jpg", i)).SetOwnerID(e.owner.ID).SetType(int(types.FileTypeFile)).
			SetFileChildren([]int{from, sub}[i%2]).SetSize(int64(i)).SetUpdatedAt(day.Add(time.Duration(i) * time.Hour))
		if i%3 == 0 {
			stm.SetStoragePolicyFiles(policy.ID)
		}
		if i%5 == 0 {
			stm.SetProps(&types.FileProps{View: &types.ExplorerView{PageSize: 100 + i}})
		}
		rows = append(rows, stm)
	}
	sources := e.client.File.CreateBulk(rows...).SaveX(e.ctx)
	var changed []*ent.Entity
	for i, f := range sources {
		if i%4 == 3 {
			continue // no content
		}
		current := store(int64(i), types.EntityTypeVersion, nil, f)
		e.client.File.UpdateOne(f).SetPrimaryEntity(current.ID).SetUpdatedAt(f.UpdatedAt).ExecX(e.ctx)
		size += int64(i)
		if i%100 == 0 {
			changed = append(changed, current, store(7, types.EntityTypeVersion, nil, f), store(3, types.EntityTypeThumbnail, nil, f))
			store(5, types.EntityTypeVersion, &session, f)
			size += 10
			e.client.Metadata.Create().SetFileID(f.ID).SetName("exif:x").SetValue(fmt.Sprint(i)).SetIsPublic(true).SaveX(e.ctx)
			e.client.Metadata.Create().SetFileID(f.ID).SetName("private").SetValue("p").SetIsPublic(false).SaveX(e.ctx)
			e.client.Metadata.Create().SetFileID(f.ID).SetName(FullTextIndexKey).SetValue("1").SetIsPublic(false).SaveX(e.ctx)
		}
	}
	shared := store(100, types.EntityTypeVersion, nil, sources[1], sources[2], sources[1200])
	size += 300

	used := e.reload(e.owner).Storage
	require.NoError(t, e.moveOrCopy(owner, []string{"cloudreve://my/From"}, "cloudreve://my/To", true))
	require.Equal(t, used+size, e.reload(e.owner).Storage)

	target := map[int]int{from: get("cloudreve://my/To/From"), sub: get("cloudreve://my/To/From/Sub")}
	for i, source := range sources {
		if i%50 != 0 && i > 5 && i < count-5 {
			continue
		}
		source = e.client.File.Query().Where(file.ID(source.ID)).WithEntities().OnlyX(e.ctx)
		copied := e.client.File.Query().Where(file.FileChildren(target[source.FileChildren]), file.Name(source.Name)).
			WithEntities().WithMetadata().OnlyX(e.ctx)
		require.True(t, source.UpdatedAt.Equal(copied.UpdatedAt), source.Name)
		require.Equal(t, []any{source.Size, source.Type, source.OwnerID, source.PrimaryEntity, source.StoragePolicyFiles, source.Props, source.IsSymbolic},
			[]any{copied.Size, copied.Type, copied.OwnerID, copied.PrimaryEntity, copied.StoragePolicyFiles, copied.Props, copied.IsSymbolic})
		var want, got []int
		for _, item := range source.Edges.Entities {
			if item.UploadSessionID == nil {
				want = append(want, item.ID)
			}
		}
		for _, item := range copied.Edges.Entities {
			got = append(got, item.ID)
		}
		slices.Sort(want)
		slices.Sort(got)
		require.Equal(t, want, got, source.Name)
		if i%100 == 0 && i%4 != 3 {
			values := map[string]string{}
			for _, item := range copied.Edges.Metadata {
				values[item.Name] = fmt.Sprintf("%s %v", item.Value, item.IsPublic)
			}
			require.Equal(t, map[string]string{"exif:x": fmt.Sprintf("%d true", i), "private": "p false"}, values)
		} else {
			require.Empty(t, copied.Edges.Metadata)
		}
	}
	require.Equal(t, count, e.client.File.Query().Where(file.FileChildrenIn(target[from], target[sub]), file.Type(int(types.FileTypeFile))).CountX(e.ctx))
	for _, item := range changed {
		require.Equal(t, 2, e.client.Entity.GetX(e.ctx, item.ID).ReferenceCount)
	}
	require.Equal(t, 6, e.client.Entity.GetX(e.ctx, shared.ID).ReferenceCount)
}

// Fylvo: files with thousands of versions are copied too, a statement takes only so many of them.
func TestCopyOfFilesWithManyVersions(t *testing.T) {
	e := newSharedFolderEnv(t)
	owner := e.as(e.owner)
	e.mkdir(owner, "cloudreve://my/From")
	e.mkdir(owner, "cloudreve://my/To")
	from, err := e.as(e.owner).Get(e.ctx, e.uri("cloudreve://my/From"))
	require.NoError(t, err)
	policy := e.client.StoragePolicy.Query().FirstX(e.ctx)
	const files, versions = 4, 5000
	for i := range files {
		f := e.client.File.Create().SetName(fmt.Sprint(i)).SetOwnerID(e.owner.ID).SetType(int(types.FileTypeFile)).SetFileChildren(from.ID()).SaveX(e.ctx)
		for range versions / 1000 {
			rows := make([]*ent.EntityCreate, 1000)
			for j := range rows {
				rows[j] = e.client.Entity.Create().SetType(int(types.EntityTypeVersion)).SetSource("x").SetSize(1).SetStoragePolicyID(policy.ID).AddFile(f)
			}
			e.client.Entity.CreateBulk(rows...).ExecX(e.ctx)
		}
	}
	require.NoError(t, e.moveOrCopy(owner, []string{"cloudreve://my/From"}, "cloudreve://my/To", true))
	copies := e.client.File.Query().Where(file.NameIn("0", "1", "2", "3"), file.FileChildrenNEQ(from.ID())).WithEntities().AllX(e.ctx)
	require.Len(t, copies, files)
	for _, f := range copies {
		require.Len(t, f.Edges.Entities, versions)
	}
	require.Equal(t, files*versions, e.client.Entity.Query().Where(entity.ReferenceCount(2)).CountX(e.ctx))
}
