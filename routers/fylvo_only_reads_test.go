package routers

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cloudreve/Cloudreve/v4/application/dependency"
	"github.com/cloudreve/Cloudreve/v4/application/dependency/deptest"
	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/file"
	"github.com/cloudreve/Cloudreve/v4/ent/user"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/auth"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs/dbfs"
	"github.com/cloudreve/Cloudreve/v4/pkg/hashid"
	"github.com/gin-gonic/gin"
	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/require"
)

// Fylvo: who opens a folder does not wait for what somebody else is storing, from the session on. Every
// other route waits, as what it decides on has to be stored.
func TestOnlyReadsDoNotWaitForATransaction(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, dep := deptest.New(t)
	engine := InitRouter(dep)
	db := dep.DBClient()
	u := deptest.NewUser(t, db, "anna@example.com", 2)
	token, err := dep.TokenAuth().Issue(ctx, &auth.IssueTokenArgs{User: u})
	require.NoError(t, err)
	picture := storePicture(t, ctx, dep, u.ID)
	share := db.Share.Create().SetUserID(u.ID).SetFileID(picture.FileChildren).SaveX(ctx)

	// request returns the data of the answer, or false when it did not come in time.
	request := func(target string, headers ...string) (chan map[string]any, func(time.Duration) (map[string]any, bool)) {
		answer := make(chan map[string]any, 1)
		go func() {
			req := httptest.NewRequest("GET", target, nil)
			req.Header.Set("Authorization", "Bearer "+token.AccessToken)
			for i := 0; i < len(headers); i += 2 {
				req.Header.Set(headers[i], headers[i+1])
			}
			rec := httptest.NewRecorder()
			engine.ServeHTTP(rec, req)
			var body map[string]any
			_ = json.Unmarshal(rec.Body.Bytes(), &body)
			answer <- body
		}()
		return answer, func(limit time.Duration) (map[string]any, bool) {
			select {
			case body := <-answer:
				return body, true
			case <-time.After(limit):
				return nil, false
			}
		}
	}

	uri := url.QueryEscape("cloudreve://my/Pictures/" + picture.Name)
	marked := []string{"/api/v4/file?uri=" + url.QueryEscape("cloudreve://my"), "/api/v4/file?uri=" + url.QueryEscape("cloudreve://my?name=a"),
		"/api/v4/file?uri=" + url.QueryEscape(fs.NewShareUri(hashid.EncodeShareID(dep.HashIDEncoder(), share.ID), "")), "/api/v4/file/info?extended=true&uri=" + uri,
		"/api/v4/user/capacity"}
	hint := []string{dbfs.ContextHintHeader, uuid.Must(uuid.NewV4()).String()}
	unmarked := map[string][]string{"/api/v4/user/me": nil, "/api/v4/file/thumb?uri=" + uri: nil, marked[0]: hint}
	// The settings and the policy are read into the cache once.
	for _, target := range marked {
		_, wait := request(target)
		body, ok := wait(10 * time.Second)
		require.True(t, ok, target)
		require.EqualValues(t, 0, body["code"], "%s: %v", target, body)
	}

	tx, err := db.Tx(ctx)
	require.NoError(t, err)
	require.NoError(t, tx.User.Update().Where(user.ID(u.ID)).SetNick("new").Exec(ctx))
	for _, target := range marked {
		_, wait := request(target)
		body, ok := wait(5 * time.Second)
		require.True(t, ok, "%s waits for the transaction", target)
		require.EqualValues(t, 0, body["code"], "%s: %v", target, body)
	}
	var pending []chan map[string]any
	defer func() {
		_ = tx.Rollback() // when the test failed: they wait for it
		for _, answer := range pending {
			<-answer
		}
	}()
	for target, headers := range unmarked {
		answer, wait := request(target, headers...)
		body, early := wait(150 * time.Millisecond)
		require.False(t, early, "%s %v does not wait for the transaction: %v", target, headers, body)
		pending = append(pending, answer)
	}
	require.NoError(t, tx.Commit())
}

// storePicture stores a picture with a thumbnail and returns it.
func storePicture(t *testing.T, ctx context.Context, dep dependency.Dep, owner int) *ent.File {
	db := dep.DBClient()
	root := db.File.Create().SetName(inventory.RootFolderName).SetType(int(types.FileTypeFolder)).SetOwnerID(owner).SaveX(ctx)
	folder := db.File.Create().SetName("Pictures").SetType(int(types.FileTypeFolder)).SetOwnerID(owner).SetParent(root).SaveX(ctx)
	source := filepath.Join(t.TempDir(), "picture")
	require.NoError(t, os.WriteFile(source, []byte("x"), 0o600))
	policy := db.StoragePolicy.Query().FirstIDX(ctx)
	picture := db.File.Create().SetName("a.jpg").SetType(int(types.FileTypeFile)).SetOwnerID(owner).SetParent(folder).
		SetStoragePolicyFiles(policy).SaveX(ctx)
	for _, kind := range []types.EntityType{types.EntityTypeVersion, types.EntityTypeThumbnail} {
		stored := db.Entity.Create().SetType(int(kind)).SetSource(source).SetSize(1).SetReferenceCount(1).
			SetStoragePolicyID(policy).AddFile(picture).SaveX(ctx)
		if kind == types.EntityTypeVersion {
			db.File.Update().Where(file.ID(picture.ID)).SetPrimaryEntity(stored.ID).ExecX(ctx)
		}
	}
	return picture
}
