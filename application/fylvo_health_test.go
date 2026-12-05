package application

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
