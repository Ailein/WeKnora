package database

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/migrations"
	"github.com/stretchr/testify/require"
)

// postgresSchemaWithFork parses upstream's PostgreSQL migrations and then the
// fork's own, in the order RunMigrationsWithOptions applies them.
func postgresSchemaWithFork() (*schemaSnapshot, error) {
	snap, err := parsePostgresVersionedSchema(migrations.VersionedFS, "versioned")
	if err != nil {
		return nil, err
	}
	names, err := migrationFileNames(migrations.ForkVersionedFS, "fork/versioned", ".up.sql")
	if err != nil {
		return nil, err
	}
	for _, name := range names {
		raw, err := fs.ReadFile(migrations.ForkVersionedFS, "fork/versioned/"+name)
		if err != nil {
			return nil, err
		}
		if err := applyPostgresSQL(snap, string(raw)); err != nil {
			return nil, fmt.Errorf("apply fork %s: %w", name, err)
		}
	}
	return snap, nil
}

// migrationFileNames lists a directory's migration files with the suffix, in
// version order (the names are zero-padded).
func migrationFileNames(fsys fs.FS, dir, suffix string) ([]string, error) {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), suffix) {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return names, nil
}

// sharedLayout writes the migration directory a database ran while the fork's
// IM migrations shared upstream's numbering: upstream's files up to upTo, then
// the fork's first forkCount files numbered from upTo+1.
func sharedLayout(t *testing.T, upstream fs.FS, upstreamDir string, fork fs.FS, forkDir string, upTo, forkCount int) string {
	t.Helper()
	dir := t.TempDir()
	names, err := migrationFileNames(upstream, upstreamDir, ".sql")
	require.NoError(t, err)
	for _, name := range names {
		version, err := strconv.Atoi(strings.SplitN(name, "_", 2)[0])
		require.NoError(t, err)
		if version > upTo {
			continue
		}
		raw, err := fs.ReadFile(upstream, upstreamDir+"/"+name)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), raw, 0o600))
	}
	forkNames, err := migrationFileNames(fork, forkDir, ".sql")
	require.NoError(t, err)
	for _, name := range forkNames {
		parts := strings.SplitN(name, "_", 2)
		n, err := strconv.Atoi(parts[0])
		require.NoError(t, err)
		if n > forkCount {
			continue
		}
		raw, err := fs.ReadFile(fork, forkDir+"/"+name)
		require.NoError(t, err)
		shared := fmt.Sprintf("%06d_%s", upTo+n, parts[1])
		require.NoError(t, os.WriteFile(filepath.Join(dir, shared), raw, 0o600))
	}
	return dir
}

func latestForkMigration(t *testing.T, fsys fs.FS, dir string) int {
	t.Helper()
	names, err := migrationFileNames(fsys, dir, ".up.sql")
	require.NoError(t, err)
	require.NotEmpty(t, names)
	n, err := strconv.Atoi(strings.SplitN(names[len(names)-1], "_", 2)[0])
	require.NoError(t, err)
	return n
}

func forkTrackState(t *testing.T, db *sql.DB) (int, bool) {
	t.Helper()
	var version int
	var dirty bool
	require.NoError(t, db.QueryRow("SELECT version, dirty FROM "+forkMigrationsTable).Scan(&version, &dirty))
	return version, dirty
}

func TestForkMigrationsRunOnTheirOwnTrack(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "fresh.db")
	require.NoError(t, RunMigrationsWithOptions("sqlite3://unused", MigrationOptions{SQLiteDBPath: dbPath}))
	db := openSQLiteDB(t, dbPath)

	version, dirty := sqliteMigrationState(t, db)
	require.Equal(t, latestEmbeddedMigrationVersion(t, migrations.SQLiteFS, "sqlite"), version,
		"the main track stays exactly upstream's")
	require.False(t, dirty)
	forkVersion, forkDirty := forkTrackState(t, db)
	require.Equal(t, latestForkMigration(t, migrations.ForkSQLiteFS, "fork/sqlite"), forkVersion)
	require.False(t, forkDirty)
	require.True(t, sqliteColumnExists(t, db, "im_channel_sessions", "handling_mode"))
	require.True(t, sqliteColumnExists(t, db, "im_channels", "browser_config"))
	require.True(t, sqliteTableExists(t, db, "im_quick_replies"))

	// A second start changes nothing.
	require.NoError(t, RunMigrationsWithOptions("sqlite3://unused", MigrationOptions{SQLiteDBPath: dbPath}))
	again, _ := forkTrackState(t, db)
	require.Equal(t, forkVersion, again)
}

