package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/migrations"
	"github.com/golang-migrate/migrate/v4"
	migratedb "github.com/golang-migrate/migrate/v4/database"
	postgresmigrate "github.com/golang-migrate/migrate/v4/database/postgres"
	sqlite3migrate "github.com/golang-migrate/migrate/v4/database/sqlite3"
	"github.com/golang-migrate/migrate/v4/source/iofs"
)

// forkMigrationsTable is the version table of the fork's own migrations in
// migrations/fork. They run after upstream's on this separate track, so the two
// numberings never meet (see migrations/fork/README.md).
const forkMigrationsTable = "fork_schema_migrations"

// forkSharedEra is a range of main-track versions the fork's IM migrations
// held while they shared upstream's numbering, and a table that upstream's
// migration with one of those numbers creates. A database whose version lies
// in the range but lacks the table ran the fork's files under those numbers and
// skipped upstream's.
type forkSharedEra struct {
	first, last   uint
	upstreamTable string
	// replayable means upstream's files from first up to the era after it can
	// run again on a database that already has some of them (IF NOT EXISTS,
	// ALTER ... TYPE, DROP/CREATE INDEX), so the version can go back before
	// first even after the database moved past the era.
	replayable bool
}

// postgresForkEras, newest first. The 10-28 era is only rewound while the
// database is still in it: upstream's 095-133 cannot run twice.
var postgresForkEras = []forkSharedEra{
	{first: 138, last: 141, upstreamTable: "wiki_ingest_plans", replayable: true},      // sync of 2026-12-12
	{first: 134, last: 136, upstreamTable: "credential_vault_items", replayable: true}, // sync of 2026-11-16
	{first: 92, last: 94, upstreamTable: "mcp_metadata"},                               // sync of 2026-10-28
}

var sqliteForkEras = []forkSharedEra{
	{first: 54, last: 57, upstreamTable: "wiki_ingest_plans", replayable: true},      // sync of 2026-12-12
	{first: 51, last: 53, upstreamTable: "credential_vault_items", replayable: true}, // sync of 2026-11-16
}

// forkMigrationMarkers tells which fork migrations a database already has, by
// what each one adds: forkMigrationMarkers[i] belongs to fork migration i+1.
var forkMigrationMarkers = []struct{ table, column string }{
	{"im_channel_sessions", "handling_mode"}, // 000001_im_session_handling_mode
	{"im_channels", "handoff_config"},        // 000002_im_handoff
	{"im_quick_replies", ""},                 // 000003_im_inbox
	{"im_channels", "browser_config"},        // 000004_im_browser
}

// schemaCatalog answers whether a table or a column exists.
type schemaCatalog interface {
	hasTable(ctx context.Context, table string) (bool, error)
	hasColumn(ctx context.Context, table, column string) (bool, error)
}

type postgresCatalog struct{ db *sql.DB }

func (c postgresCatalog) hasTable(ctx context.Context, table string) (bool, error) {
	var found bool
	err := c.db.QueryRowContext(ctx, `SELECT to_regclass($1) IS NOT NULL`, table).Scan(&found)
	return found, err
}

func (c postgresCatalog) hasColumn(ctx context.Context, table, column string) (bool, error) {
	var found bool
	err := c.db.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM information_schema.columns
		WHERE table_schema = ANY (current_schemas(false)) AND table_name = $1 AND column_name = $2)`,
		table, column).Scan(&found)
	return found, err
}

type sqliteCatalog struct{ db *sql.DB }

func (c sqliteCatalog) hasTable(ctx context.Context, table string) (bool, error) {
	var n int
	err := c.db.QueryRowContext(ctx,
		`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, table).Scan(&n)
	return n > 0, err
}

func (c sqliteCatalog) hasColumn(ctx context.Context, table, column string) (bool, error) {
	var n int
	err := c.db.QueryRowContext(ctx,
		`SELECT count(*) FROM pragma_table_info(?) WHERE name = ?`, table, column).Scan(&n)
	return n > 0, err
}

// openForkCatalog opens what repairs and baselines read the schema through. For
// SQLite it reuses the migrator's open database; for PostgreSQL it opens its own
// pool, which the returned close releases.
func openForkCatalog(dsn string, sqliteDB *sql.DB) (schemaCatalog, func(), error) {
	if sqliteDB != nil {
		return sqliteCatalog{db: sqliteDB}, func() {}, nil
	}
	connDSN, _, err := parsePostgresMigrateConfig(dsn)
	if err != nil {
		return nil, nil, err
	}
	db, err := sql.Open("postgres", connDSN)
	if err != nil {
		return nil, nil, fmt.Errorf("open postgres for the fork migration check: %w", err)
	}
	return postgresCatalog{db: db}, func() { _ = db.Close() }, nil
}

