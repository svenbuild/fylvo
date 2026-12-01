package checksums

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cloudreve/Cloudreve/v4/application/dependency"
	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/entity"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/cache"
	"github.com/cloudreve/Cloudreve/v4/pkg/connected/connectedtest"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/cloudreve/Cloudreve/v4/pkg/setting"
	"github.com/stretchr/testify/require"
)

type env struct {
	*testing.T
	ctx    context.Context
	w      *worker
	client *ent.Client
	dir    string
	old    time.Time
	// reads are the files that were read since the last walk began.
	reads map[string]int
}

func newEnv(t *testing.T) *env {
	logger := logging.NewConsoleLogger(logging.LevelError)
	kv := cache.NewMemoStore("", logger)
	client := connectedtest.Database(t, logger, kv)
	dep := dependency.NewDependency(dependency.WithLogger(logger), dependency.WithDbClient(client), dependency.WithKV(kv),
		dependency.WithConfigPath(filepath.Join(t.TempDir(), "conf.ini")))
	client.User.Create().SetEmail("a@fylvo.test").SetNick("a").SetGroupID(1).SaveX(t.Context())
	dir := t.TempDir()
	e := &env{t, t.Context(), newWorker(dep, filepath.Join(dir, "checksums.db")), client, dir,
		time.Now().Add(-time.Hour).Truncate(time.Second), nil}
	t.Cleanup(e.w.close)
	damaged.Store(false)
	open := openFile
	openFile = func(path string) (*os.File, error) {
		e.reads[filepath.Base(path)]++
		return open(path)
	}
	t.Cleanup(func() { openFile = open })
	return e
}

func (e *env) set(on string) {
	require.NoError(e, e.w.dep.SettingClient().Set(e.ctx, map[string]string{inventory.ChecksumsSetting: on}))
	require.NoError(e, e.w.dep.KV().Delete(setting.KvSettingPrefix, inventory.ChecksumsSetting))
}

func (e *env) write(name, content string, at time.Time) {
	path := filepath.Join(e.dir, name)
	require.NoError(e, os.WriteFile(path, []byte(content), 0o600))
	require.NoError(e, os.Chtimes(path, at, at))
}

func (e *env) add(name, content string, props *types.EntityProps) int {
	e.write(name, content, e.old)
	f := e.client.File.Create().SetName(name).SetType(int(types.FileTypeFile)).SetOwnerID(1).SaveX(e.ctx)
	v := e.client.Entity.Create().SetType(int(types.EntityTypeVersion)).SetSource(filepath.Join(e.dir, name)).
		SetSize(int64(len(content))).SetStoragePolicyID(1).AddFile(f).SetProps(props).SaveX(e.ctx)
	f.Update().SetPrimaryEntity(v.ID).SaveX(e.ctx)
	return f.ID
}

// walk lets the worker look through all files once, as if what it read was long ago.
func (e *env) walk() {
	if e.w.store != nil {
		_, err := e.w.store.db.Exec("UPDATE sums SET checked = 1")
		require.NoError(e, err)
	}
	e.reads = map[string]int{}
	e.w.nextWalk = time.Time{}
	e.w.turn(e.ctx)
	require.Empty(e, e.w.failed)
}

func (e *env) files(ids ...int) (res []File) {
	for _, id := range ids {
		found, _, err := e.w.dep.FileClient().SearchableFiles(e.ctx, id-1, id, 1)
		require.NoError(e, err)
		res = append(res, File{id, found[0].Version})
	}
	return res
}

func (e *env) isDamaged() bool {
	res, known := Damaged()
	require.True(e, known)
	return res
}

func TestOffReadsNothing(t *testing.T) {
	e := newEnv(t)
	e.reads = map[string]int{}
	e.add("a", "x", nil)
	require.False(t, e.w.on(e.ctx))
	e.client.Intercept(ent.InterceptFunc(func(next ent.Querier) ent.Querier {
		return ent.QuerierFunc(func(ctx context.Context, q ent.Query) (ent.Value, error) {
			t.Errorf("table is read: %T", q)
			return next.Query(ctx, q)
		})
	}))
	e.w.turn(e.ctx)
	_, err := os.Stat(e.w.path)
	require.True(t, os.IsNotExist(err))
	require.Empty(t, e.reads)
	_, known := Damaged()
	require.False(t, known)
	groups, err := Groups(e.ctx, 1, 10, 10)
	require.NoError(t, err)
	require.Empty(t, groups)
}

