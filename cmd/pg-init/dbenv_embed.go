//go:build embed_dbenv

package main

import _ "embed"

// dbenvBinary is the statically linked dbenv executable built into
// cmd/pg-init/dbenv before compiling with -tags embed_dbenv.
//
//go:embed dbenv
var dbenvBinary []byte
