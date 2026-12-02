package fylvo

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/file"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/manager"
	"github.com/cloudreve/Cloudreve/v4/pkg/hashid"
	"github.com/gofrs/uuid"
	"github.com/samber/lo"
	"github.com/stretchr/testify/require"
)

// Fylvo: what takes space.

type spaceEnv struct {
	*activityEnv
	root *ent.File
}

func newSpaceEnv(t *testing.T) *spaceEnv {
	e := newActivityEnv(t)
	root, err := e.dep.FileClient().Root(e.ctx, e.owner)
	require.NoError(t, err)
	// The ids of the accounts are the same in each test.
	spaceMu.Lock()
	defer spaceMu.Unlock()
	clear(spaceSlots)
	t.Cleanup(func() {
		spaceReaderMu.Lock()
		defer spaceReaderMu.Unlock()
		if reader := spaceReaders[e.client]; reader != nil {
			require.NoError(t, reader.Close())
		}
		delete(spaceReaders, e.client)
	})
	return &spaceEnv{e, root}
}

func (e *spaceEnv) folder(parent *ent.File, name string) *ent.File {
	return e.client.File.Create().SetName(name).SetType(int(types.FileTypeFolder)).SetOwnerID(parent.OwnerID).
		SetParent(parent).SaveX(e.ctx)
}

func (e *spaceEnv) entity(f *ent.File, size int64, typ types.EntityType) *ent.Entity {
	return e.client.Entity.Create().SetType(int(typ)).SetSource("x").SetSize(size).SetStoragePolicyID(1).
		AddFile(f).SaveX(e.ctx)
}

// file adds a file with versions of the given sizes, the last one the current.
func (e *spaceEnv) file(parent *ent.File, name string, sizes ...int64) *ent.File {
	f := e.client.File.Create().SetName(name).SetType(int(types.FileTypeFile)).SetOwnerID(parent.OwnerID).
		SetParent(parent).SaveX(e.ctx)
	for _, size := range sizes {
		f = f.Update().SetPrimaryEntity(e.entity(f, size, types.EntityTypeVersion).ID).SetSize(size).SaveX(e.ctx)
	}
	return f
}

// onFiles calls fn after each query for files, with what it found.
func (e *spaceEnv) onFiles(fn func([]*ent.File)) {
	// The queries of the own connection of a count are not seen here.
	spaceOwnReader = false
	e.t.Cleanup(func() { spaceOwnReader = true })
	e.client.File.Intercept(ent.InterceptFunc(func(next ent.Querier) ent.Querier {
		return ent.QuerierFunc(func(ctx context.Context, q ent.Query) (ent.Value, error) {
			v, err := next.Query(ctx, q)
			if files, ok := v.([]*ent.File); ok {
				fn(files)
			}
			return v, err
		})
	}))
}

func (e *spaceEnv) id(f *ent.File) string {
	return hashid.EncodeFileID(e.hasher, f.ID)
}

// get counts anew, after the used capacity was counted the way the server always does.
func (e *spaceEnv) get() *SpaceResponse {
	_, err := e.dep.UserClient().CalculateStorage(e.ctx, e.owner.ID)
	require.NoError(e.t, err)
	res, err := (&SpaceService{Refresh: true}).Get(e.as(e.owner))
	for err == nil && res.Counting {
		res, err = (&SpaceService{}).Get(e.as(e.owner))
	}
	require.NoError(e.t, err)
	return res
}

func (e *spaceEnv) requireParts(res *SpaceResponse, want map[string]SpacePart) {
	e.t.Helper()
	var sum int64
	got := map[string]SpacePart{}
	for _, p := range res.Parts {
		sum += p.Size
		if p.Size != 0 || p.Files != 0 {
			got[p.Kind] = p
		}
	}
	for kind, p := range want {
		p.Kind = kind
		want[kind] = p
	}
	require.Equal(e.t, want, got)
	require.Equal(e.t, res.Used, sum, "the parts add up to the used capacity")
}

func (e *spaceEnv) names(items []SpaceItem) []string {
	names := []string{}
	for _, item := range items {
		names = append(names, fmt.Sprintf("%s %d", item.Path, item.Size))
	}
	return names
}

