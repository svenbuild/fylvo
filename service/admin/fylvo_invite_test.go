package admin

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/cloudreve/Cloudreve/v4/application/dependency"
	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/enttest"
	"github.com/cloudreve/Cloudreve/v4/ent/user"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/pkg/cache"
	"github.com/cloudreve/Cloudreve/v4/pkg/hashid"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/cloudreve/Cloudreve/v4/pkg/serializer"
	"github.com/cloudreve/Cloudreve/v4/pkg/util"
	usersvc "github.com/cloudreve/Cloudreve/v4/service/user"
	"github.com/gin-gonic/gin"
	"github.com/pquerna/otp/totp"
	"github.com/stretchr/testify/require"
)

// Fylvo: invitations, and being signed in after registering or setting a password.

type inviteEnv struct {
	t      *testing.T
	dep    dependency.Dep
	kv     cache.Driver
	client *ent.Client
}

func newInviteEnv(t *testing.T) *inviteEnv {
	logger := logging.NewConsoleLogger(logging.LevelError)
	kv := cache.NewMemoStore("", logger)
	client := enttest.Open(t, "sqlite3", filepath.Join(t.TempDir(), "fylvo.db"))
	t.Cleanup(func() { _ = client.Close() })
	client, err := inventory.InitializeDBClient(logger, client, kv, "4.19.1")
	require.NoError(t, err)
	hasher, err := hashid.New("fylvo-test")
	require.NoError(t, err)
	return &inviteEnv{t: t, kv: kv, client: client, dep: dependency.NewDependency(
		dependency.WithLogger(logger),
		dependency.WithConfigPath(filepath.Join(t.TempDir(), "conf.ini")),
		dependency.WithDbClient(client),
		dependency.WithKV(kv),
		dependency.WithHashIDEncoder(hasher),
	)}
}

func (e *inviteEnv) request() *gin.Context {
	c, engine := gin.CreateTestContext(httptest.NewRecorder())
	engine.ContextWithFallback = true
	c.Request = httptest.NewRequest("POST", "/", nil)
	util.WithValue(c, dependency.DepCtx{}, e.dep)
	util.WithValue(c, logging.LoggerCtx{}, e.dep.Logger())
	return c
}

func (e *inviteEnv) register(email string) serializer.Response {
	return (&usersvc.UserRegisterService{UserName: email, Password: "registriert"}).Register(e.request())
}

func (e *inviteEnv) invite(email string) *InviteResponse {
	res, err := (&InviteService{Email: email}).Invite(e.request())
	require.NoError(e.t, err)
	return res
}

// reset opens the link, as the reset page does.
func (e *inviteEnv) reset(link, password string) (map[string]any, error) {
	parsed, err := url.Parse(link)
	require.NoError(e.t, err)
	require.Equal(e.t, "/session/reset", parsed.Path)
	uid, err := e.dep.HashIDEncoder().Decode(parsed.Query().Get("id"), hashid.UserID)
	require.NoError(e.t, err)
	c := e.request()
	util.WithValue(c, hashid.ObjectIDCtx{}, uid)
	res, err := (&usersvc.UserResetService{Secret: parsed.Query().Get("secret"), Password: password}).Reset(c)
	if err != nil {
		return nil, err
	}
	return answer(e.t, res), nil
}

// answer is what a client reads.
func answer(t *testing.T, data any) map[string]any {
	raw, err := json.Marshal(data)
	require.NoError(t, err)
	var res map[string]any
	require.NoError(t, json.Unmarshal(raw, &res))
	return res
}

func (e *inviteEnv) user(email string) *ent.User {
	u, err := e.dep.UserClient().GetByEmail(context.WithValue(context.Background(), inventory.LoadUserGroup{}, true), email)
	require.NoError(e.t, err)
	return u
}

func requireCode(t *testing.T, err error, code int) {
	t.Helper()
	var appErr serializer.AppError
	require.ErrorAs(t, err, &appErr)
	require.Equal(t, code, appErr.ErrCode())
}

