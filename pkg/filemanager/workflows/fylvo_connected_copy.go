package workflows

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cloudreve/Cloudreve/v4/application/constants"
	"github.com/cloudreve/Cloudreve/v4/application/dependency"
	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/task"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/connected"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs/dbfs"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/manager"
	"github.com/cloudreve/Cloudreve/v4/pkg/hashid"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/cloudreve/Cloudreve/v4/pkg/queue"
	"github.com/cloudreve/Cloudreve/v4/pkg/serializer"
	"github.com/cloudreve/Cloudreve/v4/pkg/util"
)

// Fylvo: "Copy to" between Fylvo and connected storages, in every direction (Fylvo to a
// connected storage, back, and between connected storages), and "Move everything to
// Fylvo": a whole connected storage into a folder of the account's own files, with what
// others shared with the account in a folder inside it. It only copies: nothing at the
// source is changed, nothing at the target is replaced.
//
// A copy has no bound of entries. The task goes through its sources folder by folder, in
// a fixed order (in each folder its files, then its folders, by name), and holds no more
// than the folders on its way down. It runs in stages: after ConnectedCopyStageFiles files
// or copyStageTime it gives its worker back and is queued again, with the place it reached
// in its state. A task the server ended goes on from there too. Before it copies, it walks
// the same way in stages that only count, for its progress and the room at the target.
// Folders whose names are one at the target get numbered names there, never one folder.
//
// A name that is taken at the target is "already there" when it is a file of the same size
// whose checksum (where both sides tell one) does not say otherwise, and that this run did
// not write itself; else the copy gets "name (2)". So a copy that runs again passes over
// what it copied before.

const (
	// copyMaxNumbers is how many numbered names are tried for a copy whose name is taken.
	copyMaxNumbers = 100
	// copyMaxNotes is how many entries the report names; the rest are counted.
	copyMaxNotes = 100
	// copyMaxExport is the most an exported document may have.
	copyMaxExport = 100 << 20
	// copyListTime is how long the reading of one folder may take.
	copyListTime = 5 * time.Minute
	// copyStageTime is how long one stage copies before the task gives its worker back.
	copyStageTime = 5 * time.Minute
	// copyWaitForSlot is how long a task waits before it tries again for a place.
	copyWaitForSlot = 30 * time.Second

	ProgressTypeCopyCount = "copy_count"
	ProgressTypeCopySize  = "copy_size"

	SummaryKeyConnectedCopy = "connected_copy"
)

// Reasons in the report of a copy.
const (
	CopyNoteSame       = "same"        // a file of that name and size is there already
	CopyNoteLink       = "link"        // a shortcut, or reached through one: not followed
	CopyNoteDuplicate  = "duplicate"   // the provider has several entries of that name
	CopyNoteNoExport   = "no_export"   // a document of the provider that cannot be exported
	CopyNoteChanged    = "changed"     // it changed while it was copied
	CopyNoteFull       = "full"        // no room at the target
	CopyNoteTooLarge   = "too_large"   // larger than the target takes
	CopyNoteNoName     = "no_name"     // no free name at the target
	CopyNoteFailed     = "failed"      // anything else
	CopyNoteNotReached = "not_reached" // a folder could not be read whole
	CopyNoteStopped    = "stopped"     // the task was stopped (cancelled, connection ended)
)

// ConnectedCopyStageFiles is how many files one stage copies at most (a variable for tests).
var ConnectedCopyStageFiles = 2000

// copySlots is how many copy tasks run at once on the server. A task that finds none
// free does not hold a worker of the queue: it is suspended and tries again later.
var copySlots = make(chan struct{}, 2)

// wholeCopies are the storages a "move everything" runs for right now. A second one for
// the same storage waits for the first, and then finds what it copied.
var wholeCopies sync.Map

type (
	ConnectedCopyTask struct {
		*queue.DBTask

		l        logging.Logger
		state    *ConnectedCopyState
		progress queue.Progresses

		stopMu    sync.Mutex
		stop      context.CancelFunc
		halted    bool
		connEnded bool
	}

	ConnectedCopyState struct {
		Uris []string `json:"uris"`
		Dst  string   `json:"dst"`
		// Storage is set for "move everything to Fylvo": that storage is copied whole
		// into the folder Name of Dst, what is shared with the account into the folder
		// Shared inside it.
		Storage string `json:"storage,omitempty"`
		Name    string `json:"name,omitempty"`
		Shared  string `json:"shared,omitempty"`
		// Copied, Skipped and Failed count files; Folders the folders made or found at
		// the target.
		Copied  int `json:"copied"`
		Skipped int `json:"skipped"`
		Failed  int `json:"failed"`
		Folders int `json:"folders"`
		// Notes are the entries the report names, with their reason; NotesLeft counts
		// those beyond copyMaxNotes.
		Notes     []CopyNote `json:"notes,omitempty"`
		NotesLeft int        `json:"notes_left,omitempty"`
		// Missed counts the notes: entries that are not at the target. A file that is
		// there already is counted in Skipped, not named.
		Missed int `json:"missed,omitempty"`
		// Stopped tells why the task ended before its end: CopyNoteStopped, CopyNoteFull.
		Stopped string `json:"stopped,omitempty"`

		// Counted tells that the sources were counted: Files and Bytes there are, Done
		// and DoneBytes of them are done. Needed are the bytes not at the target yet.
		Counted   bool  `json:"counted,omitempty"`
		Files     int64 `json:"files,omitempty"`
		Bytes     int64 `json:"bytes,omitempty"`
		Needed    int64 `json:"needed,omitempty"`
		Done      int64 `json:"done,omitempty"`
		DoneBytes int64 `json:"done_bytes,omitempty"`
		// Where the next stage goes on: At are the folders the copy is in, from the
		// sources down, After the key of the last entry done in the deepest of them (or
		// among the sources), Written the names the copy wrote there.
		At      []CopyStep `json:"at,omitempty"`
		After   string     `json:"after,omitempty"`
		Written []string   `json:"written,omitempty"`
	}

	// CopyStep is a folder the copy is in: its key at the source, its path at the target.
	CopyStep struct {
		Key    string `json:"key"`
		Target string `json:"target"`
	}

	CopyNote struct {
		Path   string `json:"path"`
		Reason string `json:"reason"`
	}
)

