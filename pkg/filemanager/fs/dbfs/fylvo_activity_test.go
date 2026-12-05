package dbfs

import (
	"testing"

	"github.com/cloudreve/Cloudreve/v4/ent"
	entactivity "github.com/cloudreve/Cloudreve/v4/ent/activity"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/activity"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/stretchr/testify/require"
)

// Fylvo: tests for the activity log entries the file system writes.

// activityLog starts the activity log writer for e and returns a function that gives all
// entries written since, oldest first.
func (e *sharedFolderEnv) activityLog() func() []*ent.Activity {
	r := activity.Start(inventory.NewActivityClient(e.client), e.logger)
	e.t.Cleanup(r.Close)
	start, err := e.client.Activity.Query().Count(e.ctx)
	require.NoError(e.t, err)

	return func() []*ent.Activity {
		r.Flush()
		all, err := e.client.Activity.Query().Order(ent.Asc(entactivity.FieldID)).All(e.ctx)
		require.NoError(e.t, err)
		return all[start:]
	}
}

func typesOf(entries []*ent.Activity) []activity.Type {
	res := make([]activity.Type, 0, len(entries))
	for _, e := range entries {
		res = append(res, activity.Type(e.Type))
	}
	return res
}

func (e *sharedFolderEnv) fileID(f fs.FileSystem, raw string) int {
	file, err := f.Get(e.ctx, e.uri(raw))
	require.NoError(e.t, err)
	return file.ID()
}

// trashUri finds the address of a file in the trash.
func (e *sharedFolderEnv) trashUri(f fs.FileSystem, id int) *fs.URI {
	_, res, err := f.List(e.ctx, e.uri("cloudreve://trash"), fs.WithPageSize(100))
	require.NoError(e.t, err)
	for _, file := range res.Files {
		if file.ID() == id {
			return file.Uri(false)
		}
	}
	e.t.Fatalf("file %d is not in the trash", id)
	return nil
}

func TestActivityOfMembersAndGuests(t *testing.T) {
	e := newSharedFolderEnv(t)
	log := e.activityLog()

	// The editor changes the shared folder: done by the editor, about the owner's file.
	e.upload(e.as(e.editor), e.shared("/from-editor.txt").String(), 2)
	entries := log()
	require.Len(t, entries, 1)
	require.Equal(t, e.editor.ID, entries[0].UserID)
	require.Equal(t, e.owner.ID, entries[0].OwnerID)
	require.Equal(t, e.fileID(e.as(e.owner), "cloudreve://my/Shared"), entries[0].ParentID)

	// A guest of an upload link: no account, but the link.
	link, at := e.uploadLink(&types.ShareProps{AllowUpload: true, HideContent: true})
	anonymous, err := e.userClient.AnonymousUser(e.ctx)
	require.NoError(t, err)
	require.NoError(t, e.tryUpload(e.as(anonymous), at("/from-guest.txt"), 2, nil))

	entries = log()[1:]
	require.Len(t, entries, 1)
	require.Equal(t, activity.FileUpload, activity.Type(entries[0].Type))
	require.Zero(t, entries[0].UserID)
	require.Equal(t, link.ID, entries[0].ShareID)
	require.Equal(t, e.owner.ID, entries[0].OwnerID)
	require.Equal(t, activity.ViaLink, entries[0].Via)

	// A visitor with an account: both are known.
	require.NoError(t, e.tryUpload(e.as(e.outsider), at("/from-visitor.txt"), 2, nil))
	entries = log()[2:]
	require.Len(t, entries, 1)
	require.Equal(t, e.outsider.ID, entries[0].UserID)
	require.Equal(t, link.ID, entries[0].ShareID)
	require.Empty(t, entries[0].Via)
}

// A member copying an own file into the shared folder: the owner of the folder gets the copy,
// but not the name of the member's private folder.
func TestActivityCopyIntoSharedFolderHidesTheSource(t *testing.T) {
	e := newSharedFolderEnv(t)
	editor := e.as(e.editor)
	e.mkdir(editor, "cloudreve://my/Geheim")
	e.upload(editor, "cloudreve://my/Geheim/mine.txt", 3)
	log := e.activityLog()

	_, err := editor.MoveOrCopy(e.ctx, []*fs.URI{e.uri("cloudreve://my/Geheim/mine.txt")}, e.shared(""), true)
	require.NoError(t, err)
	_, err = editor.MoveOrCopy(e.ctx, []*fs.URI{e.uri("cloudreve://my/Geheim/mine.txt")}, e.uri("cloudreve://my"), true)
	require.NoError(t, err)

	entries := log()
	require.Equal(t, []activity.Type{activity.FileCopy, activity.FileCopy}, typesOf(entries))
	require.Equal(t, e.owner.ID, entries[0].OwnerID)
	require.Empty(t, entries[0].Content.FromFolder, "not the member's folder name")
	require.Equal(t, e.editor.ID, entries[1].OwnerID)
	require.Equal(t, "Geheim", entries[1].Content.FromFolder, "within the own files it is shown")
}