func TestInvite(t *testing.T) {
	e := newInviteEnv(t)
	e.register("admin@fylvo.test")

	invited := e.invite("Oma@fylvo.test")
	require.True(t, invited.Created)
	require.WithinDuration(t, time.Now().Add(7*24*time.Hour), invited.Expires, 5*time.Second)
	u := e.user("oma@fylvo.test")
	require.Equal(t, user.StatusActive, u.Status)
	require.Equal(t, 2, u.GroupUsers)

	_, err := e.reset(invited.URL+"x", "neues-passwort")
	requireCode(t, err, serializer.CodeTempLinkExpired)

	res, err := e.reset(invited.URL, "neues-passwort")
	require.NoError(t, err)
	require.Equal(t, "oma@fylvo.test", res["email"], "what clients from before read")
	require.NotEmpty(t, res["token"].(map[string]any)["refresh_token"])
	require.Equal(t, "oma@fylvo.test", res["user"].(map[string]any)["email"])
	require.NotNil(t, res["user"].(map[string]any)["group"])
	require.NotContains(t, res, "two_fa_session")
	require.NoError(t, inventory.CheckPassword(e.user("oma@fylvo.test"), "neues-passwort"))

	// Once only.
	_, err = e.reset(invited.URL, "noch-eines")
	requireCode(t, err, serializer.CodeTempLinkExpired)

	// A second link for the same account, for a forgotten password. It ends every older session.
	again := e.invite("oma@fylvo.test")
	require.False(t, again.Created)
	_, err = e.reset(again.URL, "drittes-passwort")
	require.NoError(t, err)
	old := res["token"].(map[string]any)["refresh_token"].(string)
	_, err = e.dep.TokenAuth().Refresh(e.request(), old)
	require.Error(t, err)
}

func TestInviteIsBoundToAccountPasswordAndTime(t *testing.T) {
	e := newInviteEnv(t)
	e.register("admin@fylvo.test")
	link := e.invite("a@fylvo.test").URL
	other := e.user("admin@fylvo.test")

	// Not for another account.
	parsed, err := url.Parse(link)
	require.NoError(t, err)
	q := parsed.Query()
	q.Set("id", hashid.EncodeUserID(e.dep.HashIDEncoder(), other.ID))
	parsed.RawQuery = q.Encode()
	_, err = e.reset(parsed.String(), "neues-passwort")
	requireCode(t, err, serializer.CodeTempLinkExpired)

	// Not after the password changed otherwise.
	u := e.user("a@fylvo.test")
	_, err = e.dep.UserClient().UpdatePassword(context.Background(), u, "anders-gesetzt")
	require.NoError(t, err)
	_, err = e.reset(link, "neues-passwort")
	requireCode(t, err, serializer.CodeTempLinkExpired)

	// Not for a blocked account, and none is made for it.
	link = e.invite("a@fylvo.test").URL
	_, err = e.dep.UserClient().SetStatus(context.Background(), e.user("a@fylvo.test"), user.StatusManualBanned)
	require.NoError(t, err)
	_, err = e.reset(link, "neues-passwort")
	requireCode(t, err, serializer.CodeTempLinkExpired)
	_, err = (&InviteService{Email: "a@fylvo.test"}).Invite(e.request())
	requireCode(t, err, serializer.CodeUserBaned)

	// Not after its time, which is part of what is signed.
	link = e.invite("admin@fylvo.test").URL
	parsed, err = url.Parse(link)
	require.NoError(t, err)
	q = parsed.Query()
	q.Set("secret", q.Get("secret")+"0")
	parsed.RawQuery = q.Encode()
	_, err = e.reset(parsed.String(), "neues-passwort")
	requireCode(t, err, serializer.CodeTempLinkExpired)
}

func TestInviteGroups(t *testing.T) {
	e := newInviteEnv(t)
	for _, group := range []int{inventory.AnonymousGroupID, 99} {
		_, err := (&InviteService{Email: "a@fylvo.test", GroupID: group}).Invite(e.request())
		requireCode(t, err, serializer.CodeGroupNotFound)
	}
	_, err := (&InviteService{Email: "first@fylvo.test", GroupID: 2}).Invite(e.request())
	require.NoError(t, err)
	_, err = (&InviteService{Email: "b@fylvo.test", GroupID: 1}).Invite(e.request())
	require.NoError(t, err)
	require.Equal(t, 1, e.user("b@fylvo.test").GroupUsers)
}

func TestInviteOfAnAccountThatWasNeverActivated(t *testing.T) {
	e := newInviteEnv(t)
	e.register("admin@fylvo.test")
	e.register("a@fylvo.test")
	_, err := e.dep.UserClient().SetStatus(context.Background(), e.user("a@fylvo.test"), user.StatusInactive)
	require.NoError(t, err)

	invited := e.invite("a@fylvo.test")
	u := e.user("a@fylvo.test")
	require.Equal(t, user.StatusActive, u.Status)
	require.Error(t, inventory.CheckPassword(u, "registriert"), "the password of whoever signed up does not work")
	_, err = e.reset(invited.URL, "neues-passwort")
	require.NoError(t, err)
}

// changedMeanwhile sets another password right after one was stored.
type changedMeanwhile struct {
	inventory.UserClient
	registering bool
}

func (c *changedMeanwhile) SetOwnPassword(ctx context.Context, u *ent.User, password string) (string, error) {
	stored, err := c.UserClient.SetOwnPassword(ctx, u, password)
	if err == nil {
		current, _ := c.UserClient.GetByID(ctx, u.ID)
		_, err = c.UserClient.UpdatePassword(ctx, current, "danach-gesetzt")
	}
	return stored, err
}

