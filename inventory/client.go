package inventory

import (
	"cmp"
	"context"
	rawsql "database/sql"
	"database/sql/driver"
	"fmt"
	"strings"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"
	"github.com/cloudreve/Cloudreve/v4/ent"
	_ "github.com/cloudreve/Cloudreve/v4/ent/runtime"
	"github.com/cloudreve/Cloudreve/v4/inventory/debug"
	"github.com/cloudreve/Cloudreve/v4/pkg/cache"
	"github.com/cloudreve/Cloudreve/v4/pkg/conf"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/cloudreve/Cloudreve/v4/pkg/util"
	_ "github.com/go-sql-driver/mysql"
	_ "github.com/lib/pq"
	"modernc.org/sqlite"
)

const (
	DBVersionPrefix           = "db_version_"
	EnvDefaultOverwritePrefix = "CR_SETTING_DEFAULT_"
	EnvEnableAria2            = "CR_ENABLE_ARIA2"
)

// InitializeDBClient runs migration and returns a new ent.Client with additional configurations
// for hooks and interceptors.
func InitializeDBClient(l logging.Logger,
	client *ent.Client, kv cache.Driver, requiredDbVersion string) (*ent.Client, error) {
	ctx := context.WithValue(context.Background(), logging.LoggerCtx{}, l)
	if needMigration(client, ctx, requiredDbVersion) {
		// Run the auto migration tool.
		if err := migrate(l, client, ctx, kv, requiredDbVersion); err != nil {
			return nil, fmt.Errorf("failed to migrate database: %w", err)
		}
	} else {
		l.Info("Database schema is up to date.")
	}

	if err := ensureOAuthClientFylvoDesktop(l, client, ctx); err != nil {
		return nil, err
	}
	if err := removeRetiredOAuthClients(l, client, ctx); err != nil {
		return nil, err
	}
	if err := replaceCloudreveOAuthClientIcons(l, client, ctx); err != nil {
		return nil, err
	}
	if err := ensureActivityLog(l, client, ctx); err != nil {
		return nil, err
	}
	if err := ensureConnectedStorages(l, client, ctx); err != nil {
		return nil, err
	}
	if err := ensureIndexes(l, client, ctx); err != nil {
		return nil, err
	}
	if err := raiseWalkLimit(l, client, ctx); err != nil {
		return nil, err
	}
	if err := raiseSessionTTL(l, client, kv, ctx); err != nil {
		return nil, err
	}
	if err := lowerEventDelay(l, client, kv, ctx); err != nil {
		return nil, err
	}
	if err := ensureLocalSearch(l, client, ctx); err != nil {
		return nil, err
	}
	if err := ensureAdminAlertsSetting(client, ctx); err != nil {
		return nil, err
	}
	if err := ensureChecksumsSetting(client, ctx); err != nil {
		return nil, err
	}
	if err := upgradeThemes(l, client, ctx); err != nil {
		return nil, err
	}
	if err := removeMailLanguages(l, client, kv, ctx); err != nil {
		return nil, err
	}

	//createMockData(client, ctx)
	return client, nil
}

// postgresSource is the address of a Postgres database. Fylvo: with the SSLMode of the config, without one
// the connection is not encrypted, as before. The driver does not know "allow" and "prefer", which also work
// without encryption.
func postgresSource(db *conf.Database) string {
	mode := cmp.Or(db.SSLMode, "disable")
	if strings.HasPrefix(mode, "allow") || strings.HasPrefix(mode, "prefer") {
		mode = "disable"
	}
	return fmt.Sprintf("host=%s user=%s password=%s dbname=%s port=%d sslmode=%s",
		db.Host, db.User, db.Password, db.Name, db.Port, mode)
}

