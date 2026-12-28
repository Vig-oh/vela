// Package std embeds Vela's standard library modules into the compiler binary.
package std

import "embed"

// FS holds all embedded .vela standard library files.
//
//go:embed *.vela
var FS embed.FS
