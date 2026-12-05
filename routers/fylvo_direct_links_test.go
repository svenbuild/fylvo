package routers

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

// Fylvo: direct links are removed. A link of an older version gets a plain 404, not the
// web app and not an error of the server.
func TestOldDirectLinksAreNotFound(t *testing.T) {
	engine := newTestEngine(t)
	for _, target := range []string{"/f/AbCd/doc.txt", "/f/d/AbCd/doc.txt"} {
		for _, method := range []string{"GET", "HEAD", "OPTIONS"} {
			rec := httptest.NewRecorder()
			engine.ServeHTTP(rec, httptest.NewRequest(method, target, nil))
			require.Equal(t, http.StatusNotFound, rec.Code, method+" "+target)
			require.NotContains(t, rec.Body.String(), "<html", method+" "+target)
		}
	}
}
