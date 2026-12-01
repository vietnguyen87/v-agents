// Package migrations embeds the ordered SQL schema migrations.
// Files are named NNNN_description.sql and applied once, in order.
package migrations

import "embed"

//go:embed *.sql
var Files embed.FS
