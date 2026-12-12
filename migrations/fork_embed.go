package migrations

import "embed"

// ForkVersionedFS embeds this fork's own PostgreSQL migrations. They run on a
// track of their own (version table fork_schema_migrations) after upstream's,
// so upstream can number its migrations freely: see fork/README.md.
//
//go:embed fork/versioned/*.sql
var ForkVersionedFS embed.FS

// ForkSQLiteFS embeds this fork's own SQLite migrations, on the same track.
//
//go:embed fork/sqlite/*.sql
var ForkSQLiteFS embed.FS
