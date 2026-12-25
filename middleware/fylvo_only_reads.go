package middleware

import (
	"net/http"
	"slices"

	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs/dbfs"
	"github.com/gin-gonic/gin"
)

// OnlyReads marks the GET requests of these routes with inventory.WithReaders, so that they do not wait
// for what others store. A route belongs here only when all it does is read; what still writes in it has
// to take the mark away (inventory.WithoutReaders). A route that is missing here is slower, not wrong.
//
// A request with a context hint is never marked: the folders it reads are remembered for the next ones,
// which would go by what was just being changed.
func OnlyReads(routes ...string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.Method == http.MethodGet && slices.Contains(routes, c.FullPath()) &&
			c.GetHeader(dbfs.ContextHintHeader) == "" {
			c.Request = c.Request.WithContext(inventory.WithReaders(c.Request.Context()))
		}
		c.Next()
	}
}
