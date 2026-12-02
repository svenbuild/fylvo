package fylvo

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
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
	// spaceWork is the work between two pauses, each spacePause times as long as the work before. Only
	// when a count reads through the connection all requests share (spaceClient).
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
	// spaceForeign is how many entries of others one count reads in the trash, which has all accounts.
	spaceForeign = 20000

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
		Counting bool `json:"counting,omitempty"`
		// TrashPartial tells that not all of the trash was read.
		TrashPartial bool      `json:"trash_partial,omitempty"`
		CalculatedAt time.Time `json:"calculated_at"`
		Used         int64     `json:"used"`
		// Duplicates tells that files with the same content can be listed.
		Duplicates bool        `json:"duplicates,omitempty"`
		Parts      []SpacePart `json:"parts"`
		Folders    []SpaceItem `json:"folders"`
		Files      []SpaceItem `json:"files"`
		Versions   []SpaceItem `json:"versions"`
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
		client *ent.Client
		// shared tells that client is the connection of all requests: then the count pauses.
		shared   bool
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

	spaceServer, stopSpace = context.WithCancel(context.Background())

	// spaceReaders are the connections the counts read through, for each database (a test has many).
	spaceReaders  = map[*ent.Client]*ent.Client{}
	spaceReaderMu sync.Mutex
	// spaceDropped are readers that failed, kept to be closed when the server stops.
	spaceDropped []*ent.Client
	// spaceOwnReader is false in tests that watch the queries of the database.
	spaceOwnReader = true
)

// spaceClient returns what a count reads through: with SQLite a read-only connection of its own,
// else (or when it cannot be opened) the database of the server, and whether that is shared.
func spaceClient(ctx context.Context, dep dependency.Dep) (*ent.Client, bool) {
	db := dep.DBClient()
	if !spaceOwnReader {
		return db, true
	}
	spaceReaderMu.Lock()
	defer spaceReaderMu.Unlock()
	if ctx.Err() != nil { // the server stops
		return db, true
	}
	reader, ok := spaceReaders[db]
	if !ok {
		var err error
		if reader, err = inventory.SpaceReader(ctx, db); err != nil {
			// Tried again by the next count.
			dep.Logger().Warning("What needs space is counted through the connection of all requests: %s", err)
			return db, true
		}
		spaceReaders[db] = reader
	}
	return cmp.Or(reader, db), reader == nil
}

// StopSpace ends all counts, as the server stops, and closes their connections before the database.
func StopSpace() {
	stopSpace()
	spaceMu.Lock()
	running := lo.Values(spaceSlots)
	spaceMu.Unlock()
	// A cancelled count ends within a statement; its connection is closed only after it.
	timeout := time.After(5 * time.Second)
wait:
	for _, slot := range running {
		select {
		case <-slot.done:
		case <-timeout:
			break wait
		}
	}
	spaceReaderMu.Lock()
	defer spaceReaderMu.Unlock()
	for _, reader := range append(lo.Values(spaceReaders), spaceDropped...) {
		if reader != nil {
			_ = reader.Close()
		}
	}
	clear(spaceReaders)
	spaceDropped = nil
}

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
		res := *slot.res
		res.Duplicates = dep.SettingProvider().ChecksumsEnabled(c)
		return &res, nil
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
	over := false // more than used: what moved or went meanwhile
	defer func() {
		if r := recover(); r != nil {
			s.err = fmt.Errorf("panic: %v", r)
		}
		forget := func() {
			spaceMu.Lock()
			defer spaceMu.Unlock()
			s.drop(u.ID)
		}
		if s.err != nil || over {
			forget()
		} else {
			time.AfterFunc(spaceKeep, forget)
		}
		close(s.done)
	}()

	client, shared := spaceClient(spaceServer, dep)
	defer func() {
		// It is opened anew by the next count, or that one counts through the shared connection.
		// Another count may still read through it: it is closed when the server stops, and its
		// connection before, when idle.
		if s.err != nil && !shared && !errors.Is(s.err, context.Canceled) {
			spaceReaderMu.Lock()
			defer spaceReaderMu.Unlock()
			if db := dep.DBClient(); spaceReaders[db] == client {
				delete(spaceReaders, db)
				spaceDropped = append(spaceDropped, client)
			}
		}
	}()
	count := &spaceCount{client: client, shared: shared, owner: u, kinds: kinds, parts: map[string]*SpacePart{}}
	for _, kind := range spaceParts {
		count.parts[kind] = &SpacePart{Kind: kind}
	}
	// Ends when nobody asks any more. A new request then starts a new count.
	count.goOn = func() error {
		spaceMu.Lock()
		defer spaceMu.Unlock()
		if err := spaceServer.Err(); err != nil {
			return err
		}
		if time.Now().After(s.wanted) {
			s.drop(u.ID)
			return context.Canceled
		}
		return nil
	}
	s.res, over, s.err = count.run(spaceServer, dep)
}

