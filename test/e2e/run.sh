#!/bin/sh
# Build local binaries (including the embedded dbenv) and run the real
# PostgreSQL e2e tests. Fixtures must already be running:
#
#   docker compose -f test/e2e/compose.yaml up -d
#
# Usage: test/e2e/run.sh [-run TestName] ...
set -eu

cd "$(dirname "$0")/../.."

make build

E2E_BIN_DIR="$(pwd)/bin"
export E2E_BIN_DIR

exec go test -tags=e2e -count=1 -v ./test/e2e "$@"
