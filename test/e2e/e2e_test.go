//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"debug/elf"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/geektr-cloud/db-init/internal/dotenv"
)

const vectorVersionPrefix = "0.8"

type pgServer struct {
	major int
	port  int
	// expectedVersion is passed to pg-init --expected-versions. It is empty
	// for pre-release servers whose server_version (for example 19rc2) has no
	// dotted form the prefix rule can express; the test still asserts the
	// major version directly against the server.
	expectedVersion string
}

var servers = []pgServer{
	{17, 15417, "17"},
	{18, 15418, "18"},
	{19, 15419, ""},
}

func (s pgServer) name() string { return fmt.Sprintf("pg%d", s.major) }

func (s pgServer) upstream() string {
	return fmt.Sprintf("postgres://postgres:postgres@127.0.0.1:%d/postgres?sslmode=disable", s.port)
}

var (
	binDirOnce sync.Once
	binDirPath string
	binDirErr  error

	databaseCounter atomic.Int64

	passwordPattern = regexp.MustCompile(`^[A-Za-z0-9]{32}$`)
)

func binDir(t *testing.T) string {
	t.Helper()
	binDirOnce.Do(func() {
		if dir := os.Getenv("E2E_BIN_DIR"); dir != "" {
			binDirPath = dir
			return
		}
		wd, err := os.Getwd()
		if err != nil {
			binDirErr = err
			return
		}
		binDirPath = filepath.Clean(filepath.Join(wd, "..", "..", "bin"))
	})
	if binDirErr != nil {
		t.Fatalf("locate bin directory: %v", binDirErr)
	}
	return binDirPath
}

func binPath(t *testing.T, name string) string {
	t.Helper()
	path := filepath.Join(binDir(t), name)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("%s binary not found at %s (run make build or test/e2e/run.sh): %v", name, path, err)
	}
	return path
}

func commandEnv(extra ...string) []string {
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + os.Getenv("HOME"),
	}
	if tmp, ok := os.LookupEnv("TMPDIR"); ok {
		env = append(env, "TMPDIR="+tmp)
	}
	return append(env, extra...)
}

func uniqueDatabase(t *testing.T, srv pgServer, label string) string {
	t.Helper()
	clean := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_':
			return r
		default:
			return '_'
		}
	}, label)
	database := fmt.Sprintf("e2e_%s_%d_%d", clean, time.Now().UnixNano(), databaseCounter.Add(1))
	if len(database)+len("-ro") > 63 {
		t.Fatalf("generated database name %q is too long", database)
	}
	t.Cleanup(func() { dropArtifacts(t, srv, database) })
	return database
}

func dropArtifacts(t *testing.T, srv pgServer, database string) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	admin, err := pgx.Connect(ctx, srv.upstream())
	if err != nil {
		t.Logf("cleanup %s: connect admin: %v", database, err)
		return
	}
	defer admin.Close(context.Background())

	_, _ = admin.Exec(ctx,
		"SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()",
		database)
	if _, err := admin.Exec(ctx, "DROP DATABASE IF EXISTS "+pgx.Identifier{database}.Sanitize()); err != nil {
		t.Logf("cleanup %s: drop database: %v", database, err)
	}
	for _, role := range []string{database + "-ro", database} {
		if _, err := admin.Exec(ctx, "DROP ROLE IF EXISTS "+pgx.Identifier{role}.Sanitize()); err != nil {
			t.Logf("cleanup %s: drop role %s: %v", database, role, err)
		}
	}
}

func runCommand(t *testing.T, name string, env []string, args ...string) (stdout, stderr string, exitCode int, elapsed time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = env
	var out, errOut bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errOut

	start := time.Now()
	err := cmd.Run()
	elapsed = time.Since(start)
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("run %s: %v", filepath.Base(name), err)
		}
		exitCode = exitErr.ExitCode()
	}
	return out.String(), errOut.String(), exitCode, elapsed
}

