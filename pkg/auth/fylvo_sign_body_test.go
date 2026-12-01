package auth

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Fylvo: the body is signed whatever the path is (the uploads of slave nodes were left out once).
func TestBodyIsSigned(t *testing.T) {
	instance := HMACAuth{SecretKey: []byte("secret")}
	for _, path := range []string{"/api/v4/file", "/api/v4/slave/upload/1"} {
		signed := SignRequestDeprecated(instance, httptest.NewRequest("POST", path, strings.NewReader("a")), 60)
		changed := httptest.NewRequest("POST", path, strings.NewReader("b"))
		changed.Header = signed.Header
		require.Error(t, CheckRequest(t.Context(), instance, changed), path)
	}
}
