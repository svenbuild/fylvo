package manager

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cloudreve/Cloudreve/v4/application/dependency"
	"github.com/cloudreve/Cloudreve/v4/ent/file"
	"github.com/cloudreve/Cloudreve/v4/ent/storagepolicy"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs/dbfs"
	"github.com/cloudreve/Cloudreve/v4/pkg/queue"
	"github.com/cloudreve/Cloudreve/v4/pkg/searcher/localindex"
	"github.com/cloudreve/Cloudreve/v4/pkg/searcher/textextract"
	"github.com/cloudreve/Cloudreve/v4/pkg/setting"
	"github.com/cloudreve/Cloudreve/v4/pkg/util"
	"github.com/samber/lo"
	"github.com/stretchr/testify/require"
)

// The test program is also the one that takes the text out of documents, as the server is.
func TestMain(m *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == textextract.Command {
		os.Exit(textextract.Main(os.Args[2], os.Stdin, os.Stdout))
	}
	os.Exit(m.Run())
}

type searchEnv struct {
	*staleEnv
	p   *localSearch
	dir string
}

func newSearchEnv(t *testing.T) *searchEnv {
	e := &searchEnv{staleEnv: newStaleEnv(t), dir: filepath.Join(t.TempDir(), "search")}
	e.p = newLocalSearch(e.dep, e.dir)
	theLocalSearch.Store(e.p)
	t.Cleanup(func() {
		theLocalSearch.Store(nil)
		e.p.close()
	})
	e.set("fts_enabled", "1")
	e.set("fts_index_type", string(setting.FTSIndexTypeSQLite))
	return e
}

func (e *searchEnv) set(name, value string) {
	require.NoError(e.t, e.dep.SettingClient().Set(e.ctx, map[string]string{name: value}))
	require.NoError(e.t, e.kv.Delete(setting.KvSettingPrefix, name))
}

// put uploads a file with a content on the disk.
func (e *searchEnv) put(path, content string, entityType *types.EntityType) fs.File {
	target := e.uri("cloudreve://my/" + path)
	u := e.beginFor(e.owner, target, int64(len(content)), entityType, time.Hour)
	e.finish(u)
	TouchLocalSearch(u.session.FileID)
	file, err := e.fs(e.owner).Get(e.ctx, target, dbfs.WithFileEntities())
	require.NoError(e.t, err)
	e.write(file, content)
	return file
}

func (e *searchEnv) write(file fs.File, content string) string {
	source := util.RelativePath(file.PrimaryEntity().Source())
	require.NoError(e.t, os.MkdirAll(filepath.Dir(source), 0700))
	require.NoError(e.t, os.WriteFile(source, []byte(content), 0600))
	e.t.Cleanup(func() { _ = os.Remove(source) })
	return source
}

// rewrite is write with a content of the same length, and the date stays.
func (e *searchEnv) rewrite(file fs.File, content string) {
	info, err := os.Stat(util.RelativePath(file.PrimaryEntity().Source()))
	require.NoError(e.t, err)
	require.NoError(e.t, os.Chtimes(e.write(file, content), info.ModTime(), info.ModTime()))
}

// walk is the next full walk.
func (e *searchEnv) walk() {
	e.p.nextFull = time.Time{}
	e.p.step(e.ctx)
}

func (e *searchEnv) docs() map[int]localindex.Doc {
	docs, err := e.p.index.Load().Docs(e.ctx, 0, 1<<30, 1<<30)
	require.NoError(e.t, err)
	return docs
}

func (e *searchEnv) indexed() int {
	return len(e.docs())
}

func (e *searchEnv) found(query string) []string {
	m := NewFileManager(e.dep, e.reload(e.owner))
	res, err := m.SearchFullText(e.ctx, query, 0)
	require.NoError(e.t, err)
	names := []string{}
	for _, hit := range res.Hits {
		names = append(names, hit.File.Uri(false).Path())
	}
	require.EqualValues(e.t, len(names), res.Total)
	return names
}

func TestLocalSearchFollowsTheFiles(t *testing.T) {
	e := newSearchEnv(t)
	require.NoError(t, e.client.User.UpdateOne(e.owner).SetSettings(&types.UserSetting{VersionRetention: true}).Exec(e.ctx))
	e.put("a.txt", "Die Stromrechnung vom März", nil)
	e.put("deep/er/b.html", "<p>Auch eine <b>Rechnung</b></p>", nil)
	e.put("c.bin", "Keine Rechnung", nil)
	e.beginFor(e.owner, e.uri("cloudreve://my/running.txt"), 10, nil, time.Hour)
	require.Empty(t, e.found("rechnung"))

	e.walk()
	require.ElementsMatch(t, []string{"/a.txt", "/deep/er/b.html"}, e.found("rechnung"))
	require.Equal(t, 2, e.indexed())
	m := NewFileManager(e.dep, e.reload(e.owner))
	res, err := m.SearchFullText(e.ctx, "strom rechnung", 0)
	require.NoError(t, err)
	require.Equal(t, "Die <em>Strom</em><em>rechnung</em> vom März", res.Hits[0].Content)

	// Nothing is written to the database of Fylvo.
	a, err := e.fs(e.owner).Get(e.ctx, e.uri("cloudreve://my/a.txt"), dbfs.WithFilePublicMetadata())
	require.NoError(t, err)
	require.Empty(t, a.Metadata()[dbfs.FullTextIndexKey])

	// The trash: not found, and found again when it is back.
	require.NoError(t, m.Delete(e.ctx, []*fs.URI{e.uri("cloudreve://my/deep")}))
	require.Equal(t, []string{"/a.txt"}, e.found("rechnung"))
	e.walk()
	require.Equal(t, []string{"/a.txt"}, e.found("rechnung"))
	_, list, err := e.fs(e.owner).List(e.ctx, e.uri("cloudreve://trash"), fs.WithPageSize(10))
	require.NoError(t, err)
	require.NoError(t, e.fs(e.owner).Restore(e.ctx, list.Files[0].Uri(false)))
	require.Len(t, e.found("rechnung"), 2)

	// A new version: the old text is not found any more, the new one after the next step.
	version := types.EntityTypeVersion
	e.put("a.txt", "Ein neuer Text", &version)
	require.Equal(t, []string{"/deep/er/b.html"}, e.found("rechnung"))
	e.p.step(e.ctx)
	require.Equal(t, []string{"/a.txt"}, e.found("neuer"))

	// The older version again.
	file, err := e.fs(e.owner).Get(e.ctx, e.uri("cloudreve://my/a.txt"), dbfs.WithFileEntities())
	require.NoError(t, err)
	for _, entity := range file.Entities() {
		if entity.ID() != file.PrimaryEntityID() {
			require.NoError(t, m.SetCurrentVersion(e.ctx, e.uri("cloudreve://my/a.txt"), entity.ID()))
		}
	}
	require.Empty(t, e.found("neuer"))
	e.p.step(e.ctx)
	require.Len(t, e.found("rechnung"), 2)

	// A copy, a name that makes it no document, and a deleted file.
	require.NoError(t, m.MoveOrCopy(e.ctx, []*fs.URI{e.uri("cloudreve://my/a.txt")}, e.uri("cloudreve://my/deep"), true))
	e.p.step(e.ctx)
	require.Greater(t, time.Until(e.p.nextFull), 23*time.Hour, "no walk is brought forward")
	e.walk()
	require.ElementsMatch(t, []string{"/a.txt", "/deep/a.txt", "/deep/er/b.html"}, e.found("rechnung"))
	_, err = m.Rename(e.ctx, e.uri("cloudreve://my/deep/a.txt"), "a.dat")
	require.NoError(t, err)
	e.p.step(e.ctx)
	require.ElementsMatch(t, []string{"/a.txt", "/deep/er/b.html"}, e.found("rechnung"))
	require.NoError(t, m.Delete(e.ctx, []*fs.URI{e.uri("cloudreve://my/a.txt")}, fs.WithSkipSoftDelete(true)))
	require.Equal(t, []string{"/deep/er/b.html"}, e.found("rechnung"))
	e.walk()
	require.Equal(t, 1, e.indexed(), "its text is gone, too")
}

