package dbfs

import (
	"context"
	"path"

	"github.com/cloudreve/Cloudreve/v4/application/constants"
	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/cloudreve/Cloudreve/v4/pkg/serializer"
	"github.com/samber/lo"
)

// Fylvo: a name that is taken in the destination of a move or copy does not have to fail the
// whole action, see fs.WithOnConflict and fs.WithReportConflicts.

// maxReportedNames is how many taken names the answer lists: all of them, as a client passes them
// to fs.WithReplaceNames (max_batched_file of a new installation).
const maxReportedNames = 3000

// conflictPlan is what MoveOrCopy does after names that are taken were resolved.
type conflictPlan struct {
	targets []*File
	// names holds, by ID, the targets that get another name in the destination.
	names map[int]string
	// replaced are the files of the destination that go to the trash first.
	replaced []*File
}

// name returns the name of target in the destination.
func (p *conflictPlan) name(target *File) string {
	if name, ok := p.names[target.ID()]; ok {
		return name
	}
	return target.Name()
}

// replacedLocks locks the files that are replaced. Their names can differ in case from what
// replaces them.
func (p *conflictPlan) replacedLocks() []*LockByPath {
	locked := lo.SliceToMap(p.targets, func(target *File) (string, struct{}) { return p.name(target), struct{}{} })
	return lo.FilterMap(p.replaced, func(file *File, _ int) (*LockByPath, bool) {
		_, ok := locked[file.Name()]
		return &LockByPath{file.Uri(true), file, file.Type(), ""}, !ok
	})
}

// drop leaves the files alone that those of targets would have replaced that are not in rest.
func (p *conflictPlan) drop(targets, rest []*File) {
	_, dropped := lo.Difference(rest, targets)
	names := make(map[string]bool, len(dropped))
	for _, target := range dropped {
		if _, renamed := p.names[target.ID()]; !renamed {
			names[inventory.FoldName(target.DisplayName())] = true
		}
	}
	p.replaced = lo.Reject(p.replaced, func(file *File, _ int) bool { return names[inventory.FoldName(file.Name())] })
}

// trashReplaced moves the files that are replaced to the trash, unless one of them was moved or
// renamed since the conflicts were resolved: then its place is not what the user decided about.
func (p *conflictPlan) trashReplaced(ctx context.Context, fc inventory.FileClient, destination *File) error {
	for _, file := range p.replaced {
		current, err := fc.GetByID(ctx, file.ID())
		if err != nil || current.FileChildren != destination.ID() || current.Name != file.Name() {
			return fs.ErrFileExisted.WithError(err)
		}
	}
	return moveToTrash(ctx, fc, p.replaced)
}

// resolveConflicts decides what happens to the targets whose name is taken in the destination,
// also by another spelling or by another target. Without an option for it, nothing is looked up.
func (f *DBFS) resolveConflicts(ctx context.Context, targets []*File, destination *File, dst *fs.URI, isCopy bool,
	o *fs.FsOption) (*conflictPlan, error) {
	plan := &conflictPlan{targets: targets, names: make(map[int]string)}
	if (o.OnConflict == "" && !o.ReportConflicts) || dst.FileSystem() == constants.FileSystemTrash {
		return plan, nil
	}

	targets = lo.UniqBy(targets, func(target *File) int { return target.ID() })
	children, err := f.fileClient.ListChildNames(ctx, destination.ID())
	if err != nil {
		return nil, serializer.NewError(serializer.CodeDBError, "Failed to list the destination", err)
	}

	// A taken name without an entry that could be replaced belongs to a target.
	taken := make(map[string][]*ent.File, len(children)+len(targets))
	for _, child := range children {
		folded := inventory.FoldName(child.Name)
		taken[folded] = append(taken[folded], child)
	}
	// The sources of a copy are never replaced by it.
	sources := lo.SliceToMap(targets, func(target *File) (int, struct{}) { return target.ID(), struct{}{} })

	plan.targets = make([]*File, 0, len(targets))
	conflicts := make([]string, 0)
	// Fails with the taken names: nothing resolves them, or one is taken the user was not asked about.
	fails := o.OnConflict == ""
	asked := lo.SliceToMap(o.ReplaceNames, func(name string) (string, bool) { return inventory.FoldName(name), true })
	for _, target := range targets {
		name := target.DisplayName()
		folded := inventory.FoldName(name)
		present, isTaken := taken[folded]
		if !isCopy && target.Model.FileChildren == destination.ID() {
			continue // it is there already
		}
		if !isTaken {
			taken[folded] = []*ent.File{nil}
			plan.targets = append(plan.targets, target)
			continue
		}

		conflicts = append(conflicts, name)
		// A name another target takes replaces nothing, see canReplace.
		if o.OnConflict == fs.ConflictReplace && o.ReplaceNames != nil && present[0] != nil && !asked[folded] {
			fails = true
		}
		switch {
		case fails:
			continue
		case o.OnConflict == fs.ConflictSkip:
			continue
		case o.OnConflict == fs.ConflictReplace && canReplace(target, present, sources):
			replaced, err := f.replacedFile(ctx, destination, dst, present[0].ID)
			if err != nil {
				return nil, err
			}
			plan.replaced = append(plan.replaced, replaced)
			taken[folded] = []*ent.File{nil}
		default:
			ext := ""
			if target.Type() == types.FileTypeFile && path.Ext(name) != name {
				ext = path.Ext(name)
			}
			free := name
			for i := 1; isTaken; i++ {
				free = numberedName(name, ext, i)
				_, isTaken = taken[inventory.FoldName(free)]
			}
			if err := f.validateCopyName(ctx, target, destination, free); err != nil {
				return nil, err
			}
			taken[inventory.FoldName(free)] = []*ent.File{nil}
			plan.names[target.ID()] = free
		}
		plan.targets = append(plan.targets, target)
	}

	if fails && len(conflicts) > 0 {
		return nil, serializer.NewError(serializer.CodeNameTakenBatch, "Names are taken in the destination", &fs.NameTakenError{
			Names: conflicts[:min(len(conflicts), maxReportedNames)],
			Total: len(conflicts),
		})
	}
	return plan, nil
}

// canReplace reports whether target may replace what has its name: one file, no folder, and none
// of the targets themselves.
func canReplace(target *File, present []*ent.File, sources map[int]struct{}) bool {
	if len(present) != 1 || present[0] == nil || target.Type() != types.FileTypeFile ||
		types.FileType(present[0].Type) != types.FileTypeFile {
		return false
	}
	_, isSource := sources[present[0].ID]
	return !isSource
}

// replacedFile loads a file of the destination that is to be replaced. That takes what moving it
// to the trash takes; canWrite was checked for the folder it is in.
func (f *DBFS) replacedFile(ctx context.Context, destination *File, dst *fs.URI, id int) (*File, error) {
	if _, err := f.getNavigator(ctx, dst, NavigatorCapabilitySoftDelete); err != nil {
		return nil, err
	}

	model, err := f.fileClient.GetByID(ctx, id)
	if err != nil {
		return nil, serializer.NewError(serializer.CodeDBError, "Failed to read the file to replace", err)
	}
	return newFile(destination, model), nil
}
