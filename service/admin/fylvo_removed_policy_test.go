package admin

import (
	"context"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// Fylvo: the server would not start again with a policy of a type that was removed.
func TestRemovedPolicyTypeCannotBeSaved(t *testing.T) {
	e := newInviteEnv(t)
	policy := func() *ent.StoragePolicy {
		return &ent.StoragePolicy{Name: "Cloud", Type: "oss", Settings: &types.PolicySetting{}}
	}
	before := e.client.StoragePolicy.Query().CountX(context.Background())

	_, err := (&CreateStoragePolicyService{Policy: policy()}).Create(e.request())
	require.Error(t, err)

	c := e.request()
	c.Params = gin.Params{{Key: "id", Value: "1"}}
	_, err = (&UpdateStoragePolicyService{Policy: policy()}).Update(c)
	require.Error(t, err)

	require.Equal(t, before, e.client.StoragePolicy.Query().CountX(context.Background()))
	require.EqualValues(t, types.PolicyTypeLocal, e.client.StoragePolicy.GetX(context.Background(), 1).Type)
}
