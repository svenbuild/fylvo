package fylvo

import (
	"context"
	"time"

	"github.com/cloudreve/Cloudreve/v4/application/dependency"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/pkg/checksums"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/cloudreve/Cloudreve/v4/pkg/hashid"
	"github.com/cloudreve/Cloudreve/v4/pkg/serializer"
	"github.com/gin-gonic/gin"
	"github.com/samber/lo"
)

// Files with the same content, as the checksums know them (pkg/checksums). They are only shown.

const (
	duplicateGroups = 50
	duplicateFiles  = 10
	// duplicateStep is how many files one query asks for, duplicatePause how much longer than it took
	// is waited then.
	duplicateStep  = 2
	duplicatePause = 19
)

// duplicatesTurn lets one request work at a time.
var duplicatesTurn = make(chan struct{}, 1)

// sameContent is a variable for the tests.
var sameContent = checksums.Groups

type (
	DuplicateGroup struct {
		Size  int64       `json:"size"`
		Files []SpaceItem `json:"files"`
		// More than those.
		More bool `json:"more,omitempty"`
	}

	DuplicatesResponse struct {
		Groups []DuplicateGroup `json:"groups"`
	}
)

// ListDuplicates returns own files with the same content, outside of the trash.
func ListDuplicates(c *gin.Context) (*DuplicatesResponse, error) {
	dep, u := dependency.FromContext(c), inventory.UserFromContext(c)
	res := &DuplicatesResponse{Groups: []DuplicateGroup{}}
	if !dep.SettingProvider().ChecksumsEnabled(c) {
		return res, nil
	}
	// It ends with the server, too.
	ctx, cancel := context.WithCancel(c.Request.Context())
	defer cancel()
	defer context.AfterFunc(spaceServer, cancel)()
	select {
	case duplicatesTurn <- struct{}{}:
		defer func() { <-duplicatesTurn }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	groups, err := sameContent(ctx, u.ID, duplicateGroups, duplicateFiles)
	if err != nil {
		return nil, serializer.NewError(serializer.CodeDBError, "Failed to list checksums", err)
	}
	ids := lo.FlatMap(groups, func(g checksums.Group, _ int) []int {
		return lo.Map(g.Files, func(f checksums.File, _ int) int { return f.ID })
	})
	found := map[checksums.File]SpaceItem{}
	root := lo.Must(fs.NewUriFromString(fs.NewMyUri("")))
	for _, step := range lo.Chunk(ids, duplicateStep) {
		start := time.Now()
		files, err := dep.FileClient().SearchableFilesByID(ctx, u.ID, step)
		if err != nil {
			return nil, serializer.NewError(serializer.CodeDBError, "Failed to list files", err)
		}
		folders, err := inventory.FolderNames(ctx, dep.DBClient(), lo.Map(files, func(f inventory.SearchableFile, _ int) int { return f.ID }))
		if err != nil {
			return nil, serializer.NewError(serializer.CodeDBError, "Failed to list folders", err)
		}
		for _, f := range files {
			found[checksums.File{ID: f.ID, Version: f.Version}] = SpaceItem{ID: hashid.EncodeFileID(dep.HashIDEncoder(), f.ID), Name: f.Name,
				Path: root.Join(append(folders[f.ID], f.Name)...).String()}
		}
		select {
		case <-time.After(duplicatePause * time.Since(start)):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	for _, g := range groups {
		files := lo.FilterMap(g.Files, func(f checksums.File, _ int) (SpaceItem, bool) {
			item, ok := found[f]
			item.Size = g.Size
			return item, ok
		})
		if len(files) > 1 {
			res.Groups = append(res.Groups, DuplicateGroup{Size: g.Size, Files: files, More: g.More})
		}
	}
	return res, nil
}
