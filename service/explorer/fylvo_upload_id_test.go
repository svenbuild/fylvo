package explorer

import (
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs/dbfs"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/manager"
	"github.com/cloudreve/Cloudreve/v4/pkg/serializer"
	"github.com/gin-gonic/gin/binding"
	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/require"
)

// Fylvo: PUT /file/upload with a session_id as a client sends it, down to the chunks on the disk of a
// local storage, plain and encrypted.
func TestUploadUnderTheIDOfTheClient(t *testing.T) {
	for name, encrypted := range map[string]bool{"plain": false, "encrypted": true} {
		t.Run(name, func(t *testing.T) {
			e := newConnectedEnv(t)
			policy := e.client.StoragePolicy.GetX(e.ctx, 1)
			policy.Settings.ChunkSize, policy.Settings.Encryption = 4, encrypted
			policy.Update().SetDirNameRule(t.TempDir()).SetSettings(policy.Settings).ExecX(e.ctx)

			create := func(uri, id, fields string) (*UploadSessionResponse, int) {
				if encrypted {
					fields += `,"encryption_supported":["aes-256-ctr"]`
				}
				service := &CreateUploadSessionService{}
				body, err := json.Marshal(uri)
				require.NoError(t, err)
				require.NoError(t, binding.JSON.BindBody([]byte(`{"uri":`+string(body)+`,"size":10,"session_id":"`+id+`"`+fields+`}`), service))
				res, err := service.Create(e.as(e.alex))
				if err != nil {
					return nil, serializer.Err(e.ctx, err).Code
				}
				require.Equal(t, encrypted, res.EncryptMetadata != nil)
				return res, 0
			}
			chunk := func(id string, index int, data string) int {
				err := (&UploadService{ID: id, Index: index}).LocalUpload(e.withBody(e.alex, http.MethodPost, []byte(data)))
				if err != nil {
					return serializer.Err(e.ctx, err).Code
				}
				return 0
			}
			cancel := func(uri, id string) error {
				return (&DeleteUploadSessionService{ID: id, Uri: uri}).Delete(e.as(e.alex))
			}
			content := func(uri string) string {
				m := manager.NewFileManager(e.dep, e.alex)
				parsed, err := fs.NewUriFromString(uri)
				require.NoError(t, err)
				ctx := e.as(e.alex)
				file, err := m.Get(ctx, parsed, dbfs.WithFileEntities(), dbfs.WithNotRoot())
				require.NoError(t, err)
				source, err := m.GetEntitySource(ctx, file.PrimaryEntityID())
				require.NoError(t, err)
				defer source.Close()
				data, err := io.ReadAll(source)
				require.NoError(t, err)
				return string(data)
			}
			newID := func() string { return uuid.Must(uuid.NewV4()).String() }
			uri := "cloudreve://my/new.txt"

			// Encryption is done by the client: what it sends is stored as it is.
			id := newID()
			res, code := create(uri, id, "")
			require.Zero(t, code)
			require.Equal(t, id, res.SessionID)
			require.Zero(t, chunk(id, 0, "0123"))

			// In the middle of it another request with the id. The upload goes on afterwards.
			_, code = create("cloudreve://my/other.txt", id, "")
			require.Equal(t, serializer.CodeConflict, code)
			_, code = create(uri, id, `,"entity_type":"version"`)
			require.Equal(t, serializer.CodeConflict, code)
			require.Zero(t, chunk(id, 2, "89"))
			require.Zero(t, chunk(id, 1, "4567"))
			first := content(uri)
			if !encrypted {
				require.Equal(t, "0123456789", first)
			}

			// A new version that is cancelled, and then its requests come once more.
			id = newID()
			_, code = create(uri, id, `,"entity_type":"version"`)
			require.Zero(t, code)
			require.Zero(t, chunk(id, 0, "abcd"))
			require.NoError(t, cancel(uri, id))
			_, code = create(uri, id, `,"entity_type":"version"`)
			require.Equal(t, serializer.CodeConflict, code)
			for index, data := range []string{"abcd", "efgh", "ij"} {
				require.Equal(t, serializer.CodeUploadSessionExpired, chunk(id, index, data))
			}
			require.Equal(t, first, content(uri))

			// The same for a new file that was never seen before it was cancelled.
			id = newID()
			require.Error(t, cancel("cloudreve://my/late.txt", id))
			_, code = create("cloudreve://my/late.txt", id, "")
			require.Equal(t, serializer.CodeConflict, code)
			require.Equal(t, serializer.CodeUploadSessionExpired, chunk(id, 0, "abcd"))

			// The file can be replaced under a new id, and without one.
			for _, sent := range []string{newID(), ""} {
				res, code = create(uri, sent, `,"entity_type":"version"`)
				require.Zero(t, code)
				require.True(t, res.SessionID == sent || sent == "")
				for index, data := range []string{"ABCD", "EFGH", "IJ"} {
					require.Zero(t, chunk(res.SessionID, index, data))
				}
				require.NotEqual(t, first, content(uri))
			}
		})
	}
}

// A connected storage makes the ids of its uploads itself.
func TestUploadIDOfTheClientIsNotForConnectedStorages(t *testing.T) {
	e := newConnectedEnv(t)
	id := uuid.Must(uuid.NewV4()).String()
	res, err := (&CreateUploadSessionService{Uri: e.root + "/a.bin", Size: 5, SessionID: id}).Create(e.as(e.alex))
	require.NoError(t, err)
	require.NotEqual(t, id, res.SessionID)
}
