package manager

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cloudreve/Cloudreve/v4/application/dependency"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/pkg/conf"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/cloudreve/Cloudreve/v4/pkg/searcher/localindex"
	"github.com/cloudreve/Cloudreve/v4/pkg/searcher/textextract"
	"github.com/cloudreve/Cloudreve/v4/pkg/setting"
	"github.com/cloudreve/Cloudreve/v4/pkg/util"
	"github.com/samber/lo"
)

// Fylvo: the search in the content of files without other services (index type "sqlite", only with
// SQLite as the database and on Linux, where the limits of memory and disk space hold). A single background loop on the master keeps the index (localindex) like
// the files: it walks both in the order of the ids and handles the differences only, one file after
// the other, with a pause after each as long as it took. So it can be stopped at any time and goes
// on where it was. It writes nothing to the database of Fylvo.
//
// Uploads, new versions and new names are handled at once. Everything else (copies, deleted files)
// follows with the walk of the day: what is gone is not found before, a search asks the database about
// each hit.
//
// Only files on local storage policies are indexed, others would be downloaded for it, and no
// encrypted ones, whose text would lie in the index in the open.

const (
	localSearchBatch      = 200
	localSearchFirstDelay = time.Minute
	localSearchPoll       = 30 * time.Second
	localSearchEvery      = 24 * time.Hour
	localSearchSoon       = 15 * time.Minute
	localSearchMinPause   = 50 * time.Millisecond
	localSearchBatchPause = 20 * time.Millisecond
	// A query that takes longer tells that others wait for the database, so the pauses get longer.
	localSearchSlow         = 50 * time.Millisecond
	localSearchLongestPause = 5 * time.Second
	// localSearchTries: a version is left alone after that many failures.
	localSearchTries    = 3
	localSearchMaxIDs   = 10000
	localSearchMinSpace = 1 << 30
	// The index may take one part in localSearchShare of the space it and the free space are together.
	localSearchShare = 4
	// localSearchReport is how often the status is renewed during the work.
	localSearchReport = 5 * time.Second
	// localSearchForget is how many files are taken out of the index at a time.
	localSearchForget = 20
	// localSearchLook is how many sources are looked at for changes at a time.
	localSearchLook = 20

	localSearchPage    = 10
	localSearchTimeout = 15 * time.Second
	localSearchLstat   = time.Second
)

type (
	localSearch struct {
		dep dependency.Dep
		l   logging.Logger
		dir string
		// index is nil while the search is switched off.
		index   atomic.Pointer[localindex.Index]
		running atomic.Bool
		status  atomic.Pointer[LocalSearchStatus]
		// broken: a search found the index damaged.
		broken atomic.Bool
		wake   chan struct{}

		mu sync.Mutex
		// touched are the files to look at first.
		touched map[int]struct{}

		// Of the loop only.
		nextFull, notBefore time.Time
		// blockedWalk is when a walk last came to its end without all files; reported when the status
		// was renewed, and worked tells if it has to be.
		blockedWalk, reported time.Time
		worked                bool
		// shrinkable: text may have been deleted since all its space was given back.
		shrinkable bool
		// opened: there can be an index since this run; dropped: it was deleted after that.
		opened, dropped bool
		pause           time.Duration
		freeSpace       func(dir string) int64
		open            func(root, path string) (*os.File, error)
		lstat           func(root, path string) (os.FileInfo, error)
		// slots are the checks of the sources of hits that run, by slotOf.
		slots sync.Map
		// stuck is closed when what apart has left behind ends.
		stuck chan struct{}
	}

	// LocalSearchStatus is what the admin area shows.
	LocalSearchStatus struct {
		Available bool `json:"available"`
		// Active is the index type in use, empty if there is no search. The environment can decide it, too.
		Active  string `json:"active"`
		Running bool   `json:"running"`
		Files   int    `json:"files"`
		Size    int64  `json:"size"`
		// Blocked tells why nothing is indexed for now: space, limit or storage.
		Blocked string `json:"blocked"`
	}
)

// localSearchHits is how many hits are compared with the database at a time. A variable for the tests.
var localSearchHits = 200

