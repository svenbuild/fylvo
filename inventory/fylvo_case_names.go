package inventory

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"entgo.io/ent/dialect/sql"
	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/file"
	"github.com/cloudreve/Cloudreve/v4/pkg/serializer"
	"github.com/samber/lo"
)

// Fylvo: names that differ only in upper and lower case. Windows (NTFS) cannot hold `a.jpg`
// and `A.jpg` in one folder, so the sync app for Windows cannot either. A new name in a
// folder must therefore not be another spelling of a name that is there. Entries that are
// there already ("twins" from old data or an import from Linux) stay as they are.
//
// The check runs after the write, in the transaction of the write. SQLite runs with a
// single connection (client.go, SetMaxOpenConns(1)), so no other writer can come in between
// the write, the check and the commit; a refused write is rolled back with the transaction.

// ErrNameCaseTaken is the answer to a name that is another spelling of a name in the folder.
// The other spelling is not named: a visitor of a drop box must not learn what is there.
var ErrNameCaseTaken = serializer.NewError(serializer.CodeNameCaseTaken,
	"A file or folder with the same name in other upper and lower case is already there", nil)

// IsNameCaseTaken reports whether err is or wraps ErrNameCaseTaken.
func IsNameCaseTaken(err error) bool {
	var appErr serializer.AppError
	return errors.As(err, &appErr) && appErr.Code == serializer.CodeNameCaseTaken
}

// FoldName returns name as Windows compares file names: each character in upper case, one
// UTF-16 unit to one (so `ä` and `Ä` are one name, `ß` stays `ß`), characters outside the
// basic plane as they are, no Unicode normalisation (a composed `ü` and `u` with a combining
// mark stay two names, as on NTFS). It follows ntfs_fold of the Windows app.
func FoldName(name string) string {
	return strings.Map(func(r rune) rune {
		if r > 0xFFFF {
			return r
		}
		return unicode.ToUpper(r)
	}, name)
}