func TestLocalSearchPermissions(t *testing.T) {
	e := newSearchEnv(t)
	file := e.put("Shared/secret.txt", "Geheimnis", nil)
	e.walk()
	require.Len(t, e.found("geheimnis"), 1)

	// Neither a member of the folder, nor an admin, nor a visitor finds files of somebody else.
	admin := e.newUser("admin")
	_, err := e.client.User.UpdateOneID(admin.ID).SetGroupID(1).Save(e.ctx)
	require.NoError(t, err)
	admin = e.reload(admin)
	require.True(t, admin.Edges.Group.Permissions.Enabled(int(types.GroupPermissionIsAdmin)))
	for _, u := range []int{e.member.ID, admin.ID} {
		user, err := e.dep.UserClient().GetByID(context.WithValue(e.ctx, inventory.LoadUserGroup{}, true), u)
		require.NoError(t, err)
		res, err := NewFileManager(e.dep, user).SearchFullText(e.ctx, "geheimnis", 0)
		require.NoError(t, err)
		require.Empty(t, res.Hits)
		require.Zero(t, res.Total)
	}
	res, err := NewFileManager(e.dep, e.visitor).SearchFullText(e.ctx, "geheimnis", 0)
	require.NoError(t, err)
	require.Empty(t, res.Hits)

	// The database decides, not the index: an entry that claims another owner, or a version that is
	// not the current one, shows nothing.
	x := e.p.index.Load()
	docs, err := x.Docs(e.ctx, 0, 1<<30, 1<<30)
	require.NoError(t, err)
	doc := docs[file.ID()]
	doc.Owner = e.member.ID
	require.NoError(t, x.Put(e.ctx, doc, "Geheimnis"))
	res, err = NewFileManager(e.dep, e.reload(e.member)).SearchFullText(e.ctx, "geheimnis", 0)
	require.NoError(t, err)
	require.Empty(t, res.Hits)
	doc.Owner, doc.Version = e.owner.ID, "1.2.3"
	require.NoError(t, x.Put(e.ctx, doc, "Geheimnis"))
	require.Empty(t, e.found("geheimnis"))
	e.walk()
	require.Len(t, e.found("geheimnis"), 1)

	// What is encrypted is neither found nor kept.
	require.NoError(t, e.client.Entity.UpdateOneID(file.PrimaryEntityID()).
		SetProps(&types.EntityProps{EncryptMetadata: &types.EncryptMetadata{Algorithm: "aes-256-ctr"}}).Exec(e.ctx))
	require.Empty(t, e.found("geheimnis"))
	e.walk()
	require.Zero(t, e.indexed())
}

func TestLocalSearchIndexesOnlyLocalFiles(t *testing.T) {
	e := newSearchEnv(t)

	// A symbolic link in the storage leads nowhere.
	outside := filepath.Join(t.TempDir(), "outside.txt")
	require.NoError(t, os.WriteFile(outside, []byte("draussen"), 0600))
	link := e.put("link.txt", "draussen", nil)
	source := util.RelativePath(link.PrimaryEntity().Source())
	require.NoError(t, os.Remove(source))
	require.NoError(t, os.Symlink(outside, source))
	require.NoError(t, os.Remove(e.write(e.put("missing.txt", "fehlend", nil), "fehlend")))
	e.put("broken.docx", "no ZIP at all", nil)
	remote := e.put("remote.txt", "entfernt", nil)
	policy, err := e.client.StoragePolicy.Create().SetName("remote").SetType(types.PolicyTypeS3).SetSettings(&types.PolicySetting{}).Save(e.ctx)
	require.NoError(t, err)
	require.NoError(t, e.client.Entity.UpdateOneID(remote.PrimaryEntityID()).SetStoragePolicyID(policy.ID).Exec(e.ctx))
	e.put("fine.txt", "draussen entfernt fehlend", nil)

	e.walk()
	require.Equal(t, []string{"/fine.txt"}, e.found("draussen"))
	require.Equal(t, []string{"/fine.txt"}, e.found("entfernt"))
	require.Equal(t, []string{"/fine.txt"}, e.found("fehlend"))
	require.Equal(t, 2, e.indexed(), "the broken document is kept as done")
	status := GetLocalSearchStatus(e.ctx, e.dep)
	require.True(t, status.Available)
	require.Equal(t, 1, status.Files)
}