// localSearchWait is how long a file may take to be opened or read: more than a document has to be
// parsed, so it is the storage that does not answer. A variable for the tests.
var localSearchWait = 90 * time.Second

var theLocalSearch atomic.Pointer[localSearch]

// StartLocalSearch starts the background loop. It ends with ctx; the returned channel is closed when
// it has ended.
func StartLocalSearch(ctx context.Context, dep dependency.Dep) <-chan struct{} {
	p := newLocalSearch(dep, filepath.Join(util.RelativePath(util.DataFolder), "search-index"))
	ctx = dep.ForkWithLogger(ctx, p.l)
	ctx = context.WithValue(ctx, logging.LoggerCtx{}, p.l)
	theLocalSearch.Store(p)
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.run(ctx)
	}()
	return done
}

func newLocalSearch(dep dependency.Dep, dir string) *localSearch {
	return &localSearch{dep: dep, l: dep.Logger().CopyWithPrefix("[LocalSearch]"), dir: dir, wake: make(chan struct{}, 1),
		touched: map[int]struct{}{}, nextFull: time.Now().Add(localSearchFirstDelay), freeSpace: localindex.FreeSpace, open: openRegular,
		lstat: lstatRegular}
}

// localSearchMounts is a variable for the tests.
var localSearchMounts = "/proc/self/mountinfo"

// localSearchOS is a variable for the tests.
var localSearchOS = runtime.GOOS

func localSearchAvailable(dep dependency.Dep) bool {
	t := dep.ConfigProvider().Database().Type
	return localSearchOS == "linux" && (t == conf.SQLiteDB || t == conf.SQLite3DB || t == "")
}

// FullTextSearchUsable tells if users can search in the content of files.
func FullTextSearchUsable(ctx context.Context, dep dependency.Dep) bool {
	s := dep.SettingProvider()
	return s.FTSEnabled(ctx) && (s.FTSIndexType(ctx) != setting.FTSIndexTypeSQLite || localSearchAvailable(dep))
}

// GetLocalSearchStatus returns the status for the admin area, as the loop left it.
func GetLocalSearchStatus(ctx context.Context, dep dependency.Dep) *LocalSearchStatus {
	res := LocalSearchStatus{}
	if p := theLocalSearch.Load(); p != nil {
		if s := p.status.Load(); s != nil {
			res = *s
		}
		res.Running = p.running.Load()
	}
	res.Available = localSearchAvailable(dep)
	if FullTextSearchUsable(ctx, dep) {
		res.Active = string(dep.SettingProvider().FTSIndexType(ctx))
	}
	return &res
}

// report renews the status.
func (p *localSearch) report(ctx context.Context, x *localindex.Index, err error) error {
	res := LocalSearchStatus{Size: x.Size()}
	switch {
	case errors.Is(err, errNoSpace):
		res.Blocked = "space"
	case errors.Is(err, errLimit):
		res.Blocked = "limit"
	case errors.Is(err, errStuck):
		res.Blocked = "storage"
	}
	if old := p.status.Load(); !p.worked && old != nil && old.Blocked == res.Blocked {
		return nil
	}
	if res.Files, err = x.Files(ctx); err != nil {
		return err
	}
	p.worked, p.reported = false, time.Now()
	p.status.Store(&res)
	return nil
}

// noticed returns the error of a question to the index. One that is damaged is made again soon.
func (p *localSearch) noticed(x *localindex.Index, err error) error {
	if localindex.IsBroken(err) && p.index.Load() == x {
		p.broken.Store(true)
		p.wakeUp()
	}
	return err
}

func (p *localSearch) wakeUp() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// TouchLocalSearch has the content of a file looked at soon.
func TouchLocalSearch(fileID int) {
	p := theLocalSearch.Load()
	if p == nil || p.index.Load() == nil || fileID <= 0 {
		return
	}
	p.mu.Lock()
	if len(p.touched) < localSearchMaxIDs {
		p.touched[fileID] = struct{}{}
	}
	p.mu.Unlock()
	p.wakeUp()
}

