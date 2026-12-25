package admin

import (
	"context"
	"errors"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/stretchr/testify/require"
)

// An app that could not be deleted is not reported as deleted. One that is gone already is fine.
func TestBatchDeleteOfAppsReportsAFailure(t *testing.T) {
	e := newInviteEnv(t)
	app := e.client.OAuthClient.Create().SetGUID("guid").SetSecret("secret").SetName("App").
		SetRedirectUris([]string{"https://app.test"}).SetScopes([]string{"openid"}).SaveX(e.request())
	require.NoError(t, (&BatchOAuthClientService{IDs: []int{99999}}).Delete(e.request()))

	refused := errors.New("database is locked")
	fail := true
	e.client.OAuthClient.Use(func(next ent.Mutator) ent.Mutator {
		return ent.MutateFunc(func(ctx context.Context, m ent.Mutation) (ent.Value, error) {
			if fail {
				return nil, refused
			}
			return next.Mutate(ctx, m)
		})
	})
	require.Error(t, (&BatchOAuthClientService{IDs: []int{app.ID}}).Delete(e.request()))
	fail = false
	require.NoError(t, (&BatchOAuthClientService{IDs: []int{app.ID}}).Delete(e.request()))
	_, err := e.dep.OAuthClientClient().GetByID(e.request(), app.ID)
	require.True(t, ent.IsNotFound(err))
}
