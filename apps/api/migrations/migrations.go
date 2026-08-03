// Package migrations embeds the SQL migration files.
//
// The embed lives here rather than in the store package because go:embed cannot reach
// outside its own directory, and keeping the SQL at apps/api/migrations is worth a
// one-file package.
//
// Embedding rather than reading from disk means a built binary carries its own schema, so
// a deployment cannot drift from the migrations that shipped with it.
package migrations

import "embed"

//go:embed *.sql
var FS embed.FS

// Dir is the path within FS that goose walks.
const Dir = "."
