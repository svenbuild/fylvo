package dbfs

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/cloudreve/Cloudreve/v4/pkg/serializer"
	"github.com/stretchr/testify/require"
)

// Fylvo: names that are taken in the destination of a move or copy.

func (e *sharedFolderEnv) moveOrCopyWith(f fs.FileSystem, raws []string, dst string, isCopy bool, resolution string, report bool) error {
	uris := make([]*fs.URI, 0, len(raws))
	for _, raw := range raws {
		uris = append(uris, e.uri(raw))
	}
	_, err := f.MoveOrCopy(e.ctx, uris, e.uri(dst), isCopy, fs.WithOnConflict(resolution), fs.WithReportConflicts(report))
	return err
}

func (e *sharedFolderEnv) requireNames(raw string, want ...string) {
	e.t.Helper()
	names, err := e.names(e.as(e.owner), e.uri(raw))
	require.NoError(e.t, err)
	require.ElementsMatch(e.t, want, names)
}

func (e *sharedFolderEnv) trashNames() []string {
	_, res, err := e.as(e.owner).List(e.ctx, e.uri("cloudreve://trash"), fs.WithPageSize(100), WithFilePublicMetadata())
	require.NoError(e.t, err)
	names := make([]string, 0, len(res.Files))
	for _, file := range res.Files {
		names = append(names, file.DisplayName())
	}
	return names
}

func (e *sharedFolderEnv) id(raw string) int {
	file, err := e.as(e.owner).Get(e.ctx, e.uri(raw))
	require.NoError(e.t, err)
	return file.ID()
}

func TestMoveReportsTakenNamesAndChangesNothing(t *testing.T) {
	for _, isCopy := range []bool{false, true} {
		e := newSharedFolderEnv(t)
		e.upload(e.as(e.owner), "cloudreve://my/Private/DOC.txt", 1)
		e.upload(e.as(e.owner), "cloudreve://my/Private/free.txt", 1)
		sources := []string{"cloudreve://my/Private/free.txt", "cloudreve://my/Private/DOC.txt"}

		err := e.moveOrCopyWith(e.as(e.owner), sources, "cloudreve://my/Shared", isCopy, "", true)
		requireCode(t, err, serializer.CodeNameTakenBatch)
		var taken *fs.NameTakenError
		require.ErrorAs(t, err, &taken)
		require.Equal(t, &fs.NameTakenError{Names: []string{"DOC.txt"}, Total: 1}, taken)
		e.requireNames("cloudreve://my/Shared", "sub", "doc.txt")
		e.requireNames("cloudreve://my/Private", "secret.txt", "DOC.txt", "free.txt")

		// Old clients get the error they know.
		requireCode(t, e.moveOrCopyWith(e.as(e.owner), sources, "cloudreve://my/Shared", isCopy, "", false), serializer.CodeNameCaseTaken)
		// Without a clash the report changes nothing.
		require.NoError(t, e.moveOrCopyWith(e.as(e.owner), sources[:1], "cloudreve://my/Shared", isCopy, "", true))
	}
}

func TestMoveReportsAllTakenNames(t *testing.T) {
	e := newSharedFolderEnv(t)
	sources := make([]string, 0)
	for i := 0; i < 25; i++ {
		e.upload(e.as(e.owner), fmt.Sprintf("cloudreve://my/Shared/%d.txt", i), 0)
		e.upload(e.as(e.owner), fmt.Sprintf("cloudreve://my/Private/%d.txt", i), 0)
		sources = append(sources, fmt.Sprintf("cloudreve://my/Private/%d.txt", i))
	}
	err := e.moveOrCopyWith(e.as(e.owner), sources, "cloudreve://my/Shared", false, "", true)
	var taken *fs.NameTakenError
	require.True(t, errors.As(err, &taken))
	require.Len(t, taken.Names, 25)
	require.Equal(t, 25, taken.Total)
}