// Damage that is found later, by a search or by the loop, when nothing is to be walked through.
func TestLocalSearchGivesADamagedIndexUp(t *testing.T) {
	for _, table := range []string{"words_data", "docs"} {
		e := newSearchEnv(t)
		e.put("a.txt", "erster", nil)
		e.walk()
		m := NewFileManager(e.dep, e.reload(e.owner))

		// Its pages are overwritten, the ones of the schema are not.
		db, err := sql.Open("sqlite", filepath.Join(e.dir, "index.db"))
		require.NoError(t, err)
		var page, size int
		_, err = db.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
		require.NoError(t, err)
		require.NoError(t, db.QueryRow("SELECT rootpage, page_size FROM sqlite_schema, pragma_page_size WHERE name = ?", table).Scan(&page, &size))
		require.NoError(t, db.Close())
		e.p.close()
		f, err := os.OpenFile(filepath.Join(e.dir, "index.db"), os.O_WRONLY, 0)
		require.NoError(t, err)
		_, err = f.WriteAt(bytes.Repeat([]byte{0xee}, size), int64(page-1)*int64(size))
		require.NoError(t, err)
		require.NoError(t, f.Close())
		x, err := localindex.Open(e.dir, "")
		require.NoError(t, err)
		e.p.index.Store(x)
		require.True(t, e.p.nextFull.After(time.Now()))

		if table == "docs" {
			TouchLocalSearch(e.put("b.txt", "erster", nil).ID())
		} else {
			_, err = m.SearchFullText(e.ctx, "erster", 0)
			require.True(t, localindex.IsBroken(err), err)
			require.Len(t, e.p.wake, 1)
		}
		e.p.step(e.ctx)
		require.Empty(t, e.found("erster"))
		e.walk()
		require.Nil(t, e.p.index.Load())

		// Deleted by hand, it is made again after it was off.
		require.NoError(t, os.RemoveAll(e.dir))
		e.walk()
		require.NoDirExists(t, e.dir)
		e.set("fts_enabled", "0")
		e.p.step(e.ctx)
		e.set("fts_enabled", "1")
		e.walk()
		require.Contains(t, e.found("erster"), "/a.txt")
	}
}

// Damage of the database of Fylvo is none of the index.
func TestLocalSearchKeepsTheIndexIfTheDatabaseIsDamaged(t *testing.T) {
	e := newSearchEnv(t)
	e.put("a.txt", "erster", nil)
	e.walk()
	path := filepath.Join(t.TempDir(), "damaged.db")
	require.NoError(t, os.WriteFile(path, bytes.Repeat([]byte("no database "), 1000), 0600))
	db, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	defer db.Close()
	damage := db.QueryRow("SELECT count(*) FROM sqlite_schema").Scan(new(int))
	require.True(t, localindex.IsBroken(damage), damage)

	dep := &damagedDep{Dep: e.dep, err: damage}
	_, err = NewFileManager(dep, e.reload(e.owner)).SearchFullText(e.ctx, "erster", 0)
	require.Error(t, err)
	e.p.dep = dep
	e.walk()
	e.p.step(e.ctx)
	e.p.dep = e.dep
	require.True(t, e.p.notBefore.After(time.Now()))
	e.p.notBefore = time.Time{}
	require.Len(t, e.found("erster"), 1)
}

type damagedDep struct {
	dependency.Dep
	err error
}

func (d *damagedDep) FileClient() inventory.FileClient {
	return &damagedFiles{d.Dep.FileClient(), d.err}
}

type damagedFiles struct {
	inventory.FileClient
	err error
}

func (f *damagedFiles) SearchableFiles(context.Context, int, int, int) ([]inventory.SearchableFile, int, error) {
	return nil, 0, f.err
}

func (f *damagedFiles) SearchableFilesByID(context.Context, int, []int) ([]inventory.SearchableFile, error) {
	return nil, f.err
}

func TestLocalSearchFollowsNoLinkInThePath(t *testing.T) {
	// The folder of the storage itself is behind a link.
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	real := filepath.Join(dir, "real")
	require.NoError(t, os.Mkdir(real, 0700))
	link := filepath.Join(dir, "uploads")
	require.NoError(t, os.Symlink(real, link))
	e := newSearchEnv(t)
	_, err = e.client.StoragePolicy.Update().Where(storagepolicy.Type(types.PolicyTypeLocal)).SetDirNameRule(link + "/{uid}/{path}").Save(e.ctx)
	require.NoError(t, err)
	require.NoError(t, e.kv.DeleteAll())
	e.put("fine/a.txt", "erlaubt", nil)

	// A folder that was replaced by a link out of the storage, and one to another folder in it.
	for name, to := range map[string]string{"out": filepath.Join(dir, "elsewhere"), "in": filepath.Join(real, "2", "private"),
		"near": filepath.Join(real, "1", "private")} {
		source := util.RelativePath(e.put(name+"/a.txt", "erlaubt", nil).PrimaryEntity().Source())
		require.True(t, strings.HasPrefix(source, link), source)
		require.NoError(t, os.MkdirAll(to, 0700))
		require.NoError(t, os.Rename(source, filepath.Join(to, filepath.Base(source))))
		require.NoError(t, os.WriteFile(filepath.Join(to, filepath.Base(source)), []byte("fremd"), 0600))
		require.NoError(t, os.Remove(filepath.Dir(source)))
		if name != "out" {
			to, err = filepath.Rel(filepath.Join(real, "1"), to)
			require.NoError(t, err)
		}
		require.NoError(t, os.Symlink(to, filepath.Dir(source)))
		content, err := os.ReadFile(source)
		require.NoError(t, err)
		require.Equal(t, "fremd", string(content))
	}

	// What lies elsewhere, as an imported file, is read if there is no link on the way.
	library := filepath.Join(dir, "library")
	require.NoError(t, os.Mkdir(library, 0700))
	require.NoError(t, os.Symlink(library, filepath.Join(dir, "link")))
	require.NoError(t, os.WriteFile(filepath.Join(library, "b.txt"), []byte("importiert"), 0600))
	for name, source := range map[string]string{"b.txt": "library/b.txt", "c.txt": "link/b.txt"} {
		file := e.put(name, "nichts", nil)
		require.NoError(t, e.client.Entity.UpdateOneID(file.PrimaryEntityID()).SetSource(filepath.Join(dir, source)).Exec(e.ctx))
	}

	e.walk()
	require.Equal(t, []string{"/fine/a.txt"}, e.found("erlaubt"))
	require.Empty(t, e.found("fremd"))
	require.Equal(t, []string{"/b.txt"}, e.found("importiert"))
	require.Equal(t, 2, e.indexed())
}