func (c *changedMeanwhile) GetActiveByID(ctx context.Context, id int) (*ent.User, error) {
	if c.registering {
		current, err := c.UserClient.GetByID(ctx, id)
		if err != nil {
			return nil, err
		}
		if _, err := c.UserClient.UpdatePassword(ctx, current, "danach-gesetzt"); err != nil {
			return nil, err
		}
	}
	return c.UserClient.GetActiveByID(ctx, id)
}

// A session belongs to the password it was made with, not to one set right afterwards.
func TestSignInEndsWithAPasswordSetMeanwhile(t *testing.T) {
	e := newInviteEnv(t)
	e.register("admin@fylvo.test")
	link := e.invite("admin@fylvo.test").URL
	users := e.dep.UserClient()
	client := &changedMeanwhile{UserClient: users}
	e.dep = dependency.NewDependency(dependency.WithLogger(e.dep.Logger()), dependency.WithConfigPath(filepath.Join(t.TempDir(), "conf.ini")),
		dependency.WithDbClient(e.client), dependency.WithKV(e.kv), dependency.WithHashIDEncoder(e.dep.HashIDEncoder()),
		dependency.WithUserClient(client), dependency.WithTokenAuth(e.dep.TokenAuth()), dependency.WithGeneralAuth(e.dep.GeneralAuth()))

	res, err := e.reset(link, "neues-passwort")
	require.NoError(t, err)
	require.NoError(t, inventory.CheckPassword(e.user("admin@fylvo.test"), "danach-gesetzt"))
	_, err = e.dep.TokenAuth().Refresh(e.request(), res["token"].(map[string]any)["refresh_token"].(string))
	require.Error(t, err)

	// With 2FA the code does not finish it either.
	key, err := totp.Generate(totp.GenerateOpts{Issuer: "Fylvo", AccountName: "admin"})
	require.NoError(t, err)
	_, err = users.UpdateTwoFASecret(context.Background(), e.user("admin@fylvo.test"), key.Secret())
	require.NoError(t, err)
	res, err = e.reset(e.invite("admin@fylvo.test").URL, "neues-passwort")
	require.NoError(t, err)
	code, err := totp.GenerateCode(key.Secret(), time.Now())
	require.NoError(t, err)
	_, err = (&usersvc.OtpValidationService{SessionID: res["two_fa_session"].(string), OTP: code}).Verify2FA(e.request())
	requireCode(t, err, serializer.CodeNotFound)

	client.registering = true
	data := answer(t, e.register("b@fylvo.test").Data)
	client.registering = false
	_, err = e.dep.TokenAuth().Refresh(e.request(), data["token"].(map[string]any)["refresh_token"].(string))
	require.Error(t, err)
}

func TestResetStillAsksForTheSecondFactor(t *testing.T) {
	e := newInviteEnv(t)
	e.register("admin@fylvo.test")
	key, err := totp.Generate(totp.GenerateOpts{Issuer: "Fylvo", AccountName: "admin"})
	require.NoError(t, err)
	_, err = e.dep.UserClient().UpdateTwoFASecret(context.Background(), e.user("admin@fylvo.test"), key.Secret())
	require.NoError(t, err)

	res, err := e.reset(e.invite("admin@fylvo.test").URL, "neues-passwort")
	require.NoError(t, err)
	require.NotContains(t, res, "token")
	require.NotContains(t, res, "user")
	session := res["two_fa_session"].(string)

	_, err = (&usersvc.OtpValidationService{SessionID: session, OTP: "000000x"}).Verify2FA(e.request())
	require.Error(t, err)
	code, err := totp.GenerateCode(key.Secret(), time.Now())
	require.NoError(t, err)
	u, err := (&usersvc.OtpValidationService{SessionID: session, OTP: code}).Verify2FA(e.request())
	require.NoError(t, err)
	require.Equal(t, "admin@fylvo.test", u.Email)
}

func TestRegisterSignsIn(t *testing.T) {
	e := newInviteEnv(t)
	res := e.register("admin@fylvo.test")
	require.Zero(t, res.Code)
	data := answer(t, res.Data)
	require.Equal(t, "admin@fylvo.test", data["email"])
	token := data["token"].(map[string]any)["refresh_token"].(string)
	_, err := e.dep.TokenAuth().Refresh(e.request(), token)
	require.NoError(t, err)
	// The first account is the admin, in the answer too.
	require.Equal(t, hashid.EncodeGroupID(e.dep.HashIDEncoder(), 1), data["user"].(map[string]any)["group"].(map[string]any)["id"])

	// With mail activation nobody is signed in.
	require.NoError(t, e.dep.SettingClient().Set(context.Background(), map[string]string{"email_active": "1"}))
	_ = e.kv.Delete("setting_", "email_active")
	res = e.register("b@fylvo.test")
	require.NotZero(t, res.Code)
	require.Nil(t, res.Data)
}
