package explorer

import (
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/manager"
	"github.com/cloudreve/Cloudreve/v4/pkg/hashid"
	"github.com/cloudreve/Cloudreve/v4/pkg/serializer"
	"github.com/gin-gonic/gin/binding"
	"github.com/stretchr/testify/require"
)

// Fylvo: ids of own files, as a client sends them.

// create makes a file among the own files and returns its id as a client sees it.
func (e *connectedEnv) create(raw string) string {
	uri, err := fs.NewUriFromString(raw)
	require.NoError(e.t, err)
	file, err := manager.NewFileManager(e.dep, e.alex).Create(e.ctx, uri, types.FileTypeFile)
	require.NoError(e.t, err)
	return hashid.EncodeFileID(e.dep.HashIDEncoder(), file.ID())
}

// call sends a change of own files with a JSON body, as the routes do.
func (e *connectedEnv) call(op, body string) serializer.Response {
	bind := func(service any) {
		require.NoError(e.t, binding.JSON.BindBody([]byte(body), service))
	}
	var err error
	c := e.as(e.alex)
	switch op {
	case "rename":
		s := &RenameFileService{}
		bind(s)
		_, err = s.Rename(c)
	case "move":
		s := &MoveFileService{}
		bind(s)
		err = s.Move(c)
	case "delete":
		s := &DeleteFileService{}
		bind(s)
		err = s.Delete(c)
	case "restore":
		s := &DeleteFileService{}
		bind(s)
		err = s.Restore(c)
	case "metadata":
		s := &PatchMetadataService{}
		bind(s)
		err = s.Patch(c)
	}
	if err != nil {
		return serializer.Err(e.ctx, err)
	}
	return serializer.Response{}
}

func TestOwnFilesAreChangedByTheirIDs(t *testing.T) {
	e := newConnectedEnv(t)
	a, b := "cloudreve://my/a.txt", "cloudreve://my/b%20b.txt"
	old := e.create(a)
	require.Zero(t, e.call("rename", `{"uri":"`+a+`","new_name":"old.txt","ids":{"`+a+`":"`+old+`"}}`).Code)
	now, bID := e.create(a), e.create(b)
	_, err := manager.NewFileManager(e.dep, e.alex).Create(e.ctx, mustURI(t, "cloudreve://my/dir"), types.FileTypeFolder)
	require.NoError(t, err)

	// One row is refused with a code of its own, in every change.
	res := e.call("rename", `{"uri":"`+a+`","new_name":"x.txt","ids":{"`+a+`":"`+old+`"}}`)
	require.Equal(t, serializer.CodeOtherFile, res.Code)
	ids := `"ids":{"` + a + `":"` + old + `","cloudreve://my/b b.txt":"` + bID + `"}`
	for _, change := range []struct{ op, body string }{
		{"metadata", `{"uris":["` + a + `","` + b + `"],"patches":[{"key":"tag:x","value":"#fff"}],` + ids + `}`},
		{"move", `{"uris":["` + a + `","` + b + `"],"dst":"cloudreve://my/dir","copy":true,` + ids + `}`},
		{"delete", `{"uris":["` + a + `","` + b + `"],` + ids + `}`},
	} {
		res := e.call(change.op, change.body)
		require.Equal(t, serializer.CodeBatchOperationNotFullyCompleted, res.Code, change.op)
		require.Len(t, res.AggregatedError, 1, change.op)
		require.Equal(t, serializer.CodeOtherFile, res.AggregatedError.(map[string]serializer.Response)[a].Code, change.op)
	}

	// An id nothing has is refused, an empty one is none, and so is one for another address.
	require.Equal(t, serializer.CodeOtherFile, e.call("rename", `{"uri":"`+a+`","new_name":"x.txt","ids":{"`+a+`":"nonsense"}}`).Code)
	require.Zero(t, e.call("metadata", `{"uris":["`+a+`"],"patches":[{"key":"tag:x"}],"ids":{"`+a+`":""}}`).Code)
	require.Zero(t, e.call("metadata", `{"uris":["`+a+`"],"patches":[{"key":"tag:x"}],"ids":{"cloudreve://my/c":"`+old+`"}}`).Code)
	// A client without ids changes whatever is there, as before.
	require.Zero(t, e.call("metadata", `{"uris":["`+a+`"],"patches":[{"key":"tag:x"}]}`).Code)
	require.Zero(t, e.call("rename", `{"uri":"`+a+`","new_name":"c.txt","ids":{"`+a+`":"`+now+`"}}`).Code)
	require.Zero(t, e.call("delete", `{"uris":["cloudreve://my/c.txt"]}`).Code)
}

