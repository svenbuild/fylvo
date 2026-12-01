package fylvo

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/alerts"
	"github.com/cloudreve/Cloudreve/v4/pkg/auth"
	"github.com/cloudreve/Cloudreve/v4/pkg/util"
	"github.com/stretchr/testify/require"
)

func TestInboxAlerts(t *testing.T) {
	e := newActivityEnv(t)
	t.Chdir(t.TempDir())
	util.UseWorkingDir = true
	t.Cleanup(func() { util.UseWorkingDir = false })
	since := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	require.NoError(t, os.Mkdir("data", 0700))
	require.NoError(t, os.WriteFile(filepath.Join("data", "alerts.json"),
		[]byte(`{"disk":{"since":"`+since.Format(time.RFC3339)+`","open":true},"mail":{"since":"`+since.Format(time.RFC3339)+`","open":false}}`), 0600))
	ended, cancel := context.WithCancel(e.ctx)
	cancel()
	<-alerts.Start(ended, e.dep)

	require.NoError(t, e.client.User.UpdateOneID(e.outsider.ID).SetGroupID(1).Exec(e.ctx))
	admin, err := e.client.User.Query().WithGroup().All(e.ctx)
	require.NoError(t, err)
	list := func(u *ent.User, after time.Time, known bool) []InboxItem {
		res, err := (&InboxService{Since: after.Format(time.RFC3339Nano), Alerts: known}).List(e.as(u))
		require.NoError(t, err)
		return res.Items
	}
	for _, u := range admin {
		if u.ID != e.outsider.ID {
			require.NotContains(t, kinds(list(u, since.Add(-time.Minute), true)), inboxAlert, "for admins only")
			continue
		}
		require.Equal(t, []InboxItem{{Kind: "alert", ID: "disk", At: since, Count: 1}}, list(u, since.Add(-time.Minute), true))
		c := e.as(u)
		util.WithValue(c, auth.ScopeContextKey{}, []string{types.ScopeFilesRead})
		res, err := (&InboxService{Alerts: true}).List(c)
		require.NoError(t, err)
		require.Empty(t, res.Items, "an app that may only read files")
		require.Len(t, list(u, since.Add(time.Minute), true), 1, "for as long as it lasts")
		res, err = (&InboxService{Alerts: true}).List(e.as(u))
		require.NoError(t, err)
		require.Len(t, res.Items, 1, "also in a browser that asks for the first time")
		res, err = (&InboxService{}).List(e.as(u))
		require.NoError(t, err)
		require.Empty(t, res.Items)
		require.Empty(t, list(u, since.Add(-time.Minute), false), "an app that does not know them would show a shared folder")
	}
}

func kinds(items []InboxItem) (res []string) {
	for _, item := range items {
		res = append(res, item.Kind)
	}
	return res
}
