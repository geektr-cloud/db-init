# Database Initialization Sidecars

This project initializes a PostgreSQL database for an application and delivers credentials either as files or through a local, authentication-free proxy.

## Language

**Upstream**:
The existing PostgreSQL server used for administrative connections. Its connection string supplies the administrative credentials and network endpoint.

**Initialization**:
The idempotent process that verifies Upstream, creates or updates the requested database roles, creates or adopts the target database, and applies read-only grants.

**Target Database**:
The database named by `DATABASE`, owned by the read-write role when that role is requested.

**Read-write Role**:
The optional login role named by `USERNAME`. Its password is generated afresh during each Initialization.
_Avoid_: user, owner account

**Read-only Role**:
The optional login role named by `RO_USERNAME`, restricted to connection, schema usage, and selects on current and future tables and sequences in `public`.
_Avoid_: RO user, reader account

**Credential Template**:
A named output template using `UserName`, `Password`, `RoUser`, `RoPassword`, `Host`, `Port`, or `Database`. Referencing a role's fields requests creation of that role.

**Output Bundle**:
The selected combination of `.env`, `env`, and the embedded `dbenv` executable written to `OUTPUT_DIR` after successful Initialization.

**Authentication-free Proxy**:
A Pod-local PostgreSQL protocol endpoint that accepts application startup without password authentication and connects to Upstream with a generated role.
_Avoid_: public proxy, PostgreSQL server

**Readiness Probe**:
The TCP listener opened only after every enabled proxy endpoint is ready.