func init() {
	queue.RegisterResumableTaskFactory(queue.ConnectedCopyTaskType, NewConnectedCopyTaskFromModel)
}

// NewConnectedCopyTask makes a task that copies the entries at uris into the folder dst.
// The caller has checked the addresses.
func NewConnectedCopyTask(ctx context.Context, uris []string, dst string) (queue.Task, error) {
	return newCopyTask(ctx, &ConnectedCopyState{Uris: uris, Dst: dst})
}

// NewConnectedMoveInTask makes a task that copies the whole connected storage into the
// folder name of the account's own files (made, or taken when it is there), and what is
// shared with the account into the folder shared inside it. The caller has checked that
// the storage is the account's.
func NewConnectedMoveInTask(ctx context.Context, storage, name, shared string) (queue.Task, error) {
	return newCopyTask(ctx, &ConnectedCopyState{Uris: []string{connected.RootURI(storage)}, Dst: "cloudreve://my",
		Storage: storage, Name: name, Shared: shared})
}

func newCopyTask(ctx context.Context, state *ConnectedCopyState) (queue.Task, error) {
	saved, err := json.Marshal(state)
	if err != nil {
		return nil, err
	}
	return &ConnectedCopyTask{DBTask: &queue.DBTask{
		Task: &ent.Task{
			Type:          queue.ConnectedCopyTaskType,
			CorrelationID: logging.CorrelationID(ctx),
			PrivateState:  string(saved),
			PublicState:   &types.TaskPublicState{},
		},
		DirectOwner: inventory.UserFromContext(ctx),
	}}, nil
}

func NewConnectedCopyTaskFromModel(t *ent.Task) queue.Task {
	return &ConnectedCopyTask{DBTask: &queue.DBTask{Task: t}}
}

// Halt stops a running task. What is copied stays; the file under way is dropped.
func (m *ConnectedCopyTask) Halt() {
	m.stopMu.Lock()
	defer m.stopMu.Unlock()
	m.halted = true
	if m.stop != nil {
		m.stop()
	}
}

// connectionEnded stops the task because a connection it uses ended.
func (m *ConnectedCopyTask) connectionEnded() {
	m.stopMu.Lock()
	defer m.stopMu.Unlock()
	m.connEnded = true
	if m.stop != nil {
		m.stop()
	}
}

func (m *ConnectedCopyTask) note(path, reason string) {
	if reason == CopyNoteSame {
		// Counted, not named: the report names what is not at the target.
		return
	}
	m.Lock()
	defer m.Unlock()
	m.state.Missed++
	if len(m.state.Notes) < copyMaxNotes {
		m.state.Notes = append(m.state.Notes, CopyNote{Path: path, Reason: reason})
	} else {
		m.state.NotesLeft++
	}
}

// count changes the counts of the report, or the place of the copy.
func (m *ConnectedCopyTask) count(change func(s *ConnectedCopyState)) {
	m.Lock()
	defer m.Unlock()
	change(m.state)
}

func (m *ConnectedCopyTask) Do(ctx context.Context) (task.Status, error) {
	dep := dependency.FromContext(ctx)
	m.l = dep.Logger()
	state := &ConnectedCopyState{}
	if err := json.Unmarshal([]byte(m.State()), state); err != nil {
		return task.StatusError, fmt.Errorf("failed to unmarshal state: %w", err)
	}
	// The report of the stages before goes on.
	state.Stopped = ""
	m.Lock()
	m.state = state
	m.progress = queue.Progresses{
		ProgressTypeCopyCount: &queue.Progress{Total: state.Files, Current: state.Done},
		ProgressTypeCopySize:  &queue.Progress{Total: state.Bytes, Current: state.DoneBytes},
	}
	m.Unlock()

	ctx, stop := context.WithCancel(ctx)
	defer stop()
	m.stopMu.Lock()
	m.stop = stop
	halted := m.halted
	m.connEnded = false
	m.stopMu.Unlock()
	if halted {
		stop()
	}

	status, err := m.run(ctx, dep)
	m.Lock()
	count, size := m.progress[ProgressTypeCopyCount], m.progress[ProgressTypeCopySize]
	m.state.Files, m.state.Done = atomic.LoadInt64(&count.Total), atomic.LoadInt64(&count.Current)
	m.state.Bytes, m.state.DoneBytes = atomic.LoadInt64(&size.Total), atomic.LoadInt64(&size.Current)
	if saved, merr := json.Marshal(m.state); merr == nil {
		m.Task.PrivateState = string(saved)
	}
	m.Unlock()
	return status, err
}

var errCopyStage = errors.New("the stage is over")

// copyEnd ends the walk of a copy with the task's end.
type copyEnd struct {
	status task.Status
	err    error
}

func (e *copyEnd) Error() string { return fmt.Sprintf("the copy ends: %v", e.err) }