// The fork's IM migrations held SQLite 054-057 until 2026-12-12, the numbers
// upstream's wiki migrations now use. Such a database must still get those.
func TestForkSharedNumberingIsRepairedOnSQLite(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "shared.db")
	old := sharedLayout(t, migrations.SQLiteFS, "sqlite", migrations.ForkSQLiteFS, "fork/sqlite", 53, 4)
	require.NoError(t, RunMigrationsWithOptions("sqlite3://unused",
		MigrationOptions{SQLiteDBPath: dbPath, MigrationsDir: old}))
	db := openSQLiteDB(t, dbPath)
	version, _ := sqliteMigrationState(t, db)
	require.Equal(t, 57, version)
	require.False(t, sqliteTableExists(t, db, "wiki_ingest_plans"), "the old layout lacks upstream's 054")
	_, err := db.Exec(`INSERT INTO im_quick_replies (tenant_id, items) VALUES (1, '["您好"]')`)
	require.NoError(t, err)

	require.NoError(t, RunMigrationsWithOptions("sqlite3://unused", MigrationOptions{SQLiteDBPath: dbPath}))

	version, dirty := sqliteMigrationState(t, db)
	require.Equal(t, latestEmbeddedMigrationVersion(t, migrations.SQLiteFS, "sqlite"), version)
	require.False(t, dirty)
	require.True(t, sqliteTableExists(t, db, "wiki_ingest_plans"))
	forkVersion, forkDirty := forkTrackState(t, db)
	require.Equal(t, 4, forkVersion)
	require.False(t, forkDirty)
	var items string
	require.NoError(t, db.QueryRow(`SELECT items FROM im_quick_replies WHERE tenant_id = 1`).Scan(&items))
	require.Equal(t, `["您好"]`, items, "the fork's tables are kept, not made again")
	assertSQLiteMatchesPostgresSchema(t, db)
}

// A database still on the layout from before 2026-11-16 (fork IM at SQLite
// 051-053, upstream's 051-053 never run) catches up with both.
func TestForkSharedNumberingFromBeforeNovemberOnSQLite(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "november.db")
	old := sharedLayout(t, migrations.SQLiteFS, "sqlite", migrations.ForkSQLiteFS, "fork/sqlite", 50, 3)
	require.NoError(t, RunMigrationsWithOptions("sqlite3://unused",
		MigrationOptions{SQLiteDBPath: dbPath, MigrationsDir: old}))
	db := openSQLiteDB(t, dbPath)
	require.False(t, sqliteTableExists(t, db, "credential_vault_items"))

	require.NoError(t, RunMigrationsWithOptions("sqlite3://unused", MigrationOptions{SQLiteDBPath: dbPath}))

	version, dirty := sqliteMigrationState(t, db)
	require.Equal(t, latestEmbeddedMigrationVersion(t, migrations.SQLiteFS, "sqlite"), version)
	require.False(t, dirty)
	require.True(t, sqliteTableExists(t, db, "credential_vault_items"))
	require.True(t, sqliteColumnExists(t, db, "tenants", "default_settings"))
	require.True(t, sqliteTableExists(t, db, "wiki_ingest_plans"))
	forkVersion, _ := forkTrackState(t, db)
	require.Equal(t, 4, forkVersion, "fork 1-3 recorded, 4 run")
	require.True(t, sqliteColumnExists(t, db, "im_channels", "browser_config"))
	assertSQLiteMatchesPostgresSchema(t, db)
}

