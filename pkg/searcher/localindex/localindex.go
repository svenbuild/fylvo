// Package localindex is the search index for the content of files that needs no other service
// (Fylvo): SQLite FTS5 in a database file of its own. Everything in it can be made again from the
// files. It knows nothing about permissions except the owner; whoever asks checks the rest.
//
// The words are trigrams of the folded text (see fold), so a search finds the parts of compound
// words, which no word index with prefixes does.
package localindex

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

const (
	fileName      = "index.db"
	cacheTag      = "CACHEDIR.TAG"
	schemaVersion = 2
)

const schema = `
CREATE TABLE docs (id INTEGER PRIMARY KEY, owner INTEGER NOT NULL, version TEXT NOT NULL, stat TEXT NOT NULL, tries INTEGER NOT NULL,
	done INTEGER NOT NULL, text TEXT NOT NULL);
CREATE VIRTUAL TABLE words USING fts5(text, content='', contentless_delete=1, tokenize='trigram case_sensitive 1');
PRAGMA user_version = 2;`

type (
	Index struct {
		db   *sql.DB
		path string
	}

	// Doc is what the index knows about a file.
	Doc struct {
		ID    int
		Owner int
		// Version tells the content of the file, the index only compares it.
		Version string
		// Stat tells the size and the date of what was read.
		Stat string
		// Tries counts how often indexing this version began, Done tells that it ended.
		Tries int
		Done  bool
	}

	Hit struct {
		ID      int
		Version string
		Stat    string
	}
)

// Open opens the index in dir and makes it if it is missing, broken or from another version.
func Open(dir string) (*Index, error) {
	x, err := open(dir)
	if err == nil || !IsBroken(err) {
		return x, err
	}
	if err := Remove(dir); err != nil {
		return nil, err
	}
	return open(dir)
}

// FreeSpace returns how many bytes can still be written to the disk of dir. It is nil where that is not
// known, which is everywhere but on Linux.
var FreeSpace func(dir string) int64

var errSchema = errors.New("index of another version")

func open(dir string) (*Index, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}

	// Backup programs leave folders with this file out if they are told to.
	if err := os.WriteFile(filepath.Join(dir, cacheTag), []byte("Signature: 8a477f597d28d172789f06886806bc55\n"), 0600); err != nil {
		return nil, err
	}

	path := filepath.Join(dir, fileName)
	dsn := &url.URL{Scheme: "file", OmitHost: true, Path: path, RawQuery: "_txlock=immediate&_pragma=busy_timeout(5000)&_pragma=auto_vacuum(incremental)" +
		"&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=cache_size(-4096)"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	// One writer and two searches at a time.
	db.SetMaxOpenConns(3)

	var version, tables int
	err = db.QueryRow("SELECT (SELECT user_version FROM pragma_user_version), (SELECT count(*) FROM sqlite_schema)").
		Scan(&version, &tables)
	switch {
	case err != nil:
	case version == 0 && tables == 0:
		_, err = db.Exec("BEGIN IMMEDIATE;" + schema + "COMMIT;")
	case version != schemaVersion:
		err = errSchema
	}
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("failed to open the search index: %w", err)
	}
	return &Index{db: db, path: path}, nil
}

// Remove deletes the index in dir. The folder stays if it holds anything else.
func Remove(dir string) error {
	for _, name := range []string{fileName + "-wal", fileName + "-shm", fileName, cacheTag} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	_ = os.Remove(dir)
	return nil
}

// IsBroken tells if an error means that the index has to be made again.
func IsBroken(err error) bool {
	var e *sqlite.Error
	if errors.As(err, &e) {
		code := e.Code() & 0xff
		return code == sqlite3.SQLITE_CORRUPT || code == sqlite3.SQLITE_NOTADB
	}
	return errors.Is(err, errSchema)
}

func (x *Index) Close() error {
	return x.db.Close()
}

