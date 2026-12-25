package fylvo

import (
	"sort"
	"strings"

	"entgo.io/ent/dialect/sql"
	"github.com/cloudreve/Cloudreve/v4/application/dependency"
	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/file"
	"github.com/cloudreve/Cloudreve/v4/ent/metadata"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/pkg/serializer"
	"github.com/gin-gonic/gin"
	"github.com/samber/lo"
)

type TagResponse struct {
	Name  string `json:"name"`
	Color string `json:"color"`
	Count int    `json:"count"`
}

// ListTags returns the tags on the user's own files outside the trash, sorted by name, with the
// number of files and the color most of them use.
func ListTags(c *gin.Context) ([]TagResponse, error) {
	dep := dependency.FromContext(c)
	u := inventory.UserFromContext(c)

	rows, err := dep.DBClient().Metadata.Query().
		Where(inventory.IsTag(), metadata.IsPublic(true), ofOwner(u.ID)).
		Select(metadata.FieldName, metadata.FieldValue, metadata.FieldFileID).
		All(c)
	if err != nil {
		return nil, serializer.NewError(serializer.CodeDBError, "Failed to list tags", err)
	}

	files, err := inventory.WithFoldersAbove(c, dep.DBClient(), lo.Map(rows, func(row *ent.Metadata, _ int) int { return row.FileID }))
	if err != nil {
		return nil, serializer.NewError(serializer.CodeDBError, "Failed to list tags", err)
	}
	type tally struct {
		count  int
		colors map[string]int
	}
	tags := make(map[string]*tally)
	for _, row := range rows {
		name := strings.TrimPrefix(row.Name, inventory.TagPrefix)
		if name == "" {
			continue
		}
		if !inLiveTree(files, row.FileID) {
			continue
		}
		t, found := tags[name]
		if !found {
			t = &tally{colors: make(map[string]int)}
			tags[name] = t
		}
		t.count++
		if row.Value != "" {
			t.colors[row.Value]++
		}
	}

	res := make([]TagResponse, 0, len(tags))
	for name, t := range tags {
		color, best := "", 0
		for c, n := range t.colors {
			if n > best || (n == best && c < color) {
				color, best = c, n
			}
		}
		res = append(res, TagResponse{Name: name, Color: color, Count: t.count})
	}
	sort.Slice(res, func(i, j int) bool { return strings.ToLower(res[i].Name) < strings.ToLower(res[j].Name) })
	return res, nil
}

// ofOwner matches the metadata of the files of an account, looked up for each entry: HasFileWith makes
// SQLite read all files of the account first.
func ofOwner(id int) func(*sql.Selector) {
	return func(s *sql.Selector) {
		f := sql.Table(file.Table)
		s.Where(sql.Exists(sql.Select(f.C(file.FieldID)).From(f).
			Where(sql.And(sql.ColumnsEQ(f.C(file.FieldID), s.C(metadata.FieldFileID)), sql.EQ(f.C(file.FieldOwnerID), id)))))
	}
}

// inLiveTree tells whether a file hangs below a normal root folder, that is, neither the file nor a
// folder above it is in the trash.
func inLiveTree(files map[int]*ent.File, id int) bool {
	f := files[id]
	for f != nil && f.FileChildren != 0 {
		f = files[f.FileChildren]
	}
	return f != nil && f.Name == inventory.RootFolderName
}
