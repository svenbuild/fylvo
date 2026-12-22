package dbfs

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/file"
	"github.com/cloudreve/Cloudreve/v4/ent/metadata"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/cloudreve/Cloudreve/v4/pkg/serializer"
	"github.com/stretchr/testify/require"
)

// refused returns the addresses an error names.
func refused(t *testing.T, err error) []string {
	t.Helper()
	if err == nil {
		return nil
	}
	var ae *serializer.AggregateError
	require.True(t, errors.As(err, &ae), "%v", err)
	var paths []string
	for path := range ae.Raw() {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	return paths
}

// Fylvo: many files at once go to the trash, come back and are deleted like one by one: each with its own
// date and place, and one that is not there or whose place is taken does not hold up the others.
func TestManyFilesGoToTheTrashAndComeBack(t *testing.T) {
	e := newSharedFolderEnv(t)
	owner := e.as(e.owner)
	at := func(names ...string) *fs.URI { return e.uri("cloudreve://my").Join(names...) }
	folders := map[string]int{}
	for _, names := range [][]string{{"Many"}, {"Many", "A"}, {"Many", "B #1"}, {"Many", "B #1", "deep"}} {
		e.mkdir(owner, at(names...).String())
		f, err := e.as(e.owner).Get(e.ctx, at(names...))
		require.NoError(t, err)
		folders[at(names...).Path()] = f.ID()
	}
	day := time.Date(2020, 1, 1, 12, 0, 0, 0, time.UTC).Local()
	const count = 2200
	rows := make([]*ent.FileCreate, 0, count)
	place := func(i int) string { return []string{"/Many/A", "/Many/B #1", "/Many/B #1/deep"}[i%3] }
	for i := range count {
		rows = append(rows, e.client.File.Create().SetName(fmt.Sprintf("ä %d.txt", i)).SetOwnerID(e.owner.ID).
			SetType(int(types.FileTypeFile)).SetFileChildren(folders[place(i)]).SetUpdatedAt(day.Add(time.Duration(i)*time.Minute)))
	}
	files := e.client.File.CreateBulk(rows...).SaveX(e.ctx)
	uris := make([]*fs.URI, 0, count)
	for i := range count {
		uris = append(uris, at(append(strings.Split(place(i), "/")[1:], files[i].Name)...))
	}

	missing := at("Many", "A", "none.txt")
	err := owner.SoftDelete(e.ctx, append(slices.Clone(uris), missing)...)
	require.Equal(t, []string{missing.String()}, refused(t, err))
	require.Zero(t, e.client.File.Query().Where(file.FileChildrenIn(folders["/Many/A"], folders["/Many/B #1/deep"])).CountX(e.ctx))
	trashed := make([]*fs.URI, 0, count)
	for i, f := range files {
		now := e.client.File.Query().Where(file.ID(f.ID)).WithMetadata().OnlyX(e.ctx)
		require.Zero(t, now.FileChildren)
		require.True(t, now.UpdatedAt.After(day.AddDate(5, 0, 0)))
		if i%200 == 0 {
			values := map[string]string{}
			for _, item := range now.Edges.Metadata {
				require.True(t, item.IsPublic)
				values[item.Name] = item.Value
			}
			require.Len(t, values, 3)
			require.Equal(t, uris[i].Path(), e.uri(values[MetadataRestoreUri]).Path())
			kept, err := time.Parse(time.RFC3339Nano, values[MetadataRestoreModifiedAt])
			require.NoError(t, err)
			require.True(t, kept.Equal(f.UpdatedAt))
			require.NotEmpty(t, values[MetadataExpectedCollectTime])
		}
		trashed = append(trashed, newTrashUri(now.Name))
	}

	// The place of one is taken meanwhile, also in other case. The last 100 stay in the trash.
	e.client.File.Create().SetName("Ä 3.txt").SetOwnerID(e.owner.ID).SetType(int(types.FileTypeFile)).SetFileChildren(folders["/Many/A"]).SaveX(e.ctx)
	const back = count - 100
	err = e.as(e.owner).Restore(e.ctx, append(slices.Clone(trashed[:back]), newTrashUri("none"))...)
	require.ElementsMatch(t, []string{trashed[3].String(), newTrashUri("none").String()}, refused(t, err))
	for i, f := range files[:back] {
		now := e.client.File.GetX(e.ctx, f.ID)
		if i == 3 {
			require.Zero(t, now.FileChildren)
			continue
		}
		require.Equal(t, []any{f.Name, f.FileChildren}, []any{now.Name, now.FileChildren})
		require.True(t, now.UpdatedAt.Equal(f.UpdatedAt), f.Name)
	}
	require.Equal(t, 3*101, e.client.Metadata.Query().Where(metadata.NameHasPrefix(MetadataSysPrefix)).CountX(e.ctx))

	_, _, err = e.as(e.owner).Delete(e.ctx, append(slices.Clone(trashed[back:]), trashed[0]))
	require.Equal(t, []string{trashed[0].String()}, refused(t, err))
	require.Equal(t, count-100, e.client.File.Query().Where(file.NameHasPrefix("ä ")).CountX(e.ctx)+1)
	require.Equal(t, 1, e.client.File.Query().Where(file.FileChildrenIsNil(), file.NameNEQ("")).CountX(e.ctx))

	// Files of one folder move together.
	_, err = e.as(e.owner).MoveOrCopy(e.ctx, []*fs.URI{uris[0], uris[6], uris[9]}, e.uri("cloudreve://my/Many"), false)
	require.NoError(t, err)
	require.Equal(t, 3, e.client.File.Query().Where(file.FileChildren(folders["/Many"]), file.Type(int(types.FileTypeFile))).CountX(e.ctx))
}

// Fylvo: a file that is replaced by another one right after the files of a batch were read is refused, the
// rest is done.
func TestABatchRefusesWhatChangedAfterItWasRead(t *testing.T) {
	for name, change := range changes {
		if name == "rename" {
			continue // one by one
		}
		t.Run(name, func(t *testing.T) {
			e := newSharedFolderEnv(t)
			e.upload(e.as(e.owner), expOther, 1)
			ids := map[string]int{expDoc: e.id(expDoc), expOther: e.id(expOther)}
			other := e.state(expOther)
			now := ""
			slow := e.asInterleaved(e.owner, "doc.txt", func() {
				e.replace("renamed")
				now = e.state(expDoc)
			})
			err := change(e.expecting(ids), slow, []*fs.URI{e.uri(expDoc), e.uri(expOther)})
			require.NotEmpty(t, now)
			require.Equal(t, []string{expDoc}, refused(t, err))
			require.Equal(t, now, e.state(expDoc), "the other file is as it was")
			e.requireDone(name, other)
		})
	}
}

// Fylvo: metadata of many files is set and removed at once, private or not.
func TestMetadataOfManyFiles(t *testing.T) {
	e := newSharedFolderEnv(t)
	e.upload(e.as(e.owner), expOther, 1)
	uris := []*fs.URI{e.uri(expDoc), e.uri(expOther), e.uri("cloudreve://my/Shared/sub")}
	patch := func(metas ...fs.MetadataPatch) map[string]string {
		require.NoError(t, e.as(e.owner).PatchMetadata(e.ctx, uris, metas...))
		all := map[string]string{}
		for _, item := range e.client.Metadata.Query().Where(metadata.NameHasPrefix("tag:")).AllX(e.ctx) {
			all[fmt.Sprint(item.Name, " ", item.FileID)] = fmt.Sprint(item.Value, " ", item.IsPublic)
		}
		return all
	}
	want := func(values map[string]string) map[string]string {
		all := map[string]string{}
		for _, uri := range uris {
			for name, value := range values {
				all[fmt.Sprint(name, " ", e.id(uri.String()))] = value
			}
		}
		return all
	}
	require.Equal(t, want(map[string]string{"tag:a": "1 true", "tag:b": "2 false"}),
		patch(fs.MetadataPatch{Key: "tag:a", Value: "1"}, fs.MetadataPatch{Key: "tag:b", Value: "2", Private: true}))
	require.Equal(t, want(map[string]string{"tag:b": "3 true", "tag:c": " true"}),
		patch(fs.MetadataPatch{Key: "tag:a", Remove: true}, fs.MetadataPatch{Key: "tag:b", Value: "3"}, fs.MetadataPatch{Key: "tag:c"}))
	require.Equal(t, want(map[string]string{"tag:b": "3 true"}), patch(fs.MetadataPatch{Key: "tag:c", Remove: true}))
}

// Fylvo: a restored folder is there for the files after it, and not yet for those before it.
func TestRestoreKeepsTheOrderAroundFolders(t *testing.T) {
	e := newSharedFolderEnv(t)
	owner := e.as(e.owner)
	at := func(names ...string) *fs.URI { return e.uri("cloudreve://my").Join(names...) }
	e.mkdir(owner, at("A").String())
	ids := map[string]int{}
	for _, names := range [][]string{{"p"}, {"A", "x"}, {"A", "y"}, {"A", "z"}, {"q"}} {
		e.upload(owner, at(names...).String(), 1)
		ids[names[len(names)-1]] = e.id(at(names...).String())
	}
	ids["A"] = e.id(at("A").String())
	for _, names := range [][]string{{"p"}, {"A", "x"}, {"A", "y"}, {"A", "z"}, {"q"}, {"A"}} {
		require.NoError(t, e.as(e.owner).SoftDelete(e.ctx, at(names...)))
	}
	trash := func(name string) *fs.URI { return newTrashUri(e.client.File.GetX(e.ctx, ids[name]).Name) }
	x := trash("x")
	err := e.as(e.owner).Restore(e.ctx, trash("p"), x, trash("A"), trash("y"), trash("q"), trash("z"))
	require.Equal(t, []string{x.String()}, refused(t, err))
	for name, id := range ids {
		require.Equal(t, name == "x", e.client.File.GetX(e.ctx, id).FileChildren == 0, name)
	}
}

// Fylvo: two entries of the trash with one name (left over when a folder was removed) are looked up as always.
func TestABatchDoesNotChooseBetweenTwoOfOneName(t *testing.T) {
	e := newSharedFolderEnv(t)
	add := func(name string) int {
		return e.client.File.Create().SetName(name).SetOwnerID(e.owner.ID).SetType(int(types.FileTypeFile)).SaveX(e.ctx).ID
	}
	first, second, other := add("a.txt"), add("a.txt"), add("b.txt")
	_, _, err := e.as(e.owner).Delete(e.ctx, []*fs.URI{newTrashUri("a.txt"), newTrashUri("b.txt")})
	require.NoError(t, err)
	require.False(t, e.client.File.Query().Where(file.IDIn(first, other)).ExistX(e.ctx))
	require.True(t, e.client.File.Query().Where(file.ID(second)).ExistX(e.ctx))
}
