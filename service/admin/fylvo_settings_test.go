package admin

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/application/dependency/deptest"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs/dbfs"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/cloudreve/Cloudreve/v4/pkg/util"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// A save with several settings checks each of them, not just one picked by chance.
func TestEverySettingOfASaveIsChecked(t *testing.T) {
	e := newInviteEnv(t)
	for range 30 {
		_, err := (&SetSettingService{Settings: map[string]string{
			"siteURL":      "https://fylvo.test",
			"mime_mapping": "{broken",
		}}).SetSetting(e.request())
		require.Error(t, err)
	}
}

// The reload steps of a save, for the same reason. Settings that share a step run it once.
func TestEveryReloadStepOfASaveRuns(t *testing.T) {
	steps := reloadSteps(map[string]string{
		"smtpHost": "", "smtpPort": "", "mime_mapping": "", "fts_tika_exts": "", "siteName": "",
	})
	require.Len(t, steps, 3)

	// The search engine starts once, not once per setting that touches it.
	steps = reloadSteps(map[string]string{"fts_index_type": "", "fts_meilisearch_endpoint": "", "fts_tika_exts": ""})
	require.Len(t, steps, 1)
}

// A generator that was switched on can make thumbnails of files that had none.
func TestSavedSettingsHaveMissingThumbnailsLookedFor(t *testing.T) {
	e := newInviteEnv(t)
	dbfs.ThumbsMissing.Store(false)
	_, err := (&SetSettingService{Settings: map[string]string{"thumb_ffmpeg_enabled": "1"}}).SetSetting(e.request())
	require.NoError(t, err)
	require.True(t, dbfs.ThumbsMissing.Load())
}

// The admin area changes files without the events of the file system.
func TestFilesEditedByAnAdminHaveMissingThumbnailsLookedFor(t *testing.T) {
	e := newInviteEnv(t)
	u := deptest.NewUser(t, e.client, "admin@fylvo.test", 1)
	request := func() *gin.Context {
		c, _ := deptest.Request(e.dep, u, "POST", "/")
		util.WithValue(c, logging.LoggerCtx{}, e.dep.Logger())
		return c
	}
	ctx := context.Background()
	photo := e.client.File.Create().SetType(int(types.FileTypeFile)).SetName("a.jpg").SetOwner(u).SetStoragePolicyFiles(1).SaveX(ctx)
	e.client.Metadata.Create().SetFileID(photo.ID).SetName(dbfs.ThumbDisabledKey).SetValue("").SaveX(ctx)
	thumbnail := e.client.Entity.Create().SetType(int(types.EntityTypeThumbnail)).SetSource(filepath.Join(t.TempDir(), "a")).
		SetSize(1).SetStoragePolicyID(1).AddFile(photo).SaveX(ctx)

	dbfs.ThumbsMissing.Store(false)
	_, err := (&UpsertFileService{File: photo}).Update(request())
	require.NoError(t, err)
	require.Zero(t, e.client.Metadata.Query().CountX(ctx))
	require.True(t, dbfs.ThumbsMissing.Load())

	dbfs.ThumbsMissing.Store(false)
	require.NoError(t, (&BatchEntityService{IDs: []int{thumbnail.ID}, Force: true}).Delete(request()))
	require.Zero(t, e.client.Entity.Query().CountX(ctx))
	require.True(t, dbfs.ThumbsMissing.Load())
}