func TestMoveKeepsBoth(t *testing.T) {
	e := newSharedFolderEnv(t)
	owner := e.as(e.owner)
	e.upload(owner, "cloudreve://my/Private/doc.txt", 1)
	e.upload(owner, "cloudreve://my/Private/a.txt", 1)
	e.mkdir(owner, "cloudreve://my/Private/sub")
	e.mkdir(owner, "cloudreve://my/Private/deep")
	e.upload(owner, "cloudreve://my/Private/deep/a.txt", 1)
	e.upload(owner, "cloudreve://my/Shared/Doc (1).txt", 1)
	moved := e.id("cloudreve://my/Private/doc.txt")

	// Two sources with one name are a conflict too.
	require.NoError(t, e.moveOrCopyWith(owner, []string{"cloudreve://my/Private/doc.txt", "cloudreve://my/Private/a.txt",
		"cloudreve://my/Private/deep/a.txt", "cloudreve://my/Private/sub"}, "cloudreve://my/Shared", false, fs.ConflictKeepBoth, true))
	e.requireNames("cloudreve://my/Shared", "sub", "sub (1)", "doc.txt", "Doc (1).txt", "doc (2).txt", "a.txt", "a (1).txt")
	e.requireNames("cloudreve://my/Private", "secret.txt", "deep")
	require.Equal(t, moved, e.id("cloudreve://my/Shared/doc (2).txt"))
	require.Empty(t, e.trashNames())
}

func TestCopyInTheSameFolderIsNumbered(t *testing.T) {
	e := newSharedFolderEnv(t)
	e.mkdir(e.as(e.owner), "cloudreve://my/Shared/v1.2")
	e.upload(e.as(e.owner), "cloudreve://my/Shared/v1.2/inside.txt", 1)
	e.upload(e.as(e.owner), "cloudreve://my/Shared/.env", 1)
	sources := []string{"cloudreve://my/Shared/doc.txt", "cloudreve://my/Shared/v1.2", "cloudreve://my/Shared/.env"}

	require.NoError(t, e.moveOrCopyWith(e.as(e.owner), sources, "cloudreve://my/Shared", true, fs.ConflictKeepBoth, false))
	e.requireNames("cloudreve://my/Shared", "sub", "doc.txt", "doc (1).txt", "v1.2", "v1.2 (1)", ".env", ".env (1)")
	e.requireNames("cloudreve://my/Shared/v1.2 (1)", "inside.txt")

	// A file is not replaced by its own copy.
	require.NoError(t, e.moveOrCopyWith(e.as(e.owner), sources[:1], "cloudreve://my/Shared", true, fs.ConflictReplace, false))
	require.NoError(t, e.moveOrCopyWith(e.as(e.owner), sources[:1], "cloudreve://my/Shared", true, fs.ConflictSkip, false))
	require.NoError(t, e.moveOrCopyWith(e.as(e.editor), []string{e.shared("/doc.txt").String()}, e.shared("").String(), true, fs.ConflictKeepBoth, false))
	e.requireNames("cloudreve://my/Shared", "sub", "doc.txt", "doc (1).txt", "doc (2).txt", "doc (3).txt", "v1.2", "v1.2 (1)", ".env", ".env (1)")
	require.Empty(t, e.trashNames())
}

func TestMoveInPlaceIsNoConflict(t *testing.T) {
	e := newSharedFolderEnv(t)
	e.upload(e.as(e.owner), "cloudreve://my/Private/doc.txt", 1)
	for _, resolution := range []string{fs.ConflictReplace, fs.ConflictKeepBoth, fs.ConflictSkip, ""} {
		require.NoError(t, e.moveOrCopyWith(e.as(e.owner), []string{"cloudreve://my/Shared/doc.txt"}, "cloudreve://my/Shared", false, resolution, true))
	}
	// Together with a file of that name from elsewhere: neither is lost.
	require.NoError(t, e.moveOrCopyWith(e.as(e.owner), []string{"cloudreve://my/Private/doc.txt", "cloudreve://my/Shared/doc.txt"},
		"cloudreve://my/Shared", false, fs.ConflictReplace, true))
	e.requireNames("cloudreve://my/Shared", "sub", "doc.txt", "doc (1).txt")
	require.Empty(t, e.trashNames())
}

func TestMoveSkipsTakenNames(t *testing.T) {
	e := newSharedFolderEnv(t)
	e.upload(e.as(e.owner), "cloudreve://my/Private/doc.txt", 1)
	e.upload(e.as(e.owner), "cloudreve://my/Private/free.txt", 1)
	require.NoError(t, e.moveOrCopyWith(e.as(e.owner), []string{"cloudreve://my/Private/doc.txt", "cloudreve://my/Private/free.txt"},
		"cloudreve://my/Shared", false, fs.ConflictSkip, true))
	e.requireNames("cloudreve://my/Shared", "sub", "doc.txt", "free.txt")
	e.requireNames("cloudreve://my/Private", "secret.txt", "doc.txt")
}

