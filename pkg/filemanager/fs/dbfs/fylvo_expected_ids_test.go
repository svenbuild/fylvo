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

// Where no id is expected the whole change fails, as before.
func TestChangesWithoutIDsFailAsBeforeWhenAFileChanges(t *testing.T) {
	for _, name := range []string{"move", "trash", "delete", "metadata"} {
		t.Run(name, func(t *testing.T) {
			e := newSharedFolderEnv(t)
			e.upload(e.as(e.owner), expOther, 1)
			other := e.state(expOther)
			slow := e.asInterleaved(e.owner, "doc.txt", func() { e.replace("moved") })
			err := changes[name](e.ctx, slow, []*fs.URI{e.uri(expDoc), e.uri(expOther)})
			requireCode(t, err, serializer.CodeConflict)
			require.Equal(t, other, e.state(expOther))
		})
	}
}

// A file the move would have replaced stays when the file that moves there was refused.
func TestRefusedMoveReplacesNothing(t *testing.T) {
	e := newSharedFolderEnv(t)
	e.upload(e.as(e.owner), expOther, 1)
	e.upload(e.as(e.owner), "cloudreve://my/Private/doc.txt", 7)
	there := e.state("cloudreve://my/Private/doc.txt")
	ctx := e.expecting(map[string]int{expDoc: e.id(expDoc), expOther: e.id(expOther)})
	slow := e.asInterleaved(e.owner, "doc.txt", func() { e.replace("renamed") })
	// doc.txt is read first in the folder it comes from.
	_, err := slow.MoveOrCopy(ctx, []*fs.URI{e.uri(expDoc), e.uri(expOther)}, e.uri("cloudreve://my/Private"), false,
		fs.WithOnConflict(fs.ConflictReplace))
	var failed *serializer.AggregateError
	require.ErrorAs(t, err, &failed)
	require.Len(t, failed.Raw(), 1)
	requireCode(t, failed.Raw()[expDoc], serializer.CodeOtherFile)
	require.Equal(t, there, e.state("cloudreve://my/Private/doc.txt"))
	require.NotZero(t, e.id("cloudreve://my/Private/other.txt"))
	require.Empty(t, e.trashNames())
}

// A folder above some of the files changes: those are refused, the rest is done.
func TestRefusesFilesBelowAChangedFolder(t *testing.T) {
	e := newSharedFolderEnv(t)
	inside := []string{"cloudreve://my/Shared/sub/1.txt", "cloudreve://my/Shared/sub/2.txt"}
	uris, ids := []*fs.URI{}, map[string]int{}
	for _, raw := range append(inside, expDoc) {
		if raw != expDoc {
			e.upload(e.as(e.owner), raw, 1)
		}
		uris, ids[raw] = append(uris, e.uri(raw)), e.id(raw)
	}
	slow := e.asInterleaved(e.owner, "2.txt", func() {
		require.NoError(t, e.rename(e.as(e.owner), "cloudreve://my/Shared/sub", "before"))
	})
	var failed *serializer.AggregateError
	require.ErrorAs(t, slow.SoftDelete(e.expecting(ids), uris...), &failed)
	require.Len(t, failed.Raw(), 2)
	for _, raw := range inside {
		requireCode(t, failed.Raw()[raw], serializer.CodeOtherFile)
	}
	e.requireMissing(expDoc)
	e.requireNames("cloudreve://my/Shared/before", "1.txt", "2.txt")
}

// A lock on one file answers the whole change, with the lock, as before.
func TestALockAnswersTheWholeChange(t *testing.T) {
	e := newSharedFolderEnv(t)
	e.upload(e.as(e.owner), expOther, 1)
	_, err := e.as(e.owner).Lock(e.ctx, time.Minute, e.owner, true, fs.LockApp(fs.ApplicationDAV), e.uri(expOther), "")
	require.NoError(t, err)
	ids := e.expecting(map[string]int{expDoc: e.id(expDoc), expOther: e.id(expOther)})
	requireCode(t, e.as(e.owner).SoftDelete(ids, e.uri(expDoc), e.uri(expOther)), serializer.CodeLockConflict)
	require.NotZero(t, e.id(expDoc))
}

