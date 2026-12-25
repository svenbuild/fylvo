package manager

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cloudreve/Cloudreve/v4/application/dependency"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/credmanager"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/driver/onedrive"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/stretchr/testify/require"
)

type graphDep struct{ dependency.Dep }

func (graphDep) CredManager() credmanager.CredManager { return graphCredential{} }

type graphCredential struct{ credmanager.CredManager }

func (graphCredential) Obtain(context.Context, string) (credmanager.Credential, error) {
	return onedrive.Credential{}, nil
}

// The browser names a relayed download itself. It gets the name also with a link from the cache.
func TestCachedLinkKeepsItsFileName(t *testing.T) {
	graph := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(onedrive.FileInfo{Name: "doc.txt", DownloadURL: "https://graph.test/doc"})
	}))
	defer graph.Close()
	e := newStaleEnv(t)
	e.client.StoragePolicy.UpdateOneID(1).SetType(types.PolicyTypeOd).SetServer(graph.URL).SetSettings(&types.PolicySetting{StreamSaver: true, OdDriver: "me/drive"}).ExecX(e.ctx)
	require.NoError(t, e.kv.DeleteAll())
	owner := e.reload(e.owner)
	ctx := context.WithValue(e.ctx, inventory.UserCtx{}, owner)
	m := NewFileManager(graphDep{e.dep}, owner)
	expire := time.Now().Add(24 * time.Hour)
	for range 2 {
		urls, _, err := m.GetEntityUrls(ctx, []GetEntityUrlArgs{{URI: e.uri("cloudreve://my/Shared/doc.txt")}},
			fs.WithUrlExpire(&expire), fs.WithIsDownload(true))
		require.NoError(t, err)
		require.Equal(t, "doc.txt", urls[0].BrowserDownloadDisplayName)
	}
}
