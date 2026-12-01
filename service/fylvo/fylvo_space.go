package fylvo

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cloudreve/Cloudreve/v4/application/dependency"
	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/cloudreve/Cloudreve/v4/pkg/hashid"
	"github.com/cloudreve/Cloudreve/v4/pkg/serializer"
	"github.com/cloudreve/Cloudreve/v4/pkg/setting"
	"github.com/gin-gonic/gin"
	"github.com/samber/lo"
)

// What needs space: counted while somebody looks, in small steps with pauses, so that other
// requests go on meanwhile. The result is a snapshot that is kept for a while.

const (
	// spaceKeep is how long a result is used again.
	spaceKeep = 10 * time.Minute
	spaceTop  = 100
	// spaceWork is the work between two pauses, each spacePause times as long as the work before.
	spaceWork  = 200 * time.Microsecond
	spacePause = 19

	// Besides the categories of the sidebar.
	spaceArchive  = "archive"
	spaceOther    = "other"
	spaceVersions = "versions"
	spacePreviews = "previews"
	spaceUploads  = "uploads"
	spaceTrash    = "trash"
	// spaceUncounted is the difference to the used capacity, such as an upload made meanwhile.
	spaceUncounted = "uncounted"
)

var (
	// spaceWait is how long a request waits; then it is asked again.
	spaceWait = 5 * time.Second
	// spaceLeft is how long after the last request a count goes on.
	spaceLeft = 15 * time.Second

	spaceCategories = []setting.SearchCategory{setting.CategoryImage, setting.CategoryVideo, setting.CategoryAudio,
		setting.CategoryDocument}
	spaceParts = []string{string(setting.CategoryImage), string(setting.CategoryVideo), string(setting.CategoryAudio),
		string(setting.CategoryDocument), spaceArchive, spaceOther, spaceVersions, spacePreviews, spaceUploads, spaceTrash}
	spaceArchives = []string{".zip", ".7z", ".rar", ".tar", ".gz", ".tgz", ".bz2", ".tbz2", ".xz", ".txz", ".zst",
		".lz4", ".lzma", ".cab", ".iso"}
)

type (
	SpaceParamCtx struct{}
	SpaceService  struct {
		Refresh bool `form:"refresh"`
	}

	SpacePart struct {
		Kind  string `json:"kind"`
		Size  int64  `json:"size"`
		Files int    `json:"files"`
	}

	SpaceItem struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		Path string `json:"path"`
		Size int64  `json:"size"`
		// Count is the number of files in a folder, or of older versions of a file.
		Count int `json:"count,omitempty"`
	}

	SpaceResponse struct {
		// Counting tells to ask again; the rest is not there yet.
		Counting     bool        `json:"counting,omitempty"`
		CalculatedAt time.Time   `json:"calculated_at"`
		Used         int64       `json:"used"`
		Parts        []SpacePart `json:"parts"`
		Folders      []SpaceItem `json:"folders"`
		Files        []SpaceItem `json:"files"`
		Versions     []SpaceItem `json:"versions"`
	}

	// spaceFolder is a folder that is read; size and files include the folders below.
	spaceFolder struct {
		id      int
		name    string
		parent  *spaceFolder
		trashed bool
		size    int64
		files   int
	}

	spaceEntry struct {
		id     int
		name   string
		parent *spaceFolder
		size   int64
		count  int
	}

	spaceCount struct {
		client   *ent.Client
		owner    *ent.User
		kinds    map[string]string
		goOn     func() error
		parts    map[string]*SpacePart
		folders  []*spaceFolder
		files    []spaceEntry
		versions []spaceEntry
	}

	// spaceSlot is the count of an account: running until done is closed, then kept.
	spaceSlot struct {
		wanted time.Time
		done   chan struct{}
		res    *SpaceResponse
		err    error
	}
)

var (
	spaceSlots = map[int]*spaceSlot{}
	spaceMu    sync.Mutex
	// spaceTurn lets all counts together work no more than one.
	spaceTurn sync.Mutex
	// spaceBusy is the work since the last pause, guarded by spaceTurn.
	spaceBusy time.Duration
)

