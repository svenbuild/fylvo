package inventory

import (
	"path/filepath"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/enttest"
	"github.com/stretchr/testify/require"
)

// openTestDB returns a database with nothing but the tables, gone with the test.
func openTestDB(t *testing.T) *ent.Client {
	client := enttest.Open(t, "sqlite3", filepath.Join(t.TempDir(), "fylvo.db"))
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	return client
}