// A database that never ran the fork's migrations keeps its version and gets
// the fork track from the start.
func TestUpstreamSQLiteDatabaseGetsTheForkTrack(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "upstream.db")
	latest := latestEmbeddedMigrationVersion(t, migrations.SQLiteFS, "sqlite")
	old := sharedLayout(t, migrations.SQLiteFS, "sqlite", migrations.ForkSQLiteFS, "fork/sqlite", latest, 0)
	require.NoError(t, RunMigrationsWithOptions("sqlite3://unused",
		MigrationOptions{SQLiteDBPath: dbPath, MigrationsDir: old}))

	require.NoError(t, RunMigrationsWithOptions("sqlite3://unused", MigrationOptions{SQLiteDBPath: dbPath}))

	db := openSQLiteDB(t, dbPath)
	version, _ := sqliteMigrationState(t, db)
	require.Equal(t, latest, version)
	forkVersion, _ := forkTrackState(t, db)
	require.Equal(t, 4, forkVersion)
	require.True(t, sqliteColumnExists(t, db, "im_channel_sessions", "handling_mode"))
}

type fakeCatalog map[string]bool

func (c fakeCatalog) hasTable(_ context.Context, table string) (bool, error) { return c[table], nil }
func (c fakeCatalog) hasColumn(_ context.Context, table, column string) (bool, error) {
	return c[table+"."+column], nil
}

func TestForkRewindTargetOnPostgres(t *testing.T) {
	afterNovember := fakeCatalog{"credential_vault_items": true}
	beforeNovember := fakeCatalog{}
	upstreamOnly := fakeCatalog{"credential_vault_items": true, "wiki_ingest_plans": true, "mcp_metadata": true}
	for _, tc := range []struct {
		name    string
		catalog fakeCatalog
		version uint
		want    uint
	}{
		{"fork 138-141 since November", afterNovember, 141, 137},
		{"fork at 140, before im_browser", afterNovember, 140, 137},
		{"fork 138-141 that also skipped 134-136 in November", beforeNovember, 141, 133},
		{"still on the November layout", beforeNovember, 136, 133},
		{"still on the October layout", fakeCatalog{}, 94, 91},
		{"upstream's own 141", upstreamOnly, 141, 141},
		{"already past the shared numbers", upstreamOnly, 143, 143},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := forkRewindTarget(context.Background(), tc.catalog, postgresForkEras, tc.version)
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
}

// freshPostgresDatabase creates an empty database on the server of
// WEKNORA_MIGRATION_TEST_POSTGRES_DSN and returns its DSN.
func freshPostgresDatabase(t *testing.T) string {
	t.Helper()
	base := os.Getenv("WEKNORA_MIGRATION_TEST_POSTGRES_DSN")
	if base == "" {
		t.Skip("set WEKNORA_MIGRATION_TEST_POSTGRES_DSN to run PostgreSQL migration tests")
	}
	admin, err := sql.Open("postgres", base)
	require.NoError(t, err)
	t.Cleanup(func() { _ = admin.Close() })
	name := fmt.Sprintf("fork_migration_%d", time.Now().UnixNano())
	_, err = admin.Exec("CREATE DATABASE " + name)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = admin.Exec("DROP DATABASE IF EXISTS " + name + " WITH (FORCE)") })
	u, err := url.Parse(base)
	require.NoError(t, err)
	u.Path = "/" + name
	return u.String()
}

func postgresState(t *testing.T, db *sql.DB, table string) (int, bool) {
	t.Helper()
	var version int
	var dirty bool
	require.NoError(t, db.QueryRow("SELECT version, dirty FROM "+table).Scan(&version, &dirty))
	return version, dirty
}

func postgresHas(t *testing.T, db *sql.DB, table, column string) bool {
	t.Helper()
	var catalog schemaCatalog = postgresCatalog{db: db}
	var (
		has bool
		err error
	)
	if column == "" {
		has, err = catalog.hasTable(context.Background(), table)
	} else {
		has, err = catalog.hasColumn(context.Background(), table, column)
	}
	require.NoError(t, err)
	return has
}