func (m *ConnectedCopyTask) run(ctx context.Context, dep dependency.Dep) (task.Status, error) {
	if ctx.Err() != nil {
		return m.ended(ctx)
	}
	select {
	case copySlots <- struct{}{}:
		defer func() { <-copySlots }()
	default:
		// No place free: the worker is given back, and the task tries again later.
		m.ResumeAfter(copyWaitForSlot)
		return task.StatusSuspending, nil
	}
	if m.state.Storage != "" {
		if _, busy := wholeCopies.LoadOrStore(m.state.Storage, true); busy {
			m.ResumeAfter(copyWaitForSlot)
			return task.StatusSuspending, nil
		}
		defer wholeCopies.Delete(m.state.Storage)
	}

	// The account as it is now: it may have lost the right since the task was made.
	owner := inventory.UserFromContext(ctx)
	if owner == nil {
		return task.StatusError, fmt.Errorf("the task has no owner (%w)", queue.CriticalErr)
	}
	user, err := dep.UserClient().GetLoginUserByID(ctx, owner.ID)
	if err != nil || user.Edges.Group == nil || user.Edges.Group.Permissions == nil ||
		!user.Edges.Group.Permissions.Enabled(int(types.GroupPermissionConnectedStorage)) {
		return task.StatusError, fmt.Errorf("the account may not use connected storages (%w)", queue.CriticalErr)
	}
	ctx = context.WithValue(ctx, inventory.UserCtx{}, user)

	fm := manager.NewFileManager(dep, user)
	defer fm.Recycle()
	sides := &copySides{fm: fm, cm: connected.For(dep), user: user, conns: map[string]*copyConn{},
		sourceFolders: map[string]map[string]bool{}, onEnd: m.connectionEnded, shared: m.state.Shared}
	defer sides.close()

	dst, err := sides.target(ctx, m.state.Dst)
	if err != nil {
		if ctx.Err() != nil {
			return m.ended(ctx)
		}
		return task.StatusError, fmt.Errorf("the target cannot be used: %w (%w)", err, queue.CriticalErr)
	}
	if _, isFylvo := dst.(*fylvoTarget); isFylvo {
		for _, raw := range m.state.Uris {
			if _, _, isConnected, err := connectedAddress(raw); err != nil || !isConnected {
				// Fylvo into Fylvo is the ordinary copy: a folder of the source could be
				// taken as a folder of the target.
				return task.StatusError, fmt.Errorf("files of Fylvo cannot be copied into Fylvo here (%w)", queue.CriticalErr)
			}
		}
	}

	sources, err := m.sources(ctx, sides)
	if err != nil {
		if ctx.Err() != nil {
			return m.ended(ctx)
		}
		return task.StatusError, fmt.Errorf("the storage cannot be used: %w (%w)", err, queue.CriticalErr)
	}
	_, hasRoom := dst.room(ctx)
	w := &copyWalk{m: m, sides: sides, dst: dst, counting: !m.state.Counted, hasRoom: hasRoom,
		resume: m.state.At, after: m.state.After, resuming: true, written: map[string]bool{},
		stageEnd: time.Now().Add(copyStageTime)}
	for _, key := range m.state.Written {
		w.written[key] = true
	}
	err = w.level(ctx, sources, "", 0)
	m.count(func(s *ConnectedCopyState) {
		s.Written = s.Written[:0]
		for key := range w.written {
			s.Written = append(s.Written, key)
		}
	})
	if err == nil && w.counting {
		err = m.counted(ctx, dst)
	}
	return m.walkEnded(ctx, err)
}

// counted ends the count: the copy begins with the next stage, when the target has room
// for what is not there yet.
func (m *ConnectedCopyTask) counted(ctx context.Context, dst copyTarget) error {
	if room, ok := dst.room(ctx); ok && m.state.Needed > room {
		m.count(func(s *ConnectedCopyState) { s.Stopped = CopyNoteFull })
		m.note(m.state.Dst, CopyNoteFull)
		return &copyEnd{task.StatusError, fmt.Errorf("not enough room at the target (%w)", queue.CriticalErr)}
	}
	m.count(func(s *ConnectedCopyState) { s.Counted, s.At, s.After, s.Written = true, nil, "", nil })
	return errCopyStage
}

// walkEnded answers for a walk that returned err.
func (m *ConnectedCopyTask) walkEnded(ctx context.Context, err error) (task.Status, error) {
	var end *copyEnd
	switch {
	case errors.As(err, &end):
		return end.status, end.err
	case ctx.Err() != nil:
		return m.ended(ctx)
	case errors.Is(err, errCopyStage):
		// The next stage goes on where this one ended.
		m.ResumeAfter(0)
		return task.StatusSuspending, nil
	case err != nil:
		return task.StatusError, err
	}
	return task.StatusCompleted, nil
}

// ended answers for a task that was stopped: by its stop button, because a connection
// it uses ended, or because the server ends. In the last case it is resumed when the
// server runs again, where it was.
func (m *ConnectedCopyTask) ended(ctx context.Context) (task.Status, error) {
	m.stopMu.Lock()
	halted, connEnded := m.halted, m.connEnded
	m.stopMu.Unlock()
	switch {
	case halted:
		m.count(func(s *ConnectedCopyState) { s.Stopped = CopyNoteStopped })
		return task.StatusCanceled, nil
	case connEnded:
		m.count(func(s *ConnectedCopyState) { s.Stopped = CopyNoteStopped })
		return task.StatusError, fmt.Errorf("a connected storage of the copy was disconnected (%w)", queue.CriticalErr)
	}
	m.ResumeAfter(0)
	return task.StatusSuspending, nil
}

// copyWalk is one stage of a copy, or of its count: it goes through the sources in their
// order, from where the stage before ended.
type copyWalk struct {
	m     *ConnectedCopyTask
	sides *copySides
	dst   copyTarget
	// counting while the copy only counts; hasRoom when the target tells its room, so the
	// count looks what is there already.
	counting, hasRoom bool
	// resume and after are where the stage before ended (see ConnectedCopyState); resuming
	// while the walk has not passed that place.
	resume   []CopyStep
	after    string
	resuming bool
	// written are the names this copy wrote in the folder it copies files into: a file
	// there of the same name was not there before, so it is never "already there".
	written map[string]bool
	// files and entries this stage went through.
	files, entries int
	stageEnd       time.Time
}

