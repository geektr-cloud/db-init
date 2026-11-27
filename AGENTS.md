# Project Guide

## Project

Single Go module for three PostgreSQL sidecar commands: `pg-init`, `dbenv`, and `pg-proxy`. Domain terms and behavior contracts are in `CONTEXT.md` and `docs/design.md`.

## Commands

- `make test`: run unit tests with the race detector; e2e files use the `e2e` build tag and must stay excluded.
- `make build`: build local static binaries into `bin/`, including the embedded `dbenv` build of `pg-init`.
- `make test-e2e`: run real PostgreSQL tests; start fixtures first with `docker compose -f test/e2e/compose.yaml up -d`.
- `make docker-build`: build both runtime image targets.
- `go vet ./...`: static checks.

## Constraints

- Keep command entry points small; shared behavior belongs in focused `internal` packages.
- `internal/pgconfig` owns all common flag/environment/default semantics for `pg-init` and `pg-proxy`; command adapters keep only their specialized options.
- Use `pgx/v5`, standard-library flags/templates, and manual wiring. Do not introduce an ORM, Cobra/Viper, or a DI framework.
- Never log generated passwords or complete credentialed connection strings.
- Quote PostgreSQL identifiers and preserve idempotent, non-destructive initialization.
- Proxy data ports remain loopback-only; only the readiness probe listens on all interfaces.
- Prepare Credential Templates through `render.Prepare` before Initialization; render only the resulting `Prepared` value.
- Proxy connection-level tests use `NewServer` / `Listen` / `Serve` with real loopback listeners; reserve private codec tests for local protocol rules.
- `cmd/pg-init/dbenv` is a generated binary and must not be committed. The embed build uses `-tags=embed_dbenv`.
- GitHub Actions run unit/static checks only, never e2e. Release tags match `pg-init/v*` and publish both GHCR images.
