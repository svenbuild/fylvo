package dbfs

import (
	"context"
	"testing"
	"time"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/eventhub"
	"github.com/cloudreve/Cloudreve/v4/pkg/hashid"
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
