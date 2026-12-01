package manager

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/cloudreve/Cloudreve/v4/pkg/serializer"
	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/require"
)

// Fylvo: tests for upload sessions whose id the client chose.

func newUploadID() string {
	return uuid.Must(uuid.NewV4()).String()
}

// named creates an upload session under the given id, as PUT /file/upload does.
func (e *staleEnv) named(u *ent.User, target *fs.URI, id string, entityType *types.EntityType) (*fs.UploadCredential, error) {
	return NewFileManager(e.dep, e.reload(u)).CreateUploadSession(e.ctxOf(u), &fs.UploadRequest{Props: &fs.UploadProps{
		Uri: target, Size: 5, UploadSessionID: id, EntityType: entityType,
	}})
}

func (e *staleEnv) cancel(u *ent.User, target *fs.URI, id string) error {
	return NewFileManager(e.dep, e.reload(u)).CancelUploadSession(e.ctxOf(u), target, id)
}

func (e *staleEnv) ctxOf(u *ent.User) context.Context {
	return context.WithValue(e.ctx, inventory.UserCtx{}, e.reload(u))
}

func (e *staleEnv) session(id string) (fs.UploadSession, bool) {
	raw, ok := e.kv.Get(UploadSessionCachePrefix + id)
	if !ok {
		return fs.UploadSession{}, false
	}
	return raw.(fs.UploadSession), true
}

// refused checks the answer for an id that is taken, and that no file came of it.
func (e *staleEnv) refused(err error, path string) {
	e.t.Helper()
	require.Equal(e.t, serializer.CodeConflict, archiveErrorCode(err), "%v", err)
	require.Nil(e.t, e.file(path))
}

func requireNothingReserved(t *testing.T) {
	t.Helper()
	uploadsInCreation.Range(func(id, _ any) bool {
		t.Errorf("%v is still reserved", id)
		return true
	})
}

func TestUploadIDOfTheClient(t *testing.T) {
	e := newStaleEnv(t)
	doc := e.file("/doc.txt").PrimaryEntityID()
	version := types.EntityTypeVersion

	id := newUploadID()
	created, err := e.named(e.owner, e.uri("cloudreve://my/Shared/new.txt"), id, nil)
	require.NoError(t, err)
	require.Equal(t, id, created.SessionID)
	session, ok := e.session(id)
	require.True(t, ok)
	require.Equal(t, id, session.Props.UploadSessionID)
	require.Equal(t, id, e.file("/new.txt").Entities()[0].UploadSessionID().String())

	// The client takes it back with the id alone: the new file, and a new version of a file.
	require.NoError(t, e.cancel(e.owner, e.uri("cloudreve://my/Shared/new.txt"), id))
	require.Nil(t, e.file("/new.txt"))
	id = newUploadID()
	_, err = e.named(e.owner, e.uri("cloudreve://my/Shared/doc.txt"), id, &version)
	require.NoError(t, err)
	require.NoError(t, e.cancel(e.owner, e.uri("cloudreve://my/Shared/doc.txt"), id))
	require.Equal(t, doc, e.file("/doc.txt").PrimaryEntityID())
	require.Len(t, e.file("/doc.txt").Entities(), 1)

	requireNothingReserved(t)
}

func TestUploadIDThatIsNoneGetsOneOfTheServer(t *testing.T) {
	e := newStaleEnv(t)
	v1 := uuid.Must(uuid.NewV1()).String()
	v4 := newUploadID()
	for _, id := range []string{"", "x", v1, uuid.Nil.String(), strings.ToUpper("a" + v4[1:]), "{" + v4 + "}", "urn:uuid:" + v4,
		strings.ReplaceAll(v4, "-", ""), v4 + " ", v4[:19] + "0" + v4[20:], "../" + v4} {
		target := e.uri("cloudreve://my/Shared/new.txt")
		created, err := e.named(e.owner, target, id, nil)
		require.NoError(t, err, id)
		require.NotEqual(t, id, created.SessionID)
		_, ok := parseUploadID(created.SessionID)
		require.True(t, ok)
		_, ok = e.session(id)
		require.False(t, ok)
		require.NoError(t, e.cancel(e.owner, target, created.SessionID))
	}
	requireNothingReserved(t)
}