func TestDamage(t *testing.T) {
	e := newEnv(t)
	e.set("1")
	id := e.add("a", "content", nil)
	e.add("b", "content", nil)
	e.add("c", "content", nil)
	e.walk()
	require.False(t, e.isDamaged())
	groups, err := Groups(e.ctx, 1, 10, 10)
	require.NoError(t, err)
	require.Equal(t, []Group{{Size: 7, Files: e.files(id, id+1, id+2)}}, groups)
	groups, err = Groups(e.ctx, 2, 10, 10)
	require.NoError(t, err)
	require.Empty(t, groups)

	// Not due: nothing is read again.
	e.reads, e.w.nextWalk = map[string]int{}, time.Time{}
	e.w.turn(e.ctx)
	require.Empty(t, e.reads)

	e.write("a", "c0ntent", e.old)
	e.walk()
	require.True(t, e.isDamaged())
	require.Equal(t, map[string]int{"a": 2, "b": 1, "c": 1}, e.reads)
	// Neither listed as the same as the intact one, nor touched.
	groups, _ = Groups(e.ctx, 1, 10, 10)
	require.Equal(t, []Group{{Size: 7, Files: e.files(id+1, id+2)}}, groups)
	content, err := os.ReadFile(filepath.Join(e.dir, "a"))
	require.NoError(t, err)
	require.Equal(t, "c0ntent", string(content))

	// A restart forgets nothing, and what is damaged stays so.
	e.w.close()
	e.walk()
	require.True(t, e.isDamaged())

	e.write("a", "content", e.old)
	e.walk()
	require.False(t, e.isDamaged())
}

func TestChangesAreNoDamage(t *testing.T) {
	e := newEnv(t)
	e.set("1")
	id := e.add("date", "one", nil)
	version := e.add("version", "one", nil)
	e.add("size", "one", nil)
	e.walk()

	e.write("date", "two", e.old.Add(-time.Hour))
	e.write("size", "longer", e.old)
	e.write("version", "two", e.old)
	e.client.Entity.Update().Where(entity.SourceHasSuffix("version")).SetSize(4).ExecX(e.ctx)
	e.walk()
	require.False(t, e.isDamaged())
	groups, _ := Groups(e.ctx, 1, 10, 10)
	require.Equal(t, []Group{{Size: 3, Files: e.files(id, version)}}, groups)
}

func TestOneBadReadIsNoDamage(t *testing.T) {
	e := newEnv(t)
	e.set("1")
	e.add("a", "content", nil)
	e.walk()
	open := openFile
	openFile = func(path string) (*os.File, error) {
		if e.reads["a"] == 0 {
			e.write("bad", "c0ntent", e.old)
			e.reads["a"]++
			return open(filepath.Join(e.dir, "bad"))
		}
		return open(path)
	}
	e.walk()
	require.Equal(t, 2, e.reads["a"])
	require.False(t, e.isDamaged())
}

func TestWhatIsLeftOut(t *testing.T) {
	e := newEnv(t)
	e.set("1")
	secret := e.add("secret", "x", &types.EntityProps{EncryptMetadata: &types.EncryptMetadata{}})
	e.add("new", "x", nil)
	e.write("new", "x", time.Now())
	// More missing files in a row than one query asks for hold up nothing behind them.
	for i := range 12 {
		name := fmt.Sprintf("gone%d", i)
		e.add(name, "x", nil)
		require.NoError(t, os.Remove(filepath.Join(e.dir, name)))
	}
	last := e.add("last", "x", nil)
	e.walk()
	require.Zero(t, e.reads["secret"])
	known, err := e.w.store.between(e.ctx, 0, last)
	require.NoError(t, err)
	require.Len(t, known, 1)
	require.Contains(t, known, last)
	require.False(t, e.isDamaged())

	// A storage that is away takes nothing back and damages nothing.
	require.NoError(t, os.Rename(filepath.Join(e.dir, "last"), filepath.Join(e.dir, "away")))
	e.walk()
	known, _ = e.w.store.between(e.ctx, 0, last)
	require.Len(t, known, 1)
	require.False(t, e.isDamaged())

	// What is deleted is forgotten, at the end and in between.
	require.NoError(t, e.w.store.save(e.ctx, sum{id: secret, version: "x", hash: []byte{1}}))
	e.client.File.DeleteOneID(last).ExecX(e.ctx)
	e.walk()
	known, _ = e.w.store.between(e.ctx, 0, last)
	require.Empty(t, known)
}

