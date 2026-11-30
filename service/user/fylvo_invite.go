package user

import (
	"context"
	"fmt"
	"net/url"
	"time"

	"github.com/cloudreve/Cloudreve/v4/application/dependency"
	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/pkg/cluster/routes"
	"github.com/cloudreve/Cloudreve/v4/pkg/hashid"
)

// Fylvo: an invitation is a link to the password reset page that an admin hands out. Its secret is
// signed and not stored, so it survives a restart. It is bound to the password the account has
// when the link is made: setting a password with it, or any other way, uses it up.

const inviteTTL = 7 * 24 * time.Hour

func inviteBody(u *ent.User) string {
	return fmt.Sprintf("fylvo_invite:%d:%s", u.ID, inventory.PasswordFingerprint(u))
}

// validInvite reports whether secret belongs to an unused invitation of u.
func validInvite(dep dependency.Dep, u *ent.User, secret string) bool {
	return dep.GeneralAuth().Check(inviteBody(u), secret) == nil
}

// InviteURL returns a link with which the person sets the password of u and signs in.
func InviteURL(ctx context.Context, u *ent.User) (string, time.Time) {
	dep := dependency.FromContext(ctx)
	expires := time.Now().UTC().Add(inviteTTL).Truncate(time.Second)
	return resetURL(ctx, u, dep.GeneralAuth().Sign(inviteBody(u), expires.Unix())).String(), expires
}

// resetURL is the address of the reset page for u with secret.
func resetURL(ctx context.Context, u *ent.User, secret string) *url.URL {
	dep := dependency.FromContext(ctx)
	link := routes.MasterUserResetUrl(dep.SettingProvider().SiteURL(ctx))
	queries := link.Query()
	queries.Add("id", hashid.EncodeUserID(dep.HashIDEncoder(), u.ID))
	queries.Add("secret", secret)
	link.RawQuery = queries.Encode()
	return link
}
