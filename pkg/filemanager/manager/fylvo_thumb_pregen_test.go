package manager

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cloudreve/Cloudreve/v4/application/dependency"
	"github.com/cloudreve/Cloudreve/v4/application/dependency/deptest"
	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs/dbfs"
	"github.com/stretchr/testify/require"
)

// pregenEnv is a thumbnail maker whose clock the test turns. Every look for files goes through look,
// or to the database without one.
type pregenEnv struct {
	*staleEnv
	p     *thumbPregen
	now   time.Time
	full  int // passes over all files
	newer int // looks only at files newer than those seen
	look  func() ([]*ent.File, error)
}

type pregenDep struct {
	dependency.Dep
	files pregenFiles
}

func (d pregenDep) FileClient() inventory.FileClient { return d.files }

type pregenFiles struct {
	inventory.FileClient
	e *pregenEnv
}

func (f pregenFiles) ThumbCandidates(ctx context.Context, after, before, limit int, disabledKey string) ([]*ent.File, error) {
	if after == 0 {
		f.e.full++
	} else {
		f.e.newer++
	}
	if f.e.look == nil {
		return f.FileClient.ThumbCandidates(ctx, after, before, limit, disabledKey)
	}
	return f.e.look()
}

func newPregenEnv(t *testing.T) *pregenEnv {
	e := &pregenEnv{staleEnv: newStaleEnv(t), now: time.Now()}
	e.look = func() ([]*ent.File, error) { return nil, nil }
	dep := pregenDep{Dep: e.dep, files: pregenFiles{FileClient: e.dep.FileClient(), e: e}}
	e.p = &thumbPregen{dep: dep, l: e.dep.Logger(), skip: map[[2]int]struct{}{}, top: -1}
	dbfs.ThumbsMissing.Store(false)
	require.True(t, e.hour(), "the first pass after a start")
	return e
}

// hour lets an hour go by and tells if all files were looked at.
func (e *pregenEnv) hour() bool {
	before := e.full
	e.now = e.now.Add(time.Hour)
	e.p.step(e.ctx, e.now)
	return e.full > before
}

func TestThumbPassWithoutChangesRunsOnceADay(t *testing.T) {
	e := newPregenEnv(t)
	for day := 0; day < 2; day++ {
		for hour := 1; hour < 24; hour++ {
			require.False(t, e.hour(), "hour %d", hour)
		}
		require.True(t, e.hour())
	}

	// A wake-up looks at the newer files at once and does not bring the pass forward.
	dbfs.ThumbsMissing.Store(true)
	e.newer = 0
	e.p.step(e.ctx, e.now.Add(time.Minute))
	require.Equal(t, 1, e.newer)
	require.Equal(t, 3, e.full)
	require.True(t, e.hour())
	require.False(t, e.hour())
}

// The newest file without a thumbnail can be far below the newest file.
func TestQuietHoursDoNotAskTheDatabase(t *testing.T) {
	e := newPregenEnv(t)
	thumbnail := types.EntityTypeThumbnail
	for _, name := range []string{"a.jpg", "b.jpg", "c.jpg"} {
		photo := e.uri("cloudreve://my/Shared/" + name)
		e.finish(e.beginFor(e.owner, photo, 1, nil, time.Hour))
		e.finish(e.beginFor(e.owner, photo, 1, &thumbnail, time.Hour))
	}
	e.look, e.p.top = nil, -1
	require.True(t, e.hour())
	require.Equal(t, e.file("/doc.txt").ID(), e.p.top)

	e.full, e.newer = 0, 0
	for range 23 {
		e.hour()
	}
	require.Zero(t, e.full+e.newer)

	e.p.step(e.ctx, e.now.Add(time.Minute))
	require.Equal(t, 1, e.newer, "a wake-up looks")
}

func TestAnUploadWakesTheThumbnailMaker(t *testing.T) {
	e := newStaleEnv(t)
	id := newUploadID()
	_, err := e.named(e.owner, e.uri("cloudreve://my/Shared/new.jpg"), id, nil)
	require.NoError(t, err)
	session, _ := e.session(id)
	select {
	case <-thumbPregenWake:
	default:
	}
	_, err = NewFileManager(e.dep, e.reload(e.owner)).CompleteUpload(e.ctxOf(e.owner), &session)
	require.NoError(t, err)
	select {
	case <-thumbPregenWake:
	default:
		t.Fatal("no wake-up")
	}
}

