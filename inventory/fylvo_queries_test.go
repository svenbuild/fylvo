package inventory

import (
	"context"
	"fmt"
	"math/rand"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/enttest"
	"github.com/cloudreve/Cloudreve/v4/ent/file"
	"github.com/cloudreve/Cloudreve/v4/ent/user"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/boolset"
	"github.com/cloudreve/Cloudreve/v4/pkg/conf"
	"github.com/cloudreve/Cloudreve/v4/pkg/hashid"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/stretchr/testify/require"
)

type queryEnv struct {
	t      *testing.T
	ctx    context.Context
	client *ent.Client
	// watched is the same database and remembers its queries.
	watched *ent.Client
	queries []string
	hasher  hashid.Encoder
	users   []*ent.User
	root    *ent.File
}

func newQueryEnv(t *testing.T) *queryEnv {
	e := &queryEnv{t: t, ctx: context.Background()}
	e.client = enttest.Open(t, "sqlite3", filepath.Join(t.TempDir(), "queries.db"), enttest.WithOptions(ent.Log(func(a ...any) {
		e.queries = append(e.queries, fmt.Sprint(a...))
	})))
	t.Cleanup(func() { require.NoError(t, e.client.Close()) })
	e.watched = e.client.Debug()
	require.NoError(t, ensureIndexes(logging.NewConsoleLogger(logging.LevelError), e.client, e.ctx))
	var err error
	e.hasher, err = hashid.New("salt")
	require.NoError(t, err)
	group := e.client.Group.Create().SetName("G").SetPermissions(&boolset.BooleanSet{}).SaveX(e.ctx)
	for i := range 3 {
		e.users = append(e.users, e.client.User.Create().SetEmail(fmt.Sprintf("%d@example.com", i)).SetNick("n").SetGroupUsers(group.ID).SaveX(e.ctx))
	}
	e.root = e.client.File.Create().SetName("").SetOwnerID(e.users[0].ID).SetType(int(types.FileTypeFolder)).SaveX(e.ctx)
	return e
}

var loggedQuery = regexp.MustCompile(`query=(SELECT .*) args=\[`)

// plans runs do and returns how SQLite carries out each of its queries.
func (e *queryEnv) plans(do func()) string {
	e.queries = nil
	do()
	all := ""
	for _, logged := range e.queries {
		match := loggedQuery.FindStringSubmatch(logged)
		if match == nil {
			continue
		}
		rows, err := e.client.QueryContext(e.ctx, "EXPLAIN QUERY PLAN "+match[1], make([]any, strings.Count(match[1], "?"))...)
		require.NoError(e.t, err, match[1])
		for rows.Next() {
			var id, parent, unused int
			var detail string
			require.NoError(e.t, rows.Scan(&id, &parent, &unused, &detail))
			all += detail + "\n"
		}
		require.NoError(e.t, rows.Close())
	}
	require.NotEmpty(e.t, all)
	return all
}

// None of these reads all files, metadata or entries, in a database without statistics.
func TestFrequentQueriesReadNoWholeTable(t *testing.T) {
	e := newQueryEnv(t)
	files := NewFileClient(e.watched, conf.SQLiteDB, e.hasher)
	log := NewActivityClient(e.watched)
	folders := []*ent.File{e.root, {ID: 5}, {ID: 6}}
	list := func(args ListFileParameters, roots ...*ent.File) func() {
		return func() {
			args.PaginationArgs = &PaginationArgs{UseCursorPagination: true, PageSize: 100, OrderBy: file.FieldName}
			_, err := files.GetChildFiles(e.ctx, &args, e.users[0].ID, roots...)
			require.NoError(t, err)
		}
	}
	for name, c := range map[string]struct {
		do   func()
		want string
	}{
		"root folder":    {func() { _, _ = files.Root(e.ctx, e.users[0]) }, "file_file_children_name (file_children=? AND name=?)"},
		"folder by name": {list(ListFileParameters{}, e.root), "fylvo_file_type_name (file_children=? AND type=?)"},
		"trash":          {list(ListFileParameters{}, nil), "(file_children=? AND type=?"},
		"shared with me": {list(ListFileParameters{SharedWithMe: true}, nil), "fylvo_files_shortcuts (owner_id=? AND type=?)"},
		"search by name": {list(ListFileParameters{MixedType: true, Search: &SearchFileParameters{Name: []string{"a"}, CaseFolding: true}}, folders...),
			"file_file_children_name (file_children=? AND name>?)"},
		"search by tag": {list(ListFileParameters{MixedType: true, Search: &SearchFileParameters{Metadata: []MetadataFilter{{Key: "tag:x"}}}}, folders...),
			"fylvo_metadata_tags (name=?)"},
		"sign-ins of an account": {func() { _, _ = log.List(e.ctx, &ListActivityArgs{OwnerID: 1, Types: []int{30, 31, 36}}) },
			"fylvo_activities_account (owner_id=? AND type=?)"},
		"stale entities":   {func() { _, _ = files.StaleEntities(e.ctx) }, "USING INDEX fylvo_entities_stale"},
		"any stale entity": {func() { _, _ = files.HasStaleEntities(e.ctx) }, "INDEX fylvo_entities_stale"},
		"stale uploads":    {func() { _, _ = files.StaleUploads(e.ctx, time.Now()) }, "USING INDEX fylvo_entities_uploading"},
	} {
		plan := e.plans(c.do)
		require.Contains(t, plan, c.want, name)
		for _, table := range []string{"files", "metadata", "activities"} {
			require.NotContains(t, plan, "SCAN "+table, name)
		}
	}
}

