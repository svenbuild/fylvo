package user

import (
	"errors"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/application/dependency/deptest"
	"github.com/cloudreve/Cloudreve/v4/pkg/auth"
	"github.com/cloudreve/Cloudreve/v4/pkg/serializer"
	"github.com/cloudreve/Cloudreve/v4/pkg/util"
	"github.com/stretchr/testify/require"
)

// Fylvo: an app must not add a passkey, it could sign in with it and have all rights.
func TestAppCannotAddAPasskey(t *testing.T) {
	_, dep := deptest.New(t)
	u := deptest.NewUser(t, dep.DBClient(), "anna@example.com", 2)
	for _, app := range []bool{false, true} {
		c, _ := deptest.Request(dep, u, "PUT", "/")
		if app {
			util.WithValue(c, auth.ScopeContextKey{}, []string{"UserSecurityInfo.Write"})
		}
		_, start := PreparePasskeyRegister(c)
		_, finish := (&FinishPasskeyRegisterService{}).FinishPasskeyRegister(c)
		for _, err := range []error{start, finish} {
			var refused serializer.AppError
			require.Equal(t, app, errors.As(err, &refused) && refused.Code == serializer.CodeInsufficientScope, "%v", err)
		}
	}
}
