package inventory

import (
	rawsql "database/sql"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"

	"github.com/cloudreve/Cloudreve/v4/application/constants"
	"github.com/cloudreve/Cloudreve/v4/pkg/util"
)

// removedPolicyTypes are the types of storage policies Fylvo no longer has a driver for.
var removedPolicyTypes = []string{"cos", "ks3", "obs", "oss", "qiniu", "remote", "upyun"}

// checkRemovedSQLite is checkRemoved before the file is opened for writing, which changes it
// already (write-ahead log).
func checkRemovedSQLite(file, tablePrefix string) error {
	if !util.Exists(file) {
		return nil
	}

	address := url.URL{Scheme: "file", Path: filepath.ToSlash(file), RawQuery: "mode=ro"}
	db, err := rawsql.Open("sqlite", address.String())
	if err != nil {
		return err
	}
	defer db.Close()
	return checkRemoved(db, tablePrefix)
}

// checkRemoved returns an error for a database that needs something Fylvo no longer has. It
// only reads: the installation stays as it is and can go back to an older version.
func checkRemoved(db *rawsql.DB, tablePrefix string) error {
	// The first column of the rows. A table that is not there has none.
	query := func(statement string) []string {
		rows, err := db.Query(statement)
		if err != nil {
			return nil
		}
		defer rows.Close()

		var res []string
		for rows.Next() {
			var value string
			if rows.Scan(&value) == nil {
				res = append(res, value)
			}
		}
		return res
	}
	has := func(table string) bool {
		return len(query("SELECT id FROM "+table+" LIMIT 1")) > 0
	}

	if has(tablePrefix+"policies") && has(tablePrefix+"folders") && !has("storage_policies") {
		return fmt.Errorf("this is a database of Cloudreve 3, which Fylvo can no longer convert. Nothing was changed. "+
			"Fylvo %s is the last version that can: run its command \"migrate\", then start this version again", constants.LastVersionWithRemoved)
	}

	// A deleted policy matters only if files are still stored with it.
	policies := query("SELECT name FROM storage_policies WHERE type IN ('" + strings.Join(removedPolicyTypes, "', '") + "')" +
		" AND (deleted_at IS NULL OR id IN (SELECT storage_policy_entities FROM entities))")
	if len(policies) > 0 {
		return fmt.Errorf("these storage policies have a type that Fylvo no longer supports: %q. Nothing was changed. "+
			"Fylvo %s is the last version that supports them: start it again, move the files into a storage policy of "+
			"another type (local, S3 or OneDrive), delete these policies, then start this version again", policies, constants.LastVersionWithRemoved)
	}

	if nodes := query("SELECT name FROM nodes WHERE type = 'slave' AND deleted_at IS NULL"); len(nodes) > 0 {
		return fmt.Errorf("this installation has other nodes, which Fylvo no longer supports: %q. Nothing was changed. "+
			"Fylvo %s is the last version that supports them: start it again, delete these nodes, then start this "+
			"version again", nodes, constants.LastVersionWithRemoved)
	}

	return nil
}
