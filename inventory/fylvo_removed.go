package inventory

import (
	rawsql "database/sql"
	"fmt"
	"net/url"
	"path/filepath"

	"github.com/cloudreve/Cloudreve/v4/pkg/util"
)

// LastVersionWithRemoved is the last release that still has what checkRemoved refuses.
const LastVersionWithRemoved = "1.2.0"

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
	// A table that is not there has no rows.
	has := func(table string) bool {
		rows, err := db.Query("SELECT id FROM " + table + " LIMIT 1")
		if err != nil {
			return false
		}
		defer rows.Close()
		return rows.Next()
	}

	if has(tablePrefix+"policies") && has(tablePrefix+"folders") && !has("storage_policies") {
		return fmt.Errorf("this is a database of Cloudreve 3, which Fylvo can no longer convert. Nothing was changed. "+
			"Fylvo %s is the last version that can: run its command \"migrate\", then start this version again", LastVersionWithRemoved)
	}

	return nil
}
