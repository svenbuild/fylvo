package request

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Finder sends the length in a header of its own. A negative one would be stored as the file size.
func TestSniffContentLengthRefusesNegative(t *testing.T) {
	for header, ok := range map[string]bool{"5": true, "0": true, "-5": false, "x": false} {
		r := httptest.NewRequest("PUT", "/dav/a.txt", strings.NewReader("hello"))
		r.Header.Set("X-Expected-Entity-Length", header)
		_, _, err := SniffContentLength(r)
		require.Equal(t, ok, err == nil, "length %q: %v", header, err)
	}
}