func standardInitArgs(srv pgServer, database, outputDir string) []string {
	args := []string{
		"--upstream", srv.upstream(),
		"--database", database,
		"--expected-extensions", "vector@" + vectorVersionPrefix,
		"--env-template", "DB_URL=postgresql://{{UserName}}:{{Password}}@{{Host}}:{{Port}}/{{Database}}?sslmode=disable",
		"--env-template", "RO_DB_URL=postgresql://{{RoUser}}:{{RoPassword}}@{{Host}}:{{Port}}/{{Database}}?sslmode=disable",
		"--use-script-env",
		"--output-dir", outputDir,
	}
	if srv.expectedVersion != "" {
		args = append(args, "--expected-versions", srv.expectedVersion)
	}
	return args
}

type bundle struct {
	dir       string
	dotenv    map[string]string
	scriptEnv map[string]string
	dbURL     string
	roURL     string
}

func loadBundle(t *testing.T, dir string) *bundle {
	t.Helper()
	dotenvData, err := os.ReadFile(filepath.Join(dir, ".env"))
	if err != nil {
		t.Fatalf("read .env: %v", err)
	}
	dotenvValues, err := dotenv.Parse(dotenvData)
	if err != nil {
		t.Fatalf("parse .env: %v", err)
	}
	scriptData, err := os.ReadFile(filepath.Join(dir, "env"))
	if err != nil {
		t.Fatalf("read env: %v", err)
	}
	scriptValues, err := dotenv.Parse(scriptData)
	if err != nil {
		t.Fatalf("parse env: %v", err)
	}
	return &bundle{
		dir:       dir,
		dotenv:    dotenvValues,
		scriptEnv: scriptValues,
		dbURL:     dotenvValues["DB_URL"],
		roURL:     dotenvValues["RO_DB_URL"],
	}
}

func runInit(t *testing.T, srv pgServer, database, outputDir string, extra ...string) *bundle {
	t.Helper()
	args := append(standardInitArgs(srv, database, outputDir), extra...)
	stdout, stderr, code, _ := runCommand(t, binPath(t, "pg-init"), commandEnv(), args...)
	if code != 0 {
		t.Fatalf("pg-init against %s failed with exit %d\nstdout:\n%s\nstderr:\n%s", srv.name(), code, stdout, stderr)
	}
	return loadBundle(t, outputDir)
}

func assertMode(t *testing.T, path string, want fs.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Fatalf("%s mode = %04o, want %04o", filepath.Base(path), got, want)
	}
}

func assertStaticExecutable(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("%s is not executable: mode %04o", path, info.Mode().Perm())
	}
	file, err := elf.Open(path)
	if err != nil {
		t.Fatalf("%s is not an ELF executable: %v", path, err)
	}
	defer file.Close()
	for _, program := range file.Progs {
		if program.Type == elf.PT_INTERP {
			t.Fatalf("%s is dynamically linked (has PT_INTERP)", path)
		}
	}
}

func assertDatabaseURL(t *testing.T, raw, wantUser string, srv pgServer, database string) *url.URL {
	t.Helper()
	if raw == "" {
		t.Fatalf("database URL for user %q is empty", wantUser)
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse database URL: %v", err)
	}
	if parsed.Scheme != "postgres" && parsed.Scheme != "postgresql" {
		t.Fatalf("database URL scheme = %q", parsed.Scheme)
	}
	if got := parsed.User.Username(); got != wantUser {
		t.Fatalf("database URL user = %q, want %q", got, wantUser)
	}
	password, _ := parsed.User.Password()
	if !passwordPattern.MatchString(password) {
		t.Fatalf("database URL password is not 32 alphanumerics: %q", password)
	}
	if got := parsed.Hostname(); got != "127.0.0.1" {
		t.Fatalf("database URL host = %q", got)
	}
	if got := parsed.Port(); got != strconv.Itoa(srv.port) {
		t.Fatalf("database URL port = %q, want %d", got, srv.port)
	}
	if got := strings.TrimPrefix(parsed.Path, "/"); got != database {
		t.Fatalf("database URL database = %q, want %q", got, database)
	}
	if got := parsed.Query().Get("sslmode"); got != "disable" {
		t.Fatalf("database URL sslmode = %q, want disable", got)
	}
	return parsed
}

