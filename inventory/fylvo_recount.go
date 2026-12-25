package inventory

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"
)

// storageChanges counts the changes of files whose size is added to or taken off the used storage of
// their owner in a step of its own: those that began, and those that are through both steps.
var storageChanges struct{ begun, ended atomic.Int64 }

// recountPatience is how long a recount of the used storage waits for a moment without such a change.
var recountPatience = 5 * time.Second

// BeginStorageChange is called before files are changed whose size is applied to the used storage
// afterwards, and what it returns once that is done. A recount in between would count the change twice.
func BeginStorageChange() (done func()) {
	storageChanges.begun.Add(1)
	return func() { storageChanges.ended.Add(1) }
}

// recounting: one recount at a time, so that none takes the corrected number of another for the one it began with.
var recounting sync.Mutex

// errStorageBusy: nothing is stored then, the number before stays.
var errStorageBusy = errors.New("files are changed all the time, try again later")

// recountStorage adds up the files with sum and stores the result with store, and does so again when files were
// changed in between. store refuses (false) when the number is another one than before sum: an upload adds its
// size together with its file.
func recountStorage(ctx context.Context, sum func() (int64, error), store func(int64) (bool, error)) (int64, error) {
	recounting.Lock()
	defer recounting.Unlock()
	for end := time.Now().Add(recountPatience); ; time.Sleep(5 * time.Millisecond) {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		if time.Now().After(end) {
			return 0, errStorageBusy
		}
		// Everything that began is through, and nothing began since then.
		ended := storageChanges.ended.Load()
		quiet := func() bool { return storageChanges.begun.Load() == ended }
		if !quiet() {
			continue
		}
		total, err := sum()
		if err != nil {
			return 0, err
		}
		if !quiet() {
			continue
		}
		// A change that begins only now is not in the sum, and its size is applied after this.
		if stored, err := store(total); err != nil || stored {
			return total, err
		}
	}
}
