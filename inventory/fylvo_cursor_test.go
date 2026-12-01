package inventory

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/cloudreve/Cloudreve/v4/ent/enttest"
	"github.com/cloudreve/Cloudreve/v4/ent/file"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/boolset"
	"github.com/cloudreve/Cloudreve/v4/pkg/conf"
	"github.com/cloudreve/Cloudreve/v4/pkg/hashid"
	"github.com/stretchr/testify/require"
)

// Paging through a folder lists every entry exactly once, wherever the folders end on a page.
func TestCursorPaginationListsEverything(t *testing.T) {
	ctx := context.Background()
	client := enttest.Open(t, "sqlite3", filepath.Join(t.TempDir(), "cursor.db"))
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	hasher, err := hashid.New("salt")
	require.NoError(t, err)

	group := client.Group.Create().SetName("G").SetPermissions(&boolset.BooleanSet{}).SaveX(ctx)
	user := client.User.Create().SetEmail("a@example.com").SetNick("a").SetGroupUsers(group.ID).SaveX(ctx)
	root := client.File.Create().SetName("").SetOwnerID(user.ID).SetType(int(types.FileTypeFolder)).SaveX(ctx)
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	add := func(i int, name string, kind types.FileType) {
		at := start.Add(time.Duration(i/2) * time.Second) // pairs share a time
		client.File.Create().SetName(name).SetOwnerID(user.ID).SetParent(root).SetType(int(kind)).
			SetSize(int64(i / 3)).SetCreatedAt(at).SetUpdatedAt(at).SaveX(ctx)
	}
	const folders, filesBefore, filesAfter = 12, 9, 9
	for i := 0; i < folders; i++ {
		add(i, fmt.Sprintf("m-folder-%02d", i), types.FileTypeFolder)
	}
	for i := 0; i < filesBefore; i++ {
		add(i, fmt.Sprintf("a-file-%02d", i), types.FileTypeFile)
	}
	for i := 0; i < filesAfter; i++ {
		add(folders+i, fmt.Sprintf("z-file-%02d", i), types.FileTypeFile)
	}

	files := NewFileClient(client, conf.SQLiteDB, hasher)
	list := func(args ListFileParameters, size int, order string, dir OrderDirection) map[int]int {
		seen := map[int]int{}
		token := ""
		for page := 0; page < 100; page++ {
			args.PaginationArgs = &PaginationArgs{UseCursorPagination: true, PageToken: token, PageSize: size, OrderBy: order, Order: dir}
			res, err := files.GetChildFiles(ctx, &args, user.ID, root)
			require.NoError(t, err)
			require.LessOrEqual(t, len(res.Files), size)
			for _, f := range res.Files {
				seen[f.ID]++
			}
			if token = res.NextPageToken; token == "" {
				return seen
			}
		}
		t.Fatal("the listing does not end")
		return nil
	}

	for _, order := range []string{file.FieldName, file.FieldCreatedAt, file.FieldUpdatedAt, file.FieldSize, file.FieldID} {
		for _, dir := range []OrderDirection{OrderDirectionAsc, OrderDirectionDesc} {
			for size := 1; size <= folders+filesBefore+filesAfter+1; size++ {
				for _, c := range []struct {
					args ListFileParameters
					want int
				}{
					{ListFileParameters{}, folders + filesBefore + filesAfter},
					{ListFileParameters{MixedType: true}, folders + filesBefore + filesAfter},
					{ListFileParameters{FolderOnly: true}, folders},
				} {
					seen := list(c.args, size, order, dir)
					require.Len(t, seen, c.want, "%s %s size %d %+v", order, dir, size, c.args)
					for id, n := range seen {
						require.Equal(t, 1, n, "entry %d, %s %s size %d %+v", id, order, dir, size, c.args)
					}
				}
			}
		}
	}
}