// touchLocalSearchAt is TouchLocalSearch for the file at an address.
func (m *manager) touchLocalSearchAt(ctx context.Context, path *fs.URI) {
	if p := theLocalSearch.Load(); p == nil || p.index.Load() == nil {
		return
	}
	if file, err := m.fs.Get(ctx, path); err == nil {
		TouchLocalSearch(file.ID())
	}
}

// searchLocal searches in the files of the user. What the index says is only a proposal: the
// database decides whose file it is, which version counts and if it is in the trash.
func (m *manager) searchLocal(ctx context.Context, query string, offset int) (*FullTextSearchResults, error) {
	p := theLocalSearch.Load()
	if p == nil || m.user.ID == 0 || offset < 0 {
		return &FullTextSearchResults{}, nil
	}
	x := p.index.Load()
	if x == nil {
		return &FullTextSearchResults{}, nil
	}

	ctx, cancel := context.WithTimeout(ctx, localSearchTimeout)
	defer cancel()

	// The total is as high as it has to be for the next page: what is behind it is not looked at.
	res := &FullTextSearchResults{}
	var page, check []hitSource
	var gone []int
	hangs := map[string]bool{}
	// seen counts the hits that may be shown, next is the one to go on with.
	seen, next := 0, 0
	checked := func() {
		same, changed := p.unchanged(ctx, check, hangs)
		for _, hit := range check {
			if same[hit.ID] {
				page = append(page, hit)
			}
		}
		gone = append(gone, lo.Keys(changed)...)
		check = nil
	}
	err := x.Search(ctx, m.user.ID, query, localSearchHits, func(hits []localindex.Hit) (bool, error) {
		files, err := m.dep.FileClient().SearchableFilesByID(ctx, m.user.ID, lo.Map(hits, func(h localindex.Hit, _ int) int { return h.ID }))
		if err != nil {
			return false, fmt.Errorf("failed to get the files found: %v", err) // not taken for damage of the index
		}
		byID := lo.KeyBy(files, func(f inventory.SearchableFile) int { return f.ID })
		for _, hit := range hits {
			file := byID[hit.ID]
			if file.Version != hit.Version {
				continue
			}
			if seen++; seen <= offset {
				continue
			}
			if len(page)+len(check) == localSearchPage {
				if checked(); len(page) == localSearchPage {
					next = seen - 1
					return false, nil
				}
			}
			check = append(check, hitSource{hit, file})
		}
		return true, nil
	})
	if err != nil {
		return nil, p.noticed(x, err)
	}
	checked()
	if len(gone) > 0 {
		if err := x.Delete(ctx, gone...); err != nil {
			p.l.Warning("Failed to take changed files out of the index: %s", p.noticed(x, err))
		} else {
			// Those behind moved up.
			next = max(0, next-len(gone))
		}
	}
	res.Total = int64(offset + len(page))
	if next > 0 {
		res.Total++
		res.Next = next
	}
	for _, hit := range page {
		id := hit.ID
		file, err := m.TraverseFile(ctx, id)
		if err != nil || file.InTrashBin() {
			continue
		}
		content, err := x.Excerpt(ctx, id, query)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("failed to get the text found: %w", p.noticed(x, err))
		}
		res.Hits = append(res.Hits, FullTextSearchResult{File: file, Content: content})
	}
	return res, ctx.Err()
}

// hitSource is a hit and where its text came from.
type hitSource struct {
	localindex.Hit
	file inventory.SearchableFile
}

