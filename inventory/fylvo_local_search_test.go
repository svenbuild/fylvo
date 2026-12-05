package inventory

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestStorageRoot(t *testing.T) {
	for rule, want := range map[string]string{
		"/opt/fylvo/data/uploads/{uid}/{path}": "/opt/fylvo/data/uploads/",
		"uploads/{uid}/{path}":                 "uploads/",
		"data/user_{uid}":                      "data/",
		"{uid}/{path}":                         "",
		"/{uid}":                               "/",
		"/srv/files":                           "/srv/files",
	} {
		require.Equal(t, want, storageRoot(rule), rule)
	}
}
