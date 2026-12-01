package admin

import (
	"testing"

	"github.com/cloudreve/Cloudreve/v4/ent/setting"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/searcher/indexer"
	settings "github.com/cloudreve/Cloudreve/v4/pkg/setting"
	"github.com/cloudreve/Cloudreve/v4/pkg/util"
	"github.com/stretchr/testify/require"
)

// Fylvo: what an admin changes is noticed by the search without other services.
func TestLocalSearchHearsOfTheAdminArea(t *testing.T) {
	e := newInviteEnv(t)
	var touched []int
	old := touchLocalSearch
	touchLocalSearch = func(id int) { touched = append(touched, id) }
	t.Cleanup(func() { touchLocalSearch = old })

	admin := e.client.User.Create().SetEmail("admin@fylvo.test").SetNick("admin").SetGroupID(1).SetSettings(&types.UserSetting{}).SaveX(e.request())
	owner := e.client.User.Create().SetEmail("owner@fylvo.test").SetNick("owner").SetGroupID(2).SetSettings(&types.UserSetting{}).SaveX(e.request())
	root := e.client.File.Create().SetName(inventory.RootFolderName).SetType(int(types.FileTypeFolder)).SetOwnerID(owner.ID).SaveX(e.request())
	file := e.client.File.Create().SetName("a.dat").SetFileChildren(root.ID).SetStoragePolicyFiles(1).SetType(int(types.FileTypeFile)).SetOwnerID(owner.ID).SaveX(e.request())
	c := e.request()
	util.WithValue(c, inventory.UserCtx{}, admin)

	changed := *file
	changed.Name = "a.txt"
	_, err := (&UpsertFileService{File: &changed}).Update(c)
	require.NoError(t, err)
	require.Equal(t, []int{file.ID}, touched)
	require.NoError(t, (&BatchFileService{IDs: []int{file.ID}}).Delete(c))
	require.Equal(t, []int{file.ID, 0}, touched)
	require.NoError(t, (&BatchUserService{IDs: []int{owner.ID}}).Delete(c))
	require.Equal(t, []int{file.ID, 0, 0}, touched)
}

// The other index type and what belongs to it come and go with the choice, without a restart.
func TestChoosingTheSearchEngineReloadsIt(t *testing.T) {
	e := newInviteEnv(t)
	set := func(values map[string]string) {
		_, err := (&SetSettingService{Settings: values}).SetSetting(e.request())
		require.NoError(t, err)
	}
	require.Empty(t, e.dep.TextExtractor(e.request()).Exts())
	require.NoError(t, e.client.Setting.Update().Where(setting.Name("fts_tika_endpoint")).SetValue("http://127.0.0.1:1").Exec(e.request()))
	require.NoError(t, e.kv.Delete(settings.KvSettingPrefix, "fts_tika_endpoint"))
	set(map[string]string{"fts_index_type": "sqlite"})
	require.IsType(t, &indexer.NoopIndexer{}, e.dep.SearchIndexer(e.request()))
	require.NotEmpty(t, e.dep.TextExtractor(e.request()).Exts(), "it was read again")
}
