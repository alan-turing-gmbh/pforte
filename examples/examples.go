// Package examples holds the example configuration, so that `pforte example`
// can print it: who installed the binary alone has no checkout to copy from.
package examples

import _ "embed"

// Config is examples/pforte.toml.
//
//go:embed pforte.toml
var Config string
