//go:build !embed_dbenv

package main

// dbenvBinary is empty unless the build embeds the real dbenv executable with
// -tags embed_dbenv. Keeping a stub lets go test ./... run without a binary
// artifact.
var dbenvBinary []byte
