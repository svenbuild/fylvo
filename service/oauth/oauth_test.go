package oauth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/application/dependency"
	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/pkg/auth"
	"github.com/cloudreve/Cloudreve/v4/pkg/cache"
	"github.com/cloudreve/Cloudreve/v4/pkg/util"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type oauthTestClient struct {
	inventory.OAuthClientClient
	app           *ent.OAuthClient
	grants, reads int
}

func (c *oauthTestClient) GetByGUIDWithGrants(context.Context, string, int) (*ent.OAuthClient, error) {
	if c.app == nil {
		return nil, errors.New("unknown client")
	}
	return c.app, nil
}
func (c *oauthTestClient) UpsertGrant(context.Context, int, int, []string) error {
	c.grants++
	return nil
}
func (c *oauthTestClient) GetByGUID(context.Context, string) (*ent.OAuthClient, error) {
	c.reads++
	return nil, errors.New("stop after grant verification")
}

type oauthTestCache struct {
	cache.Driver
	code   *AuthorizationCode
	writes int
}

func (c *oauthTestCache) Get(string) (any, bool)         { return c.code, c.code != nil }
func (c *oauthTestCache) Set(string, any, int) error     { c.writes++; return nil }
func (c *oauthTestCache) Delete(string, ...string) error { return nil }

type oauthTestDep struct {
	dependency.Dep
	client *oauthTestClient
	kv     *oauthTestCache
}

func (d oauthTestDep) OAuthClientClient() inventory.OAuthClientClient { return d.client }
func (d oauthTestDep) KV() cache.Driver                               { return d.kv }
func (d oauthTestDep) UserClient() inventory.UserClient               { return nil }
func (d oauthTestDep) TokenAuth() auth.TokenAuth                      { return nil }

func oauthTestContext(client *oauthTestClient, kv *oauthTestCache) *gin.Context {
	gin.SetMode(gin.TestMode)
	c, engine := gin.CreateTestContext(httptest.NewRecorder())
	engine.ContextWithFallback = true
	ctx := context.WithValue(context.Background(), dependency.DepCtx{}, oauthTestDep{client: client, kv: kv})
	ctx = context.WithValue(ctx, inventory.UserCtx{}, &ent.User{ID: 1})
	c.Request = httptest.NewRequest("POST", "/", nil).WithContext(ctx)
	return c
}

func TestConsentDenialValidatesRedirectWithoutIssuingGrant(t *testing.T) {
	client := &oauthTestClient{app: &ent.OAuthClient{RedirectUris: []string{"http://127.0.0.1/callback"}}}
	kv := &oauthTestCache{}
	c := oauthTestContext(client, kv)
	s := GrantService{ClientID: "client", RedirectURI: "http://127.0.0.1:49152/callback", State: "state", Deny: true}
	response, err := s.Get(c)
	require.NoError(t, err)
	require.Equal(t, "access_denied", response.Error)
	require.Equal(t, "state", response.State)
	require.Empty(t, response.Code)
	require.Zero(t, client.grants)
	require.Zero(t, kv.writes)

	s.RedirectURI = "http://evil.example/callback"
	response, err = s.Get(c)
	require.ErrorContains(t, err, "Invalid redirect URI")
	require.Nil(t, response)
	client.app = nil
	s.RedirectURI = "http://127.0.0.1:49152/callback"
	response, err = s.Get(c)
	require.ErrorContains(t, err, "App not found")
	require.Nil(t, response)
	require.Zero(t, client.grants)
	require.Zero(t, kv.writes)
}

func TestTokenExchangeBindsProvidedRedirectAndRejectsPKCEDowngrade(t *testing.T) {
	uri := "http://127.0.0.1:49152/callback"
	other := "http://127.0.0.1:49153/callback"
	empty := ""
	verifier := "verifier"
	hash := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(hash[:])
	emptyHash := sha256.Sum256(nil)
	emptyChallenge := base64.RawURLEncoding.EncodeToString(emptyHash[:])
	for _, test := range []struct {
		name                string
		redirect            *string
		challenge, verifier string
		valid               bool
	}{
		{"legacy omission", nil, "", "", true},
		{"exact redirect", &uri, challenge, verifier, true},
		{"other port", &other, challenge, verifier, false},
		{"empty provided redirect", &empty, "", "", false},
		{"PKCE downgrade", &uri, "", verifier, false},
		{"missing verifier", &uri, challenge, "", false},
		{"missing verifier for the challenge of an empty string", &uri, emptyChallenge, "", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := &oauthTestClient{}
			kv := &oauthTestCache{code: &AuthorizationCode{ClientID: "client", RedirectURI: uri, CodeChallenge: test.challenge}}
			s := ExchangeTokenService{ClientID: "client", RedirectURI: test.redirect, CodeVerifier: test.verifier}
			_, err := s.Exchange(oauthTestContext(client, kv))
			require.Error(t, err)
			if test.valid {
				require.Equal(t, 1, client.reads, "valid grant reaches client credential validation")
			} else {
				require.Zero(t, client.reads, "invalid grant must fail before client credential validation")
			}
		})
	}
}

func TestConsentRequestCannotSetInternalDenial(t *testing.T) {
	var service GrantService
	require.NoError(t, json.Unmarshal([]byte(`{"deny":true}`), &service))
	require.False(t, service.Deny)
}

func TestFylvoDesktopConsentRequiresPKCE(t *testing.T) {
	redirect := inventory.OAuthClientFylvoDesktopRedirectURI
	client := &oauthTestClient{app: &ent.OAuthClient{GUID: inventory.OAuthClientFylvoDesktopGUID, RedirectUris: []string{redirect}}}
	kv := &oauthTestCache{}
	// The check uses the stored GUID, so a differently cased client ID cannot skip it.
	for _, id := range []string{inventory.OAuthClientFylvoDesktopGUID, strings.ToUpper(inventory.OAuthClientFylvoDesktopGUID)} {
		s := GrantService{ClientID: id, RedirectURI: redirect, State: "state", Scope: "openid"}
		response, err := s.Get(oauthTestContext(client, kv))
		require.ErrorContains(t, err, "PKCE code challenge required")
		require.Nil(t, response)
	}
	require.Zero(t, client.grants)
	require.Zero(t, kv.writes)
}

// An app with a few rights must not get itself more of them in the name of another app.
func TestConsentNeedsAFullSignIn(t *testing.T) {
	for _, scoped := range []bool{false, true} {
		client := &oauthTestClient{app: &ent.OAuthClient{RedirectUris: []string{"http://127.0.0.1/callback"}, Scopes: []string{"openid", "Files.Write"}}}
		kv := &oauthTestCache{}
		c := oauthTestContext(client, kv)
		if scoped {
			util.WithValue(c, auth.ScopeContextKey{}, []string{"openid", "Files.Read"})
		}
		s := GrantService{ClientID: "client", RedirectURI: "http://127.0.0.1:49152/callback", Scope: "openid Files.Write"}
		_, err := s.Get(c)
		if scoped {
			require.Error(t, err)
			require.Zero(t, client.grants+kv.writes, "nothing is given")
		} else {
			require.NoError(t, err)
			require.Equal(t, 1, client.grants)
		}
	}
}