func connect(t *testing.T, rawURL string) *pgx.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, rawURL)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func connectError(rawURL string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, rawURL)
	if err == nil {
		_ = conn.Close(context.Background())
	}
	return err
}

func pgErrorCode(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code
	}
	return ""
}

func execContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 15*time.Second)
}

func assertServerVersionAndVector(t *testing.T, conn *pgx.Conn, srv pgServer) {
	t.Helper()
	ctx, cancel := execContext()
	defer cancel()

	var version string
	if err := conn.QueryRow(ctx, "SHOW server_version").Scan(&version); err != nil {
		t.Fatalf("read server version: %v", err)
	}
	major := regexp.MustCompile(`^[0-9]+`).FindString(version)
	if major != strconv.Itoa(srv.major) {
		t.Fatalf("server version = %q, want major %d", version, srv.major)
	}

	// The fixture installs vector in the default database used by Upstream,
	// which is also where pg-init verifies EXPECTED_EXTENSIONS. Target
	// Databases created by pg-init do not install extensions themselves.
	admin := connect(t, srv.upstream())
	var extVersion string
	err := admin.QueryRow(ctx, "SELECT extversion FROM pg_extension WHERE extname = 'vector'").Scan(&extVersion)
	if err != nil {
		t.Fatalf("read vector extension version: %v", err)
	}
	if !strings.HasPrefix(extVersion, vectorVersionPrefix+".") {
		t.Fatalf("vector version = %q, want %s.x", extVersion, vectorVersionPrefix)
	}
}