func TestThumbPassThatStopsRunsAgain(t *testing.T) {
	e := newPregenEnv(t)
	dbfs.ThumbsMissing.Store(true)
	e.look = func() ([]*ent.File, error) { return nil, errors.New("no database") }
	require.True(t, e.hour())
	require.True(t, e.hour())
	e.look = func() ([]*ent.File, error) { return nil, nil }
	require.True(t, e.hour())
	require.False(t, e.hour())

	// A change while a pass runs.
	dbfs.ThumbsMissing.Store(true)
	e.look = func() ([]*ent.File, error) {
		dbfs.ThumbsMissing.Store(true)
		return nil, nil
	}
	require.True(t, e.hour())
	e.look = func() ([]*ent.File, error) { return nil, nil }
	require.True(t, e.hour())
	require.False(t, e.hour())
}

func TestThumbPassWaitsWhileSwitchedOff(t *testing.T) {
	e := newPregenEnv(t)
	set := func(value string) { deptest.SetSetting(t, e.dep, "thumb_pregen_enabled", value) }
	set("0")
	dbfs.ThumbsMissing.Store(true)
	require.False(t, e.hour())
	set("1")
	require.True(t, e.hour())
}

func TestThumbPassAfterAChange(t *testing.T) {
	e := newPregenEnv(t)
	version, thumbnail := types.EntityTypeVersion, types.EntityTypeThumbnail
	doc := e.uri("cloudreve://my/Shared/doc.txt")
	owner := func() *manager { return NewFileManager(e.dep, e.reload(e.owner)).(*manager) }
	require.NoError(t, e.client.User.UpdateOne(e.owner).SetSettings(&types.UserSetting{VersionRetention: true}).Exec(e.ctx))
	first := e.file("/doc.txt").PrimaryEntityID()
	e.finish(e.beginFor(e.owner, e.uri("cloudreve://my/Shared/Trip/a.jpg"), 1, nil, time.Hour))
	require.True(t, e.hour())

	for _, c := range []struct {
		name string
		pass bool
		do   func()
	}{
		{"new file", true, func() { e.finish(e.beginFor(e.owner, e.uri("cloudreve://my/Shared/new.jpg"), 1, nil, time.Hour)) }},
		{"new version", true, func() { e.finish(e.beginFor(e.owner, doc, 20, &version, time.Hour)) }},
		{"thumbnail stored", false, func() { e.finish(e.beginFor(e.owner, doc, 1, &thumbnail, time.Hour)) }},
		{"older version", true, func() { require.NoError(t, owner().SetCurrentVersion(e.ctx, doc, first)) }},
		{"import without media info", true, func() {
			require.NoError(t, owner().ImportPhysical(e.ctx, e.uri("cloudreve://my/Shared"), 1,
				fs.PhysicalObject{Name: "in.jpg", RelativePath: "in.jpg", Source: "in.jpg", Size: 1, LastModify: time.Now()}, false))
		}},
		{"copy of a folder for another owner", true, func() {
			require.NoError(t, NewFileManager(e.dep, e.reload(e.member)).MoveOrCopy(e.ctx, []*fs.URI{e.sharedAt("/Trip")}, e.uri("cloudreve://my"), true))
		}},
		{"thumbnails off for a file", false, func() {
			require.NoError(t, owner().PatchMedata(e.ctx, []*fs.URI{doc}, fs.MetadataPatch{Key: dbfs.ThumbDisabledKey}))
		}},
		{"thumbnails reset", true, func() {
			require.NoError(t, owner().PatchMedata(e.ctx, []*fs.URI{doc}, fs.MetadataPatch{Key: dbfs.ThumbDisabledKey, Remove: true}))
		}},
		{"same kind of name", false, func() {
			_, err := owner().Rename(e.ctx, e.uri("cloudreve://my/Shared/new.jpg"), "newer.JPG")
			require.NoError(t, err)
		}},
		{"picture name", true, func() {
			_, err := owner().Rename(e.ctx, doc, "doc.png")
			require.NoError(t, err)
		}},
		{"trash", false, func() { require.NoError(t, owner().Delete(e.ctx, []*fs.URI{e.uri("cloudreve://my/Shared/doc.png")})) }},
	} {
		c.do()
		require.Equal(t, c.pass, e.hour(), c.name)
		require.False(t, e.hour(), c.name)
	}
}
