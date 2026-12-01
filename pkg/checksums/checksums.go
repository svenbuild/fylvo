// Package checksums remembers the checksums of the files on local storage policies (Fylvo, off by
// default) and tells when a file has another content though nothing wrote to it. It only reads: no
// file is ever changed, repaired or deleted.
//
// A single background loop walks the files in the order of their ids, one after the other, with long
// pauses. Uploads know nothing of it. Encrypted files are left out: their checksum would tell about
// the content.
package checksums

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime/debug"
	"sync/atomic"
	"time"

	"github.com/cloudreve/Cloudreve/v4/application/dependency"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/cloudreve/Cloudreve/v4/pkg/searcher/localindex"
	"github.com/cloudreve/Cloudreve/v4/pkg/util"
)

const (
	firstDelay = 2 * time.Minute
	walkEvery  = 24 * time.Hour
	readAgain  = 90 * 24 * time.Hour
	// fresh: a file that was written just now may be written again within the precision of its date.
	fresh = time.Minute

	// batchSize is how many files one query asks for: SQLite has one connection for all requests.
	batchSize = 2
	// After a query and after each read there is a pause, many times as long as it took.
	batchPause   = 100 * time.Millisecond
	batchShare   = 50
	readSize     = 256 << 10
	readPause    = 20 * time.Millisecond
	readShare    = 3
	longestPause = 5 * time.Second
	// A query that takes longer tells that others wait for the database, so the pauses get longer.
	slowQuery = 50 * time.Millisecond
	// With less free space on the disk of the checksums nothing is written.
	minSpace = 1 << 30
)

// Variables for the tests.
var (
	poll = 30 * time.Second
	// freeSpace is nil where that is not known.
	freeSpace = localindex.FreeSpace
	// readWait is how long one read may take: a storage that takes longer does not answer.
	readWait = 90 * time.Second
	openFile = func(path string) (*os.File, error) {
		// Opening a pipe would wait for ever.
		if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
			return nil, errors.Join(err, errNotRead)
		}
		return os.Open(path)
	}
)

var (
	errOff     = errors.New("checksums are switched off")
	errNoSpace = errors.New("too little disk space is left for the checksums")
	errStuck   = errors.New("the storage does not answer")
	errNotRead = errors.New("the file could not be read as a whole")
)

type worker struct {
	dep  dependency.Dep
	l    logging.Logger
	path string

	store *store
	// after is the file the walk has come to.
	after    int
	nextWalk time.Time
	pause    time.Duration
	// stuck is closed when a read ends that was given up.
	stuck chan struct{}
	// failed is the last error in the log.
	failed string
}

var (
	// opened is nil while the checksums are switched off.
	opened  atomic.Pointer[store]
	damaged atomic.Bool
)

// Damaged tells if a file is known to be damaged. known is false while nothing is known.
func Damaged() (res, known bool) {
	return damaged.Load(), opened.Load() != nil
}

// Groups returns files of an account that had the same content when they were read.
func Groups(ctx context.Context, owner, limit, files int) ([]Group, error) {
	if s := opened.Load(); s != nil {
		return s.groups(ctx, owner, limit, files)
	}
	return nil, nil
}

// Start starts the background loop. It ends with ctx; the returned channel is closed then.
func Start(ctx context.Context, dep dependency.Dep) <-chan struct{} {
	w := newWorker(dep, filepath.Join(util.RelativePath(util.DataFolder), "checksums.db"))
	ctx = dep.ForkWithLogger(ctx, w.l)
	ctx = context.WithValue(ctx, logging.LoggerCtx{}, w.l)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer w.close()
		for wait := firstDelay; sleep(ctx, wait) == nil; wait = poll {
			w.turn(ctx)
		}
	}()
	return done
}

func newWorker(dep dependency.Dep, path string) *worker {
	return &worker{dep: dep, l: dep.Logger().CopyWithPrefix("[Checksums]"), path: path}
}

func (w *worker) on(ctx context.Context) bool {
	return w.dep.SettingProvider().ChecksumsEnabled(ctx)
}

// turn goes on with the walk, if there is something to do.
func (w *worker) turn(ctx context.Context) {
	if !w.on(ctx) {
		w.close()
		return
	}
	if w.hangs() || time.Now().Before(w.nextWalk) {
		return
	}
	err := w.walk(ctx)
	switch {
	case ctx.Err() != nil:
	case errors.Is(err, errOff):
		w.close()
	case err == nil:
		w.after, w.nextWalk, w.failed = 0, time.Now().Add(walkEvery), ""
	case err.Error() != w.failed:
		w.failed = err.Error()
		w.l.Warning("Stopped for now: %s", err)
	}
}

func (w *worker) close() {
	if w.store != nil {
		opened.Store(nil)
		_ = w.store.db.Close()
	}
	w.store, w.after, w.nextWalk = nil, 0, time.Time{}
}

func (w *worker) walk(ctx context.Context) (err error) {
	defer func() {
		if e := recover(); e != nil {
			w.l.Error("Panic: %v\n%s", e, debug.Stack())
			err = fmt.Errorf("panic: %v", e)
		}
	}()
	if w.store == nil {
		s, err := openStore(w.path)
		if err != nil {
			return err
		}
		w.store = s
		if err := w.report(ctx); err != nil {
			return err
		}
		opened.Store(s)
	}
	for {
		if !w.on(ctx) {
			return errOff
		}
		if err := w.store.room(); err != nil {
			return err
		}
		asked := time.Now()
		files, last, err := w.dep.FileClient().SearchableFiles(ctx, w.after, math.MaxInt, batchSize)
		if err != nil {
			return err
		}
		w.pause = nextPause(w.pause, time.Since(asked))
		if last == 0 {
			if err := w.store.forgetAbove(ctx, w.after); err != nil {
				return err
			}
			return w.report(ctx)
		}
		known, err := w.store.between(ctx, w.after, last)
		if err != nil {
			return err
		}
		for _, f := range files {
			// Go on behind it next time, whatever happens.
			w.after = f.ID
			if err := w.look(ctx, f, known[f.ID]); err != nil {
				if errors.Is(err, errNoSpace) {
					w.after = f.ID - 1
				}
				return err
			}
			delete(known, f.ID)
		}
		for id := range known {
			if err := w.store.forget(ctx, id); err != nil {
				return err
			}
		}
		w.after = last
		if err := sleep(ctx, w.pause); err != nil {
			return err
		}
	}
}

