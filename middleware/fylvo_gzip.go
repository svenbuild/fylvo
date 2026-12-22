package middleware

import (
	"io"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cloudreve/Cloudreve/v4/pkg/util"
	"github.com/gin-gonic/gin"
	"github.com/klauspost/compress/gzip"
)

// gzipPackers holds the packers that are free, by their level (util.PackLevel).
var gzipPackers sync.Map

// Gzip packs answers for clients that take gzip, except below the given paths. It decides and
// answers like github.com/gin-contrib/gzip, but with a packer that does not wear itself out on
// what is packed already: a WebDAV client may well ask for a video this way.
func Gzip(excludedPaths ...string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if !gzipWanted(c.Request, excludedPaths) {
			return
		}
		c.Header("Content-Encoding", "gzip")
		c.Writer.Header().Add("Vary", "Accept-Encoding")
		if etag := c.GetHeader("ETag"); etag != "" && !strings.HasPrefix(etag, "W/") {
			c.Header("ETag", "W/"+etag)
		}
		w := &gzipWriter{ResponseWriter: c.Writer}
		c.Writer = w
		defer func() {
			w.finish()
			if w.Size() >= 0 {
				c.Header("Content-Length", strconv.Itoa(w.Size()))
			}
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
	// packer is nil until there is something to pack, then it comes from idle.
	packer *gzip.Writer
	idle   *sync.Pool
	// status is 0 until the handler sets one or writes.
	status int
	set    bool
}

// start takes a packer for an answer that begins with data.
func (w *gzipWriter) start(data []byte) {
	if w.packer != nil {
		return
	}
	level := util.PackLevel(data)
	idle, _ := gzipPackers.LoadOrStore(level, &sync.Pool{})
	w.idle = idle.(*sync.Pool)
	packer, ok := w.idle.Get().(*gzip.Writer)
	if ok {
		packer.Reset(w.ResponseWriter)
	} else {
		packer, _ = gzip.NewWriterLevel(w.ResponseWriter, level)
	}
	// No time, as before. The packer would write a wrong one.
	packer.ModTime = time.Unix(0, 0)
	w.packer = packer
}

// finish ends the packed bytes. An error was sent as it is, and an answer without a body gets no
// gzip trailer.
func (w *gzipWriter) finish() {
	if w.status < http.StatusBadRequest && w.Size() >= 0 {
		w.start(nil)
	} else if w.packer != nil {
		w.packer.Reset(io.Discard)
	}
	if w.packer != nil {
		_ = w.packer.Close()
		w.idle.Put(w.packer)
		w.packer = nil
	}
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
	w.start(data)
	return w.packer.Write(data)
}

func (w *gzipWriter) WriteString(s string) (int, error) {
	return w.Write([]byte(s))
}

func (w *gzipWriter) Flush() {
	w.start(nil)
	_ = w.packer.Flush()
	w.ResponseWriter.Flush()
}

// plain takes back what was announced for a packed answer.
func (w *gzipWriter) plain() {
	for _, name := range []string{"Content-Encoding", "Vary", "ETag"} {
		w.Header().Del(name)
	}
}