// Members of a shared folder can read the ids of the uploads that are running in it.
func TestUploadIDInUseIsRefused(t *testing.T) {
	e := newStaleEnv(t)
	version := types.EntityTypeVersion

	// One the client chose, and one the server made.
	for name, id := range map[string]string{"/chosen.txt": newUploadID(), "/made.txt": ""} {
		created, err := e.named(e.owner, e.uri("cloudreve://my/Shared"+name), id, nil)
		require.NoError(t, err)
		id = created.SessionID
		before, _ := e.session(id)

		_, err = e.named(e.owner, e.uri("cloudreve://my/Shared/other.txt"), id, nil)
		e.refused(err, "/other.txt")
		_, err = e.named(e.owner, e.uri("cloudreve://my/Shared"+name), id, &version)
		require.Equal(t, serializer.CodeConflict, archiveErrorCode(err))
		_, err = e.named(e.member, e.sharedAt("/other.txt"), id, nil)
		e.refused(err, "/other.txt")
		_, err = e.named(e.visitor, e.linkAt("/other.txt"), id, nil)
		e.refused(err, "/other.txt")
		_, err = e.named(e.member, e.uri("cloudreve://my/own.txt"), id, nil)
		require.Equal(t, serializer.CodeConflict, archiveErrorCode(err))

		// Nor can they end it. It goes on, untouched.
		require.Error(t, e.cancel(e.member, e.sharedAt(name), id))
		require.Error(t, e.cancel(e.visitor, e.linkAt(name), id))
		after, ok := e.session(id)
		require.True(t, ok)
		require.Equal(t, before, after)
		e.finish(&upload{f: e.fs(e.owner), session: &after})
		require.NotZero(t, e.file(name).PrimaryEntityID())
	}
	requireNothingReserved(t)
}

// A request that comes late must not start an upload anew that has ended.
func TestUsedUploadIDIsRefused(t *testing.T) {
	e := newStaleEnv(t)
	at := func(name string) *fs.URI { return e.uri("cloudreve://my/Shared" + name) }

	// Cancelled. Also one the server made.
	for _, id := range []string{newUploadID(), ""} {
		created, err := e.named(e.owner, at("/a.txt"), id, nil)
		require.NoError(t, err)
		require.NoError(t, e.cancel(e.owner, at("/a.txt"), created.SessionID))
		_, err = e.named(e.owner, at("/a.txt"), created.SessionID, nil)
		e.refused(err, "/a.txt")
	}

	// Cancelled before the request to create it came through: for a new file and a new version.
	version := types.EntityTypeVersion
	id := newUploadID()
	require.Error(t, e.cancel(e.owner, at("/a.txt"), id))
	_, err := e.named(e.owner, at("/a.txt"), id, nil)
	e.refused(err, "/a.txt")
	id = newUploadID()
	require.NoError(t, e.cancel(e.owner, at("/doc.txt"), id))
	_, err = e.named(e.owner, at("/doc.txt"), id, &version)
	require.Equal(t, serializer.CodeConflict, archiveErrorCode(err))
	require.Len(t, e.file("/doc.txt").Entities(), 1)

	// Finished.
	id = newUploadID()
	_, err = e.named(e.owner, at("/b.txt"), id, nil)
	require.NoError(t, err)
	session, _ := e.session(id)
	_, err = NewFileManager(e.dep, e.reload(e.owner)).CompleteUpload(e.ctxOf(e.owner), &session)
	require.NoError(t, err)
	done := e.file("/b.txt").PrimaryEntityID()
	_, err = e.named(e.owner, at("/b.txt"), id, &version)
	require.Equal(t, serializer.CodeConflict, archiveErrorCode(err))
	require.Equal(t, done, e.file("/b.txt").PrimaryEntityID())

	// Forgotten, but a request of the old upload is still running.
	usedUploadIDs.Purge()
	_, over := TrackUploadRequest(id)
	_, err = e.named(e.owner, at("/c.txt"), id, nil)
	e.refused(err, "/c.txt")
	over()
	requireNothingReserved(t)
}

