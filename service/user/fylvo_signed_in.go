package user

import (
	"github.com/cloudreve/Cloudreve/v4/application/dependency"
	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/pkg/activity"
	"github.com/cloudreve/Cloudreve/v4/pkg/util"
	"github.com/gin-gonic/gin"
)

// SignedInUser Fylvo: the answer after registering and after a password reset. It is the account,
// as clients from before know it, together with what a sign-in answers, so that the password just
// chosen need not be typed again. An account with 2FA gets a session that waits for its code
// instead (POST /session/token/2fa).
type SignedInUser struct {
	User
	*BuiltinLoginResponse
	TwoFASession string `json:"two_fa_session,omitempty"`
}

// signIn signs in u, whose password was just set and whose group is loaded. The password is
// stored already: should this fail, the person signs in with it as before.
func signIn(c *gin.Context, u *ent.User) *SignedInUser {
	dep := dependency.FromContext(c)
	res := &SignedInUser{User: BuildUser(u, dep.HashIDEncoder())}
	if u.TwoFactorSecret != "" {
		res.TwoFASession = startTwoFA(dep, u)
		return res
	}

	util.WithValue(c, inventory.UserCtx{}, u)
	token, err := IssueToken(c)
	if err != nil {
		dep.Logger().Warning("Failed to sign in user %d after setting a password: %s", u.ID, err)
		return res
	}
	res.BuiltinLoginResponse = token
	activity.RecordAccount(c, activity.Login, u.ID, activity.MethodPassword)
	return res
}
