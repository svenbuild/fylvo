package explorer

import (
	"bytes"
	"context"
	"encoding/gob"
	"io"
	"net/http"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs/dbfs"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/manager"
	"github.com/cloudreve/Cloudreve/v4/pkg/serializer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Fylvo: the parts of an upload to a local storage, and requests that come late or twice.

// slowBody hands out its data in two halves and tells when it is asked for each.
type slowBody struct {
	first, rest io.Reader
	asked       [2]chan struct{}
	goOn        chan struct{}
	once        [2]sync.Once
	err         error
}

func newSlowBody(data string) *slowBody {
	return &slowBody{first: bytes.NewBufferString(data[:len(data)/2]), rest: bytes.NewBufferString(data[len(data)/2:]),
		asked: [2]chan struct{}{make(chan struct{}), make(chan struct{})}, goOn: make(chan struct{})}
}

func (b *slowBody) Read(p []byte) (int, error) {
	b.once[0].Do(func() { close(b.asked[0]) })
	if n, err := b.first.Read(p); err == nil {
		return n, nil
	}
	b.once[1].Do(func() { close(b.asked[1]) })
	<-b.goOn
	if b.err != nil {
		return 0, b.err
	}
	return b.rest.Read(p)
}

func (b *slowBody) Close() error { return nil }

type partsEnv struct {
	*connectedEnv
	id        string
	uri       *fs.URI
	encrypted bool
}

func newPartsEnv(t *testing.T, encrypted bool) *partsEnv {
	e := &partsEnv{connectedEnv: newConnectedEnv(t)}
	policy := e.client.StoragePolicy.GetX(e.ctx, 1)
	policy.Settings.ChunkSize, policy.Settings.Encryption = 4, encrypted
	policy.Update().SetDirNameRule(t.TempDir()).SetSettings(policy.Settings).ExecX(e.ctx)
	e.uri, _ = fs.NewUriFromString("cloudreve://my/parts.txt")
	e.start(encrypted, "")
	return e
}

// start begins an upload of a new file, or of a new version of it.
func (e *partsEnv) start(encrypted bool, entityType string) {
	service := &CreateUploadSessionService{Uri: e.uri.String(), Size: 10, EntityType: entityType}
	if encrypted {
		service.EncryptionSupported = []types.Cipher{types.CipherAES256CTR}
	}
	created, err := service.Create(e.as(e.alex))
	require.NoError(e.t, err)
	require.Equal(e.t, encrypted, created.EncryptMetadata != nil)
	e.id, e.encrypted = created.SessionID, encrypted
}

func (e *partsEnv) send(index, length int, body io.ReadCloser) int {
	c, _ := e.request(e.alex, http.MethodPost, "/")
	c.Request.Body = body
	c.Request.Header.Set("Content-Length", strconv.Itoa(length))
	if err := (&UploadService{ID: e.id, Index: index}).LocalUpload(c); err != nil {
		return serializer.Err(e.ctx, err).Code
	}
	return 0
}

func (e *partsEnv) part(index int, data string) int {
	return e.send(index, len(data), io.NopCloser(bytes.NewBufferString(data)))
}

// late starts a request for a part that stops before its first byte (half 0) or in the middle of it
// (half 1). The returned function lets it go on and gives its answer.
func (e *partsEnv) late(index int, data string, half int, err error) func() int {
	body, answer := newSlowBody(data), make(chan int, 1)
	body.err = err
	if half == 0 {
		body.rest, body.first = bytes.NewBufferString(data), bytes.NewReader(nil)
	}
	go func() { answer <- e.send(index, len(data), body) }()
	<-body.asked[1]
	return func() int {
		close(body.goOn)
		return <-answer
	}
}

func (e *partsEnv) session() (fs.UploadSession, bool) {
	raw, ok := e.dep.KV().Get(manager.UploadSessionCachePrefix + e.id)
	if !ok {
		return fs.UploadSession{}, false
	}
	return raw.(fs.UploadSession), true
}

// stored returns what is on the disk for the file: encrypted files are sent encrypted.
func (e *partsEnv) stored() string {
	file, err := manager.NewFileManager(e.dep, e.alex).Get(e.as(e.alex), e.uri, dbfs.WithFileEntities(), dbfs.WithNotRoot())
	require.NoError(e.t, err)
	data, err := os.ReadFile(file.PrimaryEntity().Source())
	require.NoError(e.t, err)
	return string(data)
}

func eachStorage(t *testing.T, test func(t *testing.T, e *partsEnv)) {
	for name, encrypted := range map[string]bool{"plain": false, "encrypted": true} {
		t.Run(name, func(t *testing.T) { test(t, newPartsEnv(t, encrypted)) })
	}
}

// A request that was let in before the last part came does not write to the file any more.
func TestLatePartDoesNotChangeThePublishedFile(t *testing.T) {
	for half := range 2 {
		eachStorage(t, func(t *testing.T, e *partsEnv) {
			require.Zero(t, e.part(0, "0123"))
			require.Zero(t, e.part(1, "4567"))
			last, first := e.late(2, "XY", 0, nil), e.late(0, "abcd", half, nil)
			require.Zero(t, e.part(2, "89")) // does not wait for the two
			published := e.stored()
			require.Len(t, published, 10)
			require.Equal(t, "456789", published[4:])

			codes := []int{last(), first()}
			require.Equal(t, published, e.stored())
			require.Equal(t, []int{serializer.CodeUploadSessionExpired, serializer.CodeUploadSessionExpired}, codes)
			require.Equal(t, serializer.CodeUploadSessionExpired, e.part(2, "ZZ"))
			require.Equal(t, published, e.stored())

			// The next upload of the same file is not affected.
			e.start(e.encrypted, "version")
			require.Zero(t, e.part(2, "IJ"))
			require.Zero(t, e.part(1, "EFGH"))
			require.Zero(t, e.part(0, "ABCD"))
			require.Equal(t, "ABCDEFGHIJ", e.stored())
		})
	}
}

// restart stores the session and reads it again, as a server that is restarted does.
func (e *partsEnv) restart() {
	before, ok := e.session()
	require.True(e.t, ok)
	var stored bytes.Buffer
	require.NoError(e.t, gob.NewEncoder(&stored).Encode(before))
	var after fs.UploadSession
	require.NoError(e.t, gob.NewDecoder(&stored).Decode(&after))
	require.NoError(e.t, e.dep.KV().Set(manager.UploadSessionCachePrefix+e.id, after, 60))
}

// Once the completion began no part is written, whatever became of it, also after a restart.
func TestPartAfterTheCompletionFailed(t *testing.T) {
	eachStorage(t, func(t *testing.T, e *partsEnv) {
		require.Zero(t, e.part(0, "0123"))
		e.restart()
		require.Zero(t, e.part(1, "4567"))

		session, _ := e.session()
		fail := true
		e.client.Metadata.Use(func(next ent.Mutator) ent.Mutator {
			return ent.MutateFunc(func(ctx context.Context, m ent.Mutation) (ent.Value, error) {
				if fail {
					return nil, context.Canceled
				}
				return next.Mutate(ctx, m)
			})
		})
		require.NotZero(t, e.part(2, "89"))
		fail = false
		for range 2 {
			require.Equal(t, serializer.CodeUploadSessionExpired, e.part(2, "ZZ"))
			data, err := os.ReadFile(session.Props.SavePath)
			require.NoError(t, err)
			require.Equal(t, "0123456789", string(data))
			e.restart()
		}
		require.NoError(t, (&DeleteUploadSessionService{ID: e.id, Uri: e.uri.String()}).Delete(e.as(e.alex)))
	})
}

// Part requests that hang or are cut off hold nothing up; the part can be sent again.
func TestCutOffPart(t *testing.T) {
	eachStorage(t, func(t *testing.T, e *partsEnv) {
		hanging := e.late(1, "4567", 1, nil)
		require.Equal(t, serializer.CodeIOFailed, e.late(1, "4567", 1, io.ErrUnexpectedEOF)())
		_, open := e.session()
		require.True(t, open)
		require.Zero(t, e.part(2, "89"))
		require.Zero(t, e.part(1, "4567"))
		require.Zero(t, e.part(0, "0123"))
		require.Equal(t, "0123456789", e.stored())
		require.Equal(t, serializer.CodeUploadSessionExpired, hanging())
		require.Equal(t, "0123456789", e.stored())
	})
}

func TestCancelWhileAPartIsWritten(t *testing.T) {
	eachStorage(t, func(t *testing.T, e *partsEnv) {
		goOn := e.late(0, "0123", 1, nil)
		require.NoError(t, (&DeleteUploadSessionService{ID: e.id, Uri: e.uri.String()}).Delete(e.as(e.alex)))
		goOn()
		_, err := manager.NewFileManager(e.dep, e.alex).Get(e.as(e.alex), e.uri)
		require.Error(t, err)
		require.Equal(t, serializer.CodeUploadSessionExpired, e.part(1, "4567"))
	})
}

// The same parts twice at once, different parts at once: one file, which stays as it was published.
func TestPartsAtOnce(t *testing.T) {
	eachStorage(t, func(t *testing.T, e *partsEnv) {
		entityType := ""
		for range 20 {
			var wg sync.WaitGroup
			for index, data := range []string{"0123", "4567", "89"} {
				for _, data := range []string{data, "abcd"[:len(data)]} {
					wg.Add(1)
					go func() {
						defer wg.Done()
						// Requests at once can get in each other's way at the lock: they come again.
						code := serializer.CodeLockConflict
						for code == serializer.CodeLockConflict {
							code = e.part(index, data)
						}
						assert.Contains(t, []int{0, serializer.CodeUploadSessionExpired}, code)
					}()
				}
			}
			published, over := make(chan string, 1), make(chan struct{})
			go func() {
				defer close(published)
				for {
					if _, open := e.session(); !open {
						published <- e.stored()
						return
					}
					select {
					case <-over:
						return
					case <-time.After(50 * time.Microsecond):
					}
				}
			}()
			wg.Wait()
			close(over)
			if content, ok := <-published; ok {
				require.Equal(t, content, e.stored())
			}
			if _, open := e.session(); open {
				// The lock was in the way of the completion.
				require.NoError(t, (&DeleteUploadSessionService{ID: e.id, Uri: e.uri.String()}).Delete(e.as(e.alex)))
			} else {
				entityType = "version"
			}
			e.start(e.encrypted, entityType)
		}
	})
}