func TestLocalSearchOnlyDoesWhatChanged(t *testing.T) {
	e := newSearchEnv(t)
	file := e.put("a.txt", "erster", nil)
	e.walk()

	// Without a new version the file is not read again, also by another run of the server.
	e.rewrite(file, "zweite")
	e.p.close()
	e.walk()
	require.Len(t, e.found("erster"), 1)

	// A file that took the server down is left alone after a while, not its next version.
	x := e.p.index.Load()
	docs, err := x.Docs(e.ctx, 0, 1<<30, 1<<30)
	require.NoError(t, err)
	doc := docs[file.ID()]
	doc.Done, doc.Tries = false, localSearchTries-1
	require.NoError(t, x.Put(e.ctx, doc, ""))
	e.walk()
	require.Len(t, e.found("zweit"), 1)
	doc.Tries = localSearchTries
	require.NoError(t, x.Put(e.ctx, doc, ""))
	e.walk()
	require.Empty(t, e.found("zweit"))
	version := types.EntityTypeVersion
	e.put("a.txt", "dritter", &version)
	e.p.step(e.ctx)
	require.Len(t, e.found("dritter"), 1)
}

func TestLocalSearchSwitches(t *testing.T) {
	e := newSearchEnv(t)
	e.put("a.txt", "erster", nil)

	// Paused: what is there can be found, nothing new comes in.
	e.walk()
	e.set(inventory.LocalSearchPausedSetting, "1")
	e.put("b.txt", "erster", nil)
	e.walk()
	require.Equal(t, []string{"/a.txt"}, e.found("erster"))
	e.set(inventory.LocalSearchPausedSetting, "0")
	e.p.step(e.ctx)
	require.Len(t, e.found("erster"), 2)

	// Stopped or paused between two files, it goes on where it was.
	for i := range 5 {
		e.put(fmt.Sprintf("c%d.txt", i), "mehrere", nil)
	}
	// The only file that is not on the disk and would be tried again each time.
	require.NoError(t, e.client.File.Update().Where(file.Name("doc.txt")).SetName("doc.bin").Exec(e.ctx))
	ctx, cancel := context.WithCancel(e.ctx)
	defer cancel()
	var opened int
	var stop func()
	e.p.open = func(root, path string) (*os.File, error) {
		if opened++; opened == 2 {
			stop()
		}
		return openRegular(root, path)
	}
	stop = cancel
	e.p.nextFull = time.Time{}
	e.p.step(ctx)
	if e.p.stuck != nil {
		<-e.p.stuck
	}
	require.Len(t, e.found("mehrere"), 1)
	opened, stop = 0, func() { e.set(inventory.LocalSearchPausedSetting, "1") }
	e.p.step(e.ctx)
	require.Equal(t, 2, opened)
	require.Len(t, e.found("mehrere"), 3)
	e.set(inventory.LocalSearchPausedSetting, "0")
	e.p.step(e.ctx)
	require.Len(t, e.found("mehrere"), 5)
	require.Equal(t, 4, opened, "each file is read once")

	// Off, and with another index type: it is not used, and stays.
	for name, values := range map[string][2]string{"fts_index_type": {"meilisearch", "sqlite"}, "fts_enabled": {"0", "1"}} {
		e.set(name, values[0])
		e.p.step(e.ctx)
		require.Nil(t, e.p.index.Load())
		require.FileExists(t, filepath.Join(e.dir, "index.db"))
		e.set(name, values[1])
		e.p.step(e.ctx)
		require.Len(t, e.found("erster"), 2)
	}
	e.set("fts_enabled", "0")
	require.False(t, FullTextSearchUsable(e.ctx, e.dep))
	e.p.step(e.ctx)
	require.Equal(t, 4, opened, "nothing is read again")

	// Off from the beginning: nothing is made.
	require.NoError(t, os.RemoveAll(e.dir))
	e.p = newLocalSearch(e.dep, e.dir)
	e.walk()
	require.NoDirExists(t, e.dir)
}

// Off, nothing is written to what is there.
func TestLocalSearchTouchesNothingUnlessOn(t *testing.T) {
	e := newSearchEnv(t)
	e.set("fts_enabled", "0")
	require.NoError(t, os.Mkdir(e.dir, 0700))
	e.walk()
	files, err := os.ReadDir(e.dir)
	require.NoError(t, err)
	require.Empty(t, files)
}

// Something else in the place of the index stays, switched on and off.
func TestLocalSearchLeavesForeignFiles(t *testing.T) {
	e := newSearchEnv(t)
	require.NoError(t, os.Mkdir(e.dir, 0700))
	index := filepath.Join(e.dir, "index.db")
	require.NoError(t, os.WriteFile(index, []byte("mine"), 0600))
	e.walk()
	e.set("fts_enabled", "0")
	e.p.step(e.ctx)
	raw, err := os.ReadFile(index)
	require.NoError(t, err)
	require.Equal(t, "mine", string(raw))
	files, err := os.ReadDir(e.dir)
	require.NoError(t, err)
	require.Len(t, files, 1)
}

func TestLocalSearchPages(t *testing.T) {
	e := newSearchEnv(t)
	for i := range 2*localSearchPage + 3 {
		e.put(fmt.Sprintf("%d.txt", i), "gemeinsam", nil)
	}
	e.walk()
	old := localSearchHits
	localSearchHits = 5
	t.Cleanup(func() { localSearchHits = old })
	m := NewFileManager(e.dep, e.reload(e.owner))
	require.NoError(t, m.Delete(e.ctx, []*fs.URI{e.uri("cloudreve://my/0.txt"), e.uri("cloudreve://my/7.txt")}))
	seen := map[int]bool{}
	for next := 0; ; {
		res, err := m.SearchFullText(e.ctx, "gemeinsam", next)
		require.NoError(t, err)
		for _, hit := range res.Hits {
			require.False(t, seen[hit.File.ID()])
			seen[hit.File.ID()] = true
		}
		require.Equal(t, *res.Next > 0, int64(len(seen)) < res.Total)
		if next = *res.Next; next == 0 {
			break
		}
		require.Len(t, res.Hits, localSearchPage)
	}
	require.Len(t, seen, 2*localSearchPage+1)
	res, err := m.SearchFullText(e.ctx, "gemeinsam", 1000)
	require.NoError(t, err)
	require.Empty(t, res.Hits)
}

