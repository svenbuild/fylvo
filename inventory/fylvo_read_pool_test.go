package inventory

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"entgo.io/ent/dialect/sql"
	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/setting"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/cache"
	"github.com/cloudreve/Cloudreve/v4/pkg/conf"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/stretchr/testify/require"
)

type debugTestConfig struct{ removedTestConfig }

func (c debugTestConfig) System() *conf.System { return &conf.System{Debug: true} }

func oneWriter(t *testing.T, source string) *sql.Driver {
	write, err := sql.Open("sqlite3", source)
	require.NoError(t, err)
	write.DB().SetMaxOpenConns(1)
	t.Cleanup(func() { _ = write.Close() })
	return write
}

// A read that has to wait for the open transaction ends with the timeout.
func briefly(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	t.Cleanup(cancel)
	return ctx
}

func TestReadsDoNotWaitForATransaction(t *testing.T) {
	base := removedTestConfig{database: conf.Database{Type: conf.SQLiteDB, DBFile: filepath.Join(t.TempDir(), "a #%41.db")}}
	for name, config := range map[string]conf.ConfigProvider{"normal": base, "debug": debugTestConfig{base}} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			client, err := NewRawEntClient(logging.NewConsoleLogger(logging.LevelError), config)
			require.NoError(t, err)
			require.NoError(t, client.Schema.Create(ctx))
			require.NoError(t, client.Setting.Create().SetName(name).SetValue("old").Exec(ctx))

			tx, err := client.Tx(ctx)
			require.NoError(t, err)
			require.NoError(t, tx.Setting.Update().Where(setting.Name(name)).SetValue("new").Exec(ctx))
			during, err := client.Setting.Query().Where(setting.Name(name)).Only(WithReaders(briefly(t)))
			require.NoError(t, err)
			require.Equal(t, "old", during.Value)
			// Without the mark, or with it taken away, it waits.
			for _, unmarked := range []func(context.Context) context.Context{
				func(ctx context.Context) context.Context { return ctx },
				func(ctx context.Context) context.Context { return WithoutReaders(WithReaders(ctx)) },
			} {
				_, err = client.Setting.Query().Where(setting.Name(name)).Only(unmarked(briefly(t)))
				require.ErrorIs(t, err, context.DeadlineExceeded)
			}
			require.NoError(t, tx.Commit())
			after, err := client.Setting.Query().Where(setting.Name(name)).Only(WithReaders(ctx))
			require.NoError(t, err)
			require.Equal(t, "new", after.Value)

			// Writes work with the mark too, ent makes them in every way it has.
			marked := WithReaders(ctx)
			made := client.Setting.Create().SetName(name + " 2").SetValue("a").SaveX(marked)
			client.Setting.UpdateOne(made).SetValue("b").SaveX(marked)
			client.Setting.Update().Where(setting.ID(made.ID)).SetValue("c").ExecX(marked)
			require.Equal(t, "c", client.Setting.GetX(marked, made.ID).Value)
			client.Setting.DeleteOne(made).ExecX(marked)

			// Closed, all of it is in the one file, and no other file was opened by the readers.
			require.NoError(t, client.Close())
			files, err := os.ReadDir(filepath.Dir(base.database.DBFile))
			require.NoError(t, err)
			require.Len(t, files, 1)
			require.Equal(t, "a #%41.db", files[0].Name())
		})
	}
}

func TestReadConnectionsRefuseWrites(t *testing.T) {
	ctx := context.Background()
	write := oneWriter(t, filepath.Join(t.TempDir(), "a.db"))
	_, err := write.ExecContext(ctx, "CREATE TABLE a (v TEXT)")
	require.NoError(t, err)
	drv, err := withReaders(ctx, write)
	require.NoError(t, err)
	pool := drv.(*readPool)
	defer pool.Close()

	_, err = pool.readers.ExecContext(ctx, "INSERT INTO a VALUES ('x')")
	require.ErrorContains(t, err, "readonly")
	for pragma, want := range map[string]int{"foreign_keys": 1, "busy_timeout": sqliteBusyTimeout, "query_only": 1} {
		var got int
		require.NoError(t, pool.readers.DB().QueryRow("PRAGMA "+pragma).Scan(&got))
		require.Equal(t, want, got, pragma)
	}
}

