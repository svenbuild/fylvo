package inventory

import (
	rawsql "database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/cloudreve/Cloudreve/v4/application/constants"
	"github.com/cloudreve/Cloudreve/v4/pkg/conf"
	"github.com/go-sql-driver/mysql"
	"github.com/lib/pq"
	"modernc.org/sqlite"
)

// removedPolicyTypes are the types of storage policies Fylvo no longer has a driver for.
var removedPolicyTypes = []string{"cos", "ks3", "obs", "oss", "qiniu", "remote", "upyun"}

// checkRemoved returns an error for a database that needs something Fylvo no longer has. It
// only reads, and runs before the schema is changed: an older version can still use the installation.
func checkRemoved(db *rawsql.DB, dbType conf.DBType, tablePrefix string) error {
	// The values of a column. A table that is not there has none.
	query := func(column, table, where string) ([]string, error) {
		rows, err := db.Query("SELECT " + column + " FROM " + table + " WHERE " + where)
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

	// Best effort: every start of Fylvo adds its version, and only without one the tables of
	// Cloudreve 3 are asked. An error there means that this is not such a database.
	started, err := query("name", "settings", "name LIKE '"+DBVersionPrefix+"4%'")
	if err == nil && len(started) == 0 {
		q := `"`
		if dbType == conf.MySqlDB {
			q = "`"
		}
		// A prefix can name a schema too ("legacy.cr_").
		prefix := q + strings.ReplaceAll(tablePrefix, ".", q+"."+q)
		policies, _ := query("id", prefix+"policies"+q, "1 = 1 LIMIT 1")
		folders, _ := query("id", prefix+"folders"+q, "1 = 1 LIMIT 1")
		if len(policies) > 0 && len(folders) > 0 {
			return fmt.Errorf("this is a database of Cloudreve 3, or its conversion was not finished, and Fylvo can no longer "+
				"convert it. Files and entries are untouched. Fylvo %s is the last version that can: run its command \"migrate\" until it "+
				"is completed, start that version once, check it, then start this version again", constants.LastVersionWithRemoved)
		}
	}

	policies, err := query("name", "storage_policies", "type IN ('"+strings.Join(removedPolicyTypes, "', '")+"') AND deleted_at IS NULL")
	if err != nil {
		return err
	}
	if len(policies) > 0 {
		return fmt.Errorf("these storage policies have a type that Fylvo no longer supports: %q. Files and entries are untouched. "+
			"Fylvo %s is the last version that supports them. Start it again and give all groups a storage policy of another type "+
			"(local, S3 or OneDrive). Download the files stored with these policies and upload them again, then delete the old "+
			"files for ever, with their older versions and those in the trash. Delete these policies as soon as no file "+
			"uses them, then start this version again. The policy with the ID 1 cannot be deleted: when no file uses it, set its type "+
			"to local with the admin API (GET /api/v4/admin/policy/1, then PUT the answer there as {\"policy\": ...} with "+
			"\"type\": \"local\")", policies, constants.LastVersionWithRemoved)
	}

	nodes, err := query("name", "nodes", "type = 'slave' AND deleted_at IS NULL")
	if err != nil {
		return err
	}
	if len(nodes) > 0 {
		return fmt.Errorf("this installation has other nodes, which Fylvo no longer supports: %q. Files and entries are untouched. "+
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
