package user

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/application/dependency"
	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/enttest"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/cache"
	"github.com/cloudreve/Cloudreve/v4/pkg/hashid"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/stretchr/testify/require"
)

type mailOfALostRequest struct {
	leave func()
	err   error
	sent  bool
}

func (m *mailOfALostRequest) Close() {}
func (m *mailOfALostRequest) Send(ctx context.Context, _, _, _ string) error {
	m.leave()
	m.sent, m.err = true, ctx.Err()
	return nil
}

func TestActivationMailWithoutTheBrowser(t *testing.T) {
	logger := logging.NewConsoleLogger(logging.LevelError)
	kv := cache.NewMemoStore("", logger)
	client := enttest.Open(t, "sqlite3", filepath.Join(t.TempDir(), "fylvo.db"))
	t.Cleanup(func() { _ = client.Close() })
	client, err := inventory.InitializeDBClient(logger, client, kv, "4.19.1")
	require.NoError(t, err)
	encoder, err := hashid.New("test")
	require.NoError(t, err)

	ctx, leave := context.WithCancel(context.Background())
	mail := &mailOfALostRequest{leave: leave}
	dep := dependency.NewDependency(dependency.WithLogger(logger), dependency.WithKV(kv), dependency.WithDbClient(client),
		dependency.WithHashIDEncoder(encoder), dependency.WithEmailClient(mail), dependency.WithConfigPath(filepath.Join(t.TempDir(), "conf.ini")))
	require.NoError(t, sendActivationEmail(ctx, dep, &ent.User{ID: 1, Email: "a@fylvo.test", Settings: &types.UserSetting{}}))
	require.True(t, mail.sent)
	require.NoError(t, mail.err, "a full queue is waited for, also when the browser went away")
}