// An error leaves nothing behind: the id can be used again.
func TestUploadIDIsFreeAfterAnError(t *testing.T) {
	e := newStaleEnv(t)
	id := newUploadID()
	for _, target := range []*fs.URI{
		e.uri("cloudreve://my/Shared/doc.txt"),     // the name is taken
		e.uri("cloudreve://my/Shared/doc.txt/sub"), // no folder
		e.uri("cloudreve://my/Shared/a:b.txt"),     // no name for a file
	} {
		_, err := e.named(e.owner, target, id, nil)
		require.Error(t, err)
		require.NotEqual(t, serializer.CodeConflict, archiveErrorCode(err))
		requireNothingReserved(t)
	}

	// Also if it fails in a worse way.
	m := NewFileManager(e.dep, e.reload(e.owner)).(*manager)
	m.fs = &slowFs{FileSystem: m.fs, prepare: func() { panic("test") }}
	require.Panics(t, func() {
		_, _ = m.CreateUploadSession(e.ctxOf(e.owner), &fs.UploadRequest{Props: &fs.UploadProps{
			Uri: e.uri("cloudreve://my/Shared/new.txt"), UploadSessionID: id}})
	})
	requireNothingReserved(t)

	_, err := e.named(e.owner, e.uri("cloudreve://my/Shared/new.txt"), id, nil)
	require.NoError(t, err)
}

func TestUploadIDOfManyAtOnce(t *testing.T) {
	e := newStaleEnv(t)
	for round := 0; round < 10; round++ {
		id := newUploadID()
		targets := map[*ent.User]*fs.URI{
			e.owner:   e.uri("cloudreve://my/Shared/owner.txt"),
			e.member:  e.sharedAt("/member.txt"),
			e.visitor: e.linkAt("/visitor.txt"),
		}
		var (
			wg      sync.WaitGroup
			created atomic.Int32
		)
		for u, target := range targets {
			for i := 0; i < 4; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					_, err := e.named(u, target, id, nil)
					if err == nil {
						created.Add(1)
					} else if archiveErrorCode(err) != serializer.CodeConflict {
						t.Error(err)
					}
				}()
			}
		}
		wg.Wait()
		require.EqualValues(t, 1, created.Load())
		requireNothingReserved(t)

		// The upload in the store is the one that was created, with its file.
		session, ok := e.session(id)
		require.True(t, ok)
		placeholders := 0
		for _, name := range []string{"/owner.txt", "/member.txt", "/visitor.txt"} {
			if file := e.file(name); file != nil {
				require.Equal(t, file.ID(), session.FileID)
				placeholders++
			}
		}
		require.Equal(t, 1, placeholders)
		for u, target := range targets {
			if u.ID == session.UID {
				require.NoError(t, e.cancel(u, target, id))
			}
		}
	}
}

// A request that is cut off late (here: while the marks of the upload are saved) leaves no lock behind.
func TestUploadThatIsCutOffLeavesNoLock(t *testing.T) {
	e := newStaleEnv(t)
	version := types.EntityTypeVersion
	var fail atomic.Bool
	e.client.Metadata.Use(func(next ent.Mutator) ent.Mutator {
		return ent.MutateFunc(func(ctx context.Context, m ent.Mutation) (ent.Value, error) {
			if fail.Load() {
				return nil, context.Canceled
			}
			return next.Mutate(ctx, m)
		})
	})

	for name, entityType := range map[string]*types.EntityType{"/new.txt": nil, "/doc.txt": &version} {
		target := e.uri("cloudreve://my/Shared" + name)
		fail.Store(true)
		_, err := e.named(e.owner, target, newUploadID(), entityType)
		require.ErrorIs(t, err, context.Canceled)
		fail.Store(false)
		_, err = e.named(e.owner, target, newUploadID(), entityType)
		require.NoError(t, err, name)
	}
	requireNothingReserved(t)
}

// slowFs does something before an upload is prepared.
type slowFs struct {
	fs.FileSystem
	prepare func()
}

func (f *slowFs) PrepareUpload(ctx context.Context, req *fs.UploadRequest, opts ...fs.Option) (*fs.UploadSession, error) {
	f.prepare()
	return f.FileSystem.PrepareUpload(ctx, req, opts...)
}