// Get returns the kept result, or counts.
func (s *SpaceService) Get(c *gin.Context) (*SpaceResponse, error) {
	u := inventory.UserFromContext(c)
	dep := dependency.FromContext(c)

	spaceMu.Lock()
	slot := spaceSlots[u.ID]
	if slot == nil || (s.Refresh && slot.finished()) {
		slot = &spaceSlot{done: make(chan struct{})}
		spaceSlots[u.ID] = slot
		go slot.run(dep, u, spaceKinds(c, dep))
	}
	slot.wanted = time.Now().Add(spaceLeft)
	spaceMu.Unlock()

	select {
	case <-slot.done:
		if slot.err != nil {
			return nil, serializer.NewError(serializer.CodeDBError, "Failed to count what needs space", slot.err)
		}
		return slot.res, nil
	case <-time.After(spaceWait):
		return &SpaceResponse{Counting: true}, nil
	case <-c.Request.Context().Done():
		return nil, c.Request.Context().Err()
	}
}

func (s *spaceSlot) finished() bool {
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

// drop forgets the slot. The caller holds spaceMu.
func (s *spaceSlot) drop(owner int) {
	if spaceSlots[owner] == s {
		delete(spaceSlots, owner)
	}
}

func (s *spaceSlot) run(dep dependency.Dep, u *ent.User, kinds map[string]string) {
	defer func() {
		if r := recover(); r != nil {
			s.err = fmt.Errorf("panic: %v", r)
		}
		forget := func() {
			spaceMu.Lock()
			defer spaceMu.Unlock()
			s.drop(u.ID)
		}
		if s.err != nil {
			forget()
		} else {
			time.AfterFunc(spaceKeep, forget)
		}
		close(s.done)
	}()

	count := &spaceCount{client: dep.DBClient(), owner: u, kinds: kinds, parts: map[string]*SpacePart{}}
	for _, kind := range spaceParts {
		count.parts[kind] = &SpacePart{Kind: kind}
	}
	// Ends when nobody asks any more. A new request then starts a new count.
	count.goOn = func() error {
		spaceMu.Lock()
		defer spaceMu.Unlock()
		if time.Now().After(s.wanted) {
			s.drop(u.ID)
			return context.Canceled
		}
		return nil
	}
	s.res, s.err = count.run(context.Background(), dep)
}

func (c *spaceCount) run(ctx context.Context, dep dependency.Dep) (*SpaceResponse, error) {
	// Folders are read one after the other; those found wait in the stack.
	stack := []*spaceFolder{{trashed: true}}
	known := map[int]bool{}
	root, err := dep.FileClient().Root(ctx, c.owner)
	if err == nil {
		stack = append(stack, &spaceFolder{id: root.ID})
		known[root.ID] = true
	} else if !ent.IsNotFound(err) { // an account that never had files
		return nil, err
	}
	for len(stack) > 0 {
		folder := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for after := ""; ; {
			entries, stored, err := c.step(ctx, folder.id, after)
			if err != nil {
				return nil, err
			}
			for _, f := range entries {
				if f.OwnerID != c.owner.ID {
					continue
				}
				if f.Type != int(types.FileTypeFolder) {
					c.addFile(f, folder, stored[f.ID])
				} else if !known[f.ID] { // it could have been moved meanwhile
					known[f.ID] = true
					child := &spaceFolder{id: f.ID, name: f.Name, parent: folder, trashed: folder.trashed}
					stack = append(stack, child)
					if !child.trashed {
						c.folders = append(c.folders, child)
					}
				}
			}
			if len(entries) < inventory.SpaceStep {
				break
			}
			after = entries[len(entries)-1].Name
		}
	}

	u, err := dep.UserClient().GetByID(ctx, c.owner.ID)
	if err != nil {
		return nil, err
	}
	res := &SpaceResponse{CalculatedAt: time.Now(), Used: u.Storage}
	uncounted := u.Storage
	for _, kind := range spaceParts {
		uncounted -= c.parts[kind].Size
		res.Parts = append(res.Parts, *c.parts[kind])
	}
	if uncounted != 0 {
		res.Parts = append(res.Parts, SpacePart{Kind: spaceUncounted, Size: uncounted})
	}
	var folders []spaceEntry
	for _, f := range c.folders {
		if f.size > 0 {
			folders = biggest(append(folders, spaceEntry{f.id, f.name, f.parent, f.size, f.files}))
		}
	}
	hasher := dep.HashIDEncoder()
	res.Folders = spaceItems(hasher, folders)
	res.Files = spaceItems(hasher, c.files)
	res.Versions = spaceItems(hasher, c.versions)
	return res, nil
}

// step reads some entries of a folder and then, now and then, leaves the database alone.
func (c *spaceCount) step(ctx context.Context, folder int, after string) ([]*ent.File, map[int][]*ent.Entity, error) {
	spaceTurn.Lock()
	defer spaceTurn.Unlock()
	start := time.Now()
	entries, err := inventory.SpaceChildren(ctx, c.client, folder, after)
	if err != nil {
		return nil, nil, err
	}
	files := lo.FilterMap(entries, func(f *ent.File, _ int) (int, bool) {
		return f.ID, f.OwnerID == c.owner.ID && f.Type == int(types.FileTypeFile)
	})
	var stored map[int][]*ent.Entity
	if len(files) > 0 {
		if stored, err = inventory.SpaceEntities(ctx, c.client, files); err != nil {
			return nil, nil, err
		}
	}
	spaceBusy += time.Since(start)
	if spaceBusy >= spaceWork {
		time.Sleep(spacePause * spaceBusy)
		spaceBusy = 0
		err = c.goOn()
	}
	return entries, stored, err
}

// spaceKinds returns the kind of each file extension: the categories of the sidebar, so that both
// mean the same files, and archives.
func spaceKinds(ctx context.Context, dep dependency.Dep) map[string]string {
	kinds := make(map[string]string)
	for _, ext := range spaceArchives {
		kinds[ext] = spaceArchive
	}
	settings := dep.SettingProvider()
	for _, category := range slices.Backward(spaceCategories) {
		query, _ := url.ParseQuery(settings.SearchCategoryQuery(ctx, category))
		for _, pattern := range query["name"] {
			if ext, ok := strings.CutPrefix(pattern, "*"); ok && strings.HasPrefix(ext, ".") {
				kinds[strings.ToLower(ext)] = string(category)
			}
		}
	}
	return kinds
}

func (c *spaceCount) add(kind string, size int64) {
	c.parts[kind].Size += size
	c.parts[kind].Files++
}

func (c *spaceCount) addFile(f *ent.File, folder *spaceFolder, stored []*ent.Entity) {
	var total, current, previews, uploads, older int64
	versions, hasCurrent := 0, false
	for _, e := range stored {
		total += e.Size
		switch {
		case e.UploadSessionID != nil:
			uploads += e.Size
		case e.Type == int(types.EntityTypeThumbnail):
			previews += e.Size
		case e.Type == int(types.EntityTypeVersion) && e.ID != f.PrimaryEntity:
			older += e.Size
			versions++
		default:
			current += e.Size
			hasCurrent = hasCurrent || e.ID == f.PrimaryEntity
		}
	}
	// Without a current version, what is there may be all there is of the file.
	if !hasCurrent {
		current, older, versions = current+older, 0, 0
	}

	if folder.trashed {
		c.add(spaceTrash, total)
		return
	}
	c.add(cmp.Or(c.kinds[strings.ToLower(path.Ext(f.Name))], spaceOther), current)
	if versions > 0 {
		c.add(spaceVersions, older)
		c.versions = biggest(append(c.versions, spaceEntry{f.ID, f.Name, folder, older, versions}))
	}
	if previews > 0 {
		c.add(spacePreviews, previews)
	}
	if uploads > 0 {
		c.add(spaceUploads, uploads)
	}
	if current > 0 {
		c.files = biggest(append(c.files, spaceEntry{f.ID, f.Name, folder, current, 0}))
	}
	for up := folder; up != nil; up = up.parent {
		up.size += total
		up.files++
	}
}

// biggest saves memory: a list that got long is cut to the top.
func biggest(entries []spaceEntry) []spaceEntry {
	if len(entries) < 10*spaceTop {
		return entries
	}
	return topSpace(entries)
}

func topSpace(entries []spaceEntry) []spaceEntry {
	slices.SortFunc(entries, func(a, b spaceEntry) int {
		return cmp.Or(cmp.Compare(b.size, a.size), cmp.Compare(a.id, b.id))
	})
	// A file that was moved meanwhile can have been read twice.
	entries = lo.UniqBy(entries, func(e spaceEntry) int { return e.id })
	return entries[:min(len(entries), spaceTop)]
}

func spaceItems(hasher hashid.Encoder, entries []spaceEntry) []SpaceItem {
	root := lo.Must(fs.NewUriFromString(fs.NewMyUri("")))
	return lo.Map(topSpace(entries), func(e spaceEntry, _ int) SpaceItem {
		names := []string{e.name}
		for f := e.parent; f.parent != nil; f = f.parent {
			names = append(names, f.name)
		}
		slices.Reverse(names)
		return SpaceItem{hashid.EncodeFileID(hasher, e.id), e.name, root.Join(names...).String(), e.size, e.count}
	})
}
