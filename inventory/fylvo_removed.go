package inventory

import (
	rawsql "database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"

	"github.com/cloudreve/Cloudreve/v4/application/constants"
	"github.com/cloudreve/Cloudreve/v4/pkg/conf"
	"github.com/cloudreve/Cloudreve/v4/pkg/util"
	"github.com/go-sql-driver/mysql"
	"github.com/lib/pq"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// removedPolicyTypes are the types of storage policies Fylvo no longer has a driver for.
var removedPolicyTypes = []string{"cos", "ks3", "obs", "oss", "qiniu", "remote", "upyun"}

// checkRemovedSQLite is checkRemoved before the file is opened for writing, which changes it
// already (write-ahead log).
func checkRemovedSQLite(file, tablePrefix string) error {
	file, _, _ = strings.Cut(file, "?") // options of the driver
	if !util.Exists(file) {
		return nil
	}
	file, err := filepath.Abs(file)
	if err != nil {
		return err
	}

	check := func(mode string) error {
		address := url.URL{Scheme: "file", Path: "/" + strings.TrimPrefix(filepath.ToSlash(file), "/"),
			RawQuery: fmt.Sprintf("mode=%s&_pragma=busy_timeout(%d)", mode, sqliteBusyTimeout)}
		db, err := rawsql.Open("sqlite", address.String())
		if err != nil {
			return err
		}
		defer db.Close()
		return checkRemoved(db, conf.SQLiteDB, tablePrefix)
	}
	err = check("ro")
	var sqliteErr *sqlite.Error
	if errors.As(err, &sqliteErr) && sqliteErr.Code()&0xff == sqlite3.SQLITE_READONLY {
		// What a crash left unfinished is taken back first, and only a writer can do that.
		err = check("rw")
	}
	return err
}

// checkRemoved returns an error for a database that needs something Fylvo no longer has. It
// only reads: the installation stays as it is and can go back to an older version.
func checkRemoved(db *rawsql.DB, dbType conf.DBType, tablePrefix string) error {
	// Quoted as Cloudreve 3 did, where a point separates schema and table.
	quote := func(table string) string {
		q := `"`
		if dbType == conf.MySqlDB {
			q = "`"
		}
		return q + strings.ReplaceAll(strings.ReplaceAll(table, q, q+q), ".", q+"."+q) + q
	}
	// The values of a column. A table that is not there has none.
	query := func(column, table, where string) ([]string, error) {
		rows, err := db.Query("SELECT " + column + " FROM " + quote(table) + " WHERE " + where)
		if isMissingTable(err) {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("failed to check the database: %w", err)
		}
		defer rows.Close()

		var res []string
		for rows.Next() {
			var value string
			if err := rows.Scan(&value); err != nil {
				return nil, fmt.Errorf("failed to check the database: %w", err)
			}
			res = append(res, value)
		}
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("failed to check the database: %w", err)
		}
		return res, nil
	}

	// The conversion copies the settings too, but only a start of the converted installation adds
	// its version.
	v3Policies, err := query("id", tablePrefix+"policies", "1 = 1 LIMIT 1")
	if err != nil {
		return err
	}
	v3Folders, err := query("id", tablePrefix+"folders", "1 = 1 LIMIT 1")
	if err != nil {
		return err
	}
	if len(v3Policies) > 0 && len(v3Folders) > 0 {
		converted, err := query("name", "settings", "name LIKE '"+DBVersionPrefix+"4%'")
		if err != nil {
			return err
		}
		if len(converted) == 0 {
			return fmt.Errorf("this is a database of Cloudreve 3, or its conversion was not finished, and Fylvo can no longer "+
				"convert it. Nothing was changed. Fylvo %s is the last version that can: run its command \"migrate\" until it "+
				"is completed, start that version once, then start this version again", constants.LastVersionWithRemoved)
		}
	}

	policies, err := query("name", "storage_policies", "type IN ('"+strings.Join(removedPolicyTypes, "', '")+"') AND deleted_at IS NULL")
	if err != nil {
		return err
	}
	if len(policies) > 0 {
		return fmt.Errorf("these storage policies have a type that Fylvo no longer supports: %q. Nothing was changed. "+
			"Fylvo %s is the last version that supports them. Start it again and give all groups a storage policy of another type "+
			"(local, S3 or OneDrive). Download the files stored with these policies and upload them again, then delete the old "+
			"files for ever, with their older versions and those in the trash. Delete these policies as soon as no file "+
			"uses them, then start this version again", policies, constants.LastVersionWithRemoved)
	}

	nodes, err := query("name", "nodes", "type = 'slave' AND deleted_at IS NULL")
	if err != nil {
		return err
	}
	if len(nodes) > 0 {
		return fmt.Errorf("this installation has other nodes, which Fylvo no longer supports: %q. Nothing was changed. "+
			"Fylvo %s is the last version that supports them: start it again, delete these nodes, then start this "+
			"version again", nodes, constants.LastVersionWithRemoved)
	}

	return nil
}

func isMissingTable(err error) bool {
	var (
		sqliteErr *sqlite.Error
		pgErr     *pq.Error
		mysqlErr  *mysql.MySQLError
	)
	switch {
	case errors.As(err, &sqliteErr):
		return strings.Contains(sqliteErr.Error(), "no such table")
	case errors.As(err, &pgErr):
		return pgErr.Code.Name() == "undefined_table"
	case errors.As(err, &mysqlErr):
		return mysqlErr.Number == 1146
	}
	return false
}
