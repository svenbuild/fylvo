package explorer

import (
	"bytes"
	"io"
	"net/http"
	"strconv"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/manager"
	"github.com/cloudreve/Cloudreve/v4/pkg/util"
	"github.com/cloudreve/Cloudreve/v4/pkg/wopi"
	"github.com/stretchr/testify/require"
)

// Fylvo: an office window opened for one file saves a copy under a new name, never over another file.
func TestSaveAsReplacesNoOtherFile(t *testing.T) {
	e := newConnectedEnv(t)
	policy := e.client.StoragePolicy.GetX(e.ctx, 1)
	policy.Update().SetDirNameRule(t.TempDir()).ExecX(e.ctx)

	put := func(name, content string) {
		c, _ := e.request(e.alex, http.MethodPut, "/")
		c.Request.Body = io.NopCloser(bytes.NewBufferString(content))
		c.Request.Header.Set("Content-Length", strconv.Itoa(len(content)))
		_, err := (&FileUpdateService{Uri: "cloudreve://my/" + name}).PutContent(c, nil)
		require.NoError(t, err)
	}
	get := func(name string) fs.File {
		uri, err := fs.NewUriFromString("cloudreve://my/" + name)
		require.NoError(t, err)
		// Not recycled: that would empty the file it returns.
		file, err := manager.NewFileManager(e.dep, e.alex).Get(e.as(e.alex), uri)
		require.NoError(t, err)
		return file
	}
	put("letter.docx", "letter")
	put("other.docx", "other")
	before := get("other.docx").PrimaryEntityID()

	saveAs := func(name string) int {
		c, rec := e.request(e.alex, http.MethodPost, "/")
		util.WithValue(c, manager.ViewerSessionCacheCtx{}, &manager.ViewerSessionCache{
			Uri: "cloudreve://my/letter.docx", UserID: e.alex.ID, FileID: get("letter.docx").ID(), Action: types.ViewerActionEdit})
		c.Request.Body = io.NopCloser(bytes.NewBufferString("changed"))
		c.Request.Header.Set("Content-Length", "7")
		c.Request.Header.Set(wopi.SuggestedTargetHeader, name)
		require.NoError(t, (&WopiService{}).PutContent(c, true))
		c.Writer.WriteHeaderNow()
		return rec.Code
	}
	require.Equal(t, http.StatusConflict, saveAs("other.docx"))
	require.Equal(t, http.StatusConflict, saveAs("Other.docx"))
	require.Equal(t, before, get("other.docx").PrimaryEntityID())
	require.Equal(t, http.StatusOK, saveAs("copy.docx"))
	require.EqualValues(t, 7, get("copy.docx").Size())
}