func TestNoReadConnectionsWithoutFileOrLog(t *testing.T) {
	ctx := context.Background()
	memory := oneWriter(t, ":memory:")
	drv, err := withReaders(ctx, memory)
	require.NoError(t, err)
	require.Same(t, memory, drv)

	noLog := oneWriter(t, filepath.Join(t.TempDir(), "a.db"))
	_, err = noLog.DB().Exec("PRAGMA journal_mode = DELETE")
	require.NoError(t, err)
	drv, err = withReaders(ctx, noLog)
	require.NoError(t, err)
	require.Same(t, noLog, drv)
}

// What stays in a cache for good is read behind an open save, also for a request that only reads.
func TestCachesWaitForASave(t *testing.T) {
	ctx := context.Background()
	client := openTestDB(t)
	kv := cache.NewMemoStore("", logging.NewConsoleLogger(logging.LevelError))
	policies, settings := NewStoragePolicyClient(client, kv), NewSettingClient(client, kv)
	policy, err := policies.Upsert(ctx, &ent.StoragePolicy{Name: "old", Type: types.PolicyTypeLocal, Settings: &types.PolicySetting{}})
	require.NoError(t, err)
	require.NoError(t, client.Setting.Create().SetName("s").SetValue("old").Exec(ctx))

	sc, tx, txCtx, err := WithTx(ctx, policies)
	require.NoError(t, err)
	changed := *policy
	changed.Name = "new"
	_, err = sc.Upsert(txCtx, &changed)
	require.NoError(t, err)
	ss, _ := InheritTx(txCtx, settings)
	require.NoError(t, ss.Set(txCtx, map[string]string{"s": "new"}))

	read := make(chan string, 2)
	go func() {
		p, err := policies.GetPolicyByID(WithReaders(ctx), policy.ID)
		if err != nil {
			read <- err.Error()
			return
		}
		read <- p.Name
	}()
	go func() {
		value, _ := settings.Get(WithReaders(ctx), "s")
		read <- value
	}()
	select {
	case value := <-read:
		t.Fatalf("read %q beside the save", value)
	case <-time.After(100 * time.Millisecond):
	}
	require.NoError(t, Commit(tx))
	require.Equal(t, "new", <-read)
	require.Equal(t, "new", <-read)
	after, err := policies.GetPolicyByID(ctx, policy.ID)
	require.NoError(t, err)
	require.Equal(t, "new", after.Name)
}

func TestCloseWaitsForARunningRead(t *testing.T) {
	ctx := context.Background()
	file := filepath.Join(t.TempDir(), "a.db")
	write := oneWriter(t, file)
	_, err := write.ExecContext(ctx, "CREATE TABLE a (v TEXT); INSERT INTO a VALUES ('x'), ('y')")
	require.NoError(t, err)
	pool, err := withReaders(ctx, write)
	require.NoError(t, err)
	rows, err := pool.(*readPool).QueryContext(WithReaders(ctx), "SELECT v FROM a")
	require.NoError(t, err)
	require.True(t, rows.Next())
	time.AfterFunc(100*time.Millisecond, func() { _ = rows.Close() })
	require.NoError(t, pool.Close())
	require.NoFileExists(t, file+"-wal")
}

func TestCloseTellsOfAReadThatDoesNotEnd(t *testing.T) {
	ctx := context.Background()
	write := oneWriter(t, filepath.Join(t.TempDir(), "a.db"))
	pool, err := withReaders(ctx, write)
	require.NoError(t, err)
	rows, err := pool.(*readPool).QueryContext(WithReaders(ctx), "SELECT 1")
	require.NoError(t, err)
	defer rows.Close()
	start := time.Now()
	require.ErrorContains(t, pool.Close(), "1 connections are still in use")
	require.Less(t, time.Since(start), 2*closeWait)
}
