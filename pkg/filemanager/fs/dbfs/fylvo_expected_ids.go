package dbfs

import (
	"context"
	"errors"

	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/cloudreve/Cloudreve/v4/pkg/serializer"
	"github.com/samber/lo"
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

// getExpectedFile is getFileByPath for a file that is going to be changed.
func (f *DBFS) getExpectedFile(ctx context.Context, navigator Navigator, path *fs.URI) (*File, error) {
	file, err := f.getFileByPath(ctx, navigator, path)
	if err != nil {
		return nil, err
	}

	if id, ok := expectedIDs(ctx)[expectedKey(path)]; ok && (file == nil || file.ID() != id) {
		return nil, ErrOtherFile
	}
	return file, nil
}

// changedFiles are the ids of files that changed, or lie in something that changed, after they
// were read. It is the cause of an ErrModified.
type changedFiles map[int]bool

func (c changedFiles) Error() string {
	return "files have been modified before lock acquisition"
}

// staleAddresses are the addresses of files that have another version than the expected one.
type staleAddresses []*fs.URI

func (s staleAddresses) Error() string {
	return "files have another version now"
}

// checkVersions reads the files with an expected version again, under their locks: a version
// saved before the lock is seen, one saved later needs the lock. What was refused before is left out.
func (f *DBFS) checkVersions(ctx context.Context, path []*fs.URI, refused *serializer.AggregateError, capabilities ...NavigatorCapability) error {
	versions, _ := ctx.Value(expectedVersionsCtx{}).(ExpectedIDs)
	var stale staleAddresses
	for _, p := range path {
		version, ok := versions[expectedKey(p)]
		if _, done := refused.Raw()[p.String()]; !ok || done {
			continue
		}
		navigator, err := f.getNavigator(ctx, p, capabilities...)
		if err != nil {
			return err
		}
		file, err := f.getExpectedFile(ctx, navigator, p)
		if err != nil {
			return err
		}
		if file.PrimaryEntityID() != version {
			stale = append(stale, p)
		}
	}
	if len(stale) > 0 {
		return stale
	}
	return nil
}

// refuseChanged takes the addresses out of path whose expected file err names as changed.
func refuseChanged(ctx context.Context, path []*fs.URI, err error) (rest, refused []*fs.URI) {
	var changed changedFiles
	errors.As(err, &changed)
	for _, p := range path {
		if id, ok := expectedIDs(ctx)[expectedKey(p)]; ok && changed[id] {
			refused = append(refused, p)
		} else {
			rest = append(rest, p)
		}
	}
	return rest, refused
}

// eachExpected runs a change of path. Nothing was done when a file changed before it was locked:
// its address is refused and the change runs again for the others.
func eachExpected(ctx context.Context, path []*fs.URI, run func(path []*fs.URI) error) error {
	ae := serializer.NewAggregateError()
	for {
		err := run(path)
		rest, refused := refuseChanged(ctx, path, err)
		for _, p := range refused {
			ae.Add(p.String(), ErrOtherFile)
		}
		var stale staleAddresses
		if errors.As(err, &stale) {
			rest, refused = lo.Without(path, stale...), stale
			for _, p := range stale {
				ae.Add(p.String(), fs.ErrStaleVersion)
			}
		}
		if len(refused) > 0 && len(rest) > 0 {
			path = rest
			continue
		}
		if len(refused) == 0 && err != nil && !ae.Merge(err) {
			return err
		}
		return ae.Aggregate()
	}
}

func (f *DBFS) SoftDelete(ctx context.Context, path ...*fs.URI) error {
	return eachExpected(ctx, path, func(path []*fs.URI) error { return f.softDelete(ctx, path...) })
}

func (f *DBFS) Delete(ctx context.Context, path []*fs.URI, opts ...fs.Option) (stale []fs.Entity, diff *fs.IndexDiff, err error) {
	err = eachExpected(ctx, path, func(path []*fs.URI) (err error) {
		stale, diff, err = f.delete(ctx, path, opts...)
		return err
	})
	return stale, diff, err
}

func (f *DBFS) MoveOrCopy(ctx context.Context, path []*fs.URI, dst *fs.URI, isCopy bool, opts ...fs.Option) (diff *fs.IndexDiff, err error) {
	err = eachExpected(ctx, path, func(path []*fs.URI) (err error) {
		diff, err = f.moveOrCopy(ctx, path, dst, isCopy, opts...)
		return err
	})
	return diff, err
}

func (f *DBFS) PatchMetadata(ctx context.Context, path []*fs.URI, metas ...fs.MetadataPatch) error {
	return eachExpected(ctx, path, func(path []*fs.URI) error { return f.patchMetadata(ctx, path, metas...) })
}