// Production's case: a database on the layout of 2026-11-16 to 12-12 (fork IM
// at 138-141) upgrades to upstream's 138-143 plus the fork track.
func TestForkSharedNumberingIsRepairedOnPostgres(t *testing.T) {
	dsn := freshPostgresDatabase(t)
	old := sharedLayout(t, migrations.VersionedFS, "versioned", migrations.ForkVersionedFS, "fork/versioned", 137, 4)
	require.NoError(t, RunMigrationsWithOptions(dsn, MigrationOptions{MigrationsDir: old}))
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	version, _ := postgresState(t, db, "schema_migrations")
	require.Equal(t, 141, version)
	require.False(t, postgresHas(t, db, "wiki_ingest_plans", ""))
	_, err = db.Exec(`INSERT INTO im_quick_replies (tenant_id, items) VALUES (1, '["您好"]')`)
	require.NoError(t, err)

	require.NoError(t, RunMigrationsWithOptions(dsn, MigrationOptions{AutoRecoverDirty: true}))

	version, dirty := postgresState(t, db, "schema_migrations")
	require.Equal(t, latestEmbeddedMigrationVersion(t, migrations.VersionedFS, "versioned"), version)
	require.False(t, dirty)
	require.True(t, postgresHas(t, db, "wiki_ingest_plans", ""))
	require.True(t, postgresHas(t, db, "task_pending_ops", "claim_epoch"))
	forkVersion, forkDirty := postgresState(t, db, forkMigrationsTable)
	require.Equal(t, 4, forkVersion)
	require.False(t, forkDirty)
	var items string
	require.NoError(t, db.QueryRow(`SELECT items FROM im_quick_replies WHERE tenant_id = 1`).Scan(&items))
	require.JSONEq(t, `["您好"]`, items)
}

// A database that went through the 2026-11-16 renumbering (fork IM 134-136
// moved to 138-140) skipped upstream's 134-136 then; it gets them now too.
func TestForkSharedNumberingFromBeforeNovemberOnPostgres(t *testing.T) {
	dsn := freshPostgresDatabase(t)
	november := sharedLayout(t, migrations.VersionedFS, "versioned", migrations.ForkVersionedFS, "fork/versioned", 133, 3)
	require.NoError(t, RunMigrationsWithOptions(dsn, MigrationOptions{MigrationsDir: november}))
	december := sharedLayout(t, migrations.VersionedFS, "versioned", migrations.ForkVersionedFS, "fork/versioned", 137, 4)
	require.NoError(t, RunMigrationsWithOptions(dsn, MigrationOptions{MigrationsDir: december}))
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	version, _ := postgresState(t, db, "schema_migrations")
	require.Equal(t, 141, version)
	require.False(t, postgresHas(t, db, "credential_vault_items", ""), "the 11-16 renumbering skipped 136")

	require.NoError(t, RunMigrationsWithOptions(dsn, MigrationOptions{AutoRecoverDirty: true}))

	version, dirty := postgresState(t, db, "schema_migrations")
	require.Equal(t, latestEmbeddedMigrationVersion(t, migrations.VersionedFS, "versioned"), version)
	require.False(t, dirty)
	require.True(t, postgresHas(t, db, "credential_vault_items", ""))
	require.True(t, postgresHas(t, db, "tenants", "default_settings"))
	require.True(t, postgresHas(t, db, "wiki_ingest_plans", ""))
	forkVersion, _ := postgresState(t, db, forkMigrationsTable)
	require.Equal(t, 4, forkVersion)
}

// A fresh PostgreSQL database gets upstream's migrations and the fork track,
// and its schema is what parsing both migration sets says it is.
func TestForkMigrationsOnFreshPostgres(t *testing.T) {
	dsn := freshPostgresDatabase(t)
	require.NoError(t, RunMigrationsWithOptions(dsn, MigrationOptions{}))
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	version, _ := postgresState(t, db, "schema_migrations")
	require.Equal(t, latestEmbeddedMigrationVersion(t, migrations.VersionedFS, "versioned"), version)
	forkVersion, _ := postgresState(t, db, forkMigrationsTable)
	require.Equal(t, 4, forkVersion)
	require.True(t, postgresHas(t, db, "im_channels", "browser_config"))
}