// run returns the result, and whether it adds up to more than is used.
func (c *spaceCount) run(ctx context.Context, dep dependency.Dep) (*SpaceResponse, bool, error) {
	if err := c.goOn(); err != nil {
		return nil, false, err
	}
	foreign, partial := 0, false
	// Folders are read one after the other; those found wait in the stack.
	stack := []*spaceFolder{{trashed: true}}
	known := map[int]bool{}
	root, err := dep.FileClient().Root(ctx, c.owner)
	if err == nil {
		stack = append(stack, &spaceFolder{id: root.ID})
		known[root.ID] = true
	} else if !ent.IsNotFound(err) { // an account that never had files
		return nil, false, err
	}
	for len(stack) > 0 {
		folder := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for after := ""; ; {
			entries, stored, err := c.step(ctx, folder.id, after)
			if err != nil {
				return nil, false, err
			}
			for _, f := range entries {
				if f.OwnerID != c.owner.ID {
					foreign++
					continue
				}
				if known[f.ID] { // it was moved meanwhile
					continue
				}
				known[f.ID] = true
				if f.Type != int(types.FileTypeFolder) {
					c.addFile(f, folder, stored[f.ID])
				} else {
					child := &spaceFolder{id: f.ID, name: f.Name, parent: folder, trashed: folder.trashed}
					stack = append(stack, child)
					if !child.trashed {
						c.folders = append(c.folders, child)
					}
				}
			}
			if len(entries) < c.limit() {
				break
			}
			if folder.id == 0 && foreign >= spaceForeign {
				partial = true
				break
			}
			after = entries[len(entries)-1].Name
		}
	}

	if err := c.goOn(); err != nil {
		return nil, false, err
	}
	u, err := dep.UserClient().GetByID(ctx, c.owner.ID)
	if err != nil {
		return nil, false, err
	}
	res := &SpaceResponse{TrashPartial: partial, CalculatedAt: time.Now(), Used: u.Storage}
	uncounted := u.Storage
	for _, kind := range spaceParts {
		uncounted -= c.parts[kind].Size
		res.Parts = append(res.Parts, *c.parts[kind])
	}
	if uncounted > 0 {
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
	return res, uncounted < 0, nil
}

// step reads some entries of a folder and then, now and then, leaves the database alone.
func (c *spaceCount) step(ctx context.Context, folder int, after string) ([]*ent.File, map[int][]*ent.Entity, error) {
	spaceTurn.Lock()
	defer spaceTurn.Unlock()
	if err := c.goOn(); err != nil {
		return nil, nil, err
	}
	start := time.Now()
	entries, err := inventory.SpaceChildren(ctx, c.client, folder, after, c.limit())
	if err != nil {
		return nil, nil, err
	}
	files := lo.FilterMap(entries, func(f *ent.File, _ int) (int, bool) {
		return f.ID, f.OwnerID == c.owner.ID && f.Type == int(types.FileTypeFile)
	})
	stored := map[int][]*ent.Entity{}
	// What is stored of 10 files at a time: a file can have many versions.
	for _, some := range lo.Chunk(files, inventory.SpaceStep) {
		if err := c.goOn(); err != nil {
			return nil, nil, err
		}
		found, err := inventory.SpaceEntities(ctx, c.client, some)
		if err != nil {
			return nil, nil, err
		}
		maps.Copy(stored, found)
	}
	if !c.shared {
		return entries, stored, nil
	}
	spaceBusy += time.Since(start)
	if spaceBusy >= spaceWork {
		if err := c.goOn(); err != nil {
			return nil, nil, err
		}
		select {
		case <-time.After(spacePause * spaceBusy):
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
		spaceBusy = 0
	}
	return entries, stored, nil
}

// limit is how many entries one statement reads.
func (c *spaceCount) limit() int {
	if c.shared {
		return inventory.SpaceStep
	}
	return inventory.SpaceReaderStep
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
