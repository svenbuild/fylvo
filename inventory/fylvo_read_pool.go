package inventory

import (
	"context"
	rawsql "database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"
)

// sqliteReaders is how many connections read beside the one that writes.
const sqliteReaders = 4

// readPool is a SQLite database with one connection for everything, and a few that only read for requests
// marked with WithReaders. With the write-ahead log such a read does not wait for a commit, which waits
// for the disk.
//
// The one connection is the default because it also orders the requests: a read waits until the open
// transaction is stored, and what is decided on it and then written is right. So a missing mark costs
// time, never correctness.
type readPool struct {
	*sql.Driver
	readers *sql.Driver
}

// withReaders adds connections that only read to the one of write. It returns write as it is when its
// database is in memory, or has no write-ahead log: without one, readers and the writer block each other.
func withReaders(ctx context.Context, write *sql.Driver) (dialect.Driver, error) {
	file, err := sqliteFile(ctx, write)
	if err != nil {
		return nil, err
	}
	var mode string
	if err := write.DB().QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode); err != nil {
		return nil, fmt.Errorf("failed to read the journal mode: %w", err)
	}
	if file == "" || mode != "wal" {
		return write, nil
	}

	// They connect with their first query, so after the schema is set up.
	readers, err := openSQLiteReader(file, "_pragma=query_only(1)", sqliteReaders)
	if err != nil {
		return nil, err
	}
	readers.DB().SetMaxIdleConns(sqliteReaders)
	readers.DB().SetConnMaxLifetime(time.Hour)
	return &readPool{Driver: write, readers: readers}, nil
}

type readersCtx struct{}

// WithReaders marks a request that only reads: its SELECTs outside of a transaction take the connections
// that only read, and see the database without what is being stored at this moment.
func WithReaders(ctx context.Context) context.Context {
	return context.WithValue(ctx, readersCtx{}, true)
}

// WithoutReaders takes the mark away: for work that writes, or fills a cache that does not run out.
// What it decides on has to be read again without the mark.
func WithoutReaders(ctx context.Context) context.Context {
	if !OnReaders(ctx) {
		return ctx
	}
	return context.WithValue(ctx, readersCtx{}, false)
}

// OnReaders tells whether the context is marked, see WithReaders.
func OnReaders(ctx context.Context) bool {
	on, _ := ctx.Value(readersCtx{}).(bool)
	return on
}

// driverFor returns the connections for a statement outside of a transaction. A write goes to the one that
// writes also with the mark; ent writes with Query too (INSERT ... RETURNING).
func (p *readPool) driverFor(ctx context.Context, query string) *sql.Driver {
	if OnReaders(ctx) && strings.HasPrefix(query, "SELECT ") {
		return p.readers
	}
	return p.Driver
}

func (p *readPool) Query(ctx context.Context, query string, args, v any) error {
	return p.driverFor(ctx, query).Query(ctx, query, args, v)
}

func (p *readPool) QueryContext(ctx context.Context, query string, args ...any) (*rawsql.Rows, error) {
	return p.driverFor(ctx, query).QueryContext(ctx, query, args...)
}

// closeWait is how long Close waits for statements that still run.
const closeWait = 2 * time.Second

// Close closes the readers first, then the connection that writes. A statement that still runs keeps its
// connection, and only the last one to close writes the log back into the database file: wait for them.
// The error tells when some did not end.
func (p *readPool) Close() error {
	err := errors.Join(p.readers.Close(), p.Driver.Close())
	for end := time.Now().Add(closeWait); ; time.Sleep(5 * time.Millisecond) {
		open := p.readers.DB().Stats().OpenConnections + p.DB().Stats().OpenConnections
		if open == 0 {
			return err
		}
		if time.Now().After(end) {
			return errors.Join(err, fmt.Errorf("%d connections are still in use after %s", open, closeWait))
		}
	}
}

// sqliteFile returns the file of a SQLite database, "" for one in memory.
func sqliteFile(ctx context.Context, db sql.ExecQuerier) (string, error) {
	rows, err := db.QueryContext(ctx, "PRAGMA database_list")
	if err != nil {
		return "", err
	}
	defer rows.Close()
	file := ""
	for rows.Next() {
		var seq int
		var name, path string
		if err := rows.Scan(&seq, &name, &path); err != nil {
			return "", err
		}
		if name == "main" {
			file = path
		}
	}
	return file, rows.Err()
}

// openSQLiteReader opens connections to a SQLite file with the options of the query.
func openSQLiteReader(file, options string, connections int) (*sql.Driver, error) {
	escape := strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23")
	driver, err := sql.Open(dialect.SQLite, "file:"+escape.Replace(file)+"?"+options)
	if err != nil {
		return nil, err
	}
	driver.DB().SetMaxOpenConns(connections)
	return driver, nil
}