// unchanged returns the hits whose source is still the one that was read, and those that are not: an
// imported file can be changed or deleted without a new version, and nothing tells which ones are
// imported. Those of a storage that does not answer are in neither; it is added to hangs and not asked again.
func (p *localSearch) unchanged(ctx context.Context, page []hitSource, hangs map[string]bool) (same, gone map[int]bool) {
	ctx, cancel := context.WithTimeout(ctx, localSearchLstat)
	defer cancel()
	type answer struct {
		slot string
		same map[int]bool
	}
	groups := lo.GroupBy(page, func(hit hitSource) string { return slotOf(hit.file) })
	answers := make(chan answer, len(groups))
	waiting := map[string]bool{}
	for slot, hits := range groups {
		if hangs[slot] {
			continue
		}
		waiting[slot] = true
		taken, _ := p.slots.LoadOrStore(slot, make(chan struct{}, 1))
		go func() {
			// One check at a time, so that one that hangs is the only one.
			select {
			case taken.(chan struct{}) <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-taken.(chan struct{}) }()
			a := answer{slot, map[int]bool{}}
			for _, hit := range hits {
				info, err := p.lstat(util.RelativePath(hit.file.Root), util.RelativePath(hit.file.Source))
				a.same[hit.ID] = err == nil && statOf(info) == hit.Stat
			}
			answers <- a
		}()
	}

	same, gone = map[int]bool{}, map[int]bool{}
	for len(waiting) > 0 {
		select {
		case a := <-answers:
			delete(waiting, a.slot)
			for id, ok := range a.same {
				if ok {
					same[id] = true
				} else {
					gone[id] = true
				}
			}
		case <-ctx.Done():
			for slot := range waiting {
				hangs[slot] = true
			}
			return same, gone
		}
	}
	return same, gone
}

// slotOf returns what a file shares with the others that may hang together with it: its storage policy
// or, if it lies elsewhere, the device that is mounted there. It asks neither of them.
func slotOf(f inventory.SearchableFile) string {
	source := filepath.Clean(util.RelativePath(f.Source))
	if rel, err := filepath.Rel(util.RelativePath(f.Root), source); err == nil && filepath.IsLocal(rel) {
		return fmt.Sprint("policy ", f.PolicyID)
	}
	mounts, _ := os.ReadFile(localSearchMounts)
	point, device := "", ""
	for line := range strings.Lines(string(mounts)) {
		fields := strings.Fields(line)
		if len(fields) < 5 {
			continue
		}
		at := mountEscapes.Replace(fields[4])
		if rel, err := filepath.Rel(at, source); err == nil && filepath.IsLocal(rel) && len(at) >= len(point) {
			point, device = at, fields[2]
		}
	}
	return "device " + device
}

var mountEscapes = strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)

func statOf(info os.FileInfo) string {
	return fmt.Sprintf("%d.%d", info.Size(), info.ModTime().UnixNano())
}

func (p *localSearch) run(ctx context.Context) {
	defer p.close()
	for {
		p.step(ctx)
		select {
		case <-ctx.Done():
			return
		case <-p.wake:
		case <-time.After(localSearchPoll):
		}
	}
}

// step does what there is to do now. A failure waits for a later step.
func (p *localSearch) step(ctx context.Context) {
	defer p.running.Store(false)
	defer func() {
		if e := recover(); e != nil {
			p.l.Error("Panic: %v\n%s", e, debug.Stack())
			p.notBefore = time.Now().Add(localSearchSoon)
		}
	}()

	if !p.enabled(ctx) {
		if err := p.drop(ctx); err != nil {
			p.l.Warning("Failed to delete the search index: %s", err)
		}
		return
	}
	if p.broken.Swap(false) {
		p.remake()
		return
	}
	if time.Now().Before(p.notBefore) {
		return
	}
	err := p.work(ctx)
	if err == nil || ctx.Err() != nil {
		return
	}
	p.l.Warning("Indexing stopped for now: %s", err)
	p.notBefore = time.Now().Add(localSearchSoon)
	if localindex.IsBroken(err) {
		p.remake()
	}
}

// remake deletes a damaged index. After a while a new one is made and filled, not at once: it can be
// the disk that is damaged.
func (p *localSearch) remake() {
	p.l.Warning("The search index is damaged and is made again.")
	p.close()
	if err := localindex.Remove(p.dir, mainDatabase(p.dep)); err != nil {
		p.l.Warning("Failed to delete the damaged search index: %s", err)
	}
	p.nextFull, p.notBefore = time.Time{}, time.Now().Add(localSearchSoon)
}