func nextPause(pause, took time.Duration) time.Duration {
	if took <= slowQuery {
		return max(batchPause, batchShare*took)
	}
	return min(max(2*pause, batchShare*took), longestPause)
}

// look reads a file if that is due. A file that cannot be read is no error: it stays as it is.
func (w *worker) look(ctx context.Context, f inventory.SearchableFile, known sum) error {
	same := known.version == f.Version
	if same && !known.damaged && time.Since(time.Unix(known.checked, 0)) < readAgain {
		if known.owner == f.OwnerID {
			return nil
		}
		known.owner = f.OwnerID
		return w.store.save(ctx, known)
	}

	// Nothing is known about another version.
	if !same && known.id != 0 {
		if err := w.store.forget(ctx, f.ID); err != nil {
			return err
		}
	}
	path := util.RelativePath(filepath.FromSlash(f.Source))
	now, err := w.read(ctx, path)
	if err == nil && same && unlike(known, now) {
		// Not because of one bad read.
		now, err = w.read(ctx, path)
	}
	if errors.Is(err, errNotRead) {
		w.l.Debug("Failed to read file %d: %s", f.ID, err)
		return nil
	}
	if err != nil {
		return err
	}

	if err := sleep(ctx, readPause); err != nil {
		return err
	}
	bad := same && unlike(known, now)
	if bad {
		now.hash = known.hash
		if !known.damaged {
			w.l.Warning("File %d of account %d (%q) is damaged: its content changed, but not its size and date. Nothing was changed. Please take it from a backup.",
				f.ID, f.OwnerID, f.Name)
		}
	}
	now.id, now.owner, now.version, now.checked, now.damaged = f.ID, f.OwnerID, f.Version, time.Now().Unix(), bad
	if err := w.store.save(ctx, now); err != nil {
		return err
	}
	if bad != known.damaged {
		return w.report(ctx)
	}
	return nil
}

// unlike tells that the content is another one, though size and date are the same.
func unlike(a, b sum) bool {
	return a.size == b.size && a.date == b.date && !bytes.Equal(a.hash, b.hash)
}

func (w *worker) report(ctx context.Context) error {
	res, err := w.store.anyDamaged(ctx)
	if err == nil {
		damaged.Store(res)
	}
	return err
}

// read reads a file, but does not wait for it for ever: a read from a storage that does not answer
// cannot be stopped. As long as that lasts nothing else is begun.
func (w *worker) read(ctx context.Context, path string) (sum, error) {
	if w.hangs() {
		return sum{}, errStuck
	}
	type answer struct {
		res sum
		err error
	}
	reading, cancel := context.WithCancel(ctx)
	defer cancel()
	answers, ended, alive := make(chan answer, 1), make(chan struct{}), make(chan struct{}, 1)
	go func() {
		defer close(ended)
		defer func() {
			if e := recover(); e != nil {
				answers <- answer{err: fmt.Errorf("%w: panic: %v", errNotRead, e)}
			}
		}()
		res, err := hashFile(reading, path, alive)
		answers <- answer{res, err}
	}()
	last := time.Now()
	tick := time.NewTicker(min(readWait, time.Second))
	defer tick.Stop()
	for {
		var err error
		select {
		case a := <-answers:
			return a.res, a.err
		case <-ctx.Done():
			err = ctx.Err()
		case <-alive:
			last = time.Now()
		case <-tick.C:
			if time.Since(last) > readWait {
				err = errStuck
			} else if !w.on(ctx) {
				err = errOff
			}
		}
		if err != nil {
			w.stuck = ended
			return sum{}, err
		}
	}
}

// hangs tells if a read that was given up has not ended.
func (w *worker) hangs() bool {
	select {
	case <-w.stuck:
		w.stuck = nil
	default:
	}
	return w.stuck != nil
}

func hashFile(ctx context.Context, path string, alive chan<- struct{}) (sum, error) {
	fail := func(err error) (sum, error) { return sum{}, errors.Join(errNotRead, err) }
	f, err := openFile(path)
	if err != nil {
		return fail(err)
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil || time.Since(before.ModTime()).Abs() < fresh {
		return fail(err)
	}
	// From the disk, and without pushing out of memory what others need.
	dropFileCache(f)
	defer dropFileCache(f)

	h, buf := sha256.New(), make([]byte, readSize)
	for size := int64(0); ; {
		start := time.Now()
		n, err := io.ReadFull(f, buf)
		h.Write(buf[:n])
		size += int64(n)
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			after, err := f.Stat()
			if err != nil || size != before.Size() || size != after.Size() || !after.ModTime().Equal(before.ModTime()) {
				return fail(err)
			}
			return sum{size: size, date: after.ModTime().UnixNano(), hash: h.Sum(nil)}, nil
		}
		if err != nil {
			return fail(err)
		}
		select {
		case alive <- struct{}{}:
		default:
		}
		if err := sleep(ctx, min(max(readPause, readShare*time.Since(start)), longestPause)); err != nil {
			return sum{}, err
		}
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}
