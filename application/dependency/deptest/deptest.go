// Package deptest sets up the dependencies of a server for tests: a fresh database, a cache in memory
// and no more.
package deptest

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/application/dependency"
	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/user"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/cache"
	"github.com/cloudreve/Cloudreve/v4/pkg/connected/connectedtest"
	"github.com/cloudreve/Cloudreve/v4/pkg/hashid"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/cloudreve/Cloudreve/v4/pkg/setting"
	"github.com/cloudreve/Cloudreve/v4/pkg/util"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// New returns the dependencies of a server that was just installed, and a context with them.
func New(t *testing.T) (context.Context, dependency.Dep) {
	t.Helper()
	logger := logging.NewConsoleLogger(logging.LevelError)
	kv := cache.NewMemoStore("", logger)
	hasher, err := hashid.New("fylvo-test")
	require.NoError(t, err)
	dep := dependency.NewDependency(
		dependency.WithLogger(logger),
		dependency.WithConfigPath(filepath.Join(t.TempDir(), "conf.ini")),
		dependency.WithDbClient(connectedtest.Database(t, logger, kv)),
		dependency.WithKV(kv),
		dependency.WithHashIDEncoder(hasher),
	)
	ctx := context.WithValue(context.Background(), dependency.DepCtx{}, dep)
	return context.WithValue(ctx, logging.LoggerCtx{}, logger), dep
}

// NewUser stores an active user, who is called like the first part of the address, and returns it
// with its group.
func NewUser(t *testing.T, client *ent.Client, email string, groupID int) *ent.User {
	t.Helper()
	ctx := context.Background()
	name, _, _ := strings.Cut(email, "@")
	created, err := client.User.Create().SetEmail(email).SetNick(name).
		SetStatus(user.StatusActive).SetGroupID(groupID).SetSettings(&types.UserSetting{}).Save(ctx)
	require.NoError(t, err)
	loaded, err := inventory.NewUserClient(client).GetByID(context.WithValue(ctx, inventory.LoadUserGroup{}, true), created.ID)
	require.NoError(t, err)
	return loaded
}

// Request returns a request of u, or of nobody, and the recorder of its answer.
func Request(dep dependency.Dep, u *ent.User, method, target string) (*gin.Context, *httptest.ResponseRecorder) {
	rec := httptest.NewRecorder()
	c, engine := gin.CreateTestContext(rec)
	engine.ContextWithFallback = true
	c.Request = httptest.NewRequest(method, target, nil)
	util.WithValue(c, dependency.DepCtx{}, dep)
	if u != nil {
		util.WithValue(c, inventory.UserCtx{}, u)
	}
	return c, rec
}

// SetSetting changes a setting the way the admin area does.
func SetSetting(t *testing.T, dep dependency.Dep, name, value string) {
	t.Helper()
	require.NoError(t, dep.SettingClient().Set(context.Background(), map[string]string{name: value}))
	require.NoError(t, dep.KV().Delete(setting.KvSettingPrefix, name))
}