// mainDatabase returns the file of the database of Fylvo.
func mainDatabase(dep dependency.Dep) string {
	c := dep.ConfigProvider().Database()
	if c.DatabaseURL == "" {
		return util.RelativePath(c.DBFile)
	}
	path, _, _ := strings.Cut(strings.TrimPrefix(c.DatabaseURL, "file:"), "?")
	return path
}

func (p *localSearch) enabled(ctx context.Context) bool {
	s := p.dep.SettingProvider()
	return localSearchAvailable(p.dep) && s.FTSEnabled(ctx) && s.FTSIndexType(ctx) == setting.FTSIndexTypeSQLite
}

// drop deletes the index after the search was switched off. The settings are asked for again: one
// that could not be read looks like one that is off.
func (p *localSearch) drop(ctx context.Context) error {
	// Only an index that can be there is looked for: never switched on, no file is touched.
	if p.index.Load() == nil && !p.opened && p.dep.SettingProvider().FTSIndexType(ctx) != setting.FTSIndexTypeSQLite || p.dropped {
		return nil
	}
	values, err := p.dep.SettingClient().Gets(ctx, []string{"fts_enabled", "fts_index_type"})
	if err != nil {
		return err
	}
	if enabled, ok := values["fts_enabled"]; !ok || localSearchAvailable(p.dep) && setting.IsTrueValue(enabled) &&
		values["fts_index_type"] == string(setting.FTSIndexTypeSQLite) {
		return nil
	}
	p.close()
	p.nextFull, p.notBefore, p.blockedWalk = time.Time{}, time.Time{}, time.Time{}
	p.broken.Store(false)
	p.mu.Lock()
	clear(p.touched)
	p.mu.Unlock()
	err = localindex.Remove(p.dir, mainDatabase(p.dep))
	p.dropped = err == nil || errors.Is(err, localindex.ErrForeign)
	return err
}

func (p *localSearch) close() {
	p.status.Store(nil)
	if x := p.index.Swap(nil); x != nil {
		if err := x.Close(); err != nil {
			p.l.Warning("Failed to close the search index: %s", err)
		}
	}
}

func (p *localSearch) work(ctx context.Context) error {
	p.opened, p.dropped = true, false
	if p.index.Load() == nil {
		x, err := localindex.Open(p.dir, mainDatabase(p.dep))
		if err != nil {
			return err
		}
		p.index.Store(x)
		p.shrinkable = true
	}

	x := p.index.Load()
	err := p.follow(ctx, x)
	if err == nil || blocked(err) {
		if failed := p.shrink(ctx, x); failed != nil {
			return failed
		}
		if failed := p.report(ctx, x, err); failed != nil {
			return failed
		}
	}
	return err
}

// follow has the index follow the files.
func (p *localSearch) follow(ctx context.Context, x *localindex.Index) error {
	if !time.Now().Before(p.nextFull) {
		// As long as nothing can be indexed, a walk a day is enough to take out what is gone.
		if err := p.room(x); err != nil && time.Since(p.blockedWalk) < localSearchEvery {
			return err
		}
		done, err := p.walk(ctx)
		if blocked(err) {
			p.blockedWalk = time.Now()
		}
		if err != nil || !done {
			return err
		}
		p.nextFull = time.Now().Add(localSearchEvery)
	}
	_, err := p.handleTouched(ctx)
	return err
}

// goOn tells if the loop may still work.
func (p *localSearch) goOn(ctx context.Context) bool {
	return ctx.Err() == nil && p.enabled(ctx) && !p.dep.SettingProvider().FTSPaused(ctx)
}

// shrink gives the space of deleted text back, as long as there is nothing else to do.
func (p *localSearch) shrink(ctx context.Context, x *localindex.Index) error {
	for p.shrinkable && p.goOn(ctx) && len(p.wake) == 0 {
		start := time.Now()
		more, err := x.Shrink(ctx)
		if err != nil {
			return err
		}
		p.worked, p.shrinkable = p.worked || more, more
		rest(ctx, start)
	}
	return nil
}

