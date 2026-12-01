package application

import (
	"io"
	"net/http"
	"strings"
	"sync/atomic"
)

// Fylvo: the server listens before it migrates the database and fills its caches. Until it is
// ready, browsers get a page. All others get no answer, as from a server that does not listen: the
// apps try again then.

const startingRetryAfter = "5"

// gate answers /healthz, and everything else with the handler once there is one.
type gate struct {
	ready  atomic.Pointer[http.Handler]
	health *health
}

func (g *gate) open(h http.Handler) {
	g.ready.Store(&h)
}

func (g *gate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	next := g.ready.Load()
	if r.URL.Path == healthPath {
		g.health.serve(w, r, next != nil)
		return
	}
	if next != nil {
		(*next).ServeHTTP(w, r)
		return
	}

	if !loadsPage(r) {
		// Ends the connection (HTTP/2: the stream) without an answer.
		panic(http.ErrAbortHandler)
	}
	h := w.Header()
	h.Set("Retry-After", startingRetryAfter)
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "SAMEORIGIN")
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Vary", "Accept, Accept-Language")
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = io.WriteString(w, startingPage(r.Header.Get("Accept-Language")))
}

// loadsPage tells whether a browser opens a page. Some HTTP libraries accept HTML too, so never
// for the addresses of the apps and of WebDAV.
func loadsPage(r *http.Request) bool {
	return r.Method == http.MethodGet && strings.Contains(r.Header.Get("Accept"), "text/html") &&
		!strings.HasPrefix(r.URL.Path, "/api/") && r.URL.Path != "/dav" && !strings.HasPrefix(r.URL.Path, "/dav/")
}

// startingPage is the page in German when that comes before English in the browser's languages.
func startingPage(acceptLanguage string) string {
	lang, title, text := "en", "Fylvo is starting", "This page opens by itself as soon as the server is ready. An update can take a few minutes."
	for _, tag := range strings.Split(strings.ToLower(acceptLanguage), ",") {
		primary, _, _ := strings.Cut(strings.TrimSpace(tag), ";")
		primary, _, _ = strings.Cut(primary, "-")
		if primary == "de" {
			lang, title, text = "de", "Fylvo startet", "Diese Seite öffnet sich von selbst, sobald der Server bereit ist. Ein Update kann ein paar Minuten dauern."
		}
		if primary == "de" || primary == "en" {
			break
		}
	}
	return `<!doctype html>
<html lang="` + lang + `">
<head>
<meta charset="utf-8">
<meta http-equiv="refresh" content="` + startingRetryAfter + `">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="color-scheme" content="light dark">
<title>` + title + `</title>
<style>
body { font-family: system-ui, sans-serif; min-height: 100vh; margin: 0; display: flex; align-items: center; justify-content: center; }
main { max-width: 26rem; padding: 1.5rem; text-align: center; line-height: 1.5; }
h1 { font-size: 1.5rem; }
</style>
</head>
<body><main><h1>` + title + `</h1><p>` + text + `</p></main></body>
</html>
`
}
