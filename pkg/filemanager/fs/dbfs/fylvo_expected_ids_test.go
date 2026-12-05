package dbfs

import (
	"context"
	"fmt"
	"path"
	"testing"
	"time"

	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/cloudreve/Cloudreve/v4/pkg/serializer"
	"github.com/stretchr/testify/require"
)

// Fylvo: changes that name the file they mean by its id.

const (
	expDoc   = "cloudreve://my/Shared/doc.txt"
	expOther = "cloudreve://my/Shared/other.txt"
)

// changes are all changes of files that take ids.
var changes = map[string]func(ctx context.Context, f fs.FileSystem, uris []*fs.URI) error{
	"move": func(ctx context.Context, f fs.FileSystem, uris []*fs.URI) error {
		_, err := f.MoveOrCopy(ctx, uris, uris[0].DirUri().Join("sub"), false)
		return err
	},
	"copy": func(ctx context.Context, f fs.FileSystem, uris []*fs.URI) error {
		_, err := f.MoveOrCopy(ctx, uris, uris[0].DirUri().Join("sub"), true)
		return err
	},
	"trash": func(ctx context.Context, f fs.FileSystem, uris []*fs.URI) error {
		return f.SoftDelete(ctx, uris...)
	},
	"delete": func(ctx context.Context, f fs.FileSystem, uris []*fs.URI) error {
		_, _, err := f.Delete(ctx, uris)
		return err
	},
	"metadata": func(ctx context.Context, f fs.FileSystem, uris []*fs.URI) error {
		return f.PatchMetadata(ctx, uris, fs.MetadataPatch{Key: "tag:x", Value: "y"})
	},
	"rename": func(ctx context.Context, f fs.FileSystem, uris []*fs.URI) error {
		ae := serializer.NewAggregateError()
		for i, uri := range uris {
			if _, _, err := f.Rename(ctx, uri, fmt.Sprintf("renamed%d.txt", i)); err != nil {
				ae.Add(uri.String(), err)
			}
		}
		return ae.Aggregate()
	},
}

// expecting returns a context with the ids of files as a client listed them.
func (e *sharedFolderEnv) expecting(ids map[string]int) context.Context {
	expected := ExpectedIDs{}
	for raw, id := range ids {
		expected.Expect(e.uri(raw), id)
	}
	return WithExpectedIDs(e.ctx, expected)
}

// replace puts another file at doc.txt, as another client does, and returns its id.
func (e *sharedFolderEnv) replace(how string) int {
	switch how {
	case "renamed":
		require.NoError(e.t, e.rename(e.as(e.owner), expDoc, "before.txt"))
	case "moved":
		require.NoError(e.t, e.moveOrCopy(e.as(e.owner), []string{expDoc}, "cloudreve://my/Private", false))
	default:
		e.remove(how == "trashed", expDoc)
	}
	e.upload(e.as(e.owner), expDoc, 5)
	return e.id(expDoc)
}

// state is all there is to see of the file at a path.
func (e *sharedFolderEnv) state(raw string) string {
	file, err := e.as(e.owner).Get(e.ctx, e.uri(raw), WithFilePublicMetadata())
	require.NoError(e.t, err)
	return fmt.Sprint(file.ID(), file.Uri(false), file.Size(), file.Metadata())
}

func TestChangesRefuseAnotherFileAtTheAddress(t *testing.T) {
	for name, change := range changes {
		for _, how := range []string{"renamed", "deleted"} {
			t.Run(name+" "+how, func(t *testing.T) {
				e := newSharedFolderEnv(t)
				e.upload(e.as(e.owner), expOther, 1)
				ids := map[string]int{expDoc: e.id(expDoc), expOther: e.id(expOther)}
				other := e.state(expOther)
				e.replace(how)
				now := e.state(expDoc)

				err := change(e.expecting(ids), e.as(e.owner), []*fs.URI{e.uri(expDoc), e.uri(expOther)})
				var failed *serializer.AggregateError
				require.ErrorAs(t, err, &failed)
				require.Len(t, failed.Raw(), 1)
				requireCode(t, failed.Raw()[expDoc], serializer.CodeOtherFile)
				require.Equal(t, now, e.state(expDoc), "the other file is as it was")

				// The rest of the batch is done.
				e.requireDone(name, other)
			})
		}
	}
}

