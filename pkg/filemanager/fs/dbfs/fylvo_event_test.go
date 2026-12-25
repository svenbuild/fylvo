package dbfs

import (
	"context"
	"testing"
	"time"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/eventhub"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/cloudreve/Cloudreve/v4/pkg/hashid"
	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/require"
)

// queryingHub needs the database before it names the subscribers, like a subscriber that comes
// or goes at that moment. It notes when the connection was not free.
type queryingHub struct {
	eventhub.EventHub
	client *ent.Client
	failed error
}

func (h *queryingHub) GetSubscribers(ctx context.Context, topic int) []eventhub.Subscriber {
	limited, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := h.client.User.Query().Count(limited); err != nil {
		h.failed = err
	}
	return h.EventHub.GetSubscribers(ctx, topic)
}

// Fylvo: new files are reported once the transaction is closed. Before, an upload could wait for a
// subscriber that waited for the connection of the upload.
func TestNewFilesAreReportedWithoutHoldingTheDatabase(t *testing.T) {
	e := newSharedFolderEnv(t)
	hub := &queryingHub{EventHub: e.events, client: e.client}
	owner := NewDatabaseFS(e.reload(e.owner), e.fileClient, e.shareClient, e.logger, e.locks, e.settings, e.policies,
		e.hasher, e.userClient, e.kv, e.kv, nil, hub)

	root := e.fileID(owner, "cloudreve://my")
	ctx := context.WithValue(e.ctx, inventory.UserCtx{}, e.owner)
	stream, _, err := e.events.Subscribe(ctx, root, "6a1c2b1e-7f63-4b92-9d3e-0f5d4c3b2a10")
	require.NoError(t, err)

	// A new folder comes with the file, in the same transaction.
	e.upload(owner, "cloudreve://my/New/file.txt", 2)
	require.NoError(t, hub.failed)

	var created []eventhub.Event
	for len(created) < 2 {
		select {
		case events := <-stream.Events:
			for _, event := range events {
				if event.Type == eventhub.EventTypeCreate {
					created = append(created, *event)
				}
			}
		case <-time.After(30 * time.Second):
			t.Fatalf("only %d of 2 events came", len(created))
		}
	}
	id := func(raw string) string { return hashid.EncodeFileID(e.hasher, e.fileID(owner, raw)) }
	require.Equal(t, []eventhub.Event{
		{Type: eventhub.EventTypeCreate, FileID: id("cloudreve://my/New"), From: "/New"},
		{Type: eventhub.EventTypeCreate, FileID: id("cloudreve://my/New/file.txt"), From: "/New/file.txt"},
	}, created)
}

// Fylvo: a restored file is reported with its own name, not with the one it has in the trash.
func TestARestoredFileIsReportedWithItsName(t *testing.T) {
	e := newSharedFolderEnv(t)
	owner := e.as(e.owner)
	e.upload(owner, "cloudreve://my/file.txt", 2)
	id := e.fileID(owner, "cloudreve://my/file.txt")
	require.NoError(t, owner.SoftDelete(e.ctx, e.uri("cloudreve://my/file.txt")))

	ctx := context.WithValue(e.ctx, inventory.UserCtx{}, e.owner)
	stream, _, err := e.events.Subscribe(ctx, e.fileID(owner, "cloudreve://my"), "6a1c2b1e-7f63-4b92-9d3e-0f5d4c3b2a10")
	require.NoError(t, err)
	require.NoError(t, e.as(e.owner).Restore(e.ctx, newTrashUri(e.client.File.GetX(e.ctx, id).Name)))

	select {
	case events := <-stream.Events:
		require.Equal(t, []*eventhub.Event{{Type: eventhub.EventTypeCreate, FileID: hashid.EncodeFileID(e.hasher, id), From: "/file.txt"}}, events)
	case <-time.After(30 * time.Second):
		t.Fatal("no event came")
	}
}

// Fylvo: the clients read the folder for every event, so an upload is one event, when it is finished.
func TestAnUploadIsReportedOnceItIsFinished(t *testing.T) {
	e := newSharedFolderEnv(t)
	owner := e.as(e.owner)
	ctx := context.WithValue(e.ctx, inventory.UserCtx{}, e.owner)
	uri := e.uri("cloudreve://my/file.txt")
	reported := func(upload func()) []*eventhub.Event {
		stream, _, err := e.events.Subscribe(ctx, e.fileID(owner, "cloudreve://my"), "6a1c2b1e-7f63-4b92-9d3e-0f5d4c3b2a10")
		require.NoError(t, err)
		sub := e.events.GetSubscribers(ctx, e.fileID(owner, "cloudreve://my"))[0]
		upload()
		events := sub.Buffer()
		e.events.Remove(ctx, e.fileID(owner, "cloudreve://my"), "6a1c2b1e-7f63-4b92-9d3e-0f5d4c3b2a10", stream)
		return events
	}
	prepare := func(kind types.EntityType) *fs.UploadSession {
		session, err := owner.PrepareUpload(e.ctx, &fs.UploadRequest{Props: &fs.UploadProps{Uri: uri, Size: 2, UploadSessionID: uuid.Must(uuid.NewV4()).String(),
			ExpireAt: time.Now().Add(time.Hour), EntityType: &kind}})
		require.NoError(t, err)
		return session
	}
	var session *fs.UploadSession
	require.Empty(t, reported(func() { session = prepare(types.EntityTypeVersion) }))
	finish := func() {
		_, err := owner.CompleteUpload(e.ctx, session)
		require.NoError(t, err)
	}
	created := reported(finish)
	require.Len(t, created, 1)
	require.Equal(t, eventhub.Event{Type: eventhub.EventTypeCreate, FileID: hashid.EncodeFileID(e.hasher, session.FileID), From: "/file.txt"}, *created[0])

	session = prepare(types.EntityTypeThumbnail)
	require.Empty(t, reported(finish))
	session = prepare(types.EntityTypeVersion)
	require.Equal(t, eventhub.EventTypeModify, string(reported(finish)[0].Type))
}
