// Package alerts tells the admins when the server needs help: in the news of the web app and by
// mail when one can be sent. Each problem is told once until it is solved.
package alerts

import (
	"encoding/json"
	"os"
	"sort"
	"sync"
	"time"
)

type (
	Kind string
	// State is what a check found. Unknown changes nothing.
	State int

	Alert struct {
		Kind  Kind
		Since time.Time
	}

	// entry is kept after its problem is solved, so that one that comes and goes is told once a
	// day at most.
	entry struct {
		Since time.Time `json:"since"` // when it was told
		Open  bool      `json:"open"`
		// Back: it came back within that day. It is open, and told when the day is over.
		Back bool `json:"back,omitempty"`
		// Seen is when its last error was seen, for what only the next error shows.
		Seen time.Time `json:"seen,omitzero"`
		// Mailed: handed over to the queue of mails.
		Mailed bool `json:"mailed,omitempty"`
	}

	book struct {
		path string

		mu      sync.Mutex
		entries map[Kind]*entry
		unsaved bool
	}
)

const (
	Disk     Kind = "disk"
	Queue    Kind = "queue"
	Database Kind = "database"
	Mail     Kind = "mail"
	// Checksum: a file is damaged, see pkg/checksums.
	Checksum Kind = "checksum"

	tellAgainAfter = 24 * time.Hour
	seenEvery      = time.Hour
	unsavedWaits   = time.Hour
)

const (
	Unknown State = iota
	Fine
	Broken
)

// openBook reads what was told before the restart.
func openBook(path string) *book {
	b := &book{path: path, entries: map[Kind]*entry{}}
	if content, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(content, &b.entries)
	}
	if b.entries == nil {
		b.entries = map[Kind]*entry{}
	}
	for kind, e := range b.entries {
		if e == nil {
			delete(b.entries, kind)
		}
	}
	return b
}

// note takes the result of a check and returns whether the problem is new.
func (b *book) note(kind Kind, state State, now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	e, told := b.entries[kind], false
	if e == nil {
		if state != Broken {
			return false
		}
		e = &entry{}
		b.entries[kind] = e
	}
	switch {
	case state == Fine && e.Open:
		e.Open, e.Back = false, false
		b.unsaved = true
	case state == Broken && (!e.Open || e.Back):
		back := now.Sub(e.Since) < tellAgainAfter
		if !back {
			e.Since, e.Mailed, told = now.UTC(), false, true
		}
		b.unsaved = b.unsaved || !e.Open || !back
		e.Open, e.Back = true, back
	}
	if b.unsaved {
		b.unsaved = b.save() != nil
	}
	return told
}

// due tells whether the problem is to be mailed. What cannot be noted on the disk waits for an
// hour: a server that is started again and again must not mail it each time.
func (b *book) due(kind Kind, now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.entries[kind]
	return e != nil && e.Open && !e.Mailed && (!b.unsaved || now.Sub(e.Since) >= unsavedWaits)
}

func (b *book) mailed(kind Kind) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.entries[kind].Mailed = true
	b.unsaved = b.save() != nil
}

// saw notes when the last error of an open problem was, for the next start.
func (b *book) saw(kind Kind, at time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if e := b.entries[kind]; e != nil && e.Open && at.Sub(e.Seen) >= seenEvery {
		e.Seen = at.UTC()
		b.unsaved = b.save() != nil
	}
}

func (b *book) save() error {
	content, err := json.Marshal(b.entries)
	if err != nil {
		return err
	}
	if err := os.WriteFile(b.path+".new", content, 0600); err != nil {
		return err
	}
	return os.Rename(b.path+".new", b.path)
}

// open lists the problems that are not solved, the newest first.
func (b *book) open() []Alert {
	b.mu.Lock()
	defer b.mu.Unlock()
	var res []Alert
	for kind, e := range b.entries {
		if e.Open {
			res = append(res, Alert{Kind: kind, Since: e.Since})
		}
	}
	sort.Slice(res, func(i, j int) bool { return res[i].Since.After(res[j].Since) })
	return res
}

func (b *book) isOpen(kind Kind) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.entries[kind]
	return e != nil && e.Open
}

// diskState says when the disk is nearly full: less than 5 percent and less than 20 GB are free.
// It is fine again only with half as much more, so that it does not go back and forth.
func diskState(free, total uint64) State {
	if total == 0 {
		return Unknown
	}
	limit := min(total/20, 20<<30)
	switch {
	case free < limit:
		return Broken
	case free >= limit+limit/2:
		return Fine
	}
	return Unknown
}

// finished is a task that came to an end.
type finished struct {
	kind   string
	failed bool
	at     time.Time
}

const (
	tasksFailing = 10
	tasksRecent  = 24 * time.Hour
)

// queueState looks at the last tasks, the newest first: the last ten of one kind failed, one of
// them within a day.
func queueState(tasks []finished, now time.Time) State {
	type streak struct {
		failed int
		ended  bool
	}
	streaks := map[string]*streak{}
	for _, t := range tasks {
		s := streaks[t.kind]
		if s == nil {
			s = &streak{ended: now.Sub(t.at) > tasksRecent}
			streaks[t.kind] = s
		}
		s.ended = s.ended || !t.failed
		if !s.ended {
			s.failed++
		}
		if s.failed >= tasksFailing {
			return Broken
		}
	}
	return Fine
}

// databaseState: the database did not answer for a while, or reported damage or a disk error
// within the last hour. It is fine after a day without one.
func databaseState(failingFor, sinceError time.Duration) State {
	switch {
	case failingFor >= 5*time.Minute || sinceError < time.Hour:
		return Broken
	case failingFor == 0 && sinceError >= tasksRecent:
		return Fine
	}
	return Unknown
}
