package inventory

import (
	"context"
	rawsql "database/sql"
	"path/filepath"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/enttest"
	"github.com/cloudreve/Cloudreve/v4/ent/node"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/boolset"
	"github.com/cloudreve/Cloudreve/v4/pkg/cache"
	"github.com/cloudreve/Cloudreve/v4/pkg/conf"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/cloudreve/Cloudreve/v4/pkg/util"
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

// installation is the database of an existing installation, with a change.
func installation(t *testing.T, change func(ctx context.Context, client *ent.Client)) string {
	logger := logging.NewConsoleLogger(logging.LevelError)
	file := filepath.Join(t.TempDir(), "fylvo.db")
	client := enttest.Open(t, "sqlite3", file)
	client, err := InitializeDBClient(logger, client, cache.NewMemoStore("", logger), "4.19.1")
	require.NoError(t, err)
	change(context.Background(), client)
	require.NoError(t, client.Close())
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

// A prefix with a schema names the tables in it.
func TestCloudreve3DatabaseInASchemaIsRefused(t *testing.T) {
	require.ErrorContains(t, open(t, plainDatabase(t, cloudreve3("cd_")...), "main.cd_"), "database of Cloudreve 3")
}

func TestHealthyDatabaseStartsHoweverItIsNamed(t *testing.T) {
	util.UseWorkingDir = true
	t.Cleanup(func() { util.UseWorkingDir = false })
	file := installation(t, func(context.Context, *ent.Client) {})
	t.Chdir(filepath.Dir(file))
	for _, name := range []string{file, "fylvo.db", "new.db", "file:fylvo.db", "file:fylvo.db?_pragma=locking_mode(EXCLUSIVE)"} {
		logger := logging.NewConsoleLogger(logging.LevelError)
		client, err := NewRawEntClient(logger, removedTestConfig{database: conf.Database{Type: conf.SQLiteDB, DBFile: name}})
		require.NoError(t, err, name)
		_, err = InitializeDBClient(logger, client, cache.NewMemoStore("", logger), "4.19.1")
		require.NoError(t, err, name)
		require.NoError(t, client.Close())
	}
}

func TestRemovedPolicyTypesAreRefused(t *testing.T) {
	for _, kind := range removedPolicyTypes {
		require.ErrorContains(t, open(t, installation(t, func(ctx context.Context, client *ent.Client) {
			client.StoragePolicy.Create().SetName("my " + kind).SetType(kind).ExecX(ctx)
		}), ""), "my "+kind)
	}

	// Of a deleted one nothing is readable any more, whatever the version, and nothing can be done about it.
	require.NoError(t, open(t, installation(t, func(ctx context.Context, client *ent.Client) {
		old := client.StoragePolicy.Create().SetName("old").SetType("oss").SaveX(ctx)
		client.Entity.Create().SetType(0).SetSource("a.txt").SetSize(1).SetStoragePolicyID(old.ID).ExecX(ctx)
		client.StoragePolicy.DeleteOne(old).ExecX(ctx)
	}), ""))

	require.NoError(t, open(t, installation(t, func(ctx context.Context, client *ent.Client) {
		for _, kind := range types.PolicyTypes {
			client.StoragePolicy.Create().SetName(kind).SetType(kind).ExecX(ctx)
		}
	}), ""))
}

func TestOtherNodesAreRefused(t *testing.T) {
	slave := func(remove bool) string {
		return installation(t, func(ctx context.Context, client *ent.Client) {
			n := client.Node.Create().SetName("my node").SetType(node.TypeSlave).SetStatus(node.StatusSuspended).
				SetCapabilities(&boolset.BooleanSet{}).SaveX(ctx)
			if remove {
				client.Node.DeleteOne(n).ExecX(ctx)
			}
		})
	}
	require.ErrorContains(t, open(t, slave(false), ""), "my node")
	require.NoError(t, open(t, slave(true), ""))
}

// With -w in an empty folder the data folder is made, as before.
func TestTheDataFolderIsMadeFirst(t *testing.T) {
	t.Chdir(t.TempDir())
	util.UseWorkingDir = true
	t.Cleanup(func() { util.UseWorkingDir = false })
	require.NoError(t, open(t, "data/fylvo.db", ""))
}
