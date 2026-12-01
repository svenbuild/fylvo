package manager

import (
	"context"
	"sync"

	"github.com/cloudreve/Cloudreve/v4/pkg/serializer"
	"github.com/gofrs/uuid"
	lru "github.com/hashicorp/golang-lru/v2"
)

// Fylvo: a client may name the upload session it creates (a v4 UUID), so that it can take the upload
// back if the answer gets lost. An id stands for one upload only: it is refused while it is in use and
// after it was used, so a request that arrives late never becomes part of another upload.

var (
	// uploadsInCreation holds, per named session being created, a channel that is closed at the end.
	uploadsInCreation sync.Map // map[uuid.UUID]chan struct{}

	// usedUploadIDs are the ids of named sessions and of cancelled ones. It only has to outlast requests
	// that are still on their way, so it is bounded (a few MB at most) and not kept over a restart.
	usedUploadIDs, _ = lru.New[uuid.UUID, struct{}](32768)
)

// parseUploadID tells whether a session id is a v4 UUID in its usual form (lower case, with dashes).
func parseUploadID(sessionID string) (uuid.UUID, bool) {
	id, err := uuid.FromString(sessionID)
	ok := err == nil && id.Version() == uuid.V4 && id.Variant() == uuid.VariantRFC4122 && id.String() == sessionID
	return id, ok
}

// reserveUploadID takes the id a client chose, until the returned function is called with whether an
// upload was made with it.
func (m *manager) reserveUploadID(id uuid.UUID) (func(used bool), error) {
	created := make(chan struct{})
	if _, taken := uploadsInCreation.LoadOrStore(id, created); taken {
		return nil, errUploadIDInUse()
	}

	release := func(used bool) {
		if used {
			usedUploadIDs.Add(id, struct{}{})
		}
		uploadsInCreation.Delete(id)
		close(created)
	}

	_, stored := m.kv.Get(UploadSessionCachePrefix + id.String())
	if stored || usedUploadIDs.Contains(id) || uploadRequestRunning(id.String()) {
		release(false)
		return nil, errUploadIDInUse()
	}

	return release, nil
}

// retireUploadID keeps the id of an upload that is being cancelled from being used (again). If the
// upload is being created right now, it waits for the end of that.
func retireUploadID(ctx context.Context, sessionID string) error {
	id, ok := parseUploadID(sessionID)
	if !ok {
		return nil
	}

	usedUploadIDs.Add(id, struct{}{})
	if created, ok := uploadsInCreation.Load(id); ok {
		select {
		case <-created.(chan struct{}):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func errUploadIDInUse() error {
	return serializer.NewError(serializer.CodeConflict, "Upload session ID is already in use", nil)
}