// caseTwinPattern is a LIKE pattern that matches every name that may fold to the same as
// name. SQLite's LIKE ignores the case of ASCII letters only, so every other character
// becomes "_" (one character), and so do i and s: `ı` and `ſ` are upper case I and S.
func caseTwinPattern(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r == '%' || r == '_' || r == '\\':
			b.WriteRune('\\')
			b.WriteRune(r)
		case r >= 0x80 || strings.ContainsRune("iIsS", r):
			b.WriteRune('_')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// foldClasses are the characters that FoldName takes for the same, by their upper case, for each
// upper case with more than one of them.
var foldClasses = sync.OnceValue(func() map[rune][]rune {
	classes := make(map[rune][]rune)
	for r := rune(0); r <= 0xFFFF; r++ {
		if upper := unicode.ToUpper(r); upper != r {
			if classes[upper] == nil {
				classes[upper] = []rune{upper}
			}
			classes[upper] = append(classes[upper], r)
		}
	}
	return classes
})

// twinRange is a part of the names of a folder as NOCASE sorts them: from <= name < to.
type twinRange struct{ from, to string }

// caseTwinRanges returns where the twins of name are in an index that ignores the case of ASCII
// letters (NOCASE), besides the names that are equal in it. Such a twin has, at some place, a
// character that this index tells apart from the one of name: `Ä` for `ä`, `ı` for `i`. Up to the
// first of them it is equal, so for each place and character it is one range. ok is false for a name
// that is not valid text, whose broken bytes FoldName takes for one character, and for one with a zero
// byte, where NOCASE stops to compare.
func caseTwinRanges(name string) (ranges []twinRange, ok bool) {
	for i, r := range name {
		if r == utf8.RuneError || r == 0 {
			return nil, false
		}
		if r > 0xFFFF {
			continue
		}
		for _, other := range foldClasses()[unicode.ToUpper(r)] {
			// For the index `I` is the same as `i`: one range has both.
			if other == r || r < utf8.RuneSelf && other < utf8.RuneSelf || 'A' <= other && other <= 'Z' {
				continue
			}
			ranges = append(ranges, twinRange{name[:i] + string(other), name[:i] + string(other+1)})
		}
	}
	return ranges, true
}

// caseTwinMaxRanges bounds the parts of the query for one name (SQLite takes 500).
const caseTwinMaxRanges = 200

// CaseTwins returns the names of the entries of the folder parent that differ from name only
// in upper and lower case.
func (f *fileClient) CaseTwins(ctx context.Context, parent int, name string) ([]string, error) {
	candidates, err := f.caseTwinCandidates(ctx, parent, name)
	if err != nil {
		return nil, fmt.Errorf("failed to look for names in other case: %w", err)
	}

	folded := FoldName(name)
	return lo.Filter(candidates, func(candidate string, _ int) bool { return candidate != name && FoldName(candidate) == folded }), nil
}

// caseTwinCandidates returns, among others, every name of the folder that folds to the same as name.
func (f *fileClient) caseTwinCandidates(ctx context.Context, parent int, name string) ([]string, error) {
	if ranges, ok := caseTwinRanges(name); ok && f.sqlite && len(ranges) <= caseTwinMaxRanges {
		return f.caseTwinsByIndex(ctx, parent, name, ranges)
	}

	return f.client.File.Query().
		Where(file.FileChildren(parent), func(s *sql.Selector) {
			s.Where(sql.P(func(b *sql.Builder) {
				b.Ident(s.C(file.FieldName)).WriteString(" LIKE ").Arg(caseTwinPattern(name)).WriteString(` ESCAPE '\'`)
			}))
		}).
		Select(file.FieldName).
		Strings(ctx)
}

// caseTwinsByIndex looks the names up in the index of ensureIndexes. LIKE reads all names of the folder,
// also for a pattern without wildcards. One query for each part: SQLite does not take the index for
// parts that are joined with OR.
func (f *fileClient) caseTwinsByIndex(ctx context.Context, parent int, name string, ranges []twinRange) ([]string, error) {
	const names = "SELECT name FROM files WHERE file_children = ? AND name COLLATE NOCASE "
	query := strings.Builder{}
	query.WriteString(names + "= ?")
	args := []any{parent, name}
	for _, r := range ranges {
		query.WriteString(" UNION ALL " + names + ">= ? AND name COLLATE NOCASE < ?")
		args = append(args, parent, r.from, r.to)
	}
	rows, err := f.client.QueryContext(ctx, query.String(), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var found []string
	for rows.Next() {
		var other string
		if err := rows.Scan(&other); err != nil {
			return nil, err
		}
		found = append(found, other)
	}
	return found, rows.Err()
}

// ensureNoCaseTwins checks the files with the given ids as they are now, after a write: none
// may share its folder with another spelling of its name.
func (f *fileClient) ensureNoCaseTwins(ctx context.Context, ids ...int) error {
	for _, chunk := range lo.Chunk(ids, 500) {
		written, err := f.client.File.Query().
			Where(file.IDIn(chunk...)).
			Select(file.FieldID, file.FieldName, file.FieldFileChildren).
			All(ctx)
		if err != nil {
			return fmt.Errorf("failed to read written files: %w", err)
		}

		// A single written entry of a folder is looked up with CaseTwins. For a folder with
		// several, as in a copy of a big folder, its names are read once: asking per entry read
		// the whole folder each time, so copying 60'000 files into one folder took 6 minutes.
		byParent := lo.GroupBy(lo.Filter(written, func(w *ent.File, _ int) bool {
			return w.FileChildren != 0 // not a root folder or an entry in the trash
		}), func(w *ent.File) int { return w.FileChildren })
		for parent, entries := range byParent {
			if len(entries) == 1 {
				twins, err := f.CaseTwins(ctx, parent, entries[0].Name)
				if err != nil {
					return err
				}
				if len(twins) > 0 {
					return ErrNameCaseTaken
				}
				continue
			}

			names, err := f.client.File.Query().Where(file.FileChildren(parent)).Select(file.FieldName).Strings(ctx)
			if err != nil {
				return fmt.Errorf("failed to read the names of a folder: %w", err)
			}
			spellings := make(map[string]map[string]struct{}, len(names))
			for _, name := range names {
				folded := FoldName(name)
				if spellings[folded] == nil {
					spellings[folded] = make(map[string]struct{}, 1)
				}
				spellings[folded][name] = struct{}{}
			}
			for _, w := range entries {
				if len(spellings[FoldName(w.Name)]) > 1 {
					return ErrNameCaseTaken
				}
			}
		}
	}
	return nil
}

// hasExactChild reports whether the folder parent has an entry named exactly name.
func (f *fileClient) hasExactChild(ctx context.Context, parent *ent.File, name string) (bool, error) {
	if parent == nil {
		return false, nil
	}
	return f.client.File.Query().Where(file.FileChildren(parent.ID), file.Name(name)).Exist(ctx)
}

func (f *fileClient) ListChildNames(ctx context.Context, parent int) ([]*ent.File, error) {
	return f.client.File.Query().
		Where(file.FileChildren(parent)).
		Select(file.FieldID, file.FieldName, file.FieldType).
		All(ctx)
}
