// Package e2e contains real PostgreSQL end-to-end tests.
//
// The tests are guarded by the e2e build tag so that a plain go test ./...
// does not require running PostgreSQL servers. Use test/e2e/run.sh, which
// builds the binaries and runs go test -tags=e2e.
package e2e
