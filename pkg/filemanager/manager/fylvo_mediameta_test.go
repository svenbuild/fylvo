package manager

import (
	"context"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/application/dependency"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs/dbfs"
	"github.com/cloudreve/Cloudreve/v4/pkg/mediameta"
	"github.com/stretchr/testify/require"
)

type depWithExtractor struct {
	dependency.Dep
	extractor mediameta.Extractor
}

func (d depWithExtractor) MediaMetaExtractor(context.Context) mediameta.Extractor { return d.extractor }

// deletingExtractor deletes the version just before it is read, as a person can.
type deletingExtractor struct {
	mediameta.Extractor
	delete func()
}

func (d deletingExtractor) Exts() []string {
	d.delete()
	return []string{"txt"}
}

func TestMediaMetaOfAVersionDeletedMeanwhile(t *testing.T) {
	e := newStaleEnv(t)
	target := e.uri("cloudreve://my/Shared/doc.txt")
	file, err := e.fs(e.owner).Get(e.ctx, target, dbfs.WithFileEntities())
	require.NoError(t, err)
	id := file.PrimaryEntity().ID()
	owner := e.reload(e.owner)
	ctx := context.WithValue(e.ctx, inventory.UserCtx{}, owner)
	dep := depWithExtractor{e.dep, deletingExtractor{delete: func() {
		e.client.File.UpdateOneID(file.ID()).ClearPrimaryEntity().ExecX(e.ctx)
		e.client.Entity.DeleteOneID(id).ExecX(e.ctx)
	}}}

	m := NewFileManager(dep, owner).(*manager)
	require.NotPanics(t, func() { err = m.ExtractAndSaveMediaMeta(ctx, target, id) })
	require.Error(t, err)
}