// NewRawEntClient returns a new ent.Client without additional configurations.
func NewRawEntClient(l logging.Logger, config conf.ConfigProvider) (*ent.Client, error) {
	l.Info("Initializing database connection...")
	dbConfig := config.Database()
	confDBType := dbConfig.Type
	if confDBType == conf.SQLite3DB || confDBType == "" {
		confDBType = conf.SQLiteDB
	}
	if confDBType == conf.MariaDB {
		confDBType = conf.MySqlDB
	}

	var (
		err    error
		client *sql.Driver
	)

	// Check if the database type is supported.
	if confDBType != conf.SQLiteDB && confDBType != conf.MySqlDB && confDBType != conf.PostgresDB {
		return nil, fmt.Errorf("unsupported database type: %s", confDBType)
	}
	// If Database connection string provided, use it directly.
	if dbConfig.DatabaseURL != "" {
		l.Info("Connect to database with connection string")
		client, err = sql.Open(string(confDBType), dbConfig.DatabaseURL)
	} else {

		switch confDBType {
		case conf.SQLiteDB:
			// Fylvo: the database is opened before anything else made the data folder (as 1.2.0 did).
			util.DataPath("")
			dbFile := util.RelativePath(dbConfig.DBFile)
			l.Info("Connect to SQLite database %q.", dbFile)
			client, err = sql.Open("sqlite3", util.RelativePath(dbConfig.DBFile))
		case conf.PostgresDB:
			l.Info("Connect to Postgres database %q.", dbConfig.Host)
			client, err = sql.Open("postgres", postgresSource(dbConfig))
		case conf.MySqlDB, conf.MsSqlDB:
			l.Info("Connect to MySQL/SQLServer database %q.", dbConfig.Host)
			var host string
			if dbConfig.UnixSocket {
				host = fmt.Sprintf("unix(%s)",
					dbConfig.Host)
			} else {
				host = fmt.Sprintf("(%s:%d)",
					dbConfig.Host,
					dbConfig.Port)
			}

			client, err = sql.Open(string(confDBType), fmt.Sprintf("%s:%s@%s/%s?charset=%s&parseTime=True&loc=Local",
				dbConfig.User,
				dbConfig.Password,
				host,
				dbConfig.Name,
				dbConfig.Charset))
		default:
			return nil, fmt.Errorf("unsupported database type %q", confDBType)
		}

		if err != nil {
			return nil, fmt.Errorf("failed to open database: %w", err)
		}

	}
	// Set connection pool
	db := client.DB()
	db.SetMaxIdleConns(50)
	if confDBType == "sqlite" || confDBType == "UNSET" {
		// Fylvo: for everything but the reads of a request marked with WithReaders.
		db.SetMaxOpenConns(1)
		// Fylvo: a new SQLite connection starts with an empty cache and reads the schema
		// again, which the first request after it waits for.
		db.SetConnMaxLifetime(time.Hour)
	} else {
		db.SetMaxOpenConns(100)
		db.SetConnMaxLifetime(time.Second * 30)
	}

	if err := checkRemoved(db, confDBType, dbConfig.TablePrefix); err != nil {
		_ = db.Close()
		return nil, err
	}

	var drv dialect.Driver = client
	if confDBType == conf.SQLiteDB && dbConfig.DatabaseURL == "" {
		if drv, err = withReaders(context.Background(), client); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("failed to open database: %w", err)
		}
	}
	driverOpt := ent.Driver(drv)

	// Enable verbose logging for debug mode.
	if config.System().Debug {
		l.Debug("Debug mode is enabled for DB client.")
		driverOpt = ent.Driver(debug.DebugWithContext(drv, func(ctx context.Context, i ...any) {
			logging.FromContext(ctx).Debug(i[0].(string), i[1:]...)
		}))
	}

	return ent.NewClient(driverOpt), nil
}

// sqliteBusyTimeout is how long, in milliseconds, a statement waits for a lock that
// someone else holds before it fails with "database is locked".
const sqliteBusyTimeout = 5000

type sqlite3Driver struct {
	*sqlite.Driver
}

type sqlite3DriverConn interface {
	Exec(string, []driver.Value) (driver.Result, error)
}

func (d sqlite3Driver) Open(name string) (conn driver.Conn, err error) {
	conn, err = d.Driver.Open(name)
	if err != nil {
		return
	}
	// Fylvo: with the write-ahead log a commit syncs the log once instead of a journal and
	// the database (FULL: a commit survives a power cut). The mode stays in the file.
	synchronous := "FULL"
	if testing.Testing() {
		// Only in "go test": its databases are thrown away, and waiting for the disk takes most of the time.
		synchronous = "OFF"
	}
	_, err = conn.(sqlite3DriverConn).Exec(fmt.Sprintf("PRAGMA foreign_keys = ON; PRAGMA busy_timeout = %d; "+
		"PRAGMA journal_mode = WAL; PRAGMA synchronous = %s;", sqliteBusyTimeout, synchronous), nil)
	if err != nil {
		_ = conn.Close()
	}
	return
}

func init() {
	rawsql.Register("sqlite3", sqlite3Driver{Driver: &sqlite.Driver{}})
}
