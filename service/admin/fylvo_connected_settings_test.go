package admin

import (
	"context"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/stretchr/testify/require"
)

// Fylvo: the settings of connected storages hold the sealed secrets of the OAuth clients.
// The generic settings API of the admin area neither returns nor writes them.
func TestConnectedSettingsAreKeptFromTheGenericAPI(t *testing.T) {
	e := newInviteEnv(t)
	ctx, dep, request := context.Background(), e.dep, e.request

	secretName := inventory.ConnectedClientSecretSetting("drive")
	idName := inventory.ConnectedClientIDSetting("drive")
	require.NoError(t, dep.SettingClient().Set(ctx, map[string]string{secretName: "sealed-value", idName: "client-id"}))

	got, err := (&GetSettingService{Keys: []string{"siteName", secretName, idName, "FYLVO_CONNECTED_DRIVE_CLIENT_SECRET"}}).GetSetting(request())
	require.NoError(t, err)
	require.Contains(t, got, "siteName")
	require.NotContains(t, got, secretName)
	require.NotContains(t, got, idName)
	for _, value := range got {
		require.NotEqual(t, "sealed-value", value)
	}

	for _, name := range []string{secretName, idName, "FYLVO_CONNECTED_DRIVE_CLIENT_SECRET", "fylvo_connected_groups_set"} {
		_, err = (&SetSettingService{Settings: map[string]string{"siteName": "Changed", name: "overwritten"}}).SetSetting(request())
		require.Error(t, err, name)
	}
	stored, err := dep.SettingClient().Gets(ctx, []string{secretName, idName, "siteName"})
	require.NoError(t, err)
	require.Equal(t, "sealed-value", stored[secretName])
	require.Equal(t, "client-id", stored[idName])
	require.NotEqual(t, "Changed", stored["siteName"], "a refused request changes nothing at all")

	// Other settings are written as before.
	_, err = (&SetSettingService{Settings: map[string]string{"siteName": "Changed"}}).SetSetting(request())
	require.NoError(t, err)
}