func TestSpaceAddsUpToTheUsedCapacity(t *testing.T) {
	e := newSpaceEnv(t)
	a := e.folder(e.root, "A & B")
	deep := e.folder(a, "50% ä")
	e.file(e.root, "one.JPG", 100)
	photo := e.file(deep, "two.heic", 10, 20, 40)
	e.entity(photo, 3, types.EntityTypeThumbnail)
	e.entity(photo, 7, types.EntityTypeLivePhoto)
	e.file(deep, "film.mp4", 1000)
	e.file(a, "song.flac", 200)
	e.file(a, "letter.pdf", 50)
	e.file(a, "all.tar.gz", 60)
	e.file(a, "noext", 5)
	// An upload that is not finished, into a file that is there and into a new one.
	for _, f := range []*ent.File{photo, e.file(e.root, "new.png")} {
		e.entity(f, 9, types.EntityTypeVersion).Update().SetUploadSessionID(uuid.Must(uuid.NewV4())).ExecX(e.ctx)
	}
	// What is gone from the storage and what others have does not count.
	gone := e.entity(photo, 500, types.EntityTypeVersion)
	gone.Update().SetDeletedAt(time.Now()).ExecX(e.ctx)
	_, err := manager.NewFileManager(e.dep, e.outsider).Create(e.ctx, e.uri("cloudreve://my/Mine"), types.FileTypeFolder)
	require.NoError(t, err)
	foreign, err := e.dep.FileClient().Root(e.ctx, e.outsider)
	require.NoError(t, err)
	e.file(foreign, "foreign.mp4", 7777)

	want := map[string]SpacePart{
		"image": {Size: 147, Files: 3}, "video": {Size: 1000, Files: 1}, "audio": {Size: 200, Files: 1},
		// doc.txt of the environment has no content.
		"document": {Size: 50, Files: 2}, "archive": {Size: 60, Files: 1}, "other": {Size: 5, Files: 1},
		"versions": {Size: 30, Files: 1}, "previews": {Size: 3, Files: 1}, "uploads": {Size: 18, Files: 2},
	}
	res := e.get()
	require.EqualValues(t, 1513, res.Used)
	e.requireParts(res, want)

	// Folders with everything below; files by what they are now.
	require.Equal(t, []string{"cloudreve://my/A%20%26%20B 1404", "cloudreve://my/A%20%26%20B/50%25%20%C3%A4 1089"}, e.names(res.Folders))
	require.Equal(t, 6, res.Folders[0].Count)
	require.Equal(t, e.id(a), res.Folders[0].ID)
	require.Equal(t, "cloudreve://my/A%20%26%20B/50%25%20%C3%A4/film.mp4 1000", e.names(res.Files)[0])
	require.Len(t, res.Files, 7)
	for _, item := range append(res.Folders, res.Files...) {
		_, err = fs.NewUriFromString(item.Path)
		require.NoError(t, err)
	}

	// The whole folder and a file in the trash, and what others have in theirs.
	m := manager.NewFileManager(e.dep, e.owner)
	require.NoError(t, m.Delete(e.ctx, []*fs.URI{e.uri("cloudreve://my/A%20%26%20B"), e.uri("cloudreve://my/one.JPG")}))
	require.NoError(t, e.dep.FileClient().SoftDelete(e.ctx, e.file(foreign, "gone.mp4", 8888)))
	res = e.get()
	require.EqualValues(t, 1513, res.Used)
	e.requireParts(res, map[string]SpacePart{"image": {Files: 1}, "document": {Files: 1}, "uploads": {Size: 9, Files: 1},
		"trash": {Size: 1504, Files: 7}})
	require.Empty(t, res.Folders)
	require.Empty(t, res.Files)
	require.Empty(t, res.Versions)
}

func TestSpaceOlderVersions(t *testing.T) {
	e := newSpaceEnv(t)
	e.file(e.root, "plain.txt", 5)
	e.file(e.root, "versions.txt", 10, 20, 40)
	// What has no current version keeps everything it has.
	e.file(e.root, "lost.txt", 70).Update().ClearPrimaryEntity().ExecX(e.ctx)

	res := e.get()
	require.Equal(t, []string{"cloudreve://my/versions.txt 30"}, e.names(res.Versions))
	require.Equal(t, 2, res.Versions[0].Count)
	e.requireParts(res, map[string]SpacePart{"document": {Size: 115, Files: 4}, "versions": {Size: 30, Files: 1}})
}