// hasForkTrack reports whether the database already runs the fork's migrations
// on their own track. Such a database needs no repair.
func hasForkTrack(ctx context.Context, catalog schemaCatalog) (bool, error) {
	return catalog.hasTable(ctx, forkMigrationsTable)
}

// rewindForkSharedHistory sets the main track back to before the fork's old
// numbers, once, for a database that ran the fork's IM migrations under them,
// so upstream's migrations with those numbers run. It does nothing for a
// database without the fork's columns or already on the fork track.
func rewindForkSharedHistory(
	ctx context.Context, m *migrate.Migrate, catalog schemaCatalog, version uint, isSQLite bool,
) error {
	if onTrack, err := hasForkTrack(ctx, catalog); err != nil || onTrack {
		return err
	}
	if hasFork, err := catalog.hasColumn(ctx, "im_channel_sessions", "handling_mode"); err != nil || !hasFork {
		return err
	}
	eras := postgresForkEras
	if isSQLite {
		eras = sqliteForkEras
	}
	target, err := forkRewindTarget(ctx, catalog, eras, version)
	if err != nil {
		return err
	}
	if target == version {
		return nil
	}
	logger.Warnf(ctx, "[Migration] The fork's IM migrations held versions that upstream's now use; "+
		"setting version %d back to %d so upstream's migrations run (see migrations/fork/README.md)",
		version, target)
	if err := m.Force(int(target)); err != nil {
		return fmt.Errorf("set migration version back to %d for upstream's skipped migrations: %w", target, err)
	}
	return nil
}

// forkRewindTarget returns the version the main track should resume from. It
// starts from the era the version lies in, then goes back past each older
// replayable era whose upstream table is still absent.
func forkRewindTarget(ctx context.Context, catalog schemaCatalog, eras []forkSharedEra, version uint) (uint, error) {
	target := version
	for _, era := range eras {
		inEra := version >= era.first && version <= era.last
		pastEra := target > era.last && era.replayable
		if !inEra && !pastEra {
			continue
		}
		has, err := catalog.hasTable(ctx, era.upstreamTable)
		if err != nil {
			return version, err
		}
		if !has {
			target = era.first - 1
		}
	}
	return target, nil
}

// warnForkSkippedForGood logs upstream migrations a database skipped in an era
// that cannot be replayed, so an operator can apply them by hand.
func warnForkSkippedForGood(ctx context.Context, catalog schemaCatalog, version uint, isSQLite bool) {
	if isSQLite {
		return
	}
	for _, era := range postgresForkEras {
		if era.replayable || version <= era.last {
			continue
		}
		if has, err := catalog.hasTable(ctx, era.upstreamTable); err == nil && !has {
			logger.Warnf(ctx, "[Migration] table %s is missing: this database ran the fork's IM migrations as "+
				"%06d-%06d and skipped upstream's migrations with those numbers. Apply migrations/versioned/"+
				"%06d-%06d by hand (see migrations/fork/README.md).",
				era.upstreamTable, era.first, era.last, era.first, era.last)
		}
	}
}

// forkBaseline returns how many of the fork's migrations a database already has,
// counted from the first while each one's change is present.
func forkBaseline(ctx context.Context, catalog schemaCatalog) (int, error) {
	n := 0
	for _, marker := range forkMigrationMarkers {
		var (
			has bool
			err error
		)
		if marker.column == "" {
			has, err = catalog.hasTable(ctx, marker.table)
		} else {
			has, err = catalog.hasColumn(ctx, marker.table, marker.column)
		}
		if err != nil {
			return 0, err
		}
		if !has {
			break
		}
		n++
	}
	return n, nil
}