// level copies items, the entries of one folder (or the sources) at the depth, into the
// folder parent of the target.
func (w *copyWalk) level(ctx context.Context, items []*copyItem, parent string, depth int) error {
	// Folders whose names are one at the target (by case, or by signs it does not take)
	// each get their own there, the same in every stage and run.
	taken := map[string]bool{}
	for _, it := range items {
		if it.dir && it.skip == "" {
			name := it.name
			for n := 2; taken[connected.Fold(name)]; n++ {
				name = connected.NumberedName(it.name, n)
			}
			it.name = name
			taken[connected.Fold(name)] = true
		}
	}

	for i, it := range items {
		if w.resuming {
			var step *CopyStep
			if depth < len(w.resume) {
				step = &w.resume[depth]
			}
			switch {
			case step != nil && it.key < step.Key, step == nil && it.key <= w.after:
				// Done in a stage before.
				continue
			case step != nil && it.key == step.Key && it.dir && it.skip == "":
				// The folder the stage before ended in: it is at the target already.
				children, err := w.sides.children(ctx, it, func(string, string) {})
				if ctx.Err() != nil {
					return ctx.Err()
				}
				items[i] = nil
				if err != nil {
					// What it has left is not reached; nothing below it is looked for.
					if !w.counting {
						w.m.note(it.show, CopyNoteNotReached)
					}
					w.resuming = false
					w.done(it, depth)
					continue
				}
				if err := w.into(ctx, it, step.Target, depth, children, true); err != nil {
					return err
				}
				w.resuming = false
				continue
			}
			// Past that place: the folder the stage before ended in is gone.
			w.resuming = false
			if step != nil {
				w.gone(step, depth)
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !w.counting && w.files >= ConnectedCopyStageFiles || w.entries > 0 && time.Now().After(w.stageEnd) {
			return errCopyStage
		}
		// Counted before a folder is entered, so the stage can end on the way down.
		w.entries++
		var err error
		if w.counting {
			err = w.tally(ctx, it, parent, depth)
		} else {
			err = w.entry(ctx, it, parent, depth)
		}
		if err != nil {
			return err
		}
		items[i] = nil
	}
	if w.resuming && depth < len(w.resume) {
		w.resuming = false
		w.gone(&w.resume[depth], depth)
	}
	return nil
}

// gone notes that the folder the stage before ended in is no longer there (by that name):
// what it had left is not copied. Everything before its place is done.
func (w *copyWalk) gone(step *CopyStep, depth int) {
	if !w.counting {
		show := w.m.state.Dst
		if uri, err := fs.NewAnyUriFromString(show); err == nil {
			show = uri.Join(strings.Split(step.Target, "/")...).String()
		}
		w.m.note(show, CopyNoteChanged)
	}
	w.m.count(func(s *ConnectedCopyState) { s.At, s.After = s.At[:depth], step.Key })
}

// tally counts one entry for the progress, and the bytes it needs at the target.
func (w *copyWalk) tally(ctx context.Context, it *copyItem, parent string, depth int) error {
	switch {
	case it.skip != "":
	case it.dir:
		// What cannot be read is reported by the copy.
		children, _ := w.sides.children(ctx, it, func(string, string) {})
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return w.into(ctx, it, w.place(ctx, parent, it.name), depth, children, false)
	default:
		size := max(it.size, 0)
		atomic.AddInt64(&w.m.progress[ProgressTypeCopyCount].Total, 1)
		atomic.AddInt64(&w.m.progress[ProgressTypeCopySize].Total, size)
		if w.hasRoom && size > 0 {
			// A copy that runs again finds its files: they need no room.
			there, err := w.dst.look(ctx, parent, it.name)
			if err == nil && there != nil && !there.dir && there.size == size {
				size = 0
			}
		}
		w.m.count(func(s *ConnectedCopyState) { s.Needed += size })
	}
	w.done(it, depth)
	return ctx.Err()
}

// place is where the copy puts the folder name in the folder parent of the target, as far
// as the count can tell without making it: the first of its numbered names that is free or
// a folder.
func (w *copyWalk) place(ctx context.Context, parent, name string) string {
	for n := 1; w.hasRoom && n <= copyMaxNumbers; n++ {
		candidate := connected.NumberedName(name, n)
		there, err := w.dst.look(ctx, parent, candidate)
		if err != nil || there == nil || there.dir {
			return joinRel(parent, candidate)
		}
	}
	return joinRel(parent, name)
}

// done notes that the entry at the depth is done.
func (w *copyWalk) done(it *copyItem, depth int) {
	w.m.count(func(s *ConnectedCopyState) {
		s.At = s.At[:depth]
		s.After = it.key
	})
}

// into copies children, the entries of the folder it, into its folder target.
func (w *copyWalk) into(ctx context.Context, it *copyItem, target string, depth int, children []*copyItem, resumed bool) error {
	w.m.count(func(s *ConnectedCopyState) {
		s.At = append(s.At[:depth], CopyStep{Key: it.key, Target: target})
		if !resumed {
			s.After = ""
		}
	})
	if !resumed {
		w.written = map[string]bool{}
	}
	if err := w.level(ctx, children, target, depth+1); err != nil {
		return err
	}
	// Its files are done: the names written there are no longer needed.
	w.written = map[string]bool{}
	w.done(it, depth)
	return nil
}

// entry copies one entry into the folder parent of the target.
func (w *copyWalk) entry(ctx context.Context, it *copyItem, parent string, depth int) error {
	m := w.m
	if it.skip != "" {
		if !it.dir {
			m.count(func(s *ConnectedCopyState) { s.Skipped++ })
		}
		m.note(it.show, it.skip)
		w.done(it, depth)
		return nil
	}
	if it.dir {
		children, listErr := w.sides.children(ctx, it, m.note)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if it.shared && listErr == nil && len(children) == 0 {
			// Nothing is shared with the account: no folder for it.
			w.done(it, depth)
			return nil
		}
		made, err := w.dst.folder(ctx, parent, it.name)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			m.l.Warning("Connected copy: the folder %s could not be made: %s", it.show, err)
			m.note(it.show, copyReason(err))
			if copyReason(err) == CopyNoteFull {
				m.count(func(s *ConnectedCopyState) { s.Stopped = CopyNoteFull })
				return &copyEnd{task.StatusError, fmt.Errorf("the target is full (%w)", queue.CriticalErr)}
			}
			w.done(it, depth)
			return nil
		}
		m.count(func(s *ConnectedCopyState) { s.Folders++ })
		if listErr != nil {
			m.note(it.show, CopyNoteNotReached)
		}
		return w.into(ctx, it, made, depth, children, false)
	}

	w.files++
	reason, err := m.copyFile(ctx, w.sides, w.dst, parent, it, w.written)
	if it.conn != nil && it.conn.ctx.Err() != nil {
		// The connection ended: the task ends, even if the watch has not stopped it yet.
		w.sides.onEnd()
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	atomic.AddInt64(&m.progress[ProgressTypeCopyCount].Current, 1)
	switch {
	case err != nil:
		m.count(func(s *ConnectedCopyState) { s.Failed++ })
		why := copyReason(err)
		if why == CopyNoteStopped {
			// Cancelled while the task goes on: a read that stood still for too long.
			why = CopyNoteFailed
		}
		m.note(it.show, why)
		m.l.Warning("Connected copy: %s could not be copied: %s", it.show, err)
		if copyReason(err) == CopyNoteFull {
			// No room for anything more.
			m.count(func(s *ConnectedCopyState) { s.Stopped = CopyNoteFull })
			return &copyEnd{task.StatusError, fmt.Errorf("the target is full (%w)", queue.CriticalErr)}
		}
	case reason == CopyNoteNoName:
		m.count(func(s *ConnectedCopyState) { s.Failed++ })
		m.note(it.show, reason)
	case reason != "":
		m.count(func(s *ConnectedCopyState) { s.Skipped++ })
		m.note(it.show, reason)
	default:
		m.count(func(s *ConnectedCopyState) { s.Copied++ })
	}
	w.done(it, depth)
	return nil
}

// copyFile copies one file into the folder parent of the target. It answers a reason
// when it passed the file over. The target is looked at before the source is opened.
func (m *ConnectedCopyTask) copyFile(ctx context.Context, sides *copySides, dst copyTarget, parent string, it *copyItem, written map[string]bool) (string, error) {
	size := it.size
	var spooled *copySpool
	defer func() {
		if spooled != nil {
			spooled.drop()
		}
	}()
	sizeProgress := m.progress[ProgressTypeCopySize]

	for n := 1; n <= copyMaxNumbers; n++ {
		name := connected.NumberedName(it.name, n)
		key := parent + "/" + connected.Fold(name)
		there, err := dst.look(ctx, parent, name)
		if err != nil {
			return "", err
		}
		if there != nil {
			if !written[key] && !there.dir && it.sameAs(there) {
				// This source is that file: no other source of this run is.
				written[key] = true
				return CopyNoteSame, nil
			}
			continue
		}
		if it.export != "" && spooled == nil {
			// A document of the provider: its length is known only once it is exported.
			if spooled, err = sides.export(ctx, it); err != nil {
				return "", err
			}
			size = spooled.size
			// Its length is part of the work from now on.
			atomic.AddInt64(&sizeProgress.Total, size)
		}
		var (
			body      io.Reader
			closeBody = func() {}
		)
		if spooled != nil {
			if _, err := spooled.file.Seek(0, io.SeekStart); err != nil {
				return "", err
			}
			body = spooled.file
		} else {
			body, size, closeBody, err = sides.open(ctx, it)
			if err != nil {
				return "", err
			}
		}
		counted := &countingReader{r: body, n: &sizeProgress.Current}
		err = dst.write(ctx, parent, name, size, counted)
		closeBody()
		if err != nil {
			// What was read of a try that is not kept is not progress.
			atomic.AddInt64(&sizeProgress.Current, -counted.read)
		}
		if errors.Is(err, errTargetTaken) {
			// Taken in the moment it was written: the next name, with the bytes read anew.
			continue
		}
		if err == nil {
			written[key] = true
		}
		return "", err
	}
	return CopyNoteNoName, nil
}

// sameAs tells whether the file there is this one, copied before: of the same size, with
// no checksum that says otherwise. An exported document has no size before its export,
// and an export need not have the same length twice: it is the one there when it has not
// changed at the provider since that file was written.
func (it *copyItem) sameAs(there *copyThere) bool {
	if it.export != "" {
		return !it.mod.IsZero() && !there.mod.Before(it.mod)
	}
	return there.size == it.size && !(it.sum.value != "" && there.sum.value != "" &&
		it.sum.kind == there.sum.kind && it.sum.value != there.sum.value)
}

// copyReason is the reason in the report for an error.
func copyReason(err error) string {
	switch {
	case errors.Is(err, connected.ErrCopyChanged):
		return CopyNoteChanged
	case errors.Is(err, errExportTooLarge):
		return CopyNoteTooLarge
	case errors.Is(err, context.Canceled):
		return CopyNoteStopped
	}
	var app serializer.AppError
	if !errors.As(err, &app) {
		// An error of a provider, in the words of the API.
		err = connected.Error(context.Background(), err)
	}
	switch {
	case errors.Is(err, fs.ErrInsufficientCapacity):
		return CopyNoteFull
	case errors.Is(err, fs.ErrFileSizeTooBig):
		return CopyNoteTooLarge
	case errors.As(err, &app) && app.Code == serializer.CodeConnectedFull:
		return CopyNoteFull
	case errors.As(err, &app) && app.Code == serializer.CodeFileTooLarge:
		return CopyNoteTooLarge
	}
	return CopyNoteFailed
}

// Progress is a copy of the progress, as it is in this moment.
func (m *ConnectedCopyTask) Progress(ctx context.Context) queue.Progresses {
	m.Lock()
	defer m.Unlock()
	out := make(queue.Progresses, len(m.progress))
	for k, p := range m.progress {
		out[k] = &queue.Progress{
			Total:      atomic.LoadInt64(&p.Total),
			Current:    atomic.LoadInt64(&p.Current),
			Identifier: p.Identifier,
		}
	}
	return out
}

func (m *ConnectedCopyTask) Summarize(hasher hashid.Encoder) *queue.Summary {
	m.Lock()
	defer m.Unlock()
	if m.state == nil {
		state := &ConnectedCopyState{}
		if err := json.Unmarshal([]byte(m.Task.PrivateState), state); err != nil {
			return nil
		}
		m.state = state
	}
	dst := m.state.Dst
	if uri, err := fs.NewUriFromString(dst); err == nil && m.state.Storage != "" {
		dst = uri.Join(connected.CopyName(m.state.Name)).String()
	}
	return &queue.Summary{
		Props: map[string]any{
			SummaryKeySrcMultiple: append([]string(nil), m.state.Uris...),
			SummaryKeyDst:         dst,
			SummaryKeyConnectedCopy: map[string]any{
				// The storage that is moved in whole, which the report offers to disconnect.
				"storage":    m.state.Storage,
				"name":       m.state.Name,
				"copied":     m.state.Copied,
				"skipped":    m.state.Skipped,
				"failed":     m.state.Failed,
				"folders":    m.state.Folders,
				"notes":      append([]CopyNote(nil), m.state.Notes...),
				"notes_left": m.state.NotesLeft,
				"missed":     m.state.Missed,
				"stopped":    m.state.Stopped,
			},
		},
	}
}

type countingReader struct {
	r    io.Reader
	n    *int64
	read int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.read += int64(n)
	atomic.AddInt64(c.n, int64(n))
	return n, err
}

// --- What is copied

type (
	copyItem struct {
		// key orders the entries of a folder for the walk: its files, then its folders,
		// by their names at the source. name is its name at the target, show the address
		// it has at the source, for the report.
		key, name, show string
		dir             bool
		size            int64
		// sum is the checksum the source told when it was listed, "" if none; mod the time
		// it was last changed at a provider.
		sum copySum
		mod time.Time
		// skip is set for an entry that is reported and not copied.
		skip string

		fylvo  fs.File
		conn   *copyConn
		row    *connected.Row
		export string
		// whole marks the root of a storage that is moved in whole, shared the folder of
		// what is shared with its account.
		whole, shared bool
	}

	copySum struct{ kind, value string }

	copyConn struct {
		c    *connected.Conn
		ctx  context.Context
		done func()
	}

	copySides struct {
		fm    manager.FileManager
		cm    *connected.Manager
		user  *ent.User
		conns map[string]*copyConn
		// sourceFolders are the ids of the folders that are copied, per connection: none
		// of them is ever taken as a folder of the target.
		sourceFolders map[string]map[string]bool
		// onEnd is called when a connection the task uses ends.
		onEnd func()
		// shared is the name of the folder for what is shared with the account, when a
		// storage is moved in whole.
		shared string
	}
)

// keyed sets the key of an entry whose name at the source is name.
func (it *copyItem) keyed(name string) *copyItem {
	if it.dir {
		it.key = "1" + name
	} else {
		it.key = "0" + name
	}
	return it
}

func sortItems(items []*copyItem) {
	sort.Slice(items, func(i, j int) bool { return items[i].key < items[j].key })
}

// conn admits the task to a connection, once for its whole run. A connection that ends
// ends the task.
func (s *copySides) conn(ctx context.Context, id string) (*copyConn, error) {
	if c := s.conns[id]; c != nil {
		return c, c.ctx.Err()
	}
	c, opCtx, done, err := s.cm.Use(ctx, s.user.ID, id)
	if err != nil {
		return nil, err
	}
	stopWatch := context.AfterFunc(opCtx, func() {
		if ctx.Err() == nil && s.onEnd != nil {
			s.onEnd()
		}
	})
	cc := &copyConn{c: c, ctx: opCtx, done: func() { stopWatch(); done() }}
	s.conns[id] = cc
	return cc, nil
}

func (s *copySides) close() {
	for _, c := range s.conns {
		c.done()
	}
}

func (s *copySides) markSource(connection, folderID string) {
	if s.sourceFolders[connection] == nil {
		s.sourceFolders[connection] = map[string]bool{}
	}
	s.sourceFolders[connection][folderID] = true
}

// connectedAddress splits an address of a connected storage into its storage and path.
func connectedAddress(raw string) (id, path string, ok bool, err error) {
	uri, err := fs.NewAnyUriFromString(raw)
	if err != nil {
		return "", "", false, err
	}
	if uri.FileSystem() != constants.FileSystemConnected {
		return "", "", false, nil
	}
	path, err = connected.CheckPath(uri.U.Path)
	if err != nil {
		return "", "", true, err
	}
	if uri.U.User != nil {
		id = uri.U.User.Username()
	}
	return id, path, true, nil
}

func joinRel(parent, name string) string {
	switch {
	case parent == "":
		return name
	case name == "":
		return parent
	}
	return parent + "/" + name
}

// sources are what the task copies, in the order of the walk. A source that cannot be
// read is an entry that is reported. Only a storage that is moved in whole and cannot be
// used is an error.
func (m *ConnectedCopyTask) sources(ctx context.Context, sides *copySides) ([]*copyItem, error) {
	if m.state.Storage != "" {
		cc, err := sides.conn(ctx, m.state.Storage)
		if err != nil {
			return nil, err
		}
		root, err := sides.cm.Tree().ResolveNow(cc.ctx, cc.c, "")
		if err != nil {
			return nil, err
		}
		it := &copyItem{name: connected.CopyName(m.state.Name), show: connected.RootURI(m.state.Storage), dir: true,
			conn: cc, row: root, whole: true}
		return []*copyItem{it.keyed("")}, nil
	}
	var items []*copyItem
	for i, raw := range m.state.Uris {
		it, err := sides.source(ctx, raw)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			it = &copyItem{show: raw, dir: true, skip: copyReason(err)}
		}
		// In the order they were chosen, files first.
		items = append(items, it.keyed(fmt.Sprintf("%06d", i)))
	}
	sortItems(items)
	return items, nil
}

// source is one address the task copies, with everything below it.
func (s *copySides) source(ctx context.Context, raw string) (*copyItem, error) {
	id, path, isConnected, err := connectedAddress(raw)
	if err != nil {
		return nil, err
	}
	if !isConnected {
		uri, err := fs.NewUriFromString(raw)
		if err != nil {
			return nil, err
		}
		f, err := s.fm.Get(ctx, uri, dbfs.WithFileEntities(), dbfs.WithRequiredCapabilities(dbfs.NavigatorCapabilityDownloadFile))
		if err != nil {
			return nil, err
		}
		if len(f.Uri(false).Elements()) == 0 {
			// The root of a file system: no source of a copy.
			return nil, fs.ErrPathNotExist
		}
		return &copyItem{name: connected.CopyName(f.DisplayName()), show: raw, dir: f.Type() == types.FileTypeFolder,
			size: f.Size(), fylvo: f}, nil
	}
	cc, err := s.conn(ctx, id)
	if err != nil {
		return nil, err
	}
	if path == "" {
		// The root of a storage: no source of a copy.
		return nil, connected.ErrUnsupported
	}
	row, err := s.cm.Tree().ResolveNow(cc.ctx, cc.c, path)
	if err != nil {
		return nil, err
	}
	if row.ViaLink || row.Link != nil {
		// A shortcut, or something reached through one.
		return &copyItem{show: raw, dir: true, skip: CopyNoteLink}, nil
	}
	it := connectedItem(cc, row)
	it.show = raw
	if it.dir {
		s.markSource(cc.c.ID, row.ContentID())
	}
	return it, nil
}

// children lists the entries of the folder it, in the order of the walk. What cannot be
// read whole is noted; err tells that nothing could be read.
func (s *copySides) children(ctx context.Context, it *copyItem, note func(string, string)) ([]*copyItem, error) {
	var items []*copyItem
	if it.fylvo != nil {
		ctx, cancel := context.WithTimeout(ctx, copyListTime)
		defer cancel()
		err := s.fm.Walk(ctx, it.fylvo.Uri(false), 1, func(f fs.File, level int) error {
			if level == 0 {
				return nil
			}
			child := &copyItem{name: connected.CopyName(f.DisplayName()), show: f.Uri(false).String(),
				dir: f.Type() == types.FileTypeFolder, size: f.Size(), fylvo: f}
			if f.IsSymbolic() {
				child.skip = CopyNoteLink
			}
			items = append(items, child.keyed(f.DisplayName()))
			return nil
		}, dbfs.WithFileEntities(), dbfs.WithRequiredCapabilities(dbfs.NavigatorCapabilityDownloadFile))
		if err != nil {
			if len(items) == 0 {
				return nil, err
			}
			// The bound of a walk of the account's group: the rest is not reached.
			note(it.show, CopyNoteNotReached)
		}
		sortItems(items)
		return items, nil
	}

	cc := it.conn
	ctx, cancel := context.WithTimeout(cc.ctx, copyListTime)
	defer cancel()
	var (
		rows    []*connected.Row
		omitted int
		err     error
	)
	if it.shared {
		rows, omitted, err = s.cm.Tree().Shared(ctx, cc.c)
		for _, r := range rows {
			// For the report: shown inside the folder they are copied into.
			r.Path = joinRel(it.row.Path, r.Path)
		}
	} else {
		rows, omitted, err = s.cm.Tree().Children(ctx, cc.c, it.row)
	}
	if err != nil {
		return nil, err
	}
	if omitted > 0 {
		note(it.show, CopyNoteNotReached)
	}
	for _, r := range rows {
		items = append(items, connectedItem(cc, r))
	}
	sortItems(items)
	if it.whole && cc.c.Shares() {
		// What is shared with the account, after everything of its own.
		name := connected.CopyName(s.shared)
		shared := &copyItem{key: "2", name: name, show: connectedShow(cc.c.ID, name), dir: true,
			conn: cc, row: &connected.Row{Path: name}, shared: true}
		items = append(items, shared)
	}
	return items, nil
}

// connectedItem is an entry of a connected storage, as it is copied.
func connectedItem(cc *copyConn, r *connected.Row) *copyItem {
	it := &copyItem{name: connected.CopyName(r.Name), show: connectedShow(cc.c.ID, r.Path), dir: r.IsDir, size: r.Size,
		sum: copySum{kind: cc.c.Provider, value: r.Hash}, mod: r.ModTime, conn: cc, row: r}
	switch {
	case r.Unsupported != "":
		it.skip = CopyNoteDuplicate
	case r.Link != nil:
		it.skip = CopyNoteLink
	case r.Native != "":
		formats := connected.ExportFormats[r.Native]
		if len(formats) == 0 {
			it.skip = CopyNoteNoExport
		} else {
			it.export = formats[0]
			it.name = connected.CopyName(connected.ExportName(r.Name, r.Native, it.export))
			it.size, it.sum = -1, copySum{}
		}
	}
	return it.keyed(r.Name)
}

func connectedShow(id, path string) string {
	uri, err := fs.NewAnyUriFromString(connected.RootURI(id))
	if err != nil || path == "" {
		return connected.RootURI(id)
	}
	return uri.Join(strings.Split(path, "/")...).String()
}

var errExportTooLarge = errors.New("the exported document is too large")

// open opens the bytes of a file to copy, with their size.
func (s *copySides) open(ctx context.Context, it *copyItem) (io.Reader, int64, func(), error) {
	if it.fylvo != nil {
		if it.fylvo.Size() == 0 && it.fylvo.PrimaryEntityID() == 0 {
			// An empty file that never had content.
			return bytes.NewReader(nil), 0, func() {}, nil
		}
		es, err := s.fm.GetEntitySource(ctx, it.fylvo.PrimaryEntityID())
		if err != nil {
			return nil, 0, nil, err
		}
		return es, it.fylvo.Size(), func() { _ = es.Close() }, nil
	}
	cc := it.conn
	if err := cc.ctx.Err(); err != nil {
		return nil, 0, nil, err
	}
	r, err := s.cm.OpenCopy(cc.ctx, cc.c, it.row)
	if err != nil {
		return nil, 0, nil, err
	}
	if r.Size() == 0 {
		// Nothing to read, but the file is checked all the same.
		if _, err := io.Copy(io.Discard, r); err != nil {
			_ = r.Close()
			return nil, 0, nil, err
		}
		_ = r.Close()
		return bytes.NewReader(nil), 0, func() {}, nil
	}
	return r, r.Size(), func() { _ = r.Close() }, nil
}

type copySpool struct {
	file *os.File
	size int64
}

func (s *copySpool) drop() {
	_ = s.file.Close()
	_ = os.Remove(s.file.Name())
}

// export takes a document of the provider in whole into the installation's temporary
// folder, checked against the version it was exported in.
func (s *copySides) export(ctx context.Context, it *copyItem) (*copySpool, error) {
	cc := it.conn
	if err := cc.ctx.Err(); err != nil {
		return nil, err
	}
	body, err := s.cm.OpenExport(cc.ctx, cc.c, it.row, it.export)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	dir := util.DataPath(dependency.FromContext(ctx).SettingProvider().TempPath(ctx))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	tmp, err := os.CreateTemp(dir, "fylvo-copy-")
	if err != nil {
		return nil, err
	}
	spool := &copySpool{file: tmp}
	n, err := io.Copy(tmp, io.LimitReader(body, copyMaxExport+1))
	if err == nil && n > copyMaxExport {
		err = errExportTooLarge
	}
	if err != nil {
		spool.drop()
		return nil, err
	}
	spool.size = n
	return spool, nil
}

// --- Where it is copied to

var errTargetTaken = errors.New("the name was taken in the moment it was written")

type (
	copyTarget interface {
		// folder makes the folder name in the folder parent (paths below the target),
		// or takes the one there, and returns its path.
		folder(ctx context.Context, parent, name string) (string, error)
		// look tells what is at name in the folder parent; nil if nothing.
		look(ctx context.Context, parent, name string) (*copyThere, error)
		// write stores a new file; errTargetTaken if the name is taken.
		write(ctx context.Context, parent, name string, size int64, body io.Reader) error
		// room is how much the target takes yet, if it says.
		room(ctx context.Context) (int64, bool)
	}

	copyThere struct {
		dir  bool
		size int64
		sum  copySum
		mod  time.Time
	}
)

func (s *copySides) target(ctx context.Context, raw string) (copyTarget, error) {
	id, path, isConnected, err := connectedAddress(raw)
	if err != nil {
		return nil, err
	}
	if isConnected {
		if !connected.Writes() {
			return nil, connected.ErrUnsupported
		}
		cc, err := s.conn(ctx, id)
		if err != nil {
			return nil, err
		}
		row, err := s.cm.Tree().ResolveNow(cc.ctx, cc.c, path)
		if err != nil {
			return nil, err
		}
		if !row.Enterable() || row.ViaLink || row.Link != nil {
			return nil, connected.ErrUnsupported
		}
		return &connectedTarget{s: s, cc: cc, base: path}, nil
	}
	uri, err := fs.NewUriFromString(raw)
	if err != nil {
		return nil, err
	}
	if uri.FileSystem() != constants.FileSystemMy {
		// Only into the account's own files: they count against its own room.
		return nil, fs.ErrPathNotExist
	}
	folder, err := s.fm.Get(ctx, uri, dbfs.WithRequiredCapabilities(dbfs.NavigatorCapabilityUploadFile))
	if err != nil {
		return nil, err
	}
	if folder.Type() != types.FileTypeFolder {
		return nil, fs.ErrPathNotExist
	}
	return &fylvoTarget{s: s, base: folder.Uri(false)}, nil
}

type fylvoTarget struct {
	s    *copySides
	base *fs.URI
}

func (t *fylvoTarget) at(parent, name string) *fs.URI {
	uri := t.base
	if parent != "" {
		uri = uri.Join(strings.Split(parent, "/")...)
	}
	return uri.Join(name)
}

func (t *fylvoTarget) folder(ctx context.Context, parent, name string) (string, error) {
	for n := 1; n <= copyMaxNumbers; n++ {
		candidate := connected.NumberedName(name, n)
		there, err := t.look(ctx, parent, candidate)
		if err != nil {
			return "", err
		}
		if there != nil && there.dir {
			return joinRel(parent, candidate), nil
		}
		if there != nil {
			continue
		}
		if _, err := t.s.fm.Create(ctx, t.at(parent, candidate), types.FileTypeFolder); err != nil {
			if errors.Is(err, fs.ErrFileExisted) {
				// Taken in this moment, or by another spelling of the name: the next one.
				continue
			}
			return "", err
		}
		return joinRel(parent, candidate), nil
	}
	return "", errors.New("no free name for the folder")
}

func (t *fylvoTarget) look(ctx context.Context, parent, name string) (*copyThere, error) {
	f, err := t.s.fm.Get(ctx, t.at(parent, name))
	if err != nil {
		if ent.IsNotFound(err) || errors.Is(err, fs.ErrPathNotExist) {
			return nil, nil
		}
		var app serializer.AppError
		if errors.As(err, &app) && app.Code == serializer.CodeParentNotExist {
			return nil, nil
		}
		return nil, err
	}
	return &copyThere{dir: f.Type() == types.FileTypeFolder, size: f.Size(), mod: f.UpdatedAt()}, nil
}

func (t *fylvoTarget) write(ctx context.Context, parent, name string, size int64, body io.Reader) error {
	_, err := t.s.fm.Update(ctx, &fs.UploadRequest{
		Props: &fs.UploadProps{Uri: t.at(parent, name), Size: size},
		File:  io.NopCloser(body),
	}, fs.WithNoEntityType())
	if errors.Is(err, fs.ErrFileExisted) {
		return errTargetTaken
	}
	return err
}

func (t *fylvoTarget) room(ctx context.Context) (int64, bool) {
	c, err := t.s.fm.Capacity(ctx)
	if err != nil || c.Total <= 0 {
		return 0, false
	}
	return max(c.Total-c.Used, 0), true
}

type connectedTarget struct {
	s    *copySides
	cc   *copyConn
	base string
}

func (t *connectedTarget) path(parent, name string) string {
	return joinRel(joinRel(t.base, parent), name)
}

func (t *connectedTarget) folder(ctx context.Context, parent, name string) (string, error) {
	sources := t.s.sourceFolders[t.cc.c.ID]
	for n := 1; n <= copyMaxNumbers; n++ {
		candidate := connected.NumberedName(name, n)
		row, err := t.s.cm.CreateEntry(t.cc.ctx, t.cc.c, t.path(parent, candidate), true, false)
		var app serializer.AppError
		if errors.As(err, &app) && (app.Code == serializer.CodeObjectExist || app.Code == serializer.CodeNameCaseTaken) {
			continue
		}
		if err != nil {
			return "", err
		}
		if !row.IsDir || sources[row.ContentID()] {
			// Not a folder, or a folder that is being copied: nothing is put into what
			// is read.
			continue
		}
		return joinRel(parent, candidate), nil
	}
	return "", errors.New("no free name for the folder")
}

func (t *connectedTarget) look(ctx context.Context, parent, name string) (*copyThere, error) {
	row, err := t.s.cm.Tree().ResolveNow(t.cc.ctx, t.cc.c, t.path(parent, name))
	switch {
	case errors.Is(err, connected.ErrNotFound):
		return nil, nil
	case errors.Is(err, connected.ErrAmbiguous):
		// Several entries of that name: taken, and none of them is the copy.
		return &copyThere{size: -2}, nil
	case err != nil:
		return nil, err
	}
	if row.Link != nil || row.Native != "" {
		return &copyThere{size: -2}, nil
	}
	return &copyThere{dir: row.IsDir, size: row.Size, sum: copySum{kind: t.cc.c.Provider, value: row.Hash}, mod: row.ModTime}, nil
}

func (t *connectedTarget) write(ctx context.Context, parent, name string, size int64, body io.Reader) error {
	_, err := t.s.cm.Save(t.cc.ctx, t.cc.c, connected.UploadRequest{Path: t.path(parent, name), Size: size}, body)
	var app serializer.AppError
	if errors.As(err, &app) && (app.Code == serializer.CodeObjectExist || app.Code == serializer.CodeNameCaseTaken) {
		return errTargetTaken
	}
	return err
}

func (t *connectedTarget) room(ctx context.Context) (int64, bool) { return 0, false }
