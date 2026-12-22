package middleware

import (
	"io"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"
	"github.com/klauspost/compress/gzip"
)

// gzipLevel makes answers at most a few percent bigger than level 6 of the standard library.
const gzipLevel = 6

// Gzip packs answers for clients that take gzip, except below the given paths. It decides and
// answers like github.com/gin-contrib/gzip, but with a packer that is several times faster and
// does not wear itself out on what is packed already: a WebDAV client may well ask for a video
// this way.
func Gzip(excludedPaths ...string) gin.HandlerFunc {
	packers := sync.Pool{New: func() any {
		packer, _ := gzip.NewWriterLevel(io.Discard, gzipLevel)
		return packer
	}}
	return func(c *gin.Context) {
		if !gzipWanted(c.Request, excludedPaths) {
			return
		}
		packer := packers.Get().(*gzip.Writer)
		packer.Reset(c.Writer)

		c.Header("Content-Encoding", "gzip")
		c.Writer.Header().Add("Vary", "Accept-Encoding")
		if etag := c.GetHeader("ETag"); etag != "" && !strings.HasPrefix(etag, "W/") {
			c.Header("ETag", "W/"+etag)
		}
		w := &gzipWriter{ResponseWriter: c.Writer, packer: packer}
		c.Writer = w
		defer func() {
			// An error is sent as it is, and an answer without a body gets no gzip trailer.
			if w.status >= http.StatusBadRequest || w.Size() < 0 {
				packer.Reset(io.Discard)
			}
			_ = packer.Close()
			if w.Size() >= 0 {
				c.Header("Content-Length", strconv.Itoa(w.Size()))
			}
			packers.Put(packer)
		}()
		c.Next()
	}
}

func gzipWanted(r *http.Request, excludedPaths []string) bool {
	if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") || strings.Contains(r.Header.Get("Connection"), "Upgrade") {
		return false
	}
	switch path.Ext(r.URL.Path) {
	case ".png", ".gif", ".jpeg", ".jpg":
		return false
	}
	for _, excluded := range excludedPaths {
		if strings.HasPrefix(r.URL.Path, excluded) {
			return false
		}
	}
	return true
}

type gzipWriter struct {
	gin.ResponseWriter
	packer *gzip.Writer
	// status is 0 until the handler sets one or writes.
	status int
	set    bool
}

func (w *gzipWriter) WriteHeader(code int) {
	w.status, w.set = code, true
	if code >= http.StatusBadRequest {
		w.plain()
	}
	w.Header().Del("Content-Length")
	w.ResponseWriter.WriteHeader(code)
}

func (w *gzipWriter) Status() int {
	if w.set {
		return w.status
	}
	return w.ResponseWriter.Status()
}

func (w *gzipWriter) Write(data []byte) (int, error) {
	w.Header().Del("Content-Length")
	w.status = w.Status()
	if w.status >= http.StatusBadRequest {
		w.plain()
		return w.ResponseWriter.Write(data)
	}
	return w.packer.Write(data)
}

func (w *gzipWriter) WriteString(s string) (int, error) {
	return w.Write([]byte(s))
}

func (w *gzipWriter) Flush() {
	_ = w.packer.Flush()
	w.ResponseWriter.Flush()
}

// plain takes back what was announced for a packed answer.
func (w *gzipWriter) plain() {
	for _, name := range []string{"Content-Encoding", "Vary", "ETag"} {
		w.Header().Del(name)
	}
}