// room tells if files can be indexed.
func (p *localSearch) room(x *localindex.Index) error {
	free, size := p.freeSpace(p.dir), x.Size()
	switch {
	case p.hangs():
		return errStuck
	case free < localSearchMinSpace:
		return fmt.Errorf("%w: %d MB", errNoSpace, free>>20)
	case size > (free+size)/localSearchShare:
		return fmt.Errorf("%w: %d MB", errLimit, size>>20)
	}
	return nil
}

// With these nothing can be indexed for now, but what is gone is taken out of the index.
var (
	errNoSpace = errors.New("too little disk space is left")
	errLimit   = errors.New("the index takes as much space as it may")
	errStuck   = errors.New("the storage does not answer")
)

func blocked(err error) bool {
	return errors.Is(err, errNoSpace) || errors.Is(err, errLimit) || errors.Is(err, errStuck)
}

// walk compares all files with the index. It returns false when it was stopped before the end.
func (p *localSearch) walk(ctx context.Context) (bool, error) {
	after := 0
	var block error
	for {
		last, done, err := p.batch(ctx, after, math.MaxInt)
		if blocked(err) {
			block = err
		} else if err != nil || !done {
			return false, err
		}
		if last == 0 {
			return block == nil, block
		}
		after = last
		// What was just uploaded goes first.
		if block == nil {
			if done, err := p.handleTouched(ctx); err != nil && !blocked(err) || err == nil && !done {
				return false, err
			}
		}
		select {
		case <-ctx.Done():
			return false, nil
		case <-time.After(p.pause):
		}
	}
}

func (p *localSearch) handleTouched(ctx context.Context) (bool, error) {
	for {
		// It is forgotten before the work: an upload meanwhile has it looked at again.
		p.mu.Lock()
		id := 0
		for id = range p.touched {
			delete(p.touched, id)
			break
		}
		p.mu.Unlock()
		if id == 0 {
			return true, nil
		}
		if _, done, err := p.batch(ctx, id-1, id); err != nil || !done {
			p.mu.Lock()
			p.touched[id] = struct{}{}
			p.mu.Unlock()
			return false, err
		}
	}
}

// nextPause returns the pause after a query that took that long.
func nextPause(pause, took time.Duration) time.Duration {
	if took <= localSearchSlow {
		return localSearchBatchPause
	}
	return min(max(2*pause, took), localSearchLongestPause)
}

// reportDue renews the status now and then.
func (p *localSearch) reportDue(ctx context.Context, x *localindex.Index, block error) error {
	if time.Since(p.reported) < localSearchReport {
		return nil
	}
	return p.report(ctx, x, block)
}

// begin marks the beginning of a piece of work.
func (p *localSearch) begin() {
	p.running.Store(true)
	p.worked, p.shrinkable = true, true
}

// rest makes the pause after a piece of work, as long as it took. It returns false when the loop has
// to end.
func rest(ctx context.Context, start time.Time) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(max(localSearchMinPause, time.Since(start))):
		return true
	}
}