// A page is filled up with the hits behind those that are not shown, and the next one begins there.
func TestLocalSearchFillsThePage(t *testing.T) {
	old := localSearchHits
	localSearchHits = 5
	t.Cleanup(func() { localSearchHits = old })
	for _, hangs := range []bool{false, true} {
		e := newSearchEnv(t)
		library := t.TempDir()
		const n = 3 * localSearchPage
		for i := range n {
			file := e.put(fmt.Sprintf("%d.txt", i), "gemeinsam", nil)
			if i%2 == 0 || i < 12 {
				source := filepath.Join(library, fmt.Sprint(i))
				require.NoError(t, os.WriteFile(source, []byte("gemeinsam"), 0600))
				require.NoError(t, e.client.Entity.UpdateOneID(file.PrimaryEntityID()).SetSource(source).Exec(e.ctx))
			}
		}
		e.walk()
		lstat := e.p.lstat
		answer := make(chan struct{})
		e.p.lstat = func(root, path string) (os.FileInfo, error) {
			if strings.HasPrefix(path, library) {
				if hangs {
					<-answer
				}
				return nil, os.ErrNotExist
			}
			return lstat(root, path)
		}
		m := NewFileManager(e.dep, e.reload(e.owner))
		seen := map[int]bool{}
		var pages []int
		for next, more := 0, true; more; {
			res, err := m.SearchFullText(e.ctx, "gemeinsam", next)
			require.NoError(t, err)
			for _, hit := range res.Hits {
				require.False(t, seen[hit.File.ID()])
				seen[hit.File.ID()] = true
			}
			pages = append(pages, len(res.Hits))
			next, more = *res.Next, *res.Next > 0
		}
		require.Len(t, seen, 9)
		require.Equal(t, []int{9}, pages)
		close(answer)
	}
}

// What is left out after the page was chosen: the next one leads on, and none is promised at the end.
func TestLocalSearchPageAfterTheLastFilter(t *testing.T) {
	e := newSearchEnv(t)
	for i := range localSearchPage + 2 {
		e.put(fmt.Sprintf("%d.txt", i), "gemeinsam", nil)
	}
	e.walk()
	m := NewFileManager(e.dep, e.reload(e.owner))
	taken := 0
	lstat := e.p.lstat
	// The text of the first ones disappears between the check and the excerpt.
	e.p.lstat = func(root, path string) (os.FileInfo, error) {
		if taken == 0 {
			taken++
			db, err := sql.Open("sqlite", filepath.Join(e.dir, "index.db"))
			require.NoError(t, err)
			_, err = db.Exec("DELETE FROM docs WHERE id IN (SELECT id FROM docs ORDER BY id DESC)")
			require.NoError(t, err)
			require.NoError(t, db.Close())
		}
		return lstat(root, path)
	}
	res, err := m.SearchFullText(e.ctx, "gemeinsam", 0)
	require.NoError(t, err)
	require.Empty(t, res.Hits)
	require.Equal(t, localSearchPage, *res.Next)
	require.EqualValues(t, 1, res.Total)
}

// Hits that may not be shown do not take the place of those that may.
func TestLocalSearchLooksBehindTheTrash(t *testing.T) {
	old := localSearchHits
	localSearchHits = 5
	t.Cleanup(func() { localSearchHits = old })
	e := newSearchEnv(t)
	m := NewFileManager(e.dep, e.reload(e.owner))
	for i := range 6 {
		e.put(fmt.Sprintf("old/sub/%d.txt", i), "nadel", nil)
		e.put(fmt.Sprintf("%d.txt", i), "nadel", nil)
	}
	e.put("live.txt", "nadel "+strings.Repeat("und andere Wörter ", 200), nil)
	e.walk()

	// In the trash itself and in a folder there.
	var uris []*fs.URI
	for i := range 6 {
		uris = append(uris, e.uri(fmt.Sprintf("cloudreve://my/%d.txt", i)))
	}
	require.NoError(t, m.Delete(e.ctx, append(uris, e.uri("cloudreve://my/old"))))
	require.Equal(t, []string{"/live.txt"}, e.found("nadel"))

	// Old versions.
	for i := range 6 {
		file := e.put(fmt.Sprintf("new%d.txt", i), "anders", nil)
		require.NoError(t, e.p.index.Load().Put(e.ctx, localindex.Doc{ID: file.ID(), Owner: e.owner.ID, Version: "1.1.1", Done: true}, "nadel"))
	}
	require.Equal(t, []string{"/live.txt"}, e.found("nadel"))

	// Restored, they are found without being indexed again.
	_, list, err := e.fs(e.owner).List(e.ctx, e.uri("cloudreve://trash"), fs.WithPageSize(10))
	require.NoError(t, err)
	for _, file := range list.Files {
		require.NoError(t, e.fs(e.owner).Restore(e.ctx, file.Uri(false)))
	}
	res, err := m.SearchFullText(e.ctx, "nadel", 10)
	require.NoError(t, err)
	require.Len(t, res.Hits, 3)
	require.EqualValues(t, 13, res.Total)

	// As many searches at once as the index has connections, and more.
	ctx, cancel := context.WithTimeout(e.ctx, 10*time.Second)
	defer cancel()
	errs := make(chan error)
	for range 6 {
		go func() {
			_, err := m.SearchFullText(ctx, "nadel", 0)
			errs <- err
		}()
	}
	for range 6 {
		require.NoError(t, <-errs)
	}
}

