package entitysource

import (
	"bytes"
	"context"
	"crypto/tls"
	"io"
	"math/rand"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/driver/local"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/encrypt"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/cloudreve/Cloudreve/v4/pkg/hashid"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// Fylvo: what a client gets of a file in the local storage, over a real connection.

type noMime struct{}

func (noMime) TypeByName(string) string { return "" }

type testEntity struct {
	fs.Entity
	size  int64
	props *types.EntityProps
}

func (e *testEntity) Size() int64               { return e.size }
func (e *testEntity) Props() *types.EntityProps { return e.props }

type serveTest struct {
	path   string
	size   int64
	props  *types.EntityProps
	opts   []EntitySourceOption
	tls    bool
	status int
}

// ask serves the file to one request and returns the answer and its body.
func (s *serveTest) ask(t *testing.T, method string, header map[string]string) (*http.Response, []byte, error) {
	t.Helper()
	gin.SetMode(gin.ReleaseMode)
	l := logging.NewConsoleLogger(logging.LevelError)
	hasher, err := hashid.New("salt")
	require.NoError(t, err)
	entity, err := local.NewLocalFileEntity(types.EntityTypeVersion, s.path)
	require.NoError(t, err)
	policy := &ent.StoragePolicy{Type: types.PolicyTypeLocal}

	engine := gin.New()
	engine.Handle(method, "/file", func(c *gin.Context) {
		source := NewEntitySource(&testEntity{entity, s.size, s.props}, local.New(policy, l), policy, nil, nil, hasher, nil, l, nil,
			noMime{}, func(types.Cipher) (encrypt.Cryptor, error) { return encrypt.NewAES256CTR(nil), nil }, WithContext(c))
		defer source.Close()
		source.Serve(c.Writer, c.Request, s.opts...)
		s.status = c.Writer.Status()
	})
	server := httptest.NewUnstartedServer(engine)
	if s.tls {
		server.StartTLS()
	} else {
		server.Start()
	}
	defer server.Close()

	request, err := http.NewRequest(method, server.URL+"/file", nil)
	require.NoError(t, err)
	for key, value := range header {
		request.Header.Set(key, value)
	}
	client := &http.Client{Transport: &http.Transport{DisableCompression: true, TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	defer client.CloseIdleConnections()
	response, err := client.Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	return response, body, err
}

func newServeTest(t *testing.T, size int) (*serveTest, []byte) {
	content := make([]byte, size)
	rand.New(rand.NewSource(1)).Read(content)
	path := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(path, content, 0o644))
	return &serveTest{path: path, size: int64(size)}, content
}

func TestServeWhole(t *testing.T) {
	for _, size := range []int{0, 1, 511, 512, 513, 4096, 3<<20 + 17} {
		s, content := newServeTest(t, size)
		response, body, err := s.ask(t, "GET", nil)
		require.NoError(t, err)
		require.Equal(t, 200, response.StatusCode)
		require.Equal(t, 200, s.status)
		require.True(t, bytes.Equal(content, body), "size %d", size)
		require.Equal(t, strconv.Itoa(size), response.Header.Get("Content-Length"))
		require.Equal(t, "bytes", response.Header.Get("Accept-Ranges"))
		require.NotEmpty(t, response.Header.Get("Etag"))
		require.Equal(t, http.DetectContentType(content[:min(size, 512)]), response.Header.Get("Content-Type"))

		response, body, err = s.ask(t, "HEAD", nil)
		require.NoError(t, err)
		require.Equal(t, 200, response.StatusCode)
		require.Empty(t, body)
		require.Equal(t, int64(size), response.ContentLength)
	}
}

func TestServeRanges(t *testing.T) {
	s, content := newServeTest(t, 1<<20+5)
	size := strconv.Itoa(len(content))
	for value, want := range map[string]struct {
		body   []byte
		range_ string
	}{
		"bytes=0-0":            {content[:1], "bytes 0-0/" + size},
		"bytes=100-":           {content[100:], "bytes 100-" + strconv.Itoa(len(content)-1) + "/" + size},
		"bytes=700000-700999":  {content[700000:701000], "bytes 700000-700999/" + size},
		"bytes=-10":            {content[len(content)-10:], "bytes " + strconv.Itoa(len(content)-10) + "-" + strconv.Itoa(len(content)-1) + "/" + size},
		"bytes=5-999999999999": {content[5:], "bytes 5-" + strconv.Itoa(len(content)-1) + "/" + size},
	} {
		response, body, err := s.ask(t, "GET", map[string]string{"Range": value})
		require.NoError(t, err)
		require.Equal(t, 206, response.StatusCode, value)
		require.Equal(t, 206, s.status, value)
		require.True(t, bytes.Equal(want.body, body), value)
		require.Equal(t, want.range_, response.Header.Get("Content-Range"))
		require.Equal(t, int64(len(want.body)), response.ContentLength)
	}

	response, _, err := s.ask(t, "GET", map[string]string{"Range": "bytes=9999999-"})
	require.NoError(t, err)
	require.Equal(t, 416, response.StatusCode)

	response, body, err := s.ask(t, "GET", map[string]string{"Range": "bytes=1-3,900000-900100"})
	require.NoError(t, err)
	require.Equal(t, 206, response.StatusCode)
	_, params, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
	require.NoError(t, err)
	parts := multipart.NewReader(bytes.NewReader(body), params["boundary"])
	for _, want := range [][]byte{content[1:4], content[900000:900101]} {
		part, err := parts.NextPart()
		require.NoError(t, err)
		got, err := io.ReadAll(part)
		require.NoError(t, err)
		require.True(t, bytes.Equal(want, got))
	}
}

func TestServeConditions(t *testing.T) {
	s, content := newServeTest(t, 100_000)
	response, _, err := s.ask(t, "GET", nil)
	require.NoError(t, err)
	etag := response.Header.Get("Etag")

	response, body, err := s.ask(t, "GET", map[string]string{"If-None-Match": etag})
	require.NoError(t, err)
	require.Equal(t, 304, response.StatusCode)
	require.Empty(t, body)

	response, _, err = s.ask(t, "GET", map[string]string{"If-Match": `"other"`})
	require.NoError(t, err)
	require.Equal(t, 412, response.StatusCode)

	// Another version than the one the client has a part of: the whole file.
	response, body, err = s.ask(t, "GET", map[string]string{"Range": "bytes=10-20", "If-Range": `"other"`})
	require.NoError(t, err)
	require.Equal(t, 200, response.StatusCode)
	require.True(t, bytes.Equal(content, body))
}

func TestServeOtherWays(t *testing.T) {
	t.Run("speed limit", func(t *testing.T) {
		s, content := newServeTest(t, 300_000)
		s.opts = []EntitySourceOption{WithSpeedLimit(100 << 20)}
		_, body, err := s.ask(t, "GET", map[string]string{"Range": "bytes=7-"})
		require.NoError(t, err)
		require.True(t, bytes.Equal(content[7:], body))
	})
	t.Run("tls", func(t *testing.T) {
		s, content := newServeTest(t, 300_000)
		s.tls = true
		_, body, err := s.ask(t, "GET", map[string]string{"Range": "bytes=7-"})
		require.NoError(t, err)
		require.True(t, bytes.Equal(content[7:], body))
	})
	t.Run("encrypted", func(t *testing.T) {
		s, plain := newServeTest(t, 300_000)
		secret := &types.EncryptMetadata{Algorithm: types.CipherAES256CTR, KeyPlainText: make([]byte, 32), IV: make([]byte, 16)}
		cryptor := encrypt.NewAES256CTR(nil)
		require.NoError(t, cryptor.LoadMetadata(context.Background(), secret))
		require.NoError(t, cryptor.SetSource(io.NopCloser(bytes.NewReader(plain)), nil, s.size, 0))
		stored, err := io.ReadAll(cryptor)
		require.NoError(t, err)
		require.False(t, bytes.Equal(plain, stored))
		require.NoError(t, os.WriteFile(s.path, stored, 0o644))
		s.props = &types.EntityProps{EncryptMetadata: secret}
		for value, want := range map[string][]byte{"": plain, "bytes=1001-200000": plain[1001:200001]} {
			_, body, err := s.ask(t, "GET", map[string]string{"Range": value})
			require.NoError(t, err)
			require.True(t, bytes.Equal(want, body), value)
		}
	})
}

// A file that is shorter than the database says must not look like a complete download.
func TestServeOfShortFileBreaksOff(t *testing.T) {
	s, content := newServeTest(t, 200_000)
	s.size = 300_000
	response, body, err := s.ask(t, "GET", nil)
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	require.Equal(t, int64(300_000), response.ContentLength)
	require.True(t, bytes.Equal(content, body))
}
