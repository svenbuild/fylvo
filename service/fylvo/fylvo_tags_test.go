package fylvo

import (
	"fmt"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/stretchr/testify/require"
)

// The tags of the side bar: only of the own files, only what is not in the trash (also not with a
// folder above), only public ones.
func TestListTagsCountsTheOwnLiveFiles(t *testing.T) {
	e := newActivityEnv(t)
	ctx := e.ctx
	root := e.client.File.Create().SetName("").SetOwnerID(e.outsider.ID).SetType(int(types.FileTypeFolder)).SaveX(ctx).ID
	add := func(owner, parent int, name string, kind types.FileType) int {
		stm := e.client.File.Create().SetName(name).SetOwnerID(owner).SetType(int(kind))
		if parent != 0 {
			stm.SetFileChildren(parent)
		}
		return stm.SaveX(ctx).ID
	}
	tag := func(file int, name, color string, public bool) {
		e.client.Metadata.Create().SetFileID(file).SetName(name).SetValue(color).SetIsPublic(public).SaveX(ctx)
	}

	u := e.outsider.ID
	deep := root
	for i := range 5 {
		deep = add(u, deep, fmt.Sprintf("Folder %d", i), types.FileTypeFolder)
	}
	trashed := add(u, 0, "2c1a3f1e-trash", types.FileTypeFolder)
	below := add(u, trashed, "below", types.FileTypeFolder)
	for i := range 1200 {
		file := add(u, []int{root, deep}[i%2], fmt.Sprintf("%d.txt", i), types.FileTypeFile)
		tag(file, "tag:Work", []string{"#111", "#222", "#222"}[i%3], true)
	}
	tag(deep, "tag:folder", "", true)
	for i, parent := range []int{0, trashed, below} {
		file := add(u, parent, fmt.Sprintf("gone %d", i), types.FileTypeFile)
		tag(file, "tag:Work", "#333", true)
		tag(file, "tag:only in the trash", "#333", true)
	}
	one := add(u, root, "one", types.FileTypeFile)
	tag(one, "tag:archive", "#b", true)
	tag(one, "tag:", "#b", true)
	tag(one, "tagged", "#b", true)
	tag(one, "tag:private", "#b", false)
	two := add(u, root, "two", types.FileTypeFile)
	tag(two, "tag:archive", "#a", true)
	tag(add(e.owner.ID, root, "of somebody else", types.FileTypeFile), "tag:foreign", "", true)

	got, err := ListTags(e.as(e.outsider))
	require.NoError(t, err)
	require.Equal(t, []TagResponse{
		{Name: "archive", Color: "#a", Count: 2}, // as many of each color: the first by name
		{Name: "folder", Count: 1},
		{Name: "Work", Color: "#222", Count: 1200},
	}, got)

	got, err = ListTags(e.as(e.member))
	require.NoError(t, err)
	require.Empty(t, got)
}
