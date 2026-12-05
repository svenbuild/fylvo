package inventory

import (
	rawsql "database/sql"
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

// plainDatabase creates a SQLite file with these statements.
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

func open(t *testing.T, file, prefix string) error {
	config := removedTestConfig{database: conf.Database{Type: conf.SQLiteDB, DBFile: file, TablePrefix: prefix}}
	client, err := NewRawEntClient(logging.NewConsoleLogger(logging.LevelError), config)
	if err == nil {
		require.NoError(t, client.Close())
	}
	return err
}

func cloudreve3(prefix string) []string {
	return []string{
		`CREATE TABLE "` + prefix + `policies" (id INTEGER PRIMARY KEY, name TEXT)`,
		`CREATE TABLE "` + prefix + `folders" (id INTEGER PRIMARY KEY, name TEXT)`,
		`INSERT INTO "` + prefix + `policies" (name) VALUES ('Default storage policy')`,
		`INSERT INTO "` + prefix + `folders" (name) VALUES ('/')`,
	}
}

func TestCloudreve3DatabaseIsRefused(t *testing.T) {
	for _, prefix := range []string{"", "cd_", "legacy-"} {
		v3 := cloudreve3(prefix)
		require.ErrorContains(t, open(t, plainDatabase(t, v3...), prefix), "database of Cloudreve 3")

		// A conversion that stopped has policies already, and the version of Cloudreve 3 among its settings.
		stopped := append(v3, "CREATE TABLE storage_policies (id INTEGER PRIMARY KEY, name TEXT, type TEXT, deleted_at DATETIME)",
			"INSERT INTO storage_policies (name, type) VALUES ('Default storage policy', 'local')",
			"CREATE TABLE settings (id INTEGER PRIMARY KEY, name TEXT)", "INSERT INTO settings (name) VALUES ('db_version_3.8.3')")
		require.ErrorContains(t, open(t, plainDatabase(t, stopped...), prefix), "database of Cloudreve 3")

		// Started after it was converted into the same database.
		converted := append(stopped, "INSERT INTO settings (name) VALUES ('db_version_4.19.1')")
		require.NoError(t, open(t, plainDatabase(t, converted...), prefix))
	}

	// What cannot be read counts as no.
	require.NoError(t, open(t, plainDatabase(t, "CREATE TABLE policies (id INTEGER PRIMARY KEY)", "CREATE TABLE settings (id INTEGER PRIMARY KEY)"), ""))
}