// A storage that does not answer holds up neither the loop nor the end of the server.
func TestLocalSearchIsNotHeldUp(t *testing.T) {
	// within runs f, which must end by itself.
	within := func(f func()) {
		t.Helper()
		done := make(chan struct{})
		go func() {
			defer close(done)
			f()
		}()
		select {
		case <-done:
		case <-time.After(20 * time.Second):
			t.Fatal("held up")
		}
	}
	for _, where := range []string{"opening", "reading"} {
		for _, ext := range []string{"txt", "html"} {
			e := newSearchEnv(t)
			require.NoError(t, e.client.File.Update().Where(file.Name("doc.txt")).SetName("doc."+ext).Exec(e.ctx))
			e.put("a."+ext, "erster", nil)
			e.put("b.txt", "zweiter", nil)
			answer := make(chan struct{})
			var opened atomic.Int32
			e.p.open = func(root, path string) (*os.File, error) {
				answer := answer
				if opened.Add(1); where == "opening" {
					<-answer
					return nil, errors.New("gone")
				}
				// A pipe in which nothing comes is read without an end, as a file of a hanging disk.
				r, w, err := os.Pipe()
				if err == nil {
					go func() {
						<-answer
						_ = w.Close()
					}()
				}
				return r, err
			}

			// The server ends.
			ctx, cancel := context.WithCancel(e.ctx)
			go func() {
				for opened.Load() == 0 {
					time.Sleep(time.Millisecond)
				}
				time.Sleep(100 * time.Millisecond)
				cancel()
			}()
			e.p.nextFull = time.Time{}
			within(func() { e.p.step(ctx) })
			for _, doc := range e.docs() {
				require.Zero(t, doc.Tries, "the file can do nothing for it")
			}
			require.Equal(t, where == "reading", e.indexed() == 1)

			// Nothing new is begun before that ends, but the rest of the work is done.
			close(answer)
			if e.p.stuck != nil {
				within(func() { <-e.p.stuck })
			}
			answer = make(chan struct{})
			opened.Store(0)
			old := localSearchWait
			localSearchWait = 300 * time.Millisecond
			e.ghosts(100000)
			for range 5 {
				e.p.notBefore = time.Time{}
				within(e.walk)
			}
			localSearchWait = old
			require.EqualValues(t, 1, opened.Load())
			require.NotContains(t, e.docs(), 100000)
			require.True(t, e.p.notBefore.After(time.Now()))
			require.True(t, e.p.nextFull.Before(time.Now()), "it was no whole walk")

			// When the storage answers again, it goes on.
			close(answer)
			within(func() { <-e.p.stuck })
			e.p.open, e.p.notBefore = openRegular, time.Time{}
			e.walk()
			require.Equal(t, []string{"/a." + ext}, e.found("erster"))
			require.Equal(t, []string{"/b.txt"}, e.found("zweiter"))

			// Switching off has an effect also meanwhile.
			version := types.EntityTypeVersion
			e.put("b.txt", "dritter", &version)
			answer = make(chan struct{})
			e.p.open = func(string, string) (*os.File, error) {
				<-answer
				return nil, errors.New("gone")
			}
			localSearchWait = 100 * time.Millisecond
			within(func() { e.p.step(e.ctx) })
			localSearchWait = old
			e.set("fts_enabled", "0")
			within(func() { e.p.step(e.ctx) })
			require.Nil(t, e.p.index.Load())
			close(answer)
			<-e.p.stuck
		}
	}
}

// An imported file can be changed or deleted by others, and come back.
func TestLocalSearchShowsOnlyWhatWasRead(t *testing.T) {
	e := newSearchEnv(t)
	library := filepath.Join(t.TempDir(), "library")
	require.NoError(t, os.Mkdir(library, 0700))
	source := filepath.Join(library, "a.txt")
	imported := e.put("a.txt", "x", nil)
	require.NoError(t, e.client.Entity.UpdateOneID(imported.PrimaryEntityID()).SetSource(source).Exec(e.ctx))
	e.put("b.txt", "geheim", nil)

	day := time.Now().Add(-24 * time.Hour)
	for name, change := range map[string]func(){
		"date": func() { require.NoError(t, os.Chtimes(source, day, day)) },
		"size": func() {
			require.NoError(t, os.WriteFile(source, []byte("anderes"), 0600))
			_ = os.Chtimes(source, day, day)
		},
		"gone":   func() { require.NoError(t, os.Remove(source)) },
		"folder": func() { require.NoError(t, os.Remove(source)); require.NoError(t, os.Mkdir(source, 0700)) },
		"link": func() {
			require.NoError(t, os.Rename(library, library+"2"))
			require.NoError(t, os.Symlink(library+"2", library))
		},
	} {
		require.NoError(t, os.WriteFile(source, []byte("geheim"), 0600))
		if name == "size" {
			require.NoError(t, os.Chtimes(source, day, day))
		}
		e.walk()
		require.Len(t, e.found("geheim"), 2, name)
		change()
		require.Equal(t, []string{"/b.txt"}, e.found("geheim"), name)
		require.NotContains(t, e.docs(), imported.ID(), name)
		if name == "link" {
			require.NoError(t, os.Remove(library))
			require.NoError(t, os.Rename(library+"2", library))
		}
		require.NoError(t, os.RemoveAll(source))
	}

	// A storage that does not answer hides its hits only, and nothing of it is taken out.
	require.NoError(t, os.WriteFile(source, []byte("geheim"), 0600))
	e.walk()
	lstat := e.p.lstat
	held, answer := make(chan struct{}), make(chan struct{})
	var all atomic.Bool
	e.p.lstat = func(root, path string) (os.FileInfo, error) {
		if path == source {
			<-held
		}
		if all.Load() {
			<-answer
		}
		return lstat(root, path)
	}
	for range 2 {
		require.Equal(t, []string{"/b.txt"}, e.found("geheim"))
	}
	require.Contains(t, e.docs(), imported.ID())
	close(held)
	all.Store(true)
	before := e.indexed()
	require.Positive(t, before)
	require.Empty(t, e.found("geheim"))
	require.Empty(t, e.found("geheim"))
	require.Equal(t, before, e.indexed())
	close(answer)
}

// The walk of the day notices a source that was changed without a new version.
func TestLocalSearchWalkSeesChangedSources(t *testing.T) {
	e := newSearchEnv(t)
	imported := e.put("a.txt", "erster", nil)
	broken := e.put("b.docx", "kein ZIP", nil)
	gone := e.put("c.txt", "erster", nil)
	e.walk()
	require.Len(t, e.found("erster"), 2)
	e.write(imported, "ein zweiter")
	require.NoError(t, os.Remove(util.RelativePath(gone.PrimaryEntity().Source())))
	doc := e.docs()[broken.ID()]
	doc.Done, doc.Tries = false, localSearchTries
	require.NoError(t, e.p.index.Load().Put(e.ctx, doc, ""))
	e.write(broken, "auch noch kein ZIP")
	var opened []string
	e.p.open = func(root, path string) (*os.File, error) {
		opened = append(opened, filepath.Base(path))
		return openRegular(root, path)
	}
	require.NoError(t, e.client.File.Update().Where(file.Name("doc.txt")).SetName("doc.bin").Exec(e.ctx))
	e.walk()
	require.Equal(t, []string{"/a.txt"}, e.found("zweiter"))
	require.True(t, e.docs()[broken.ID()].Done)
	require.Contains(t, e.docs(), gone.ID())
	require.Len(t, opened, 2)
	e.walk()
	require.Len(t, opened, 2, "only once")

	// A storage that does not answer.
	old := localSearchWait
	localSearchWait = 100 * time.Millisecond
	defer func() { localSearchWait = old }()
	answer := make(chan struct{})
	e.p.lstat = func(string, string) (os.FileInfo, error) { <-answer; return nil, os.ErrNotExist }
	e.ghosts(100000)
	e.walk()
	require.Equal(t, "storage", GetLocalSearchStatus(e.ctx, e.dep).Blocked)
	require.NotContains(t, e.docs(), 100000)
	close(answer)
	<-e.p.stuck
}