// batch compares the next files with an id above after, up to and including to, with the index. It
// returns the highest id up to which it did, 0 if there is nothing behind.
func (p *localSearch) batch(ctx context.Context, after, to int) (last int, done bool, err error) {
	if !p.goOn(ctx) {
		return 0, false, nil
	}
	x := p.index.Load()
	asked := time.Now()
	files, last, err := p.dep.FileClient().SearchableFiles(ctx, after, to, localSearchBatch)
	p.pause = nextPause(p.pause, time.Since(asked))
	if err != nil {
		return 0, false, fmt.Errorf("failed to get the files: %v", err) // not taken for damage of the index
	}
	if last > 0 {
		to = last
	}
	known, err := x.Docs(ctx, after, to, localSearchBatch)
	if err != nil {
		return 0, false, err
	}
	if len(known) == localSearchBatch {
		// More may follow. Files behind the last one are not known to be missing in the index.
		last = slices.Max(lo.Keys(known))
		files = lo.Filter(files, func(f inventory.SearchableFile, _ int) bool { return f.ID <= last })
	}

	changed, block := p.changed(ctx, x, files, known)
	if block != nil && !blocked(block) {
		return 0, false, block
	}
	for _, f := range files {
		if !textextract.Supports(util.Ext(f.Name)) {
			continue
		}
		doc, ok := known[f.ID]
		delete(known, f.ID)
		if ok && doc.Version == f.Version && doc.Owner == f.OwnerID && (doc.Done || doc.Tries >= localSearchTries) && !changed[f.ID] {
			continue
		}
		if !p.goOn(ctx) {
			return 0, false, nil
		}
		if err := p.room(x); err != nil {
			block = err
		}
		if block != nil {
			continue
		}
		p.begin()
		start := time.Now()
		if doc.Version != f.Version || changed[f.ID] {
			doc.Tries = 0
		}
		if err := p.one(ctx, x, f, doc.Tries); blocked(err) {
			block = err
		} else if err != nil {
			return 0, false, err
		}
		if err := p.reportDue(ctx, x, block); err != nil {
			return 0, false, err
		}
		if !rest(ctx, start) {
			return 0, false, nil
		}
	}

	// What is left is gone, encrypted or not a file to search in.
	for _, ids := range lo.Chunk(lo.Keys(known), localSearchForget) {
		if !p.goOn(ctx) {
			return 0, false, nil
		}
		p.begin()
		start := time.Now()
		if err := x.Delete(ctx, ids...); err != nil {
			return 0, false, err
		}
		if !rest(ctx, start) {
			return 0, false, nil
		}
	}
	return last, block == nil, block
}

// changed returns the files whose source is not the one that was read any more, as that of an imported
// file can be without a new version. One that is gone is none of them.
func (p *localSearch) changed(ctx context.Context, x *localindex.Index, files []inventory.SearchableFile, known map[int]localindex.Doc) (map[int]bool, error) {
	files = lo.Filter(files, func(f inventory.SearchableFile, _ int) bool {
		return textextract.Supports(util.Ext(f.Name)) && known[f.ID].Version == f.Version
	})
	res := map[int]bool{}
	for _, some := range lo.Chunk(files, localSearchLook) {
		if !p.goOn(ctx) {
			return res, nil
		}
		if err := p.room(x); err != nil {
			return res, err
		}
		start := time.Now()
		var ids []int
		err := p.apart(ctx, func() error {
			var found []int
			for _, f := range some {
				info, err := p.lstat(util.RelativePath(f.Root), util.RelativePath(f.Source))
				if err == nil && statOf(info) != known[f.ID].Stat {
					found = append(found, f.ID)
				}
			}
			ids = found
			return nil
		})
		if err != nil {
			return map[int]bool{}, err
		}
		for _, id := range ids {
			res[id] = true
		}
		if !rest(ctx, start) {
			return res, nil
		}
	}
	return res, nil
}

// apart runs f, but does not wait for it for ever: reading from a storage that does not answer cannot
// be stopped. As long as that lasts nothing else is begun, so there is one such f at most. It must not
// use the index, which may be gone by then.
func (p *localSearch) apart(ctx context.Context, f func() error) error {
	if p.hangs() {
		return errStuck
	}

	res, ended := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(ended)
		defer func() {
			if e := recover(); e != nil {
				p.l.Error("Panic: %v\n%s", e, debug.Stack())
				res <- fmt.Errorf("panic: %v", e)
			}
		}()
		res <- f()
	}()
	timeout := time.NewTimer(localSearchWait)
	defer timeout.Stop()
	select {
	case err := <-res:
		return err
	case <-ctx.Done():
		p.stuck = ended
		return ctx.Err()
	case <-timeout.C:
		p.stuck = ended
		return errStuck
	}
}

// hangs tells if something that apart began has not ended.
func (p *localSearch) hangs() bool {
	if p.stuck != nil {
		select {
		case <-p.stuck:
			p.stuck = nil
		default:
		}
	}
	return p.stuck != nil
}

