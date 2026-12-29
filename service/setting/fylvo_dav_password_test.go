package setting

import (
	"testing"

	"github.com/cloudreve/Cloudreve/v4/application/dependency/deptest"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/auth"
	"github.com/cloudreve/Cloudreve/v4/pkg/boolset"
	"github.com/cloudreve/Cloudreve/v4/pkg/util"
	"github.com/stretchr/testify/require"
)

// Fylvo: an app that may only see the WebDAV accounts does not get their passwords.
func TestReadOnlyAppSeesNoWebDAVPassword(t *testing.T) {
	ctx, dep := deptest.New(t)
	u := deptest.NewUser(t, dep.DBClient(), "anna@example.com", 2)
	_, err := dep.DavAccountClient().Create(ctx, &inventory.CreateDavAccountParams{
		UserID: u.ID, Name: "laptop", URI: "cloudreve://my", Password: "secret", Options: &boolset.BooleanSet{}})
	require.NoError(t, err)

	for _, test := range []struct {
		scopes   []string
		password string
	}{
		{nil, "secret"},
		{[]string{types.ScopeDavAccountWrite}, "secret"},
		{[]string{types.ScopeDavAccountRead}, ""},
	} {
		c, _ := deptest.Request(dep, u, "GET", "/")
		if test.scopes != nil {
			util.WithValue(c, auth.ScopeContextKey{}, test.scopes)
		}
		res, err := (&ListDavAccountsService{PageSize: 10}).List(c)
		require.NoError(t, err)
		require.Len(t, res.Accounts, 1)
		require.Equal(t, "laptop", res.Accounts[0].Name)
		require.Equal(t, test.password, res.Accounts[0].Password, "%v", test.scopes)
	}
}
