package dbfs

import (
	"context"

	"github.com/cloudreve/Cloudreve/v4/application/constants"
	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/samber/lo"
)

// Fylvo: a request can name thousands of files, mostly of one folder. Looked up one by one, each took
// several queries.

type (
	readTogetherCtx struct{}
	// readFiles are files that were read already, by folder (0: the trash) and name. Each is handed out
	// once: who asks again gets the file as it is then.
	readFiles map[readKey]*ent.File
	readKey   struct {
		parent int
		name   string
	}
)

// readStep is how many files one query reads.
const readStep = 1000

func (r readFiles) take(parent *ent.File, name string) *ent.File {
	key := readKey{name: name}
	if parent != nil {
		key.parent = parent.ID
	}
	model := r[key]
	delete(r, key)
	return model
}

// readTogether reads the files at the addresses with one query for each folder they are in. The context
// is for getting these files one after the other right after it, and nothing else. What is not read here,
// for whatever reason, is looked up then as always, and so are errors. Only own files and the trash: a
// share has checks of its own, such as its password, that count how often they are made.
func (f *DBFS) readTogether(ctx context.Context, paths []*fs.URI) context.Context {
	if inventory.IsAnonymousUser(f.user) {
		return ctx // has no files, and is refused for each address
	}
	folders := make(map[string][]*fs.URI)
	for _, path := range paths {
		own := path.FileSystem() == constants.FileSystemMy || path.FileSystem() == constants.FileSystemTrash
		if own && len(path.Elements()) > 0 {
			folder := f.navigatorId(path) + "\x00" + path.DirUri().String()
			folders[folder] = append(folders[folder], path)
		}
	}

	read := make(readFiles)
	for _, paths := range folders {
		if len(paths) < 2 {
			continue
		}
		navigator, err := f.getNavigator(ctx, paths[0])
		if err != nil {
			continue
		}
		var parent *ent.File
		if paths[0].FileSystem() != constants.FileSystemTrash {
			folder, err := f.getFileByPath(ctx, navigator, paths[0].DirUri())
			if err != nil || folder == nil || folder.IsSymbolic() {
				continue
			}
			parent = folder.Model
		} else if len(paths[0].Elements()) > 1 {
			continue
		}
		names := lo.Uniq(lo.Map(paths, func(path *fs.URI, _ int) string {
			elements := path.Elements()
			return elements[len(elements)-1]
		}))
		for _, some := range lo.Chunk(names, readStep) {
			models, err := f.fileClient.GetChildFilesByName(ctx, parent, f.user.ID, some)
			if err != nil {
				break
			}
			for _, model := range models {
				key := readKey{model.FileChildren, model.Name}
				if _, twice := read[key]; twice {
					model = nil // possible in the trash of old data: which one is meant is decided as always
				}
				read[key] = model
			}
		}
	}
	return context.WithValue(ctx, readTogetherCtx{}, read)
}