// one indexes one file. Errors are those of the index and of a storage that does not answer; a file
// that cannot be read is none.
func (p *localSearch) one(ctx context.Context, x *localindex.Index, f inventory.SearchableFile, tries int) error {
	var source *os.File
	var stat string
	err := p.apart(ctx, func() (err error) {
		if source, err = p.open(util.RelativePath(f.Root), util.RelativePath(f.Source)); err != nil {
			return err
		}
		info, err := source.Stat()
		if err != nil {
			_ = source.Close()
			return err
		}
		stat = statOf(info)
		return nil
	})
	if err != nil && (ctx.Err() != nil || errors.Is(err, errStuck)) {
		return err
	}
	if err != nil {
		// Tried again with every walk.
		p.l.Debug("File %d is not there to be indexed: %s", f.ID, err)
		return nil
	}

	// Counted before, so that a file that takes the server down does so a few times only. This also
	// takes the text of an older version out.
	doc := localindex.Doc{ID: f.ID, Owner: f.OwnerID, Version: f.Version, Stat: stat, Tries: tries + 1}
	if err := x.Put(ctx, doc, ""); err != nil {
		_ = source.Close()
		return err
	}
	var text string
	err = p.apart(ctx, func() (err error) {
		defer source.Close()
		text, err = textextract.Extract(ctx, util.Ext(f.Name), source)
		return err
	})
	switch {
	case errors.Is(err, errStuck):
		return err
	case err == nil, errors.Is(err, textextract.ErrUnsupported):
		doc.Done = true
	case ctx.Err() != nil:
		// The server ends, the file can do nothing for it.
		doc.Tries = tries
		return x.Put(context.WithoutCancel(ctx), doc, "")
	default:
		p.l.Debug("The text of file %d could not be read: %s", f.ID, err)
		text = ""
	}
	return x.Put(ctx, doc, text)
}

// folderOf opens the folder of a file, but nothing a symbolic link leads to. The folder of the storage may lie behind links, what is in it must not. What is stored elsewhere (imported files) must
// have none in its whole path.
func folderOf(root, path string) (dir *os.Root, name string, err error) {
	if root, err = filepath.Abs(root); err != nil {
		return nil, "", err
	}
	if path, err = filepath.Abs(path); err != nil {
		return nil, "", err
	}
	rel, err := filepath.Rel(root, path)
	if err != nil || !filepath.IsLocal(rel) {
		root = filepath.VolumeName(path) + string(filepath.Separator)
		if rel, err = filepath.Rel(root, path); err != nil {
			return nil, "", err
		}
	}

	if dir, err = os.OpenRoot(root); err != nil {
		return nil, "", err
	}
	names := strings.Split(rel, string(filepath.Separator))
	for _, name := range names[:len(names)-1] {
		next, err := openFolder(dir, name)
		_ = dir.Close()
		if err != nil {
			return nil, "", err
		}
		dir = next
	}
	return dir, names[len(names)-1], nil
}

// lstatRegular tells about the file that openRegular would open.
func lstatRegular(root, path string) (os.FileInfo, error) {
	dir, name, err := folderOf(root, path)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	info, err := dir.Lstat(name)
	if err == nil && !info.Mode().IsRegular() {
		err = fmt.Errorf("%q is no regular file", path)
	}
	return info, err
}

// openRegular opens a file, but no device, and only what folderOf finds.
func openRegular(root, path string) (*os.File, error) {
	dir, name, err := folderOf(root, path)
	if err != nil {
		return nil, err
	}
	defer dir.Close()

	before, err := dir.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, fmt.Errorf("%q is no regular file", path)
	}
	f, err := dir.Open(name)
	if err != nil {
		return nil, err
	}
	if opened, err := f.Stat(); err != nil || !os.SameFile(before, opened) {
		_ = f.Close()
		return nil, fmt.Errorf("%q was replaced", path)
	}
	return f, nil
}

// openFolder opens a folder in dir that is no link. A root alone follows those that stay inside of it.
func openFolder(dir *os.Root, name string) (*os.Root, error) {
	before, err := dir.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !before.IsDir() {
		return nil, fmt.Errorf("%q is no folder", name)
	}
	next, err := dir.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	if opened, err := next.Stat("."); err != nil || !os.SameFile(before, opened) {
		_ = next.Close()
		return nil, fmt.Errorf("%q was replaced", name)
	}
	return next, nil
}
