package dbfs

import (
	"context"
	"errors"

	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/cloudreve/Cloudreve/v4/pkg/serializer"
)

// Fylvo: a change can name the file it means. An address with an expected id stands for that
// file only: when another one is there now, the address is refused with 40915 and the others
// are done. A file is read before its lock; one that changed in between (ensureConsistency) is
// refused the same way. A file that was moved or renamed is not followed.

// ErrOtherFile is the answer for an address another file took since the client listed it.
var ErrOtherFile = serializer.NewError(serializer.CodeOtherFile, "Another file is at this address now", nil)

type (
	expectedIDsCtx      struct{}
	expectedVersionsCtx struct{}
)

// ExpectedIDs are the ids of files by the address they are expected at.
type ExpectedIDs map[string]int

// Expect adds an address. An address with two different ids fits no file.
func (e ExpectedIDs) Expect(uri *fs.URI, id int) {
	key := expectedKey(uri)
	if before, ok := e[key]; ok && before != id {
		id = -1
	}
	e[key] = id
}

// expectedKey names an address by what it leads to, however it is escaped.
func expectedKey(uri *fs.URI) string {
	return string(uri.FileSystem()) + "\x00" + uri.ID("") + "\x00" + uri.Path()
}

// WithExpectedIDs returns a context in which a rename, move, copy, deletion, restore or change
// of metadata only touches the files expected at their addresses.
func WithExpectedIDs(ctx context.Context, ids ExpectedIDs) context.Context {
	return context.WithValue(ctx, expectedIDsCtx{}, ids)
}

// WithExpectedVersions returns a context in which a deletion only takes the files that have the
// expected version (the id of their entity), by address. Another one is refused with 40076.
func WithExpectedVersions(ctx context.Context, versions ExpectedIDs) context.Context {
	return context.WithValue(ctx, expectedVersionsCtx{}, versions)
}

func expectedIDs(ctx context.Context) ExpectedIDs {
	ids, _ := ctx.Value(expectedIDsCtx{}).(ExpectedIDs)
	return ids
}

func expectedVersions(ctx context.Context) ExpectedIDs {
	versions, _ := ctx.Value(expectedVersionsCtx{}).(ExpectedIDs)
	return versions
}

// getExpectedFile is getFileByPath for a file that is going to be changed.
func (f *DBFS) getExpectedFile(ctx context.Context, navigator Navigator, path *fs.URI) (*File, error) {
	file, err := f.getFileByPath(ctx, navigator, path)
	if err != nil {
		return nil, err
	}

	key := expectedKey(path)
	if id, ok := expectedIDs(ctx)[key]; ok && (file == nil || file.ID() != id) {
		return nil, ErrOtherFile
	}
	if version, ok := expectedVersions(ctx)[key]; ok && (file == nil || file.PrimaryEntityID() != version) {
		return nil, fs.ErrStaleVersion
	}
	return file, nil
}

// changedFiles are files, by id, that changed after they were read, with the answer for a client
// that named them. It is the cause of an ErrModified.
type changedFiles map[int]error

func (c changedFiles) Error() string {
	return "files have been modified before lock acquisition"
}

// keepUnchanged takes the files a client named, and err says have changed, out of targets and
// adds their answers to ae. addresses are those of the targets. When anything else changed, as
// the destination or a file without an id, err stays the answer to everything. So it does in
// folders of somebody else: who took a right away and changed a file in one go has the last word.
func (f *DBFS) keepUnchanged(ctx context.Context, err error, targets []*File, addresses map[*File]*fs.URI, ae *serializer.AggregateError, others ...*File) ([]*File, error) {
	var changed changedFiles
	if !errors.As(err, &changed) {
		return targets, err
	}
	for _, file := range append(others, targets...) {
		if file.OwnerID() != f.user.ID {
			return nil, err
		}
	}

	rest := make([]*File, 0, len(targets))
	refused := make(map[*File]error)
	known := make(map[int]bool)
	for _, target := range targets {
		answer, isChanged := changed[target.ID()]
		known[target.ID()] = true
		key := expectedKey(addresses[target])
		_, hasID := expectedIDs(ctx)[key]
		_, hasVersion := expectedVersions(ctx)[key]
		switch {
		case !isChanged, answer == fs.ErrStaleVersion && !hasVersion:
			rest = append(rest, target)
		case answer == ErrOtherFile && !hasID:
			return nil, err
		default:
			refused[target] = answer
		}
	}
	for id := range changed {
		if !known[id] {
			return nil, err
		}
	}
	for target, answer := range refused {
		ae.Add(addresses[target].String(), answer)
	}
	return rest, nil
}
