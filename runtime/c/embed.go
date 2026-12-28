// Package crt embeds Vela's native C99 reference-counting runtime.
package crt

import _ "embed"

// Header contains vela_rt.h.
//
//go:embed src/vela_rt.h
var Header string

// Source contains vela_rt.c.
//
//go:embed src/vela_rt.c
var Source string
