package user

import (
	"testing"

	"github.com/cloudreve/Cloudreve/v4/application/dependency/deptest"
	"github.com/cloudreve/Cloudreve/v4/ent/user"
	"github.com/stretchr/testify/require"
)

// Fylvo: whoever is signed in sees the name of a blocked account, not its mail address.
func TestMailOfABlockedAccountIsNotShown(t *testing.T) {
	ctx, dep := deptest.New(t)
	deptest.SetSetting(t, dep, "expose_user_email", "1")
	u := deptest.NewUser(t, dep.DBClient(), "sam@example.com", 2)
	require.Equal(t, "sam@example.com", BuildUserRedacted(ctx, u, RedactLevelUser, dep.HashIDEncoder()).Email)

	for _, status := range []user.Status{user.StatusManualBanned, user.StatusSysBanned, user.StatusInactive} {
		u.Status = status
		shown := BuildUserRedacted(ctx, u, RedactLevelUser, dep.HashIDEncoder())
		require.Empty(t, shown.Email, status)
		require.Equal(t, "sam", shown.Nickname)
	}
}
