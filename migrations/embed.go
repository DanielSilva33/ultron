// Package migrations embeds the forward-only SQL migrations. A file is named
// NNNN_name.sql; once applied it must never change (its checksum is stored).
package migrations

import "embed"

//go:embed *.sql
var FS embed.FS