// Lists have the biggest, also when there are more than one statement reads, and stay as they are.
func TestSpaceTopIsOneSnapshot(t *testing.T) {
	e := newSpaceEnv(t)
	for i := range 12 * spaceTop {
		e.file(e.root, fmt.Sprintf("%05d.bin", i), int64(i+1))
	}
	for i := range spaceTop + 20 {
		e.file(e.folder(e.root, fmt.Sprintf("folder %d", i)), "a.bin", 1, 1)
	}
	res := e.get()
	for _, list := range [][]SpaceItem{res.Folders, res.Files, res.Versions} {
		require.Len(t, list, spaceTop)
		require.Len(t, lo.UniqBy(list, func(i SpaceItem) string { return i.ID }), spaceTop)
	}
	for i, item := range res.Files {
		require.EqualValues(t, 12*spaceTop-i, item.Size)
	}

	e.file(e.root, "bigger.bin", 1<<30)
	kept, err := (&SpaceService{}).Get(e.as(e.owner))
	require.NoError(t, err)
	require.Equal(t, res, kept)
	require.Equal(t, "bigger.bin", e.get().Files[0].Name)
}

// An account sees nothing of others, also not of the folders they shared with it.
func TestSpaceOnlyOwn(t *testing.T) {
	e := newSpaceEnv(t)
	e.file(e.folder(e.root, "Secret"), "a.txt", 5, 6)
	res, err := (&SpaceService{Refresh: true}).Get(e.as(e.member))
	require.NoError(t, err)
	require.Empty(t, append(append(res.Folders, res.Files...), res.Versions...))
}

// The count goes on for a request that did not wait for it, once for all, and ends when nobody asks.
func TestSpaceEndsWhenNobodyAsks(t *testing.T) {
	e := newSpaceEnv(t)
	for i := range 3 * inventory.SpaceStep {
		e.file(e.root, fmt.Sprint(i, ".txt"), 1)
	}
	wait, left := spaceWait, spaceLeft
	t.Cleanup(func() { spaceWait, spaceLeft = wait, left })
	spaceWait, spaceLeft = 20*time.Millisecond, 50*time.Millisecond
	ask := func() *spaceSlot {
		res, err := (&SpaceService{}).Get(e.as(e.owner))
		require.NoError(t, err)
		require.True(t, res.Counting)
		spaceMu.Lock()
		defer spaceMu.Unlock()
		return spaceSlots[e.owner.ID]
	}
	var slot *spaceSlot
	var queries atomic.Int32
	e.onFiles(func([]*ent.File) { queries.Add(1) })
	func() {
		spaceTurn.Lock()
		defer spaceTurn.Unlock()
		slot = ask()
		require.Same(t, slot, ask())
		time.Sleep(2 * spaceLeft)
		queries.Store(0)
	}()
	<-slot.done
	require.ErrorIs(t, slot.err, context.Canceled)
	require.Zero(t, queries.Load(), "after it waited for another count")

	// Also when the server stops.
	server, stop := spaceServer, stopSpace
	defer func() { spaceServer, stopSpace = server, stop }()
	spaceServer, stopSpace = context.WithCancel(e.ctx)
	spaceWait, spaceLeft = wait, left
	StopSpace()
	_, err := (&SpaceService{}).Get(e.as(e.owner))
	require.Error(t, err)
	require.Zero(t, queries.Load())
	spaceServer, stopSpace = server, stop

	// The next one starts anew.
	spaceWait, spaceLeft = wait, left
	require.Len(t, e.get().Files, 3*inventory.SpaceStep)
}