// requireDone checks that other.txt, as it was before, was changed, and doc.txt was not copied.
func (e *sharedFolderEnv) requireDone(change, before string) {
	switch change {
	case "copy":
		require.NotZero(e.t, e.id("cloudreve://my/Shared/sub/other.txt"))
		e.requireMissing("cloudreve://my/Shared/sub/doc.txt")
	case "metadata":
		require.NotEqual(e.t, before, e.state(expOther))
	default:
		e.requireMissing(expOther)
	}
}

// Two clients at once: one keeps deleting the file it listed, the other keeps replacing it.
func TestRacingDeletionNeverTakesAReplacement(t *testing.T) {
	e := newSharedFolderEnv(t)
	listed := e.id(expDoc)
	ctx := e.expecting(map[string]int{expDoc: listed})
	done, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-done:
				return
			default:
				_ = e.as(e.owner).SoftDelete(ctx, e.uri(expDoc))
			}
		}
	}()
	for i := 0; i < 40; i++ {
		_ = e.rename(e.as(e.owner), expDoc, fmt.Sprintf("old%d.txt", i))
		_ = e.tryUpload(e.as(e.owner), e.uri(expDoc), 1, nil)
	}
	close(done)
	<-stopped

	_, res, err := e.as(e.owner).List(e.ctx, e.uri("cloudreve://trash"), fs.WithPageSize(100))
	require.NoError(t, err)
	for _, file := range res.Files {
		require.Equal(t, listed, file.ID(), "only the listed file may be in the trash")
	}
}

func TestTrashNamesItsFile(t *testing.T) {
	e := newSharedFolderEnv(t)
	id := e.id(expDoc)
	e.remove(true, expDoc)
	inTrash := e.trashUri(e.as(e.owner), id)
	wrong, right := e.expecting(map[string]int{inTrash.String(): id + 1}), e.expecting(map[string]int{inTrash.String(): id})

	var failed *serializer.AggregateError
	require.ErrorAs(t, e.as(e.owner).Restore(wrong, inTrash), &failed)
	requireCode(t, failed.Raw()[inTrash.String()], serializer.CodeOtherFile)
	_, _, err := e.as(e.owner).Delete(wrong, []*fs.URI{inTrash})
	require.ErrorAs(t, err, &failed)
	requireCode(t, failed.Raw()[inTrash.String()], serializer.CodeOtherFile)

	// A file that took the name meanwhile stays; the restore fails as it did before.
	e.upload(e.as(e.owner), expDoc, 1)
	now := e.state(expDoc)
	require.Error(t, e.as(e.owner).Restore(right, inTrash))
	require.Equal(t, now, e.state(expDoc))
	e.remove(false, expDoc)

	require.NoError(t, e.as(e.owner).Restore(right, inTrash))
	require.Equal(t, id, e.id(expDoc))
	e.remove(true, expDoc)
	inTrash = e.trashUri(e.as(e.owner), id)
	_, _, err = e.as(e.owner).Delete(e.expecting(map[string]int{inTrash.String(): id}), []*fs.URI{inTrash})
	require.NoError(t, err)
	require.Empty(t, e.trashNames())

	// The root of the trash is no file, whatever its id.
	root := e.uri("cloudreve://trash")
	require.ErrorAs(t, e.as(e.owner).Restore(e.expecting(map[string]int{root.String(): 1}), root), &failed)
}

// The row of a shortcut is the shortcut, not the folder it leads to.
func TestShortcutsAreChangedByTheirOwnID(t *testing.T) {
	e := newSharedFolderEnv(t)
	link := "cloudreve://my/Link"
	_, err := e.as(e.editor).Create(e.ctx, e.uri(link), types.FileTypeFolder, WithSymbolicLink(),
		fs.WithMetadata(map[string]string{MetadataSharedRedirect: e.shared("").String(), MetadataSharedOwner: "x"}))
	require.NoError(t, err)
	file, err := e.as(e.editor).Get(e.ctx, e.uri(link))
	require.NoError(t, err)

	var failed *serializer.AggregateError
	err = e.as(e.editor).SoftDelete(e.expecting(map[string]int{link: e.id("cloudreve://my/Shared")}), e.uri(link))
	require.ErrorAs(t, err, &failed)
	requireCode(t, failed.Raw()[link], serializer.CodeOtherFile)
	require.NoError(t, e.as(e.editor).SoftDelete(e.expecting(map[string]int{link: file.ID()}), e.uri(link)))
	e.requireNames("cloudreve://my/Shared", "sub", "doc.txt")
}