// What hangs and goes on later finds nothing changed under it, and changes nothing. With -race.
func TestLocalSearchLateAnswers(t *testing.T) {
	e := newSearchEnv(t)
	for i := range 3 {
		e.put(fmt.Sprintf("%d.txt", i), "erster", nil)
	}
	e.walk()
	old := localSearchWait
	localSearchWait = 50 * time.Millisecond
	defer func() { localSearchWait = old }()
	x := e.p.index.Load()
	files, _, err := e.dep.FileClient().SearchableFiles(e.ctx, 0, math.MaxInt, 100)
	require.NoError(t, err)

	// The walk.
	known := e.docs()
	answer := make(chan struct{})
	e.p.lstat = func(root, path string) (os.FileInfo, error) { <-answer; return lstatRegular(root, path) }
	_, err = e.p.changed(e.ctx, x, files, known)
	require.ErrorIs(t, err, errStuck)
	stuck := e.p.stuck
	close(answer)
	clear(known)
	e.p.lstat = lstatRegular
	<-stuck

	// A search.
	answer2, ended := make(chan struct{}), make(chan struct{}, 100)
	e.p.lstat = func(string, string) (os.FileInfo, error) {
		<-answer2
		ended <- struct{}{}
		return nil, os.ErrNotExist
	}
	require.Empty(t, e.found("erster"))
	close(answer2)
	<-ended
	e.p.lstat = lstatRegular
	<-ended

	// Opening.
	answer3 := make(chan struct{})
	e.p.open = func(root, path string) (*os.File, error) { <-answer3; return openRegular(root, path) }
	require.ErrorIs(t, e.p.one(e.ctx, x, files[len(files)-1], 0), errStuck)
	stuck = e.p.stuck
	close(answer3)
	e.p.open = openRegular
	<-stuck
}

// What lies outside the folder of its storage shares its slot with the device it is on.
func TestLocalSearchSlots(t *testing.T) {
	localSearchMounts = filepath.Join(t.TempDir(), "mountinfo")
	defer func() { localSearchMounts = "/proc/self/mountinfo" }()
	require.NoError(t, os.WriteFile(localSearchMounts, []byte("1 0 8:1 / / rw - ext4 a rw\n2 1 0:50 / /mnt/a\\040b rw - nfs b rw\n"+
		"3 1 0:51 / /mnt/c rw - nfs c rw\n4 1 0:52 / /mnt/c rw - nfs d rw\n"), 0600))
	for path, want := range map[string]string{"/data/up/1/x": "policy 7", "/data/upper/x": "device 8:1", "/mnt/a b/x": "device 0:50",
		"/mnt/ab/x": "device 8:1", "/mnt/c/d/x": "device 0:52"} {
		require.Equal(t, want, slotOf(inventory.SearchableFile{Root: "/data/up/", Source: path, PolicyID: 7}), path)
	}
}

// Others go first when the database is slow.
func TestLocalSearchMakesLongerPauses(t *testing.T) {
	require.Equal(t, localSearchBatchPause, nextPause(time.Second, localSearchSlow))
	require.Equal(t, 80*time.Millisecond, nextPause(localSearchBatchPause, 80*time.Millisecond))
	require.Equal(t, 160*time.Millisecond, nextPause(80*time.Millisecond, 60*time.Millisecond))
	require.Equal(t, localSearchLongestPause, nextPause(localSearchLongestPause, time.Minute))
}

func TestLocalSearchSurvivesAPanic(t *testing.T) {
	e := newSearchEnv(t)
	e.put("a.txt", "erster", nil)
	e.p.open = func(string, string) (*os.File, error) { panic("test") }
	e.walk()
	e.p.open = openRegular
	e.walk()
	require.Len(t, e.found("erster"), 1)
}

func TestLocalSearchNeedsSQLite(t *testing.T) {
	e := newSearchEnv(t)
	e.dep.ConfigProvider().Database().Type = "postgres"
	require.False(t, FullTextSearchUsable(e.ctx, e.dep))
	e.walk()
	require.Nil(t, e.p.index.Load())
	require.NoDirExists(t, e.dir)
	status := GetLocalSearchStatus(e.ctx, e.dep)
	require.False(t, status.Available)
	// Other index types are not concerned.
	e.set("fts_index_type", "meilisearch")
	require.True(t, FullTextSearchUsable(e.ctx, e.dep))
}

func TestLocalSearchNeedsLinux(t *testing.T) {
	e := newSearchEnv(t)
	localSearchOS = "windows"
	defer func() { localSearchOS = "linux" }()
	require.False(t, FullTextSearchUsable(e.ctx, e.dep))
	e.walk()
	require.Nil(t, e.p.index.Load())
	require.NoDirExists(t, e.dir)
	require.False(t, GetLocalSearchStatus(e.ctx, e.dep).Available)
}

// The page shows what is in use, also when the environment decides it.
func TestLocalSearchStatusTellsTheEngine(t *testing.T) {
	e := newSearchEnv(t)
	require.Equal(t, "sqlite", GetLocalSearchStatus(e.ctx, e.dep).Active)
	e.set("fts_index_type", "meilisearch")
	require.Equal(t, "meilisearch", GetLocalSearchStatus(e.ctx, e.dep).Active)
	e.set("fts_enabled", "0")
	require.Empty(t, GetLocalSearchStatus(e.ctx, e.dep).Active)
}

// The hooks of the other index types do nothing for this one.
func TestLocalSearchLeavesTheOtherIndexAlone(t *testing.T) {
	e := newSearchEnv(t)
	e.set("fts_tika_endpoint", "http://127.0.0.1:1")
	queued := 0
	dep := &queueCounter{Dep: e.dep, count: &queued}
	m := NewFileManager(dep, e.reload(e.owner)).(*manager)
	ctx := context.WithValue(e.ctx, inventory.UserCtx{}, e.owner)
	uri := e.uri("cloudreve://my/a.txt")
	diff := &fs.IndexDiff{IndexToUpdate: []fs.IndexDiffUpdateDetails{{Uri: *uri, FileID: 1, OwnerID: e.owner.ID, EntityID: 1}}}

	require.False(t, m.shouldIndexFullText(ctx, "a.txt", 10))
	m.processIndexDiff(ctx, diff)
	require.Zero(t, queued)

	e.set("fts_index_type", "meilisearch")
	require.True(t, m.shouldIndexFullText(ctx, "a.txt", 10))
	m.processIndexDiff(ctx, diff)
	require.Equal(t, 1, queued)
}

// queueCounter counts how often the queue of the other index types is asked for.
type queueCounter struct {
	dependency.Dep
	count *int
}