func TestMoveAndCopyReplaceThroughTheTrash(t *testing.T) {
	for _, isCopy := range []bool{false, true} {
		e := newSharedFolderEnv(t)
		owner := e.as(e.owner)
		e.upload(owner, "cloudreve://my/Private/DOC.txt", 3)
		e.mkdir(owner, "cloudreve://my/Private/sub")
		old := e.id("cloudreve://my/Shared/doc.txt")

		// The folder does not replace the folder of its name.
		require.NoError(t, e.moveOrCopyWith(owner, []string{"cloudreve://my/Private/DOC.txt", "cloudreve://my/Private/sub"},
			"cloudreve://my/Shared", isCopy, fs.ConflictReplace, true))
		e.requireNames("cloudreve://my/Shared", "sub", "sub (1)", "DOC.txt")
		require.Equal(t, []string{"doc.txt"}, e.trashNames())

		// The old one can be restored to its place.
		_, res, err := owner.List(e.ctx, e.uri("cloudreve://trash"), fs.WithPageSize(10))
		require.NoError(t, err)
		require.Equal(t, old, res.Files[0].ID())
		require.NoError(t, e.as(e.owner).SoftDelete(e.ctx, e.uri("cloudreve://my/Shared/DOC.txt")))
		require.NoError(t, e.as(e.owner).Restore(e.ctx, res.Files[0].Uri(false)))
		require.Equal(t, old, e.id("cloudreve://my/Shared/doc.txt"))
	}
}

func TestRestoreByMoveKeepsBoth(t *testing.T) {
	e := newSharedFolderEnv(t)
	owner := e.as(e.owner)
	require.NoError(t, owner.SoftDelete(e.ctx, e.uri("cloudreve://my/Shared/doc.txt")))
	e.upload(owner, "cloudreve://my/Shared/doc.txt", 2)
	_, res, err := owner.List(e.ctx, e.uri("cloudreve://trash"), fs.WithPageSize(10))
	require.NoError(t, err)

	err = e.moveOrCopyWith(e.as(e.owner), []string{res.Files[0].Uri(false).String()}, "cloudreve://my/Shared", false, "", true)
	requireCode(t, err, serializer.CodeNameTakenBatch)
	require.NoError(t, e.moveOrCopyWith(e.as(e.owner), []string{res.Files[0].Uri(false).String()}, "cloudreve://my/Shared", false, fs.ConflictKeepBoth, true))
	e.requireNames("cloudreve://my/Shared", "sub", "doc.txt", "doc (1).txt")
	require.Empty(t, e.trashNames())
}

func TestConflictsChangeNoPermission(t *testing.T) {
	e := newSharedFolderEnv(t)
	e.upload(e.as(e.owner), "cloudreve://my/Shared/sub/doc.txt", 1)
	for _, u := range []string{"reader", "outsider"} {
		member := map[string]fs.FileSystem{"reader": e.as(e.reader), "outsider": e.as(e.outsider)}[u]
		for _, resolution := range []string{fs.ConflictReplace, fs.ConflictKeepBoth, ""} {
			err := e.moveOrCopyWith(member, []string{e.shared("/sub/doc.txt").String()}, e.shared("").String(), false, resolution, true)
			require.Error(t, err, u)
			var taken *fs.NameTakenError
			require.False(t, errors.As(err, &taken), u)
		}
	}
	e.requireNames("cloudreve://my/Shared", "sub", "doc.txt")

	// A member who may edit may also delete, into the trash of the owner.
	require.NoError(t, e.moveOrCopyWith(e.as(e.editor), []string{e.shared("/sub/doc.txt").String()}, e.shared("").String(), false, fs.ConflictReplace, true))
	e.requireNames("cloudreve://my/Shared", "sub", "doc.txt")
	require.Equal(t, []string{"doc.txt"}, e.trashNames())
}

func TestReplaceStopsAtALockedFile(t *testing.T) {
	e := newSharedFolderEnv(t)
	owner := e.as(e.owner)
	e.upload(owner, "cloudreve://my/Private/DOC.txt", 3)
	_, err := owner.Lock(e.ctx, -1, e.reload(e.owner), true, fs.LockApp(fs.ApplicationViewer), e.uri("cloudreve://my/Shared/doc.txt"), "")
	require.NoError(t, err)

	err = e.moveOrCopyWith(e.as(e.owner), []string{"cloudreve://my/Private/DOC.txt"}, "cloudreve://my/Shared", false, fs.ConflictReplace, true)
	requireCode(t, err, serializer.CodeLockConflict)
	e.requireNames("cloudreve://my/Shared", "sub", "doc.txt")
	require.Empty(t, e.trashNames())
}

