package inventory

import (
	"bytes"
	"context"
	rawsql "database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cloudreve/Cloudreve/v4/application/constants"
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

// openDatabase opens the database as the server does. A refused one must stay as it was.
func openDatabase(t *testing.T, file, prefix string) error {
	before, err := os.ReadFile(file)
	require.NoError(t, err)
	err = open(t, file, prefix)
	if err == nil {
		return nil
	}

	after, readErr := os.ReadFile(file)
	require.NoError(t, readErr)
	require.Equal(t, before, after)
	require.ErrorContains(t, err, "Nothing was changed")
	require.ErrorContains(t, err, "Fylvo "+constants.LastVersionWithRemoved)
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
	for _, prefix := range []string{"", "cd_", "legacy-", `a"b`} {
		v3 := cloudreve3(strings.ReplaceAll(prefix, `"`, `""`))
		require.ErrorContains(t, openDatabase(t, plainDatabase(t, v3...), prefix), "database of Cloudreve 3")

		// A conversion that stopped has policies already, and the version of Cloudreve 3 among its settings.
		stopped := append(v3, "CREATE TABLE storage_policies (id INTEGER PRIMARY KEY, name TEXT, type TEXT, deleted_at DATETIME)",
			"INSERT INTO storage_policies (name, type) VALUES ('Default storage policy', 'local')",
			"CREATE TABLE settings (id INTEGER PRIMARY KEY, name TEXT)", "INSERT INTO settings (name) VALUES ('db_version_3.8.3')")
		require.ErrorContains(t, openDatabase(t, plainDatabase(t, stopped...), prefix), "database of Cloudreve 3")

		// Started after it was converted into the same database.
		converted := append(stopped, "INSERT INTO settings (name) VALUES ('db_version_4.19.1')")
		require.NoError(t, openDatabase(t, plainDatabase(t, converted...), prefix))
	}

	require.NoError(t, openDatabase(t, plainDatabase(t, "CREATE TABLE settings (id INTEGER PRIMARY KEY)"), ""))
}

// With --use-working-dir the path stays relative, and options of the driver may follow it.
func TestDatabaseIsCheckedHoweverItIsNamed(t *testing.T) {
	util.UseWorkingDir = true
	t.Cleanup(func() { util.UseWorkingDir = false })
	file := plainDatabase(t, cloudreve3("")...)
	t.Chdir(filepath.Dir(filepath.Dir(file)))
	relative := filepath.Join(filepath.Base(filepath.Dir(file)), filepath.Base(file))
	before, err := os.ReadFile(file)
	require.NoError(t, err)

	for _, name := range []string{relative, file + "?_pragma=cache_size(100)", relative + "?_pragma=cache_size(100)"} {
		require.ErrorContains(t, open(t, name, ""), "database of Cloudreve 3")
		after, err := os.ReadFile(file)
		require.NoError(t, err)
		require.True(t, bytes.Equal(before, after), name)
	}
}

// An error other than a missing table must not count as "nothing found".
func TestDatabaseThatCannotBeReadIsRefused(t *testing.T) {
	file := plainDatabase(t, cloudreve3("")...)
	db, err := rawsql.Open("sqlite", file)
	require.NoError(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	_, err = db.Exec("BEGIN EXCLUSIVE")
	require.NoError(t, err)
	require.ErrorContains(t, open(t, file, ""), "locked")

	// A lock that ends is waited for.
	time.AfterFunc(500*time.Millisecond, func() { _, _ = db.Exec("COMMIT") })
	require.ErrorContains(t, open(t, file, ""), "database of Cloudreve 3")

	noColumns := plainDatabase(t, "CREATE TABLE storage_policies (id INTEGER PRIMARY KEY)")
	require.ErrorContains(t, open(t, noColumns, ""), "no such column")
}

// A crash leaves an unfinished change, which only someone who may write can take back.
func TestDatabaseOfACrashedServerIsChecked(t *testing.T) {
	crashed := func(statements ...string) string {
		file := plainDatabase(t, append(statements, "CREATE TABLE big (value BLOB)",
			"INSERT INTO big WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 500) SELECT randomblob(4000) FROM n")...)
		db, err := rawsql.Open("sqlite", file+"?_pragma=cache_size(1)")
		require.NoError(t, err)
		defer db.Close()
		db.SetMaxOpenConns(1)
		for _, statement := range []string{"BEGIN", "UPDATE big SET value = randomblob(4000)"} {
			_, err = db.Exec(statement)
			require.NoError(t, err)
		}

		copied := filepath.Join(t.TempDir(), "fylvo.db")
		for _, ending := range []string{"", "-journal"} {
			content, err := os.ReadFile(file + ending)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(copied+ending, content, 0600))
		}
		return copied
	}
	require.NoError(t, open(t, crashed(), ""))
	require.ErrorContains(t, open(t, crashed(cloudreve3("")...), ""), "database of Cloudreve 3")
}

func TestRemovedPolicyTypesAreRefused(t *testing.T) {
	for _, kind := range removedPolicyTypes {
		require.ErrorContains(t, openDatabase(t, installation(t, func(ctx context.Context, client *ent.Client) {
			client.StoragePolicy.Create().SetName("my " + kind).SetType(kind).ExecX(ctx)
		}), ""), "my "+kind)
	}

	// Of a deleted one nothing is readable any more, whatever the version, and nothing can be done about it.
	require.NoError(t, openDatabase(t, installation(t, func(ctx context.Context, client *ent.Client) {
		old := client.StoragePolicy.Create().SetName("old").SetType("oss").SaveX(ctx)
		client.Entity.Create().SetType(0).SetSource("a.txt").SetSize(1).SetStoragePolicyID(old.ID).ExecX(ctx)
		client.StoragePolicy.DeleteOne(old).ExecX(ctx)
	}), ""))

	require.NoError(t, openDatabase(t, installation(t, func(ctx context.Context, client *ent.Client) {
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
	require.ErrorContains(t, openDatabase(t, slave(false), ""), "my node")
	require.NoError(t, openDatabase(t, slave(true), ""))
}

// A server that was killed leaves its write-ahead log, which holds the newest rows.
func TestRemovedPolicyInTheWriteAheadLogIsRefused(t *testing.T) {
	file := installation(t, func(context.Context, *ent.Client) {})
	db, err := rawsql.Open("sqlite3", file)
	require.NoError(t, err)
	defer db.Close()
	_, err = db.Exec("INSERT INTO storage_policies (created_at, updated_at, name, type) VALUES (datetime(), datetime(), 'new', 'oss')")
	require.NoError(t, err)

	copied := filepath.Join(t.TempDir(), "fylvo.db")
	for _, ending := range []string{"", "-wal"} {
		content, err := os.ReadFile(file + ending)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(copied+ending, content, 0600))
	}
	require.ErrorContains(t, openDatabase(t, copied, ""), "new")
}
