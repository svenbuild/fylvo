package explorer

import (
	"context"

	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs/dbfs"
	"github.com/cloudreve/Cloudreve/v4/pkg/hashid"
	"github.com/gin-gonic/gin"
)

// expected returns the context of a change of own or shared files that names the files it
// means (Fylvo, see dbfs.WithExpectedIDs). An address without an id changes whatever is there,
// as for clients that send none.
func (ids connectedIDs) expected(c *gin.Context, hasher hashid.Encoder) context.Context {
	if len(ids) == 0 {
		return c
	}

	return dbfs.WithExpectedIDs(c, ids.decode(hasher, hashid.FileID))
}

func (ids connectedIDs) decode(hasher hashid.Encoder, kind int) dbfs.ExpectedIDs {
	expected := make(dbfs.ExpectedIDs, len(ids))
	for raw, hashed := range ids {
		uri, err := fs.NewUriFromString(raw)
		if err != nil || hashed == "" {
			continue
		}
		expected.Expect(uri, decodeID(hashed, hasher, kind))
	}
	return expected
}

// expectedFileID is the id of the file a save replaces, 0 when the client named none.
func expectedFileID(hashed string, hasher hashid.Encoder) int {
	if hashed == "" {
		return 0
	}
	return decodeID(hashed, hasher, hashid.FileID)
}

func decodeID(hashed string, hasher hashid.Encoder, kind int) int {
	id, err := hasher.Decode(hashed, kind)
	if err != nil {
		return -1 // nothing has it
	}
	return id
}