// A client that sends no ids, or the right ones, gets what it got before.
func TestChangesWithoutIDsAndWithTheRightOnes(t *testing.T) {
	for name, change := range changes {
		for _, with := range []bool{false, true} {
			t.Run(fmt.Sprint(name, " ids: ", with), func(t *testing.T) {
				e := newSharedFolderEnv(t)
				ctx := e.ctx
				e.replace("trashed")
				before := e.state(expDoc)
				if with {
					ctx = e.expecting(map[string]int{expDoc: e.id(expDoc)})
				}
				require.NoError(t, change(ctx, e.as(e.owner), []*fs.URI{e.uri(expDoc)}))
				switch name {
				case "copy":
					require.NotZero(t, e.id("cloudreve://my/Shared/sub/doc.txt"))
				case "metadata":
					require.NotEqual(t, before, e.state(expDoc))
				default:
					e.requireMissing(expDoc)
				}
			})
		}
	}
}

// Another client replaces the file after it was read and before it is locked.
func TestChangesRefuseAFileReplacedBeforeTheLock(t *testing.T) {
	for name, change := range changes {
		for _, how := range []string{"moved", "trashed", "deleted"} {
			t.Run(name+" "+how, func(t *testing.T) {
				e := newSharedFolderEnv(t)
				e.upload(e.as(e.owner), expOther, 1)
				ctx := e.expecting(map[string]int{expDoc: e.id(expDoc), expOther: e.id(expOther)})
				other, now := e.state(expOther), ""
				slow := e.asInterleaved(e.owner, "doc.txt", func() {
					e.replace(how)
					now = e.state(expDoc)
				})
				err := change(ctx, slow, []*fs.URI{e.uri(expDoc), e.uri(expOther)})
				var failed *serializer.AggregateError
				require.ErrorAs(t, err, &failed)
				require.Len(t, failed.Raw(), 1)
				requireCode(t, failed.Raw()[expDoc], serializer.CodeOtherFile)
				require.Equal(t, now, e.state(expDoc), "the other file is as it was")
				e.requireDone(name, other)
				// No lock is left.
				require.NoError(t, e.moveOrCopy(e.as(e.owner), []string{expDoc}, "cloudreve://my/Shared/sub", false))
			})
		}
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

// The id of a file that has another path now is not followed to that path.
func TestChangesDoNotFollowARenamedFile(t *testing.T) {
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			e := newSharedFolderEnv(t)
			ctx := e.expecting(map[string]int{expDoc: e.id(expDoc)})
			require.NoError(t, e.rename(e.as(e.owner), expDoc, "new.txt"))
			now := e.state("cloudreve://my/Shared/new.txt")

			err := change(ctx, e.as(e.owner), []*fs.URI{e.uri(expDoc)})
			var failed *serializer.AggregateError
			require.ErrorAs(t, err, &failed)
			require.Equal(t, serializer.CodeParentNotExist, serializer.Err(e.ctx, failed.Raw()[expDoc]).Code)
			require.Equal(t, now, e.state("cloudreve://my/Shared/new.txt"))
		})
	}
}