// Docs returns what is known about the files with an id above after, up to and including to: of the
// first ones, as many as the limit.
func (x *Index) Docs(ctx context.Context, after, to, limit int) (map[int]Doc, error) {
	rows, err := x.db.QueryContext(ctx, "SELECT id, owner, version, stat, tries, done FROM docs WHERE id > ? AND id <= ? ORDER BY id LIMIT ?",
		after, to, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	res := map[int]Doc{}
	for rows.Next() {
		var d Doc
		if err := rows.Scan(&d.ID, &d.Owner, &d.Version, &d.Stat, &d.Tries, &d.Done); err != nil {
			return nil, err
		}
		res[d.ID] = d
	}
	return res, rows.Err()
}

// Put replaces what is known about a file.
func (x *Index) Put(ctx context.Context, d Doc, text string) error {
	tx, err := x.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, "DELETE FROM words WHERE rowid = ?", d.ID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO docs (id, owner, version, stat, tries, done, text) VALUES (?, ?, ?, ?, ?, ?, ?)",
		d.ID, d.Owner, d.Version, d.Stat, d.Tries, d.Done, text); err != nil {
		return err
	}
	if text != "" {
		folded, _ := fold(text)
		if _, err := tx.ExecContext(ctx, "INSERT INTO words (rowid, text) VALUES (?, ?)", d.ID, folded); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Delete forgets files.
func (x *Index) Delete(ctx context.Context, ids ...int) error {
	tx, err := x.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, "DELETE FROM words WHERE rowid = ?", id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM docs WHERE id = ?", id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Search gives the files of an owner that hold every word of the query to each, the best first and
// as many at a time as size, until it wants no more. It must not use the index.
func (x *Index) Search(ctx context.Context, owner int, query string, size int, each func([]Hit) (more bool, err error)) error {
	match := matchOf(query)
	if match == "" {
		return nil
	}

	rows, err := x.db.QueryContext(ctx, "SELECT d.id, d.version, d.stat FROM words JOIN docs d ON d.id = words.rowid "+
		"WHERE words MATCH ? AND d.owner = ? ORDER BY words.rank", match, owner)
	if err != nil {
		return err
	}
	defer rows.Close()

	var hits []Hit
	for rows.Next() {
		var h Hit
		if err := rows.Scan(&h.ID, &h.Version, &h.Stat); err != nil {
			return err
		}
		if hits = append(hits, h); len(hits) < size {
			continue
		}
		if more, err := each(hits); err != nil || !more {
			return err
		}
		hits = hits[:0]
	}
	if err := rows.Err(); err != nil || len(hits) == 0 {
		return err
	}
	_, err = each(hits)
	return err
}

// Excerpt returns the part of a file's text around the first word found, with <em> around the words.
func (x *Index) Excerpt(ctx context.Context, id int, query string) (string, error) {
	var text string
	if err := x.db.QueryRowContext(ctx, "SELECT text FROM docs WHERE id = ?", id).Scan(&text); err != nil {
		return "", err
	}
	return excerpt(text, terms(query)), nil
}

// shrinkPages is how many pages Shrink works on at a time.
const shrinkPages = 256

// Shrink does a small part of what gives the space of deleted text back to the disk: it merges the words,
// which deletes those of the text, and shortens the file. It tells if there is more to do.
func (x *Index) Shrink(ctx context.Context) (more bool, err error) {
	conn, err := x.db.Conn(ctx)
	if err != nil {
		return false, err
	}
	defer conn.Close()

	var before, after, free, left int
	if err := conn.QueryRowContext(ctx, "SELECT total_changes()").Scan(&before); err != nil {
		return false, err
	}
	if _, err := conn.ExecContext(ctx, "INSERT INTO words (words, rank) VALUES ('merge', ?)", shrinkPages); err != nil {
		return false, err
	}
	if err := conn.QueryRowContext(ctx, "SELECT total_changes()").Scan(&after); err != nil {
		return false, err
	}
	// The command itself is one change.
	if after-before >= 2 {
		return true, nil
	}

	if err := conn.QueryRowContext(ctx, "PRAGMA freelist_count").Scan(&free); err != nil || free == 0 {
		return false, err
	}
	if _, err := conn.ExecContext(ctx, fmt.Sprintf("PRAGMA incremental_vacuum(%d)", shrinkPages)); err != nil {
		return false, err
	}
	if err := conn.QueryRowContext(ctx, "PRAGMA freelist_count").Scan(&left); err != nil || left > 0 && left < free {
		return err == nil, err
	}
	// The file gets shorter only now.
	_, err = conn.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)")
	return false, err
}

// Files returns how many files are in the index with their text.
func (x *Index) Files(ctx context.Context) (files int, err error) {
	err = x.db.QueryRowContext(ctx, "SELECT count(*) FROM words_docsize").Scan(&files)
	return files, err
}

// Size returns how many bytes the index takes.
func (x *Index) Size() (size int64) {
	for _, suffix := range []string{"", "-wal"} {
		if info, err := os.Stat(x.path + suffix); err == nil {
			size += info.Size()
		}
	}
	return size
}