// TestPGInitOutputs covers Output Bundle contents, file modes, embedded
// dbenv, and the server version/extension assertions for every fixture.
func TestPGInitOutputs(t *testing.T) {
	for _, srv := range servers {
		t.Run(srv.name(), func(t *testing.T) {
			database := uniqueDatabase(t, srv, "outputs_"+srv.name())
			outputDir := t.TempDir()

			bundle := runInit(t, srv, database, outputDir)

			assertMode(t, filepath.Join(outputDir, ".env"), 0o444)
			assertMode(t, filepath.Join(outputDir, "env"), 0o444)
			assertMode(t, filepath.Join(outputDir, "dbenv"), 0o555)
			assertStaticExecutable(t, filepath.Join(outputDir, "dbenv"))

			stdout, stderr, code, _ := runCommand(t, filepath.Join(outputDir, "dbenv"), commandEnv(), "--help")
			if code != 0 {
				t.Fatalf("run embedded dbenv failed with exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
			}
			if !strings.Contains(stdout, "patch-dotenv") {
				t.Fatalf("embedded dbenv help missing patch-dotenv:\n%s", stdout)
			}

			if bundle.dbURL == "" || bundle.roURL == "" {
				t.Fatalf(".env does not contain both DB_URL and RO_DB_URL: %v", bundle.dotenv)
			}
			for key, want := range bundle.dotenv {
				if got := bundle.scriptEnv[key]; got != want {
					t.Fatalf("env file %s = %q, want %q", key, got, want)
				}
			}
			if len(bundle.scriptEnv) != len(bundle.dotenv) {
				t.Fatalf("env has %d keys, .env has %d", len(bundle.scriptEnv), len(bundle.dotenv))
			}

			assertDatabaseURL(t, bundle.dbURL, database, srv, database)
			assertDatabaseURL(t, bundle.roURL, database+"-ro", srv, database)

			rwConn := connect(t, bundle.dbURL)
			assertServerVersionAndVector(t, rwConn, srv)

			roConn := connect(t, bundle.roURL)
			var currentUser string
			if err := roConn.QueryRow(context.Background(), "SELECT current_user").Scan(&currentUser); err != nil {
				t.Fatalf("read RO current_user: %v", err)
			}
			if currentUser != database+"-ro" {
				t.Fatalf("RO current_user = %q, want %q", currentUser, database+"-ro")
			}
		})
	}
}

// TestRolePrivileges verifies RW write access, RO read-only access, and
// default privileges for tables created after the RO role exists.
func TestRolePrivileges(t *testing.T) {
	for _, srv := range servers {
		t.Run(srv.name(), func(t *testing.T) {
			database := uniqueDatabase(t, srv, "grants_"+srv.name())
			bundle := runInit(t, srv, database, t.TempDir())

			rwConn := connect(t, bundle.dbURL)
			roConn := connect(t, bundle.roURL)

			ctx, cancel := execContext()
			defer cancel()

			if _, err := rwConn.Exec(ctx, "CREATE TABLE items (id integer PRIMARY KEY, note text)"); err != nil {
				t.Fatalf("RW create table: %v", err)
			}
			if _, err := rwConn.Exec(ctx, "INSERT INTO items (id, note) VALUES (1, 'first')"); err != nil {
				t.Fatalf("RW insert: %v", err)
			}

			var count int
			if err := roConn.QueryRow(ctx, "SELECT count(*) FROM items").Scan(&count); err != nil {
				t.Fatalf("RO select: %v", err)
			}
			if count != 1 {
				t.Fatalf("RO select count = %d, want 1", count)
			}

			if _, err := roConn.Exec(ctx, "INSERT INTO items (id, note) VALUES (2, 'ro')"); pgErrorCode(err) != "42501" {
				t.Fatalf("RO insert error = %v, want 42501 permission denied", err)
			}
			if _, err := roConn.Exec(ctx, "CREATE TABLE ro_table (id integer)"); pgErrorCode(err) != "42501" {
				t.Fatalf("RO create table error = %v, want 42501 permission denied", err)
			}

			// Created after the RO role and grants, so access depends on the
			// default privileges applied during Initialization.
			if _, err := rwConn.Exec(ctx, "CREATE TABLE later_items (id integer PRIMARY KEY)"); err != nil {
				t.Fatalf("RW create later table: %v", err)
			}
			if _, err := rwConn.Exec(ctx, "INSERT INTO later_items (id) VALUES (7)"); err != nil {
				t.Fatalf("RW insert later table: %v", err)
			}
			if err := roConn.QueryRow(ctx, "SELECT count(*) FROM later_items").Scan(&count); err != nil {
				t.Fatalf("RO select later table (default privileges): %v", err)
			}
			if count != 1 {
				t.Fatalf("RO select later table count = %d, want 1", count)
			}
			if _, err := roConn.Exec(ctx, "INSERT INTO later_items (id) VALUES (8)"); pgErrorCode(err) != "42501" {
				t.Fatalf("RO insert later table error = %v, want 42501 permission denied", err)
			}
		})
	}
}

// TestRerunRotatesPasswords verifies idempotent re-initialization: existing
// data survives, new credentials work, and old passwords are rejected.
func TestRerunRotatesPasswords(t *testing.T) {
	for _, srv := range servers {
		t.Run(srv.name(), func(t *testing.T) {
			database := uniqueDatabase(t, srv, "rerun_"+srv.name())

			first := runInit(t, srv, database, t.TempDir())
			firstRW := connect(t, first.dbURL)
			ctx, cancel := execContext()
			defer cancel()
			if _, err := firstRW.Exec(ctx, "CREATE TABLE rerun_items (id integer PRIMARY KEY)"); err != nil {
				t.Fatalf("first run create table: %v", err)
			}
			if _, err := firstRW.Exec(ctx, "INSERT INTO rerun_items (id) VALUES (42)"); err != nil {
				t.Fatalf("first run insert: %v", err)
			}

			second := runInit(t, srv, database, t.TempDir())
			if first.dbURL == second.dbURL {
				t.Fatal("rerun produced the same read-write credentials")
			}
			if first.roURL == second.roURL {
				t.Fatal("rerun produced the same read-only credentials")
			}

			if err := connectError(first.dbURL); pgErrorCode(err) != "28P01" {
				t.Fatalf("old RW password error = %v, want 28P01 invalid_password", err)
			}
			if err := connectError(first.roURL); pgErrorCode(err) != "28P01" {
				t.Fatalf("old RO password error = %v, want 28P01 invalid_password", err)
			}

			newRW := connect(t, second.dbURL)
			var count int
			if err := newRW.QueryRow(ctx, "SELECT count(*) FROM rerun_items").Scan(&count); err != nil {
				t.Fatalf("new RW select after rerun: %v", err)
			}
			if count != 1 {
				t.Fatalf("new RW select count = %d, want 1 (data must survive rerun)", count)
			}

			newRO := connect(t, second.roURL)
			if err := newRO.QueryRow(ctx, "SELECT count(*) FROM rerun_items").Scan(&count); err != nil {
				t.Fatalf("new RO select after rerun: %v", err)
			}
			if count != 1 {
				t.Fatalf("new RO select count = %d, want 1", count)
			}
		})
	}
}

// TestDbenv covers exec environment overlay and patch-dotenv behavior.
func TestDbenv(t *testing.T) {
	sourceBin := binPath(t, "dbenv")

	copyExecutable := func(t *testing.T, dir string) string {
		t.Helper()
		data, err := os.ReadFile(sourceBin)
		if err != nil {
			t.Fatalf("read dbenv: %v", err)
		}
		path := filepath.Join(dir, "dbenv")
		if err := os.WriteFile(path, data, 0o755); err != nil {
			t.Fatalf("write dbenv: %v", err)
		}
		if err := os.Chmod(path, 0o755); err != nil {
			t.Fatalf("chmod dbenv: %v", err)
		}
		return path
	}

	t.Run("exec overlays dotenv on inherited environment", func(t *testing.T) {
		dir := t.TempDir()
		dbenv := copyExecutable(t, dir)
		if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("KEY=\"from-dotenv\"\nONLY=\"dotenv\"\n"), 0o644); err != nil {
			t.Fatalf("write .env: %v", err)
		}

		envCommand, err := exec.LookPath("env")
		if err != nil {
			t.Fatalf("find env command: %v", err)
		}
		stdout, stderr, code, _ := runCommand(t, dbenv, commandEnv("KEY=from-inherited", "OTHER=inherited"), "exec", envCommand)
		if code != 0 {
			t.Fatalf("dbenv exec failed with exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
		}
		values := parseEnvOutput(stdout)
		if got := values["KEY"]; got != "from-dotenv" {
			t.Fatalf("KEY = %q, want from-dotenv (dotenv must override inherited)", got)
		}
		if got := values["ONLY"]; got != "dotenv" {
			t.Fatalf("ONLY = %q, want dotenv", got)
		}
		if got := values["OTHER"]; got != "inherited" {
			t.Fatalf("OTHER = %q, want inherited (inherited environment must survive)", got)
		}
	})

	t.Run("patch-dotenv defaults to sibling .env and creates destination", func(t *testing.T) {
		dir := t.TempDir()
		dbenv := copyExecutable(t, dir)
		source := "FROM_DEFAULT=\"yes\"\n"
		if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(source), 0o644); err != nil {
			t.Fatalf("write .env: %v", err)
		}
		destination := filepath.Join(dir, "app.env")

		stdout, stderr, code, _ := runCommand(t, dbenv, commandEnv(), "patch-dotenv", destination)
		if code != 0 {
			t.Fatalf("patch-dotenv failed with exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
		}
		data, err := os.ReadFile(destination)
		if err != nil {
			t.Fatalf("read created destination: %v", err)
		}
		values, err := dotenv.Parse(data)
		if err != nil {
			t.Fatalf("parse created destination: %v", err)
		}
		if values["FROM_DEFAULT"] != "yes" {
			t.Fatalf("created destination = %q, want appended source", data)
		}
	})

	t.Run("patch-dotenv --from appends to existing destination", func(t *testing.T) {
		dir := t.TempDir()
		dbenv := copyExecutable(t, dir)
		source := filepath.Join(dir, "custom.env")
		if err := os.WriteFile(source, []byte("APPENDED=\"two\"\n"), 0o644); err != nil {
			t.Fatalf("write custom source: %v", err)
		}
		destination := filepath.Join(dir, "existing.env")
		// No trailing newline: patch-dotenv must insert the separator.
		if err := os.WriteFile(destination, []byte("EXISTING=\"one\""), 0o644); err != nil {
			t.Fatalf("write destination: %v", err)
		}

		stdout, stderr, code, _ := runCommand(t, dbenv, commandEnv(), "patch-dotenv", destination, "--from", source)
		if code != 0 {
			t.Fatalf("patch-dotenv --from failed with exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
		}
		data, err := os.ReadFile(destination)
		if err != nil {
			t.Fatalf("read destination: %v", err)
		}
		if !strings.HasPrefix(string(data), "EXISTING=\"one\"\n") {
			t.Fatalf("existing content was not preserved with a newline separator: %q", data)
		}
		values, err := dotenv.Parse(data)
		if err != nil {
			t.Fatalf("parse destination: %v", err)
		}
		if values["EXISTING"] != "one" || values["APPENDED"] != "two" {
			t.Fatalf("destination values = %v, want existing and appended", values)
		}

		// Run again to confirm appends accumulate rather than overwrite.
		stdout, stderr, code, _ = runCommand(t, dbenv, commandEnv(), "patch-dotenv", destination, "--from="+source)
		if code != 0 {
			t.Fatalf("second patch-dotenv failed with exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
		}
		data, err = os.ReadFile(destination)
		if err != nil {
			t.Fatalf("read destination after second patch: %v", err)
		}
		if got := strings.Count(string(data), "APPENDED=\"two\""); got != 2 {
			t.Fatalf("APPENDED appears %d times, want 2: %q", got, data)
		}
	})
}

func parseEnvOutput(output string) map[string]string {
	values := make(map[string]string)
	for _, line := range strings.Split(output, "\n") {
		key, value, ok := strings.Cut(line, "=")
		if ok {
			values[key] = value
		}
	}
	return values
}

// TestDefaultDBURL verifies that omitting templates renders DB_URL for the
// read-write role.
func TestDefaultDBURL(t *testing.T) {
	srv := servers[0]
	database := uniqueDatabase(t, srv, "default")
	outputDir := t.TempDir()

	args := []string{
		"--upstream", srv.upstream(),
		"--database", database,
		"--expected-versions", srv.expectedVersion,
		"--expected-extensions", "vector@" + vectorVersionPrefix,
		"--output-dir", outputDir,
	}
	stdout, stderr, code, _ := runCommand(t, binPath(t, "pg-init"), commandEnv(), args...)
	if code != 0 {
		t.Fatalf("pg-init failed with exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}

	data, err := os.ReadFile(filepath.Join(outputDir, ".env"))
	if err != nil {
		t.Fatalf("read .env: %v", err)
	}
	values, err := dotenv.Parse(data)
	if err != nil {
		t.Fatalf("parse .env: %v", err)
	}
	if len(values) != 1 {
		t.Fatalf(".env keys = %v, want only DB_URL", values)
	}
	rawURL, ok := values["DB_URL"]
	if !ok {
		t.Fatalf(".env missing DB_URL: %v", values)
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("parse DB_URL: %v", err)
	}
	if got := parsed.User.Username(); got != database {
		t.Fatalf("DB_URL user = %q, want %q", got, database)
	}
	if err := connectError(rawURL); err != nil {
		t.Fatalf("default DB_URL is not usable: %v", err)
	}

	conn := connect(t, rawURL)
	var currentUser string
	if err := conn.QueryRow(context.Background(), "SELECT current_user").Scan(&currentUser); err != nil {
		t.Fatalf("query current_user: %v", err)
	}
	if currentUser != database {
		t.Fatalf("current_user = %q, want %q", currentUser, database)
	}
}

// TestMismatchFailsFast verifies version and extension assertions fail
// immediately instead of waiting for the 30s connection timeout.
func TestMismatchFailsFast(t *testing.T) {
	srv := servers[0]

	t.Run("version", func(t *testing.T) {
		database := uniqueDatabase(t, srv, "badversion")
		bare := srv
		bare.expectedVersion = ""
		args := append(standardInitArgs(bare, database, t.TempDir()), "--expected-versions", "99")
		stdout, stderr, code, elapsed := runCommand(t, binPath(t, "pg-init"), commandEnv(), args...)
		if code == 0 {
			t.Fatalf("pg-init unexpectedly succeeded\nstdout:\n%s\nstderr:\n%s", stdout, stderr)
		}
		if elapsed >= 15*time.Second {
			t.Fatalf("version mismatch took %s, want immediate failure", elapsed)
		}
		if combined := stdout + stderr; !strings.Contains(combined, "does not match any expected version") {
			t.Fatalf("missing version mismatch error:\n%s", combined)
		}
	})

	t.Run("extension", func(t *testing.T) {
		database := uniqueDatabase(t, srv, "badextension")
		args := append(standardInitArgs(srv, database, t.TempDir()), "--expected-extensions", "vector@9.9")
		stdout, stderr, code, elapsed := runCommand(t, binPath(t, "pg-init"), commandEnv(), args...)
		if code == 0 {
			t.Fatalf("pg-init unexpectedly succeeded\nstdout:\n%s\nstderr:\n%s", stdout, stderr)
		}
		if elapsed >= 15*time.Second {
			t.Fatalf("extension mismatch took %s, want immediate failure", elapsed)
		}
		combined := stdout + stderr
		if !strings.Contains(combined, `extension "vector" version`) || !strings.Contains(combined, "does not match") {
			t.Fatalf("missing extension mismatch error:\n%s", combined)
		}
	})
}

// TestPGProxy covers both forwarded endpoints, startup override, read/write
// separation, query cancellation through the proxy, and SIGTERM shutdown.
func TestPGProxy(t *testing.T) {
	srv := servers[0]
	database := uniqueDatabase(t, srv, "proxy")

	used := make(map[int]bool)
	rwPort := freePort(t, used, "127.0.0.1:0")
	roPort := freePort(t, used, "127.0.0.1:0")
	probePort := freePort(t, used, ":0")

	logFile, err := os.CreateTemp(t.TempDir(), "pg-proxy-*.log")
	if err != nil {
		t.Fatalf("create log file: %v", err)
	}
	defer logFile.Close()

	args := []string{
		"--upstream", srv.upstream(),
		"--database", database,
		"--expected-versions", strconv.Itoa(srv.major),
		"--expected-extensions", "vector@" + vectorVersionPrefix,
		"--fwd-rw=true",
		"--fwd-ro=true",
		"--port", strconv.Itoa(rwPort),
		"--ro-port", strconv.Itoa(roPort),
		"--probe-port", strconv.Itoa(probePort),
	}
	cmd := exec.Command(binPath(t, "pg-proxy"), args...)
	cmd.Env = commandEnv()
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	if err := cmd.Start(); err != nil {
		t.Fatalf("start pg-proxy: %v", err)
	}

	done := make(chan struct{})
	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
		close(done)
	}()
	t.Cleanup(func() {
		select {
		case <-done:
			return
		default:
		}
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			_ = cmd.Process.Kill()
			<-done
		}
	})

	waitForProbe(t, probePort, done, logFile)

	// No password, sslmode=disable, deliberately wrong startup user and
	// database: the proxy must override both with the generated identity.
	rwURL := fmt.Sprintf("postgres://app@127.0.0.1:%d/postgres?sslmode=disable", rwPort)
	roURL := fmt.Sprintf("postgres://app@127.0.0.1:%d/postgres?sslmode=disable", roPort)

	rwConn := connect(t, rwURL)
	ctx, cancel := execContext()
	defer cancel()

	var user, currentDatabase string
	if err := rwConn.QueryRow(ctx, "SELECT current_user, current_database()").Scan(&user, &currentDatabase); err != nil {
		t.Fatalf("RW identity query: %v", err)
	}
	if user != database {
		t.Fatalf("RW startup user = %q, want overridden %q", user, database)
	}
	if currentDatabase != database {
		t.Fatalf("RW startup database = %q, want overridden %q", currentDatabase, database)
	}

	if _, err := rwConn.Exec(ctx, "CREATE TABLE proxy_items (id integer PRIMARY KEY, note text)"); err != nil {
		t.Fatalf("RW create table through proxy: %v", err)
	}
	if _, err := rwConn.Exec(ctx, "INSERT INTO proxy_items (id, note) VALUES (1, 'rw')"); err != nil {
		t.Fatalf("RW insert through proxy: %v", err)
	}

	roConn := connect(t, roURL)
	if err := roConn.QueryRow(ctx, "SELECT current_user, current_database()").Scan(&user, &currentDatabase); err != nil {
		t.Fatalf("RO identity query: %v", err)
	}
	if user != database+"-ro" {
		t.Fatalf("RO startup user = %q, want overridden %q", user, database+"-ro")
	}
	if currentDatabase != database {
		t.Fatalf("RO startup database = %q, want overridden %q", currentDatabase, database)
	}

	var count int
	if err := roConn.QueryRow(ctx, "SELECT count(*) FROM proxy_items").Scan(&count); err != nil {
		t.Fatalf("RO select through proxy: %v", err)
	}
	if count != 1 {
		t.Fatalf("RO select count = %d, want 1", count)
	}
	if _, err := roConn.Exec(ctx, "INSERT INTO proxy_items (id, note) VALUES (2, 'ro')"); pgErrorCode(err) != "42501" {
		t.Fatalf("RO insert through proxy error = %v, want 42501 permission denied", err)
	}

	// Cancel a long-running query using the pgx client's CancelRequest. The
	// request itself travels through the proxy's loopback listener.
	cancelConn := rwConn.PgConn()
	queryCtx, cancelQuery := context.WithTimeout(context.Background(), 20*time.Second)
	queryErr := make(chan error, 1)
	go func() {
		_, err := rwConn.Exec(queryCtx, "SELECT pg_sleep(60)")
		queryErr <- err
	}()
	time.Sleep(time.Second)

	cancelCtx, cancelRequest := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelRequest()
	if err := cancelConn.CancelRequest(cancelCtx); err != nil {
		cancelQuery()
		t.Fatalf("CancelRequest through proxy: %v", err)
	}
	select {
	case err := <-queryErr:
		cancelQuery()
		if code := pgErrorCode(err); code != "57014" {
			t.Fatalf("cancelled query error = %v, want 57014 query_canceled", err)
		}
	case <-time.After(12 * time.Second):
		cancelQuery()
		t.Fatal("query cancellation through proxy did not take effect")
	}

	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("send SIGTERM: %v", err)
	}
	select {
	case err := <-waitCh:
		if err != nil {
			t.Fatalf("pg-proxy exited with error after SIGTERM: %v\nlogs:\n%s", err, readFileString(logFile.Name()))
		}
	case <-time.After(15 * time.Second):
		t.Fatalf("pg-proxy did not exit after SIGTERM\nlogs:\n%s", readFileString(logFile.Name()))
	}
}

func freePort(t *testing.T, used map[int]bool, listenAddr string) int {
	t.Helper()
	for attempt := 0; attempt < 20; attempt++ {
		listener, err := net.Listen("tcp", listenAddr)
		if err != nil {
			t.Fatalf("find free port: %v", err)
		}
		port := listener.Addr().(*net.TCPAddr).Port
		_ = listener.Close()
		if !used[port] {
			used[port] = true
			return port
		}
	}
	t.Fatal("could not find a free port")
	return 0
}

func waitForProbe(t *testing.T, port int, done <-chan struct{}, logFile *os.File) {
	t.Helper()
	address := fmt.Sprintf("127.0.0.1:%d", port)
	deadline := time.Now().Add(40 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-done:
			t.Fatalf("pg-proxy exited before the probe listened\nlogs:\n%s", readFileString(logFile.Name()))
		default:
		}
		conn, err := net.DialTimeout("tcp", address, time.Second)
		if err == nil {
			_ = conn.Close()
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("readiness probe %s did not listen\nlogs:\n%s", address, readFileString(logFile.Name()))
}

func readFileString(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Sprintf("<read %s: %v>", path, err)
	}
	return string(data)
}