func TestReplaceOnlyNamesThatWereAskedAbout(t *testing.T) {
	for _, isCopy := range []bool{false, true} {
		e := newSharedFolderEnv(t)
		owner := e.as(e.owner)
		sources := []string{"cloudreve://my/Private/new.txt", "cloudreve://my/Private/DOC.txt", "cloudreve://my/Private/sub"}
		e.upload(owner, sources[0], 1)
		e.upload(owner, sources[1], 1)
		e.mkdir(owner, sources[2])
		// Taken since the user was asked about doc.txt and sub.
		e.upload(owner, "cloudreve://my/Shared/new.txt", 2)
		replace := func(names []string) error {
			_, err := owner.MoveOrCopy(e.ctx, []*fs.URI{e.uri(sources[0]), e.uri(sources[1]), e.uri(sources[2])}, e.uri("cloudreve://my/Shared"), isCopy,
				fs.WithOnConflict(fs.ConflictReplace), fs.WithReplaceNames(names))
			return err
		}

		for _, names := range [][]string{{}, {"doc.txt", "sub"}, {"DOC.txt", "new.txt"}} {
			err := replace(names)
			requireCode(t, err, serializer.CodeNameTakenBatch)
			var taken *fs.NameTakenError
			require.ErrorAs(t, err, &taken)
			require.Equal(t, &fs.NameTakenError{Names: []string{"new.txt", "DOC.txt", "sub"}, Total: 3}, taken)
			e.requireNames("cloudreve://my/Shared", "sub", "doc.txt", "new.txt")
			e.requireNames("cloudreve://my/Private", "secret.txt", "DOC.txt", "new.txt", "sub")
			require.Empty(t, e.trashNames())
		}

		// The names of the answer, in any spelling, and more than are taken.
		require.NoError(t, replace([]string{"NEW.txt", "doc.txt", "sub", "other.txt"}))
		e.requireNames("cloudreve://my/Shared", "sub", "sub (1)", "DOC.txt", "new.txt")
		require.ElementsMatch(t, []string{"doc.txt", "new.txt"}, e.trashNames())
	}
}

func TestNamesNumberedInTheActionNeedNoQuestion(t *testing.T) {
	e := newSharedFolderEnv(t)
	owner := e.as(e.owner)
	sources := []*fs.URI{e.uri("cloudreve://my/Private/sub"), e.uri("cloudreve://my/Private/sub (1)")}
	for _, source := range sources {
		e.mkdir(owner, source.String())
	}
	_, err := owner.MoveOrCopy(e.ctx, sources, e.uri("cloudreve://my/Shared"), false,
		fs.WithOnConflict(fs.ConflictReplace), fs.WithReplaceNames([]string{"sub"}))
	require.NoError(t, err)
	e.requireNames("cloudreve://my/Shared", "doc.txt", "sub", "sub (1)", "sub (1) (1)")
}

func TestNumberedNamesFit(t *testing.T) {
	for _, length := range []int{1, 100, 245, 250, 251, 254} {
		ext := "." + strings.Repeat("e", length-1)
		name := strings.Repeat("ü", (maxNameLength-length)/2) + ext
		seen := map[string]bool{name: true}
		for _, i := range []int{1, 2, 10, 100} {
			numbered := numberedName(name, ext, i)
			require.NoError(t, validateFileName(numbered), numbered)
			require.True(t, utf8.ValidString(numbered))
			require.False(t, seen[numbered], "names differ")
			seen[numbered] = true
			if length <= 245 {
				require.True(t, strings.HasSuffix(numbered, fmt.Sprintf(" (%d)%s", i, ext)))
			}
		}
	}
}

func TestKeepBothWithALongExtension(t *testing.T) {
	e := newSharedFolderEnv(t)
	name := "a." + strings.Repeat("e", 253)
	e.upload(e.as(e.owner), "cloudreve://my/Shared/"+name, 1)
	require.NoError(t, e.moveOrCopyWith(e.as(e.owner), []string{"cloudreve://my/Shared/" + name}, "cloudreve://my/Shared", true, fs.ConflictKeepBoth, false))
	e.requireNames("cloudreve://my/Shared", "sub", "doc.txt", name, name[:251]+" (1)")
}