// A client that gave up waiting for the answer cancels an upload that is still being created.
func TestCancelWaitsForTheCreation(t *testing.T) {
	e := newStaleEnv(t)
	target := e.uri("cloudreve://my/Shared/slow.txt")
	id := newUploadID()
	started, goOn := make(chan struct{}), make(chan struct{})

	m := NewFileManager(e.dep, e.reload(e.owner)).(*manager)
	m.fs = &slowFs{FileSystem: m.fs, prepare: func() { close(started); <-goOn }}
	ctx := e.ctxOf(e.owner)
	created, cancelled := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := m.CreateUploadSession(ctx, &fs.UploadRequest{Props: &fs.UploadProps{Uri: target, Size: 5, UploadSessionID: id}})
		created <- err
	}()
	<-started

	// Others are refused meanwhile, and a client that does not want to wait does not have to.
	_, err := e.named(e.member, e.sharedAt("/other.txt"), id, nil)
	e.refused(err, "/other.txt")
	short, stop := context.WithTimeout(ctx, 20*time.Millisecond)
	defer stop()
	require.ErrorIs(t, NewFileManager(e.dep, e.reload(e.owner)).CancelUploadSession(short, target, id), context.DeadlineExceeded)

	second := NewFileManager(e.dep, e.reload(e.owner))
	go func() { cancelled <- second.CancelUploadSession(ctx, target, id) }()
	select {
	case err := <-cancelled:
		t.Fatal("cancelled an upload that is still being created", err)
	case <-time.After(50 * time.Millisecond):
	}

	close(goOn)
	require.NoError(t, <-created)
	require.NoError(t, <-cancelled)
	require.Nil(t, e.file("/slow.txt"))
	_, ok := e.session(id)
	require.False(t, ok)
	requireNothingReserved(t)
}

// fakeS3 answers what an upload needs of an S3 storage.
type fakeS3 struct {
	refuse  atomic.Bool
	aborted atomic.Int32
}

func (s *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case s.refuse.Load():
		w.WriteHeader(http.StatusForbidden)
	case r.Method == http.MethodPost:
		_, _ = w.Write([]byte(`<InitiateMultipartUploadResult><UploadId>u1</UploadId></InitiateMultipartUploadResult>`))
	case r.Method == http.MethodDelete:
		s.aborted.Add(1)
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func TestUploadIDWithS3(t *testing.T) {
	e := newStaleEnv(t)
	storage := &fakeS3{}
	server := httptest.NewServer(storage)
	defer server.Close()
	policy := e.client.StoragePolicy.GetX(e.ctx, 1)
	policy.Settings.S3ForcePathStyle, policy.Settings.Region = true, "test"
	policy.Update().SetType(types.PolicyTypeS3).SetServer(server.URL).SetBucketName("b").SetAccessKey("a").SetSecretKey("s").
		SetDirNameRule("up").SetSettings(policy.Settings).ExecX(e.ctx)
	target := e.uri("cloudreve://my/Shared/s3.bin")

	id := newUploadID()
	created, err := e.named(e.owner, target, id, nil)
	require.NoError(t, err)
	require.Equal(t, id, created.SessionID)
	require.Len(t, created.UploadURLs, 1)
	session, _ := e.session(id)
	require.Contains(t, session.Callback, "/"+id+"/"+session.CallbackSecret)
	_, err = e.named(e.member, e.sharedAt("/other.bin"), id, nil)
	e.refused(err, "/other.bin")
	require.NoError(t, e.cancel(e.owner, target, id))
	require.EqualValues(t, 1, storage.aborted.Load())
	require.Nil(t, e.file("/s3.bin"))

	// The storage refuses after the file was made: it is taken back, and the id stays used, as what
	// was taken back is cleaned up later by that id.
	id = newUploadID()
	storage.refuse.Store(true)
	_, err = e.named(e.owner, target, id, nil)
	require.Error(t, err)
	require.Nil(t, e.file("/s3.bin"))
	requireNothingReserved(t)
	storage.refuse.Store(false)
	_, err = e.named(e.owner, target, id, nil)
	e.refused(err, "/s3.bin")
	_, err = e.named(e.owner, target, newUploadID(), nil)
	require.NoError(t, err)
}