func TestAStorageThatHangs(t *testing.T) {
	e := newEnv(t)
	e.set("1")
	e.add("hangs", "x", nil)
	e.add("a", "x", nil)
	open, wait, release, opening := openFile, readWait, make(chan struct{}), make(chan struct{}, 2)
	readWait = 50 * time.Millisecond
	t.Cleanup(func() { readWait = wait })
	openFile = func(path string) (*os.File, error) {
		if filepath.Base(path) == "hangs" {
			opening <- struct{}{}
			<-release
			return nil, os.ErrNotExist
		}
		return open(path)
	}
	e.reads = map[string]int{}
	e.w.turn(e.ctx)
	require.Equal(t, errStuck.Error(), e.w.failed)
	// Nothing else is begun meanwhile.
	e.w.turn(e.ctx)
	require.Empty(t, e.reads)

	stuck := e.w.stuck
	close(release)
	<-stuck
	// It goes on behind it.
	e.w.turn(e.ctx)
	require.Empty(t, e.w.failed)
	require.Equal(t, map[string]int{"a": 1}, e.reads)

	// It ends with the server.
	release = make(chan struct{})
	ctx, cancel := context.WithCancel(e.ctx)
	<-opening
	go func() {
		<-opening
		cancel()
	}()
	e.w.nextWalk, readWait = time.Time{}, time.Hour
	start := time.Now()
	e.w.turn(ctx)
	require.Less(t, time.Since(start), 10*time.Second)
	stuck = e.w.stuck
	close(release)
	<-stuck
}

func TestSwitchedOffWhileReading(t *testing.T) {
	e := newEnv(t)
	e.set("1")
	e.add("a", string(bytes.Repeat([]byte("x"), 200*readSize)), nil)
	wait := readWait
	// How often it is looked at the switch, too.
	readWait = 500 * time.Millisecond
	t.Cleanup(func() { readWait = wait })
	e.reads = map[string]int{}
	time.AfterFunc(100*time.Millisecond, func() { e.set("0") })
	start := time.Now()
	e.w.turn(e.ctx)
	require.Less(t, time.Since(start), 3*time.Second)
	_, known := Damaged()
	require.False(t, known)
	require.Nil(t, e.w.store)
	if e.w.stuck != nil {
		<-e.w.stuck
	}
}

func TestNothingIsWrittenWithoutSpace(t *testing.T) {
	e := newEnv(t)
	e.set("1")
	free := int64(minSpace - 1)
	old := freeSpace
	freeSpace = func(string) int64 { return free }
	t.Cleanup(func() { freeSpace = old })
	rows := func() map[int]sum {
		known, err := e.w.store.between(e.ctx, 0, 1000)
		require.NoError(t, err)
		return known
	}
	blocked := func() {
		t.Helper()
		e.reads, e.w.nextWalk = map[string]int{}, time.Time{}
		e.w.turn(e.ctx)
		require.Equal(t, errNoSpace.Error(), e.w.failed)
	}
	id := e.add("a", "x", nil)
	e.add("b", "x", nil)
	blocked()
	require.NoFileExists(t, e.w.path)
	require.Empty(t, e.reads)

	// It gets short between two files: it goes on there, with none left out.
	free = minSpace
	open := openFile
	openFile = func(path string) (*os.File, error) {
		if filepath.Base(path) == "b" {
			free = minSpace - 1
		}
		return open(path)
	}
	blocked()
	require.Len(t, rows(), 1)
	openFile, free = open, minSpace
	e.walk()
	require.Len(t, rows(), 2)
	require.Equal(t, map[string]int{"b": 1}, e.reads)

	// Nothing is forgotten either.
	free = minSpace - 1
	e.client.File.DeleteOneID(id + 1).ExecX(e.ctx)
	blocked()
	require.ErrorIs(t, e.w.store.save(e.ctx, sum{id: 5}), errNoSpace)
	require.ErrorIs(t, e.w.store.forget(e.ctx, id), errNoSpace)
	require.ErrorIs(t, e.w.store.forgetAbove(e.ctx, 0), errNoSpace)
	require.Len(t, rows(), 2)
	free = minSpace
	e.walk()
	require.Len(t, rows(), 1)
}

func TestPausesGetLonger(t *testing.T) {
	require.Equal(t, batchPause, nextPause(0, time.Millisecond))
	require.Equal(t, 500*time.Millisecond, nextPause(0, 10*time.Millisecond))
	require.Equal(t, longestPause, nextPause(batchPause, time.Second))
}
