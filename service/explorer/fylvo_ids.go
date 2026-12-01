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

	expected := make(dbfs.ExpectedIDs, len(ids))
	for raw, hashed := range ids {
		uri, err := fs.NewUriFromString(raw)
		if err != nil || hashed == "" {
			continue
		}
		id, err := hasher.Decode(hashed, hashid.FileID)
		if err != nil {
			id = -1 // no file has it
		}
		expected.Expect(uri, id)
	}
	return dbfs.WithExpectedIDs(c, expected)
}