// runForkMigrations applies migrations/fork on its own track. A database that
// ran the fork's migrations under the old shared numbering starts the track at
// what it already has, because SQLite's ADD COLUMN cannot run twice.
func runForkMigrations(ctx context.Context, dsn string, opts MigrationOptions, catalog schemaCatalog) error {
	isSQLite := opts.SQLiteDBPath != "" || strings.HasPrefix(dsn, "sqlite3://")
	onTrack, err := hasForkTrack(ctx, catalog)
	if err != nil {
		return fmt.Errorf("check the fork migration track: %w", err)
	}
	baseline := 0
	if !onTrack {
		if baseline, err = forkBaseline(ctx, catalog); err != nil {
			return fmt.Errorf("check which fork migrations ran: %w", err)
		}
	}

	m, err := openForkMigrate(dsn, opts, isSQLite)
	if err != nil {
		return err
	}
	defer m.Close()

	if baseline > 0 {
		logger.Infof(ctx, "[Migration] The fork's first %d migrations ran on the shared track; "+
			"recording them on %s", baseline, forkMigrationsTable)
		if err := m.Force(baseline); err != nil {
			return fmt.Errorf("record the fork migrations that already ran: %w", err)
		}
	}

	if version, dirty, err := m.Version(); err == nil && dirty {
		if !opts.AutoRecoverDirty {
			return fmt.Errorf("fork migration track is dirty at version %d", version)
		}
		if err := recoverFromDirtyState(ctx, m, version); err != nil {
			return fmt.Errorf("fork migration track: %w", err)
		}
	}
	if err := m.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		version, dirty, verr := m.Version()
		if verr != nil || !dirty || !opts.AutoRecoverDirty {
			return fmt.Errorf("fork migrations failed: %w", err)
		}
		if err := recoverFromDirtyState(ctx, m, version); err != nil {
			return fmt.Errorf("fork migration track: %w", err)
		}
		if err := m.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
			return fmt.Errorf("fork migrations failed after recovery: %w", err)
		}
	}
	if version, _, err := m.Version(); err == nil {
		logger.Infof(ctx, "[Migration] Fork migrations at version %d", version)
	}
	return nil
}

// openForkMigrate opens a migrator for migrations/fork whose version table is
// forkMigrationsTable.
func openForkMigrate(dsn string, opts MigrationOptions, isSQLite bool) (*migrate.Migrate, error) {
	var (
		dbDriver migratedb.Driver
		fsys     fs.FS
		dir      string
		dbName   string
	)
	if isSQLite {
		dbPath := opts.SQLiteDBPath
		if dbPath == "" {
			dbPath = sqlitePathFromMigrateDSN(dsn)
		}
		if err := validateWritableSQLitePath(dbPath); err != nil {
			return nil, err
		}
		sqlDB, err := sql.Open("sqlite3", BuildSQLiteMigrateDSN(dbPath))
		if err != nil {
			return nil, fmt.Errorf("open sqlite for fork migrations: %w", err)
		}
		drv, err := sqlite3migrate.WithInstance(sqlDB, &sqlite3migrate.Config{MigrationsTable: forkMigrationsTable})
		if err != nil {
			_ = sqlDB.Close()
			return nil, fmt.Errorf("create sqlite driver for fork migrations: %w", err)
		}
		dbDriver, fsys, dir, dbName = drv, migrations.ForkSQLiteFS, "fork/sqlite", "sqlite3"
	} else {
		connDSN, cfg, err := parsePostgresMigrateConfig(dsn)
		if err != nil {
			return nil, err
		}
		forkCfg := *cfg
		forkCfg.MigrationsTable = forkMigrationsTable
		forkCfg.MigrationsTableQuoted = false
		sqlDB, err := sql.Open("postgres", connDSN)
		if err != nil {
			return nil, fmt.Errorf("open postgres for fork migrations: %w", err)
		}
		conn, err := sqlDB.Conn(context.Background())
		if err != nil {
			_ = sqlDB.Close()
			return nil, fmt.Errorf("acquire postgres connection for fork migrations: %w", err)
		}
		px, err := postgresmigrate.WithConnection(context.Background(), conn, &forkCfg)
		if err != nil {
			_ = conn.Close()
			_ = sqlDB.Close()
			return nil, fmt.Errorf("create postgres driver for fork migrations: %w", err)
		}
		dbDriver = &ownedMigrateDriver{Driver: px, sqlDB: sqlDB}
		fsys, dir, dbName = migrations.ForkVersionedFS, "fork/versioned", "postgres"
	}
	src, err := iofs.New(fsys, dir)
	if err != nil {
		_ = dbDriver.Close()
		return nil, fmt.Errorf("read embedded fork migrations: %w", err)
	}
	m, err := migrate.NewWithInstance("iofs", src, dbName, dbDriver)
	if err != nil {
		_ = src.Close()
		_ = dbDriver.Close()
		return nil, fmt.Errorf("create fork migrator: %w", err)
	}
	return m, nil
}
