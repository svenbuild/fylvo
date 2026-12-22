package inventory

import (
	"context"
	"math/rand"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode"

	"github.com/cloudreve/Cloudreve/v4/ent/enttest"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/boolset"
	"github.com/cloudreve/Cloudreve/v4/pkg/conf"
	"github.com/cloudreve/Cloudreve/v4/pkg/hashid"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/stretchr/testify/require"
)

// CaseTwins finds the names a look at every name of the folder finds, whatever characters they have.
func TestCaseTwinsFindsWhatACompleteLookFinds(t *testing.T) {
	ctx := context.Background()
	client := enttest.Open(t, "sqlite3", filepath.Join(t.TempDir(), "twins.db"))
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	require.NoError(t, ensureIndexes(logging.NewConsoleLogger(logging.LevelError), client, ctx))
	hasher, err := hashid.New("salt")
	require.NoError(t, err)
	group := client.Group.Create().SetName("G").SetPermissions(&boolset.BooleanSet{}).SaveX(ctx)
	user := client.User.Create().SetEmail("a@example.com").SetNick("a").SetGroupUsers(group.ID).SaveX(ctx)
	folder := func(name string) int {
		return client.File.Create().SetName(name).SetOwnerID(user.ID).SetType(int(types.FileTypeFolder)).SaveX(ctx).ID
	}
	here, elsewhere := folder("here"), folder("elsewhere")

	// Characters with other spellings, some with three, some that only look alike, wildcards of LIKE,
	// an unassigned end of the plane, one above it, and broken bytes.
	parts := []string{"i", "I", "ı", "İ", "s", "S", "ſ", "\u00df", "\u1e9e", "k", "K", "\u212a", "ä", "Ä", "a\u0308", "ǆ", "ǅ", "Ǆ", "σ", "ς", "Σ",
		"µ", "μ", "Μ", "a", "A", "z", "Z", "{", "[", "@", "_", "%", "\\", " ", ".", "1", "\U00010428", "\U00010400", "😀",
		"\uffff", "\ufffd", "\x00", "\xff", "\xfe", "\ue000", "\ud7ff", "\u00ff", "Ÿ"}
	random := rand.New(rand.NewSource(1))
	names := map[string]bool{}
	for len(names) < 3000 {
		var b strings.Builder
		for range 1 + random.Intn(3) {
			b.WriteString(parts[random.Intn(len(parts))])
		}
		names[b.String()] = true
	}
	// Another spelling behind a zero byte, where SQLite stops to compare.
	for _, name := range []string{"a\x00b", "a\x00B", "A\x00ä", "a\x00Ä", "a\x00c"} {
		names[name] = true
	}
	// Long names, with many places where another spelling can start.
	long := strings.Repeat("Mississippi ", 20)
	for _, name := range []string{long, strings.ToUpper(long), strings.Replace(long, "s", "ſ", 7), long + "x", strings.Repeat("Ää", 120), strings.Repeat("ää", 120)} {
		names[name] = true
	}
	all := make([]string, 0, len(names))
	for name := range names {
		all = append(all, name)
		client.File.Create().SetName(name).SetOwnerID(user.ID).SetParentID(here).SetType(int(types.FileTypeFile)).SaveX(ctx)
		client.File.Create().SetName(name).SetOwnerID(user.ID).SetParentID(elsewhere).SetType(int(types.FileTypeFile)).SaveX(ctx)
	}
	client.File.Create().SetName("only elsewhere").SetOwnerID(user.ID).SetParentID(elsewhere).SetType(int(types.FileTypeFile)).SaveX(ctx)

	files := NewFileClient(client, conf.SQLiteDB, hasher)
	found := 0
	for _, name := range append(all, "ONLY ELSEWHERE", "not there") {
		var want []string
		for _, other := range all {
			if other != name && FoldName(other) == FoldName(name) {
				want = append(want, other)
			}
		}
		got, err := files.CaseTwins(ctx, here, name)
		require.NoError(t, err)
		slices.Sort(want)
		slices.Sort(got)
		require.Equal(t, len(want), len(got), "%q: %q, not %q", name, want, got)
		if len(want) > 0 {
			require.Equal(t, want, got, "%q", name)
			found += len(got)
		}
	}
	require.Greater(t, found, 1000)
}

// The other spellings of a character are those with the same upper case, as FoldName compares.
func TestFoldClassesAreComplete(t *testing.T) {
	for r := rune(0); r <= 0xFFFF; r++ {
		if upper := unicode.ToUpper(r); upper != r {
			require.Contains(t, foldClasses()[upper], r)
			require.Contains(t, foldClasses()[upper], upper)
			require.Equal(t, upper, unicode.ToUpper(upper), "%U", r)
		}
	}
}
