package manager

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cloudreve/Cloudreve/v4/ent/file"
	"github.com/cloudreve/Cloudreve/v4/ent/storagepolicy"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs/dbfs"
	"github.com/cloudreve/Cloudreve/v4/pkg/searcher/localindex"
	"github.com/cloudreve/Cloudreve/v4/pkg/searcher/textextract"
	"github.com/cloudreve/Cloudreve/v4/pkg/setting"
	"github.com/cloudreve/Cloudreve/v4/pkg/util"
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

// ghosts adds entries of files that are gone.
func (e *searchEnv) ghosts(ids ...int) {
	for _, id := range ids {
		require.NoError(e.t, e.p.index.Load().Put(e.ctx, localindex.Doc{ID: id, Owner: e.owner.ID, Version: "1.1.1", Done: true}, "weg"))
	}
}