// A version belongs to its file: another file at the path never gets or loses it.
func TestVersionsOfAnotherFileAreRefused(t *testing.T) {
	e := newSharedFolderEnv(t)
	version := types.EntityTypeVersion
	first, err := e.as(e.owner).Get(e.ctx, e.uri(expDoc), WithFileEntities())
	require.NoError(t, err)
	require.NoError(t, e.tryUploadVersion(e.as(e.owner), e.uri(expDoc), 20, &version))
	e.replace("renamed")
	now := e.state(expDoc)
	for _, remove := range []bool{false, true} {
		_, err := e.as(e.owner).VersionControl(e.ctx, e.uri(expDoc), first.PrimaryEntityID(), remove)
		requireCode(t, err, serializer.CodeEntityNotExist)
	}
	require.Equal(t, now, e.state(expDoc))
}

// A copy has the version of its source, so a save also names the file it replaces.
func TestSavesNameTheirFile(t *testing.T) {
	e := newSharedFolderEnv(t)
	save := func(id int, previous string) error {
		version := types.EntityTypeVersion
		session, err := e.as(e.owner).PrepareUpload(e.ctx, &fs.UploadRequest{Props: &fs.UploadProps{
			Uri: e.uri(expDoc), Size: 30, UploadSessionID: fmt.Sprint(time.Now().UnixNano()), ExpireAt: time.Now().Add(time.Hour),
			EntityType: &version, PreviousVersion: previous, PreviousRequired: previous != "", ExpectedFileID: id,
		}})
		if err == nil {
			_, err = e.as(e.owner).CompleteUpload(e.ctx, session)
		}
		return err
	}
	id, previous := e.id(expDoc), e.version(expDoc)
	owner := e.as(e.owner)
	require.NoError(t, e.moveOrCopy(owner, []string{expDoc}, "cloudreve://my/Private", true))
	require.NoError(t, e.rename(owner, expDoc, "before.txt"))
	require.NoError(t, e.moveOrCopy(owner, []string{"cloudreve://my/Private/doc.txt"}, "cloudreve://my/Shared", false))
	require.Equal(t, previous, e.version(expDoc), "the copy has the same version")
	require.NotEqual(t, id, e.id(expDoc))

	now := e.state(expDoc)
	requireCode(t, save(id, previous), serializer.CodeStaleVersion)
	requireCode(t, save(id, ""), serializer.CodeStaleVersion)
	requireCode(t, save(-1, ""), serializer.CodeStaleVersion)
	require.Equal(t, now, e.state(expDoc))
	require.NoError(t, save(e.id(expDoc), previous))
	require.NoError(t, save(e.id(expDoc), ""))
	// A client that names no file, as before.
	require.NoError(t, save(0, e.version(expDoc)))
}

// A member whose right is taken away in the same moment a file changes moves nothing at all.
func TestAChangeInAShareRefusesEverything(t *testing.T) {
	for _, name := range []string{"move", "copy"} {
		t.Run(name, func(t *testing.T) {
			e := newSharedFolderEnv(t)
			e.upload(e.as(e.owner), expOther, 1)
			other := e.state(expOther)
			doc, second := e.shared("/doc.txt"), e.shared("/"+path.Base(expOther))
			ctx := e.expecting(map[string]int{doc.String(): e.id(expDoc), second.String(): e.id(expOther)})
			slow := e.asInterleaved(e.editor, "doc.txt", func() { e.replace("renamed") })
			requireCode(t, changes[name](ctx, slow, []*fs.URI{doc, second}), serializer.CodeConflict)
			require.Equal(t, other, e.state(expOther))
		})
	}
}