func (d *queueCounter) MediaMetaQueue(ctx context.Context) queue.Queue {
	*d.count++
	return d.Dep.MediaMetaQueue(ctx)
}

// ghosts adds entries of files that are gone.
func (e *searchEnv) ghosts(ids ...int) {
	for _, id := range ids {
		require.NoError(e.t, e.p.index.Load().Put(e.ctx, localindex.Doc{ID: id, Owner: e.owner.ID, Version: "1.1.1", Done: true}, "weg"))
	}
}

func TestLocalSearchForgetsInBatches(t *testing.T) {
	e := newSearchEnv(t)
	e.put("a.txt", "erster", nil)
	// Folders: their ids are between those of the two files.
	folders := make([]int, 450)
	for i := range folders {
		folder, err := e.client.File.Create().SetName(fmt.Sprint("folder", i)).SetType(int(types.FileTypeFolder)).
			SetOwnerID(e.owner.ID).Save(e.ctx)
		require.NoError(t, err)
		folders[i] = folder.ID
	}
	second := e.put("b.txt", "erster", nil)
	e.walk()
	require.Equal(t, 2, e.indexed())

	// One step takes out a part only, also of a large gap and behind the last file.
	e.ghosts(folders...)
	last, done, err := e.p.batch(e.ctx, 0, math.MaxInt)
	require.NoError(t, err)
	require.True(t, done)
	require.Positive(t, last)
	require.GreaterOrEqual(t, e.indexed(), 2+250)
	e.ghosts(lo.Map(folders, func(id, _ int) int { return id + 10000 })...)
	before := e.indexed()
	last, done, err = e.p.batch(e.ctx, second.ID(), math.MaxInt)
	require.NoError(t, err)
	require.True(t, done)
	require.Positive(t, last, "there is more")
	require.Equal(t, before-localSearchBatch, e.indexed())

	// Paused, nothing is taken out, and a pause in the middle has an effect.
	e.set(inventory.LocalSearchPausedSetting, "1")
	e.walk()
	require.Equal(t, before-localSearchBatch, e.indexed())
	e.set(inventory.LocalSearchPausedSetting, "0")
	go func() {
		for e.indexed() == before-localSearchBatch {
			time.Sleep(time.Millisecond)
		}
		e.set(inventory.LocalSearchPausedSetting, "1")
	}()
	_, done, err = e.p.batch(e.ctx, 0, math.MaxInt)
	require.NoError(t, err)
	require.False(t, done)
	require.Greater(t, e.indexed(), before-2*localSearchBatch)
	require.Less(t, e.indexed(), before-localSearchBatch)

	e.set(inventory.LocalSearchPausedSetting, "0")

	// All of it in the end, without touching the files that are there.
	e.rewrite(second, "anders")
	e.walk()
	require.Equal(t, 2, e.indexed())
	require.ElementsMatch(t, []string{"/a.txt", "/b.txt"}, e.found("erster"))
	require.False(t, e.p.nextFull.Before(time.Now()))
}

func TestLocalSearchWithoutSpace(t *testing.T) {
	e := newSearchEnv(t)
	e.put("a.txt", "erster", nil)
	e.walk()
	e.p.freeSpace = func(string) int64 { return localSearchMinSpace - 1 }
	e.put("b.txt", "zweiter", nil)
	e.ghosts(1, 100000)
	e.walk()
	require.Empty(t, e.found("zweiter"))
	require.Len(t, e.found("erster"), 1)
	require.Equal(t, 1, e.indexed(), "what is gone is taken out")
	require.True(t, e.p.notBefore.After(time.Now()))
	require.True(t, e.p.nextFull.Before(time.Now()))
	require.Equal(t, "space", GetLocalSearchStatus(e.ctx, e.dep).Blocked)

	// The walk is not done over and over meanwhile.
	e.ghosts(100000)
	e.p.notBefore = time.Time{}
	e.walk()
	require.Equal(t, 2, e.indexed())
	e.p.blockedWalk, e.p.notBefore = time.Now().Add(-localSearchEvery), time.Time{}
	e.walk()
	require.Equal(t, 1, e.indexed())

	// The same with an index that takes as much as it may.
	e.p.notBefore = time.Time{}
	e.p.freeSpace = func(string) int64 { return localSearchMinSpace }
	require.NoError(t, e.p.room(e.p.index.Load()))
	big, err := os.OpenFile(filepath.Join(e.dir, "index.db-wal"), os.O_WRONLY, 0)
	require.NoError(t, err)
	info, err := big.Stat()
	require.NoError(t, err)
	require.NoError(t, big.Truncate(localSearchMinSpace/2))
	e.walk()
	require.Empty(t, e.found("zweiter"))
	status := GetLocalSearchStatus(e.ctx, e.dep)
	require.Equal(t, "limit", status.Blocked)
	require.Equal(t, 1, status.Files)
	require.NoError(t, big.Truncate(info.Size()))
	require.NoError(t, big.Close())

	e.p.freeSpace = localindex.FreeSpace
	e.p.notBefore = time.Time{}
	e.p.step(e.ctx)
	require.Len(t, e.found("zweiter"), 1)
	status = GetLocalSearchStatus(e.ctx, e.dep)
	require.Empty(t, status.Blocked)
	require.Equal(t, 2, status.Files)
}

// The status does not wait for the index or the disk.
func TestLocalSearchStatusIsFromMemory(t *testing.T) {
	e := newSearchEnv(t)
	e.put("a.txt", "erster", nil)
	e.walk()
	status := *GetLocalSearchStatus(e.ctx, e.dep)
	require.Equal(t, 1, status.Files)
	require.Positive(t, status.Size)
	require.NoError(t, e.p.index.Load().Close())
	require.NoError(t, os.RemoveAll(e.dir))
	require.Equal(t, status, *GetLocalSearchStatus(e.ctx, e.dep))
}

// What was deleted is given back to the disk when there is nothing else to do.
func TestLocalSearchShrinks(t *testing.T) {
	e := newSearchEnv(t)
	e.walk()
	text := strings.Repeat("ein langer Text ", 30000)
	for id := range 20 {
		require.NoError(t, e.p.index.Load().Put(e.ctx, localindex.Doc{ID: 100000 + id, Version: "1", Done: true}, text))
	}
	e.p.worked = true
	e.p.step(e.ctx)
	before := GetLocalSearchStatus(e.ctx, e.dep).Size
	e.walk()
	require.Less(t, GetLocalSearchStatus(e.ctx, e.dep).Size, before/20)
}