// The log of an account has what it did and what happened to it, each entry once, newest first, page by page.
func TestActivityOfAnAccountPageByPage(t *testing.T) {
	e := newQueryEnv(t)
	random := rand.New(rand.NewSource(1))
	kinds := []int{1, 2, 12, 30, 31, 36, 37}
	type entry struct{ id, by, about, kind int }
	var entries []entry
	for range 400 {
		x := entry{by: random.Intn(4), about: random.Intn(4), kind: kinds[random.Intn(len(kinds))]}
		stm := e.client.Activity.Create().SetType(x.kind)
		if x.by > 0 {
			stm.SetUserID(x.by)
		}
		if x.about > 0 {
			stm.SetOwnerID(x.about)
		}
		x.id = stm.SaveX(e.ctx).ID
		entries = append(entries, x)
	}
	slices.Reverse(entries)
	log := NewActivityClient(e.client)
	for _, args := range []ListActivityArgs{{Account: 1}, {Account: 2, Types: []int{30, 31}}, {Account: 3, Types: []int{1, 37}}, {OwnerID: 1, Types: []int{30, 36}},
		{OwnerID: 2, Types: []int{12, 30}}, {Types: []int{37}}, {}, {Account: 99}} {
		for _, size := range []int{1, 7, 50} {
			var want, got []int
			for _, x := range entries {
				if (args.Account == 0 || x.by == args.Account || x.about == args.Account) && (args.OwnerID == 0 || x.about == args.OwnerID) &&
					(args.Types == nil || slices.Contains(args.Types, x.kind)) {
					want = append(want, x.id)
				}
			}
			page := args
			page.PageSize = size
			for {
				res, err := log.List(e.ctx, &page)
				require.NoError(t, err)
				require.LessOrEqual(t, len(res.Entries), size)
				for _, x := range res.Entries {
					got = append(got, x.ID)
				}
				if res.Next == 0 {
					break
				}
				page.Before = res.Next
			}
			require.Equal(t, want, got, "%+v, %d", args, size)
		}
	}
}

// The list of the admin has files only, in every order, and the used space of an account is that of all
// versions of its files, a version of two files twice.
func TestFilesOfAllAccountsAndUsedSpace(t *testing.T) {
	e := newQueryEnv(t)
	policy := e.client.StoragePolicy.Create().SetName("p").SetType("local").SaveX(e.ctx)
	add := func(owner int, name string, kind types.FileType, symbolic bool, size int64) *ent.File {
		return e.client.File.Create().SetName(name).SetOwnerID(e.users[owner].ID).SetType(int(kind)).SetIsSymbolic(symbolic).
			SetFileChildren(e.root.ID).SetSize(size).SaveX(e.ctx)
	}
	store := func(size int64, deleted bool, files ...*ent.File) {
		stm := e.client.Entity.Create().SetType(0).SetSource("x").SetSize(size).SetStoragePolicyID(policy.ID).AddFile(files...)
		if deleted {
			stm.SetDeletedAt(time.Now())
		}
		stm.SaveX(e.ctx)
	}
	b, a, c := add(0, "b", types.FileTypeFile, false, 5), add(0, "a", types.FileTypeFile, false, 9), add(1, "c", types.FileTypeFile, false, 7)
	folder := add(0, "folder", types.FileTypeFolder, false, 8)
	add(0, "link", types.FileTypeFile, true, 6)
	store(1, false, a)
	store(20, false, a, b)
	store(300, true, a)
	store(4000, false, c)
	store(50000, false, folder)

	files := NewFileClient(e.client, conf.SQLiteDB, e.hasher)
	for order, want := range map[string]string{file.FieldName: "a b c", file.FieldSize: "b c a", file.FieldID: "b a c"} {
		for _, dir := range []OrderDirection{OrderDirectionAsc, OrderDirectionDesc} {
			res, err := files.FlattenListFiles(e.ctx, &FlattenListFileParameters{PaginationArgs: &PaginationArgs{PageSize: 10, OrderBy: order, Order: dir}})
			require.NoError(t, err)
			names := make([]string, 0, 3)
			for _, f := range res.Files {
				names = append(names, f.Name)
			}
			if dir == OrderDirectionDesc {
				slices.Reverse(names)
			}
			require.Equal(t, want, strings.Join(names, " "), order)
			require.Equal(t, 3, res.TotalItems)
		}
	}

	users := NewUserClient(e.client)
	for owner, want := range []int64{41, 4000, 0} {
		sum, err := users.CalculateStorage(e.ctx, e.users[owner].ID)
		require.NoError(t, err)
		require.Equal(t, want, sum)
		require.Equal(t, want, e.client.User.Query().Where(user.ID(e.users[owner].ID)).OnlyX(e.ctx).Storage)
	}
}