func mustURI(t *testing.T, raw string) *fs.URI {
	uri, err := fs.NewUriFromString(raw)
	require.NoError(t, err)
	return uri
}

func TestRestoreByIDs(t *testing.T) {
	e := newConnectedEnv(t)
	id := e.create("cloudreve://my/a.txt")
	require.Zero(t, e.call("delete", `{"uris":["cloudreve://my/a.txt"],"ids":{"cloudreve://my/a.txt":"`+id+`"}}`).Code)
	_, res, err := manager.NewFileManager(e.dep, e.alex).List(e.ctx, mustURI(t, "cloudreve://trash"), &manager.ListArgs{PageSize: 10})
	require.NoError(t, err)
	inTrash := res.Files[0].Uri(false).String()
	other := e.create("cloudreve://my/b.txt")

	refused := e.call("restore", `{"uris":["`+inTrash+`"],"ids":{"`+inTrash+`":"`+other+`"}}`)
	require.Equal(t, serializer.CodeOtherFile, refused.AggregatedError.(map[string]serializer.Response)[inTrash].Code)
	require.Zero(t, e.call("restore", `{"uris":["`+inTrash+`"],"ids":{"`+inTrash+`":"`+id+`"}}`).Code)
}

func TestDeletionsByVersion(t *testing.T) {
	e := newConnectedEnv(t)
	a, b := "cloudreve://my/a.txt", "cloudreve://my/b.txt"
	e.create(a)
	e.create(b)
	file, err := manager.NewFileManager(e.dep, e.alex).Get(e.ctx, mustURI(t, a))
	require.NoError(t, err)
	version := hashid.EncodeEntityID(e.dep.HashIDEncoder(), file.PrimaryEntityID())
	for _, wrong := range []string{"nonsense", hashid.EncodeEntityID(e.dep.HashIDEncoder(), file.PrimaryEntityID()+1)} {
		e.create(b + wrong)
		res := e.call("delete", `{"uris":["`+a+`","`+b+wrong+`"],"versions":{"`+a+`":"`+wrong+`"}}`)
		require.Len(t, res.AggregatedError, 1)
		require.Equal(t, serializer.CodeStaleVersion, res.AggregatedError.(map[string]serializer.Response)[a].Code)
	}
	require.Zero(t, e.call("delete", `{"uris":["`+b+`"],"versions":{"`+b+`":""}}`).Code)
	require.Zero(t, e.call("delete", `{"uris":["`+a+`"],"versions":{"`+a+`":"`+version+`"}}`).Code)
}

func TestSavesSendTheFileID(t *testing.T) {
	e := newConnectedEnv(t)
	a := "cloudreve://my/a.txt"
	old := e.create(a)
	require.Zero(t, e.call("rename", `{"uri":"`+a+`","new_name":"old.txt"}`).Code)
	e.create(a)
	requireStale := func(err error) { require.Equal(t, serializer.CodeStaleVersion, serializer.Err(e.ctx, err).Code) }

	create := &CreateUploadSessionService{}
	require.NoError(t, binding.JSON.BindBody([]byte(`{"uri":"`+a+`","size":1,"entity_type":"version","file_id":"`+old+`"}`), create))
	_, err := create.Create(e.as(e.alex))
	requireStale(err)

	c := e.as(e.alex)
	c.Request = httptest.NewRequest("PUT", "/?file_id="+old+"&uri="+url.QueryEscape(a), strings.NewReader("x")).WithContext(c.Request.Context())
	update := &FileUpdateService{}
	require.NoError(t, c.ShouldBindQuery(update))
	_, err = update.PutContent(c, nil)
	requireStale(err)
}
