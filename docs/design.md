# Design

## Scope

Three Go commands share one module:

- `cmd/pg-init`: initialize PostgreSQL and render an Output Bundle, then exit.
- `cmd/dbenv`: inject or consume the generated `.env` in minimal containers.
- `cmd/pg-proxy`: initialize PostgreSQL and serve authentication-free read-write and/or read-only protocol endpoints.

The release produces two independent images. The `pg-init` image contains only `pg-init`; a statically linked `dbenv` executable is embedded into it at build time. The `pg-proxy` image contains only `pg-proxy`.

## Configuration

Command-line flags override environment variables, which override defaults. Repeated `--env-template` flags replace all `ENV_TEMPLATE_*` values. Both commands require `UPSTREAM` and `DATABASE`.

One resolved configuration module owns common parsing semantics for the two command adapters. Common environment values are trimmed and empty values count as unset. Wait durations accept non-negative fractional seconds; zero selects the default. Version and extension flags are repeatable, replace environment values on first use, and append thereafter. Explicit empty flags still override their environment values.

Common defaults:

- `USERNAME = DATABASE`
- `RO_USERNAME = <USERNAME>-ro`
- `WAIT_PERIOD_SECONDS = 1`
- `WAIT_TIMEOUT_SECONDS = 30`
- `EXPECTED_VERSIONS` and `EXPECTED_EXTENSIONS` are empty, disabling those assertions.

`pg-init` defaults:

- `OUTPUT_DIR = /outputs`
- `USE_DOT_ENV = true`
- `USE_ENV_TOOL = true`, forcing `USE_DOT_ENV = true`
- `USE_SCRIPT_ENV = false`

`pg-proxy` defaults:

- `FWD_RW = true`
- `FWD_RO = false`
- `PORT = 5432`
- `RO_PORT = 6543`
- `PROBE_PORT = 7654`

## Verification and waiting

Parse and validate all configuration and Credential Templates before connecting. Retry temporary network failures, PostgreSQL connection exceptions, startup/shutdown states, and connection-slot exhaustion until the timeout. Invalid credentials, invalid upstream databases, assertion failures, and other permanent server/configuration errors fail immediately.

Each version expectation is a prefix converted to an anchored regular expression: `16` becomes `^16\..*`, and `17.1` becomes `^17\.1\..*`. Multiple server versions are alternatives. Every extension expectation must be installed in the Upstream administrative database; `vector@0.8` applies the same prefix rule to `pg_extension.extversion`. Initialization does not install extensions into the Target Database.

## Initialization

Initialization is idempotent. Passwords contain exactly 32 alphanumeric characters from `crypto/rand`.

For each requested role, create it when absent and otherwise update its password. Create the Target Database when absent. When a read-write role is requested, make it the database owner. Apply read-only grants to `public` tables and sequences, including default privileges for future objects created by the read-write role. If only the read-only role is requested, the upstream administrative role retains ownership and is used for default privileges.

Never drop existing databases, roles, or objects. Quote PostgreSQL identifiers; do not interpolate unvalidated names into SQL.

## Credential rendering

Templates use Go template syntax with the seven function-style variables shown in CONTEXT.md, for example `{{UserName}}`. One preparation step parses and validates the AST, retains the compiled templates, and determines which roles are needed before Initialization. Rendering consumes only this prepared result; callers cannot bypass preparation through the normal interface. Unknown variables and malformed `NAME=TEMPLATE` values are configuration errors.

With no templates, render one `DB_URL` containing a standard PostgreSQL URL for the read-write role. Write outputs atomically:

- `.env`: dotenv assignments, mode `0444`.
- `env`: POSIX `export` assignments, mode `0444`.
- `dbenv`: the embedded executable, mode `0555`.

`dbenv exec` overlays `.env` values on inherited environment variables and replaces itself with the requested process. `patch-dotenv` appends the source dotenv to the destination, creating it when necessary. Neither command logs credentials.

## Proxy protocol

The read-write and read-only endpoints listen on loopback. The readiness listener binds all interfaces for kubelet TCP probes.

During PostgreSQL startup, reject client SSL and GSSAPI encryption negotiation with `N`; applications should use `sslmode=disable` or `prefer`. Connect to Upstream using the selected generated role and the upstream TLS settings. Preserve application runtime parameters where possible. After upstream authentication, send the client authentication success, upstream parameter statuses, backend key data, and ready status, then relay bytes in both directions.

Track live upstream connections so PostgreSQL CancelRequest packets cancel the corresponding upstream session. Individual connection failures do not stop healthy listeners. Listener failure or process cancellation shuts down the service. Open the probe listener only after every enabled data listener is bound.

## Project layout

Use a single module, minimal `main` packages, and focused `internal` packages. Use `pgx/v5` for PostgreSQL, the standard library for CLI parsing and templates, and manual constructor wiring without a DI framework.

Unit tests run with `go test -race ./...`. Connection-level proxy tests cross the same `NewServer` / `Listen` / `Serve` interface as the production caller, using real loopback listeners and a shared fake Upstream; private codec tests remain for malformed packets and other local rules. Real PostgreSQL tests live under `test/e2e` and are excluded from GitHub Actions. Compose provides PostgreSQL 17, 18, and 19 with pgvector.

## Release

Tag pushes matching `pg-init/v*` run unit/static checks and publish multi-architecture images to GHCR:

- `ghcr.io/geektr-cloud/db-init/pg-init:latest` and `:<version>`
- `ghcr.io/geektr-cloud/db-init/pg-proxy:latest` and `:<version>`

`<version>` is the tag with the `pg-init/` prefix removed. GitHub Actions uses current stable major action versions and does not run e2e tests.