// A member of a shared folder sees the ids of the owner's files under addresses of the share.
func TestChangesInAShareNameTheirFile(t *testing.T) {
	for _, name := range []string{"move", "copy", "trash", "rename"} {
		t.Run(name, func(t *testing.T) {
			e := newSharedFolderEnv(t)
			doc := e.shared("/doc.txt")
			old := e.id(expDoc)
			id := e.replace("renamed")
			now := e.state(expDoc)

			err := changes[name](e.expecting(map[string]int{doc.String(): old}), e.as(e.editor), []*fs.URI{doc})
			var failed *serializer.AggregateError
			require.ErrorAs(t, err, &failed)
			requireCode(t, failed.Raw()[doc.String()], serializer.CodeOtherFile)
			require.Equal(t, now, e.state(expDoc))

			require.NoError(t, changes[name](e.expecting(map[string]int{doc.String(): id}), e.as(e.editor), []*fs.URI{doc}))
			// Who may not change a file still may not, whatever id is sent.
			require.Error(t, changes[name](e.expecting(map[string]int{e.shared("/sub").String(): e.id("cloudreve://my/Shared/sub")}),
				e.as(e.reader), []*fs.URI{e.shared("/sub")}))
		})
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

func TestExpectedIDsByAddress(t *testing.T) {
	e := newSharedFolderEnv(t)
	e.upload(e.as(e.owner), "cloudreve://my/Shared/a b.txt", 1)
	id := e.id("cloudreve://my/Shared/a b.txt")
	ids := ExpectedIDs{}
	ids.Expect(e.uri("cloudreve://my/Shared/a b.txt"), id)
	ids.Expect(e.uri("cloudreve://my/Shared/a%20b.txt"), id)
	require.Len(t, ids, 1)
	ctx := WithExpectedIDs(e.ctx, ids)
	require.NoError(t, e.as(e.owner).PatchMetadata(ctx, []*fs.URI{e.uri("cloudreve://my/Shared/a%20b.txt")}, fs.MetadataPatch{Key: "tag:x"}))

	// Two ids for one address fit nothing, in whatever order they come.
	ids.Expect(e.uri("cloudreve://my/Shared/a%20b.txt"), id+1)
	ids.Expect(e.uri("cloudreve://my/Shared/a%20b.txt"), id)
	var failed *serializer.AggregateError
	require.ErrorAs(t, e.as(e.owner).SoftDelete(ctx, e.uri("cloudreve://my/Shared/a%20b.txt")), &failed)

	// An id for an address of a share says nothing about an own address, and the other way round.
	require.NotEqual(t, expectedKey(e.shared("/doc.txt")), expectedKey(e.uri(expDoc)))
	require.NotEqual(t, expectedKey(e.uri("cloudreve://a@share/doc.txt")), expectedKey(e.uri("cloudreve://b@share/doc.txt")))
	require.Equal(t, expectedKey(e.uri("cloudreve://a:pw@share/doc.txt")), expectedKey(e.uri("cloudreve://a@share/doc.txt")))
}

// expectingVersions returns ctx with the versions of files as a client listed them.
func (e *sharedFolderEnv) expectingVersions(ctx context.Context, raws ...string) context.Context {
	versions := ExpectedIDs{}
	for _, raw := range raws {
		file, err := e.as(e.owner).Get(e.ctx, e.uri(raw), WithFileEntities())
		require.NoError(e.t, err)
		versions.Expect(e.uri(raw), file.PrimaryEntityID())
	}
	return WithExpectedVersions(ctx, versions)
}

// A version saved before the deletion has its lock is never taken along, whatever the order.
func TestDeletionsTakeOnlyTheVersionTheyName(t *testing.T) {
	version := types.EntityTypeVersion
	for _, name := range []string{"trash", "delete"} {
		for _, order := range [][]string{{expDoc, expOther}, {expOther, expDoc}} {
			for _, between := range []bool{false, true} {
				t.Run(fmt.Sprint(name, order, between), func(t *testing.T) {
					e := newSharedFolderEnv(t)
					e.upload(e.as(e.owner), expOther, 1)
					ids := e.expecting(map[string]int{expDoc: e.id(expDoc), expOther: e.id(expOther)})
					ctx := e.expectingVersions(ids, expDoc, expOther)
					save := func() { require.NoError(t, e.tryUploadVersion(e.as(e.owner), e.uri(expDoc), 20, &version)) }
					f := e.as(e.owner)
					if between {
						f = e.asInterleaved(e.owner, "doc.txt", save)
					} else {
						save()
					}
					saved := ""
					if !between {
						saved = e.version(expDoc)
					}
					var failed *serializer.AggregateError
					require.ErrorAs(t, changes[name](ctx, f, []*fs.URI{e.uri(order[0]), e.uri(order[1])}), &failed)
					require.Len(t, failed.Raw(), 1)
					requireCode(t, failed.Raw()[expDoc], serializer.CodeStaleVersion)
					e.requireMissing(expOther)
					require.NotZero(t, e.id(expDoc))
					if !between {
						require.Equal(t, saved, e.version(expDoc))
					}
					// The version that is there now, also without an id, and no lock is left.
					require.NoError(t, changes[name](e.expectingVersions(e.ctx, expDoc), e.as(e.owner), []*fs.URI{e.uri(expDoc)}))
					e.requireMissing(expDoc)
				})
			}
		}
	}
}

// The file is told apart first: another file has another version too.
func TestVersionsComeAfterIDs(t *testing.T) {
	e := newSharedFolderEnv(t)
	ids := e.expecting(map[string]int{expDoc: e.id(expDoc)})
	ctx := e.expectingVersions(ids, expDoc)
	e.upload(e.as(e.owner), expOther, 1)
	// A file that is gone is told as before, too.
	gone := "cloudreve://my/Shared/gone.txt"
	e.upload(e.as(e.owner), gone, 1)
	ctx = e.expectingVersions(ctx, expDoc, gone)
	e.remove(false, gone)
	e.replace("renamed")
	var failed *serializer.AggregateError
	require.ErrorAs(t, e.as(e.owner).SoftDelete(ctx, e.uri(expDoc), e.uri(gone), e.uri(expOther)), &failed)
	require.Len(t, failed.Raw(), 2)
	requireCode(t, failed.Raw()[gone], serializer.CodeParentNotExist)
	requireCode(t, failed.Raw()[expDoc], serializer.CodeOtherFile)
	e.requireMissing(expOther)
}

// In a share the version of the owner's file counts.
func TestDeletionsInAShareNameTheVersion(t *testing.T) {
	e := newSharedFolderEnv(t)
	doc := e.shared("/doc.txt")
	file, err := e.as(e.owner).Get(e.ctx, e.uri(expDoc), WithFileEntities())
	require.NoError(t, err)
	wrong, right := ExpectedIDs{}, ExpectedIDs{}
	wrong.Expect(doc, file.PrimaryEntityID()+1)
	right.Expect(doc, file.PrimaryEntityID())
	var failed *serializer.AggregateError
	require.ErrorAs(t, e.as(e.editor).SoftDelete(WithExpectedVersions(e.ctx, wrong), doc), &failed)
	requireCode(t, failed.Raw()[doc.String()], serializer.CodeStaleVersion)
	require.NoError(t, e.as(e.editor).SoftDelete(WithExpectedVersions(e.ctx, right), doc))
	e.requireMissing(expDoc)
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

// The target is replaced by another folder of its name: nothing goes into that one.
func TestAReplacedTargetRefusesEverything(t *testing.T) {
	for _, name := range []string{"move", "copy"} {
		t.Run(name, func(t *testing.T) {
			e := newSharedFolderEnv(t)
			e.upload(e.as(e.owner), expOther, 1)
			other := e.state(expOther)
			ctx := e.expecting(map[string]int{expDoc: e.id(expDoc), expOther: e.id(expOther)})
			slow := e.asInterleaved(e.owner, "doc.txt", func() {
				e.replace("renamed")
				require.NoError(t, e.rename(e.as(e.owner), "cloudreve://my/Shared/sub", "before"))
				_, err := e.as(e.owner).Create(e.ctx, e.uri("cloudreve://my/Shared/sub"), types.FileTypeFolder)
				require.NoError(t, err)
			})
			requireCode(t, changes[name](ctx, slow, []*fs.URI{e.uri(expDoc), e.uri(expOther)}), serializer.CodeConflict)
			require.Equal(t, other, e.state(expOther))
			e.requireNames("cloudreve://my/Shared/sub")
		})
	}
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
