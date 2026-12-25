package inventory

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/pkg/conf"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/stretchr/testify/require"
)

// openTestDB returns a database with nothing but the tables, gone with the test. It has the
// connections of a server.
func openTestDB(t *testing.T) *ent.Client {
	config := removedTestConfig{database: conf.Database{Type: conf.SQLiteDB, DBFile: filepath.Join(t.TempDir(), "fylvo.db")}}
	client, err := NewRawEntClient(logging.NewConsoleLogger(logging.LevelError), config)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	require.NoError(t, client.Schema.Create(context.Background()))
	return client
}