// With SQLite a count reads through a read-only connection of its own, and finds the same.
func TestSpaceOwnReader(t *testing.T) {
	e := newSpaceEnv(t)
	e.file(e.folder(e.root, "b"), "a.txt", 5)
	res := e.get()
	e.requireParts(res, map[string]SpacePart{"document": {Size: 5, Files: 2}}) // with the empty Shared/doc.txt
	require.Equal(t, []string{"cloudreve://my/b/a.txt 5"}, e.names(res.Files))
	many := e.folder(e.root, "many")
	for i := range 2*inventory.SpaceReaderStep + 1 {
		e.file(many, fmt.Sprint(i, ".bin"), 1)
	}
	e.requireParts(e.get(), map[string]SpacePart{"document": {Size: 5, Files: 2},
		"other": {Size: 2*inventory.SpaceReaderStep + 1, Files: 2*inventory.SpaceReaderStep + 1}})

	reader, shared := spaceClient(e.ctx, e.dep)
	require.False(t, shared)
	require.NotSame(t, e.client, reader)
	again, _ := spaceClient(e.ctx, e.dep)
	require.Same(t, reader, again, "one for each database")
	require.ErrorContains(t, reader.File.Create().SetName("x").SetType(int(types.FileTypeFile)).SetOwnerID(e.owner.ID).
		Exec(e.ctx), "readonly", "it only reads")

	// Closed before the database as the server stops, and none opened after it.
	server, stop := spaceServer, stopSpace
	defer func() { spaceServer, stopSpace = server, stop }()
	spaceServer, stopSpace = context.WithCancel(e.ctx)
	StopSpace()
	_, err := reader.File.Query().Count(e.ctx)
	require.Error(t, err, "closed")
	after, shared := spaceClient(spaceServer, e.dep)
	require.True(t, shared)
	require.Same(t, e.client, after)
}

// A file that is moved while it counts counts once.
func TestSpaceMovedMeanwhile(t *testing.T) {
	e := newSpaceEnv(t)
	later := e.folder(e.root, "a")
	f := e.file(e.folder(e.root, "b"), "a.txt", 5)
	moves := 0
	e.onFiles(func(files []*ent.File) {
		if moves == 0 && lo.ContainsBy(files, func(found *ent.File) bool { return found.ID == f.ID && found.Name != "" }) {
			moves++
			f.Update().SetParent(later).ExecX(e.ctx)
		}
	})
	e.client.User.UpdateOneID(e.owner.ID).SetStorage(5).ExecX(e.ctx)
	res, err := (&SpaceService{}).Get(e.as(e.owner))
	require.NoError(t, err)
	require.Equal(t, 1, moves)
	e.requireParts(res, map[string]SpacePart{"document": {Size: 5, Files: 2}})
}

// What others have in the trash is read up to a limit; own entries do not count for it.
func TestSpaceTrashLimit(t *testing.T) {
	e := newSpaceEnv(t)
	limit := spaceForeign
	t.Cleanup(func() { spaceForeign = limit })
	spaceForeign = 3 * inventory.SpaceStep
	trash := func(u *ent.User, n int) {
		for range n {
			e.client.File.Create().SetName(uuid.Must(uuid.NewV4()).String()).SetType(int(types.FileTypeFile)).
				SetOwnerID(u.ID).SaveX(e.ctx)
		}
	}
	trash(e.owner, 10*inventory.SpaceStep)
	res := e.get()
	require.False(t, res.TrashPartial)
	require.Equal(t, 10*inventory.SpaceStep, res.Parts[len(spaceParts)-1].Files)

	queries := 0
	e.onFiles(func([]*ent.File) { queries++ })
	e.client.File.Delete().Where(file.FileChildrenIsNil(), file.NameNEQ("")).ExecX(e.ctx)
	trash(e.outsider, 30*inventory.SpaceStep)
	res, err := (&SpaceService{Refresh: true}).Get(e.as(e.owner))
	require.NoError(t, err)
	require.True(t, res.TrashPartial)
	require.Less(t, queries, 15, "however much others have there")
}

func TestSpaceShowsADifference(t *testing.T) {
	e := newSpaceEnv(t)
	e.file(e.root, "a.txt", 5)
	for counter, part := range map[int64]*SpacePart{5: nil, 12: {Kind: "uncounted", Size: 7}, 2: nil} {
		e.client.User.UpdateOneID(e.owner.ID).SetStorage(counter).ExecX(e.ctx)
		res, err := (&SpaceService{Refresh: true}).Get(e.as(e.owner))
		require.NoError(t, err)
		last := res.Parts[len(res.Parts)-1]
		if part == nil {
			require.Equal(t, "trash", last.Kind)
		} else {
			require.Equal(t, *part, last)
		}
		// More than is used was counted while something changed: not kept.
		spaceMu.Lock()
		require.Equal(t, counter >= 5, spaceSlots[e.owner.ID] != nil)
		spaceMu.Unlock()
	}
}
