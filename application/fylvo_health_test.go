package application

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func ask(h http.Handler, method, path string, header ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, nil)
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Set(header[i], header[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestWhileStarting(t *testing.T) {
	g := &gate{health: newHealth(func(context.Context) error { return errors.New("not asked while starting") })}
	server := httptest.NewUnstartedServer(g)
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()
	plain := httptest.NewServer(g)
	defer plain.Close()
	for _, s := range []*httptest.Server{server, plain} {
		for _, r := range []struct{ method, path, accept string }{
			{"POST", "/api/v4/session/token/refresh", "text/html"}, {"GET", "/api/v4/site/ping", "text/html, *; q=.2"},
			{"GET", "/dav", "text/html"}, {"PROPFIND", "/dav/folder", "*/*"}, {"GET", "/dav/a.html", "text/html"},
			{"PUT", "/dav/a.txt", ""}, {"GET", "/f/abc/a.txt", ""}, {"GET", "/sw.js", "*/*"}, {"HEAD", "/home", "text/html"},
		} {
			req, err := http.NewRequest(r.method, s.URL+r.path, strings.NewReader("body"))
			require.NoError(t, err)
			req.Header.Set("Accept", r.accept)
			_, err = s.Client().Do(req)
			require.Error(t, err, "no status: %v", r)
		}
	}

	for languages, lang := range map[string]string{"": "en", "de-CH,de;q=0.9,en;q=0.8": "de", "en-US,de;q=0.5": "en",
		"fr-FR,de;q=0.5": "de", "ja": "en", "DE": "de"} {
		w := ask(g, "GET", "/home", "Accept", "text/html,*/*;q=0.8", "Accept-Language", languages)
		require.Equal(t, http.StatusServiceUnavailable, w.Code)
		require.Equal(t, "5", w.Header().Get("Retry-After"))
		require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		page := w.Body.String()
		require.Contains(t, page, `<html lang="`+lang+`">`, languages)
		require.Contains(t, page, `<meta http-equiv="refresh" content="5">`)
		for _, external := range []string{"src=", "href=", "url(", "<script", "\u00df"} {
			require.NotContains(t, page, external)
		}
	}

	w := ask(g, "GET", "/healthz")
	require.Equal(t, http.StatusOK, w.Code, "a long migration is no reason to end the server")
	require.Equal(t, "starting\n", w.Body.String())

	g.open(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) }))
	require.Equal(t, http.StatusTeapot, ask(g, "GET", "/home").Code)
	require.Equal(t, http.StatusTeapot, ask(g, "GET", "/api/v4/site/ping").Code)
}

func TestHealth(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var result error
		checks := 0
		h := newHealth(func(context.Context) error { checks++; return result })
		g := &gate{health: h}
		g.open(http.NotFoundHandler())
		code := func() int { return ask(g, "GET", "/healthz").Code }

		require.Equal(t, 200, code())
		require.Equal(t, 200, code())
		require.Equal(t, 1, checks, "asking often costs nothing")

		// A failure counts only when it lasts.
		result = errors.New("database is locked")
		time.Sleep(20 * time.Second)
		require.Equal(t, 200, code())
		result = nil
		time.Sleep(30 * time.Second)
		require.Equal(t, 200, code())

		result = errors.New("secret detail")
		time.Sleep(30 * time.Second)
		require.Equal(t, 200, code())
		time.Sleep(61 * time.Second)
		w := ask(g, "GET", "/healthz")
		require.Equal(t, 503, w.Code)
		require.Equal(t, "unhealthy\n", w.Body.String())
		result = nil
		time.Sleep(11 * time.Second)
		require.Equal(t, 200, code())
	})
}

func TestHealthOfAStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := &gate{health: newHealth(func(context.Context) error { return nil })}
		time.Sleep(startLimit)
		require.Equal(t, 200, ask(g, "GET", "/healthz").Code)
		time.Sleep(time.Second)
		w := ask(g, "GET", "/healthz")
		require.Equal(t, 503, w.Code, "not for ever")
		require.Equal(t, "unhealthy\n", w.Body.String())
		g.open(http.NotFoundHandler())
		require.Equal(t, 200, ask(g, "GET", "/healthz").Code, "ready in the end")
	})
}

func TestHealthOfAHangingCheck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hang := make(chan struct{})
		var checks atomic.Int32
		h := newHealth(func(context.Context) error { checks.Add(1); <-hang; return nil })
		g := &gate{health: h}
		g.open(http.NotFoundHandler())

		start := time.Now()
		require.Equal(t, 200, ask(g, "GET", "/healthz").Code, "a stall of the disk")
		require.Equal(t, 5*time.Second, time.Since(start))
		time.Sleep(time.Minute)
		require.Equal(t, 503, ask(g, "GET", "/healthz").Code)
		require.EqualValues(t, 1, checks.Load(), "one check at a time")
		close(hang)
		synctest.Wait()
		require.Equal(t, 200, ask(g, "GET", "/healthz").Code)
	})
}

func TestHealthAddress(t *testing.T) {
	path := filepath.Join(t.TempDir(), "health")
	t.Setenv(envHealthFile, path)
	written := func() string {
		content, err := os.ReadFile(path)
		require.NoError(t, err)
		return string(content)
	}
	for address, want := range map[string]string{"127.0.0.1:0": "http://127.0.0.1:", "[::]:0": "http://127.0.0.1:", ":0": "http://127.0.0.1:"} {
		l, err := net.Listen("tcp", address)
		require.NoError(t, err)
		writeHealthAddress("http", l)
		_ = l.Close()
		require.True(t, strings.HasPrefix(written(), want), written())
		require.True(t, strings.HasSuffix(written(), "/healthz"), written())
	}
	l, err := net.Listen("unix", filepath.Join(t.TempDir(), "s"))
	require.NoError(t, err)
	defer l.Close()
	writeHealthAddress("http", l)
	require.Equal(t, "-", written())
}
