package checksums

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"
)

// store is a SQLite file of its own, so that no request waits for it.
type store struct {
	db  *sql.DB
	dir string
}

// sum is the checksum of a file. No API returns the hash.
type sum struct {
	id, owner int
	// version tells the content, see inventory.SearchableFile.
	version string
	// Size, date (Unix nanoseconds) and SHA-256 of what was read, and when (Unix seconds).
	size, date int64
	hash       []byte
	checked    int64
	damaged    bool
}

// Group are files of an account with the same content.
type Group struct {
	Size  int64
	Files []File
	// More than those.
	More bool
}

// File is a file as it was read.
type File struct {
	ID int
	// Version is that of inventory.SearchableFile.
	Version string
}

func openStore(path string) (*store, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(path)
	if err := room(dir); err != nil {
		return nil, err
	}
	// Nobody else may read it.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	dsn := &url.URL{Scheme: "file", OmitHost: true, Path: path, RawQuery: "_pragma=busy_timeout(5000)" +
		"&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=cache_size(-4096)"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(2)
	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS sums (id INTEGER PRIMARY KEY, owner INTEGER NOT NULL, version TEXT NOT NULL,
		size INTEGER NOT NULL, date INTEGER NOT NULL, hash BLOB NOT NULL, checked INTEGER NOT NULL, damaged INTEGER NOT NULL);
		CREATE INDEX IF NOT EXISTS sums_content ON sums (owner, size, hash, damaged);
		CREATE INDEX IF NOT EXISTS sums_damaged ON sums (id) WHERE damaged = 1;`)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	return &store{db, dir}, nil
}

func room(dir string) error {
	if freeSpace != nil && freeSpace(dir) < minSpace {
		return errNoSpace
	}
	return nil
}

func (s *store) room() error { return room(s.dir) }

// write is the only way to change something.
func (s *store) write(ctx context.Context, query string, args ...any) error {
	if err := s.room(); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, query, args...)
	return err
}

// between returns the checksums of the files with an id above after, up to and including to.
func (s *store) between(ctx context.Context, after, to int) (map[int]sum, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, owner, version, size, date, hash, checked, damaged FROM sums
		WHERE id > ? AND id <= ?`, after, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	res := map[int]sum{}
	for rows.Next() {
		var c sum
		if err := rows.Scan(&c.id, &c.owner, &c.version, &c.size, &c.date, &c.hash, &c.checked, &c.damaged); err != nil {
			return nil, err
		}
		res[c.id] = c
	}
	return res, rows.Err()
}

func (s *store) save(ctx context.Context, c sum) error {
	return s.write(ctx, "INSERT OR REPLACE INTO sums (id, owner, version, size, date, hash, checked, damaged) VALUES (?, ?, ?, ?, ?, ?, ?, ?)",
		c.id, c.owner, c.version, c.size, c.date, c.hash, c.checked, c.damaged)
}

func (s *store) forget(ctx context.Context, id int) error {
	return s.write(ctx, "DELETE FROM sums WHERE id = ?", id)
}

// forgetAbove forgets the files with an id above after.
func (s *store) forgetAbove(ctx context.Context, after int) error {
	return s.write(ctx, "DELETE FROM sums WHERE id > ?", after)
}

func (s *store) anyDamaged(ctx context.Context) (res bool, err error) {
	err = s.db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM sums WHERE damaged = 1)").Scan(&res)
	return res, err
}

// groups returns the files of an account with the same content, those with the most space first.
func (s *store) groups(ctx context.Context, owner, limit, files int) ([]Group, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT size, hash FROM sums WHERE owner = ? AND damaged = 0 GROUP BY size, hash
		HAVING count(*) > 1 ORDER BY size * (count(*) - 1) DESC, hash LIMIT ?`, owner, limit)
	if err != nil {
		return nil, err
	}
	var res []Group
	var hashes [][]byte
	for rows.Next() {
		var g Group
		var hash []byte
		if err := rows.Scan(&g.Size, &hash); err != nil {
			_ = rows.Close()
			return nil, err
		}
		res, hashes = append(res, g), append(hashes, hash)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range res {
		if err := s.filesOf(ctx, &res[i], owner, hashes[i], files); err != nil {
			return nil, err
		}
	}
	return res, nil
}

func (s *store) filesOf(ctx context.Context, g *Group, owner int, hash []byte, limit int) error {
	rows, err := s.db.QueryContext(ctx, `SELECT id, version FROM sums WHERE owner = ? AND size = ? AND hash = ? AND damaged = 0
		ORDER BY id LIMIT ?`, owner, g.Size, hash, limit+1)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var f File
		if err := rows.Scan(&f.ID, &f.Version); err != nil {
			return err
		}
		g.Files = append(g.Files, f)
	}
	if len(g.Files) > limit {
		g.Files, g.More = g.Files[:limit], true
	}
	return rows.Err()
}
