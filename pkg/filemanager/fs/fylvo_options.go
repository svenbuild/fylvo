package fs

import (
	"fmt"
	"time"
)

// WithModifiedAt gives a new folder this date as creation and change date instead of now.
// Fylvo: the import of an existing folder uses it to keep the dates of the folders on disk.
func WithModifiedAt(t time.Time) Option {
	return OptionFunc(func(o *FsOption) {
		if !t.IsZero() {
			o.ModifiedAt = &t
		}
	})
}

// WithCopyName gives the copy of a single file or folder another name than its source.
// Fylvo: a WebDAV COPY names its destination. Copying under the old name first and renaming
// after failed whenever the destination folder already held that name, as in a copy within
// the same folder.
func WithCopyName(name string) Option {
	return OptionFunc(func(o *FsOption) {
		o.CopyName = name
	})
}

// What MoveOrCopy does with a name the destination already holds.
const (
	ConflictKeepBoth = "keep_both"
	ConflictSkip     = "skip"
	ConflictReplace  = "replace"
)

// WithOnConflict resolves names that are taken in the destination of MoveOrCopy: keep_both
// numbers the new one, skip leaves it where it is, replace moves the old file to the trash.
// Folders never replace and are never replaced, they keep both. Empty fails as before.
func WithOnConflict(resolution string) Option {
	return OptionFunc(func(o *FsOption) {
		o.OnConflict = resolution
	})
}

// WithReplaceNames limits ConflictReplace to the names the user was asked about. Any other name
// that is taken fails the whole action with a NameTakenError. Nil is no limit.
func WithReplaceNames(names []string) Option {
	return OptionFunc(func(o *FsOption) {
		o.ReplaceNames = names
	})
}

// WithReportConflicts makes MoveOrCopy answer taken names with a NameTakenError, before
// anything is changed, unless WithOnConflict resolves them.
func WithReportConflicts(b bool) Option {
	return OptionFunc(func(o *FsOption) {
		o.ReportConflicts = b
	})
}

// NameTakenError lists the names that are taken in the destination (the first 3000) and how many
// there are.
type NameTakenError struct {
	Names []string `json:"names"`
	Total int      `json:"total"`
}

func (e *NameTakenError) Error() string {
	return fmt.Sprintf("%d names are taken in the destination", e.Total)
}

// ResponseData hands the names to the client, see serializer.ErrWithDetails.
func (e *NameTakenError) ResponseData() any { return e }
