# The fork's own migrations

`versioned/` (PostgreSQL) and `sqlite/` hold the schema changes this fork adds on
top of upstream Tencent/WeKnora. They run after upstream's migrations on a
separate track. Its version table is `fork_schema_migrations`, so the numbers
here start at 1 and never meet upstream's.

## Why a separate track

Until 2026-12-12 the fork put its migrations after upstream's in
`migrations/versioned` and `migrations/sqlite`, and renumbered them at every
upstream sync (092–094, then 134–136, then 138–141). golang-migrate records one
version per database and runs only files numbered above it. A database that had
run the fork's files under a number therefore skipped upstream's file when
upstream later took that number. The 12-12 sync would have skipped upstream's
138–141, then failed on 142 and left the database dirty.

`internal/database/fork_migration.go` repairs databases from that time, once,
before migrating:

- **Main track.** When the main track's version is one the fork's files held,
  and the table upstream's file creates is absent, the version is set back, so
  upstream's files run. If the 11-16 sync also skipped upstream's 134–136
  (SQLite 051–053), it goes back to before them; those files can run again.
- **Fork track.** It starts at the fork migrations the database already has,
  told by the columns each one adds, so they do not run twice. SQLite's
  `ADD COLUMN` cannot run twice.

## Adding a migration

Add the next number to both directories, PostgreSQL and SQLite, as upstream
does. Never add fork files to `migrations/versioned` or `migrations/sqlite`.
At an upstream sync those two directories stay exactly upstream's.
