package explorer

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/manager"
	"github.com/cloudreve/Cloudreve/v4/pkg/serializer"
	"github.com/gin-gonic/gin/binding"
	"github.com/stretchr/testify/require"
)

// Fylvo: replace_names as a client sends it, with more names than a question shows.
func TestMoveReplacesTheNamesOfTheQuestion(t *testing.T) {
	e := newConnectedEnv(t)
	m := manager.NewFileManager(e.dep, e.alex)
	create := func(raw string, typ types.FileType) {
		uri, err := fs.NewUriFromString(raw)
		require.NoError(t, err)
		_, err = m.Create(e.ctx, uri, typ)
		require.NoError(t, err)
	}
	create("cloudreve://my/from", types.FileTypeFolder)
	create("cloudreve://my/to", types.FileTypeFolder)
	uris := make([]string, 0)
	for i := 0; i < 25; i++ {
		create(fmt.Sprintf("cloudreve://my/from/%d.txt", i), types.FileTypeFile)
		create(fmt.Sprintf("cloudreve://my/to/%d.txt", i), types.FileTypeFile)
		uris = append(uris, fmt.Sprintf(`"cloudreve://my/from/%d.txt"`, i))
	}
	move := func(fields string) serializer.Response {
		service := &MoveFileService{}
		require.NoError(t, binding.JSON.BindBody([]byte(`{"uris":[`+strings.Join(uris, ",")+`],"dst":"cloudreve://my/to",`+fields+`}`), service))
		if err := service.Move(e.as(e.alex)); err != nil {
			return serializer.Err(e.ctx, err)
		}
		return serializer.Response{}
	}

	question := move(`"report_conflicts":true`)
	require.Equal(t, serializer.CodeNameTakenBatch, question.Code)
	var answer struct {
		Names []string
		Total int
	}
	raw, err := json.Marshal(question.Data)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &answer))
	require.Len(t, answer.Names, 25)
	require.Equal(t, 25, answer.Total)

	// An empty list is a list. Incomplete ones get the same answer.
	require.Equal(t, question.Data, move(`"on_conflict":"replace","replace_names":[]`).Data)
	require.Equal(t, question.Data, move(`"on_conflict":"replace","replace_names":["0.txt"]`).Data)

	names, err := json.Marshal(answer.Names)
	require.NoError(t, err)
	require.Zero(t, move(`"on_conflict":"replace","replace_names":`+string(names)).Code)
}
