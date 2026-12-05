package fylvo

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/manager"
	"github.com/stretchr/testify/require"
)

// Fylvo: account preferences, favorites and tags (design/customize-plan.md).

func (e *activityEnv) reload(u *ent.User) *ent.User {
	fresh, err := e.dep.UserClient().GetByID(context.WithValue(e.ctx, inventory.LoadUserGroup{}, true), u.ID)
	require.NoError(e.t, err)
	return fresh
}

func (e *activityEnv) patch(u *ent.User, body string) (*PrefsResponse, error) {
	var parts map[string]json.RawMessage
	require.NoError(e.t, json.Unmarshal([]byte(body), &parts))
	return PatchPrefs(e.as(e.reload(u)), parts)
}

func TestSettingsWritersKeepEachOther(t *testing.T) {
	e := newActivityEnv(t)
	stale := e.reload(e.owner)

	_, err := e.patch(e.owner, `{"start_page":"home"}`)
	require.NoError(t, err)

	// The admin sets a new password with a copy loaded before the change.
	_, err = e.dep.UserClient().Upsert(e.ctx, stale, "admin-passwort", "", &types.UserSetting{FylvoMustChangePassword: true})
	require.NoError(t, err)
	fresh := e.reload(e.owner)
	require.True(t, fresh.Settings.FylvoMustChangePassword)
	require.Equal(t, "home", *fresh.Settings.FylvoPrefs.StartPage)

	// The person sets their own password with a copy loaded before another change.
	held := e.reload(e.owner)
	_, err = e.patch(e.owner, `{"view":{"density":"normal"}}`)
	require.NoError(t, err)
	_, err = e.dep.UserClient().SetOwnPassword(e.ctx, held, "eigenes-passwort")
	require.NoError(t, err)
	fresh = e.reload(e.owner)
	require.False(t, fresh.Settings.FylvoMustChangePassword)
	require.Equal(t, "normal", fresh.Settings.FylvoPrefs.Density)

	// Many writers at once lose nothing.
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := e.dep.UserClient().UpdateSettings(e.ctx, e.owner.ID, func(s *types.UserSetting) error {
				s.Pined = append(s.Pined, types.PinedFile{Uri: "cloudreve://my/" + string(rune('a'+i))})
				return nil
			})
			require.NoError(t, err)
		}(i)
	}
	wg.Wait()
	require.Len(t, e.reload(e.owner).Settings.Pined, 20)
}

func favoriteNames(res *FavoritesResponse) []string {
	out := make([]string, 0, len(res.Files))
	for _, f := range res.Files {
		out = append(out, f.Path)
	}
	return out
}

func (e *activityEnv) star(u *ent.User, uris ...string) (*FavoriteIDsResponse, error) {
	return (&FavoritesAddService{Uris: uris}).Add(e.as(e.reload(u)))
}

func (e *activityEnv) favorites(u *ent.User) *FavoritesResponse {
	res, err := ListFavorites(e.as(e.reload(u)))
	require.NoError(e.t, err)
	return res
}

func TestFavoritesOfAMember(t *testing.T) {
	e := newActivityEnv(t)

	// Inside a shared folder and the shared folder itself.
	_, err := e.star(e.member, e.memberShare+"/doc.txt", e.memberShare)
	require.NoError(t, err)
	paths := favoriteNames(e.favorites(e.member))
	require.Len(t, paths, 2)
	require.Equal(t, e.memberShare+"/doc.txt", paths[1])

	// Not through a public link, not the owner's private files, not "shared with me" entries.
	// Not through a public link, even to a file the member can reach as member.
	for _, uri := range []string{e.link + "/doc.txt", "cloudreve://my/Private", "cloudreve://shared_with_me/x",
		"cloudreve://my?name=doc", "cloudreve://my"} {
		_, err := e.star(e.member, uri)
		require.Error(t, err, uri)
	}
	_, err = e.star(e.outsider, e.memberShare+"/doc.txt")
	require.Error(t, err)
	_, err = e.star(e.outsider, e.link+"/doc.txt")
	require.Error(t, err, "a public link is not the outsider's")

	// Moved out of the shared folder: gone for the member, nothing leaks.
	owner := manager.NewFileManager(e.dep, e.owner)
	defer owner.Recycle()
	require.NoError(t, owner.MoveOrCopy(e.ctx, []*fs.URI{e.uri("cloudreve://my/Shared/doc.txt")}, e.uri("cloudreve://my/Private"), false))
	list := e.favorites(e.member)
	require.Len(t, list.Files, 1)
	require.Equal(t, 1, list.Unavailable)

	// The admin of the outsider kind gets no special path: the outsider sees nothing of it.
	_, err = e.dep.UserClient().UpdateSettings(e.ctx, e.outsider.ID, func(s *types.UserSetting) error {
		s.FylvoFavorites = []types.FylvoFavorite{{FileID: e.privateID}}
		return nil
	})
	require.NoError(t, err)
	list = e.favorites(e.outsider)
	require.Empty(t, list.Files)
	require.Equal(t, 1, list.Unavailable)
}
