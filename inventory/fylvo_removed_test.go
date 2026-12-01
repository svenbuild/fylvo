package inventory

import (
	rawsql "database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/pkg/conf"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/stretchr/testify/require"
)

type removedTestConfig struct {
	conf.ConfigProvider
	database conf.Database
}

func (c removedTestConfig) Database() *conf.Database { return &c.database }
func (c removedTestConfig) System() *conf.System     { return &conf.System{} }

// plainDatabase creates a SQLite file without the write-ahead log, as an older version did.
func plainDatabase(t *testing.T, statements ...string) string {
	file := filepath.Join(t.TempDir(), "a #%.db")
	db, err := rawsql.Open("sqlite", file)
	require.NoError(t, err)
	defer db.Close()
	for _, statement := range statements {
		_, err := db.Exec(statement)
		require.NoError(t, err, statement)
	}
	return file
}

// openDatabase opens the database as the server does. A refused one must stay as it was.
func openDatabase(t *testing.T, file, prefix string) error {
	before, err := os.ReadFile(file)
	require.NoError(t, err)
	config := removedTestConfig{database: conf.Database{Type: conf.SQLiteDB, DBFile: file, TablePrefix: prefix}}
	client, err := NewRawEntClient(logging.NewConsoleLogger(logging.LevelError), config)
	if err == nil {
		require.NoError(t, client.Close())
		return nil
	}

	after, readErr := os.ReadFile(file)
	require.NoError(t, readErr)
	require.Equal(t, before, after)
	return err
}

func TestCloudreve3DatabaseIsRefused(t *testing.T) {
	for _, prefix := range []string{"", "cd_"} {
		v3 := []string{
			"CREATE TABLE " + prefix + "policies (id INTEGER PRIMARY KEY, name TEXT)",
			"CREATE TABLE " + prefix + "folders (id INTEGER PRIMARY KEY, name TEXT)",
			"INSERT INTO " + prefix + "policies (name) VALUES ('Default storage policy')",
			"INSERT INTO " + prefix + "folders (name) VALUES ('/')",
		}
		err := openDatabase(t, plainDatabase(t, v3...), prefix)
		require.ErrorContains(t, err, "database of Cloudreve 3")
		require.ErrorContains(t, err, "Fylvo "+LastVersionWithRemoved)

		// Already converted into the same database.
		converted := append(v3, "CREATE TABLE storage_policies (id INTEGER PRIMARY KEY)", "INSERT INTO storage_policies DEFAULT VALUES")
		require.NoError(t, openDatabase(t, plainDatabase(t, converted...), prefix))
	}

	require.NoError(t, openDatabase(t, plainDatabase(t, "CREATE TABLE settings (id INTEGER PRIMARY KEY)"), ""))
}
