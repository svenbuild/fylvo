package middleware

import (
	"bytes"
	stdgzip "compress/gzip"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/gin-contrib/gzip"
	"github.com/gin-gonic/gin"
	kgzip "github.com/klauspost/compress/gzip"
	"github.com/stretchr/testify/require"
)

// The answers with Gzip are the ones of gin-contrib/gzip, which it replaced: status, headers and
// content. Only the packed bytes may differ.
func TestGzipAnswersAsBefore(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	noise := make([]byte, 300_000)
	rand.New(rand.NewSource(1)).Read(noise)
	text := strings.Repeat("a line of text\n", 20_000)

	handlers := map[string]gin.HandlerFunc{
		"text":         func(c *gin.Context) { c.String(200, text) },
		"short":        func(c *gin.Context) { c.String(200, "ok") },
		"noise":        func(c *gin.Context) { c.Data(200, "video/mp4", noise) },
		"written only": func(c *gin.Context) { _, _ = c.Writer.Write(noise[:1000]) },
		"nothing":      func(c *gin.Context) {},
		"no content":   func(c *gin.Context) { c.Status(204) },
		"not modified": func(c *gin.Context) { c.Header("Etag", `"x"`); c.Writer.WriteHeader(304) },
		"header now":   func(c *gin.Context) { c.Status(201); c.Writer.WriteHeaderNow() },
		"flush first":  func(c *gin.Context) { c.Status(207); c.Writer.Flush(); _, _ = c.Writer.WriteString(text) },
		"flushed 404":  func(c *gin.Context) { c.Status(404); c.Writer.Flush() },
		"empty write":  func(c *gin.Context) { _, _ = c.Writer.Write(nil) },
		"empty 201":    func(c *gin.Context) { c.Status(201) },
		"redirect":     func(c *gin.Context) { c.Redirect(302, "/other") },
		"error":        func(c *gin.Context) { c.Header("Etag", `"x"`); c.String(404, text) },
		"error, empty": func(c *gin.Context) { c.Status(401); c.Abort() },
		"http.Error":   func(c *gin.Context) { http.Error(c.Writer, "gone", 410) },
		"with length": func(c *gin.Context) {
			c.Header("Content-Length", "300000")
			c.Status(206)
			_, _ = c.Writer.Write(noise)
		},
		"in parts": func(c *gin.Context) {
			c.Status(207)
			for i := range 50 {
				_, _ = c.Writer.WriteString(text[i*100 : (i+1)*100])
				if i%20 == 0 {
					c.Writer.Flush()
				}
			}
		},
	}

	type answer struct {
		status int
		header http.Header
		length int64
		body   string
	}
	ask := func(t *testing.T, pack, handler gin.HandlerFunc, method, path string, header map[string]string) answer {
		engine := gin.New()
		engine.Use(pack)
		engine.Any("/*path", handler)
		server := httptest.NewServer(engine)
		defer server.Close()
		request, err := http.NewRequest(method, server.URL+path, nil)
		require.NoError(t, err)
		for name, value := range header {
			request.Header.Set(name, value)
		}
		client := &http.Client{
			Transport:     &http.Transport{DisableCompression: true, DisableKeepAlives: true},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
		response, err := client.Do(request)
		require.NoError(t, err)
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		require.NoError(t, err)
		res := answer{status: response.StatusCode, header: response.Header, length: response.ContentLength, body: string(body)}
		if response.Header.Get("Content-Encoding") == "gzip" && res.length > 0 {
			// The length of the packed bytes may differ, not whether there is one.
			res.length = 1
			res.header.Set("Content-Length", "packed")
		}
		if response.Header.Get("Content-Encoding") == "gzip" && len(body) > 0 {
			reader, err := stdgzip.NewReader(strings.NewReader(res.body))
			require.NoError(t, err)
			unpacked, err := io.ReadAll(reader)
			require.NoError(t, err)
			res.body = string(unpacked)
		}
		res.header.Del("Date")
		return res
	}

	packed := 0
	for name, handler := range handlers {
		for _, method := range []string{"GET", "HEAD", "PROPFIND"} {
			for _, path := range []string{"/dav/video.mp4", "/dav/photo.jpg", "/dav/PHOTO.JPG", "/api/v4/file", "/index.html"} {
				for _, header := range []map[string]string{
					{}, {"Accept-Encoding": "gzip"}, {"Accept-Encoding": "br, gzip;q=0.5", "ETag": `"y"`}, {"Accept-Encoding": "br"},
				} {
					before := ask(t, gzip.Gzip(gzip.DefaultCompression, gzip.WithExcludedPaths([]string{"/api/", "/craft"})), handler, method, path, header)
					now := ask(t, Gzip("/api/", "/craft"), handler, method, path, header)
					require.Equal(t, before, now, "%s %s %s %v", name, method, path, header)
					if now.header.Get("Content-Encoding") == "gzip" {
						packed++
					}
				}
			}
		}
	}
	require.NotZero(t, packed)
}

// Packed at least as small as before where it matters, and nothing gets lost with either packer.
func TestGzipSizes(t *testing.T) {
	noise := make([]byte, 1<<20)
	rand.New(rand.NewSource(1)).Read(noise)
	table, r := strings.Builder{}, rand.New(rand.NewSource(2))
	for i := range 40_000 {
		fmt.Fprintf(&table, "%d,%.3f,%s,2026-%02d-%02d\n", i, r.NormFloat64()*5+20, []string{"ok", "warn", "error"}[r.Intn(3)], r.Intn(12)+1, r.Intn(28)+1)
	}
	source, err := os.ReadFile("fylvo_craft.go")
	require.NoError(t, err)

	pack := func(w io.WriteCloser, out *bytes.Buffer, data []byte) int {
		_, err := w.Write(data)
		require.NoError(t, err)
		require.NoError(t, w.Close())
		reader, err := stdgzip.NewReader(bytes.NewReader(out.Bytes()))
		require.NoError(t, err)
		unpacked, err := io.ReadAll(reader)
		require.NoError(t, err)
		require.True(t, bytes.Equal(data, unpacked))
		return out.Len()
	}
	for name, c := range map[string]struct {
		data    []byte
		packers *gzipPackers
	}{
		"packed already":             {noise, gzipQuick},
		"table":                      {[]byte(table.String()), gzipWell},
		"source":                     {source, gzipWell},
		"short":                      {noise[:100], gzipWell},
		"text before what is packed": {append([]byte(table.String())[:64<<10], noise...), gzipWell},
	} {
		packers := packersFor(c.data[:min(len(c.data), 32<<10)])
		require.Same(t, c.packers, packers, name)
		var before, now bytes.Buffer
		old, err := stdgzip.NewWriterLevel(&before, stdgzip.DefaultCompression)
		require.NoError(t, err)
		packer, err := kgzip.NewWriterLevel(&now, packers.level)
		require.NoError(t, err)
		sizeBefore, sizeNow := pack(old, &before, c.data), pack(packer, &now, c.data)
		require.LessOrEqual(t, float64(sizeNow), 1.02*float64(sizeBefore), "%s: %d, was %d", name, sizeNow, sizeBefore)
	}
}
