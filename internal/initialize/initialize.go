// Package initialize performs idempotent PostgreSQL initialization.
package initialize

import (
	"context"
	"crypto/rand"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	defaultWaitPeriod  = time.Second
	defaultWaitTimeout = 30 * time.Second
)

// Config configures Initialization.
type Config struct {
	Upstream           string
	ExpectedVersions   []string
	ExpectedExtensions []string // raw extension or extension@version items
	WaitPeriod         time.Duration
	WaitTimeout        time.Duration
	Database           string
	Username           string
	ROUsername         string
	NeedReadWrite      bool
	NeedReadOnly       bool
}

// Result contains the connection values produced by Initialization.
type Result struct {
	Host       string
	Port       uint16
	Database   string
	UserName   string
	Password   string
	RoUser     string
	RoPassword string
}

// Run verifies Upstream and initializes the Target Database and requested
// roles. All operations are idempotent; nothing is ever dropped.
func Run(ctx context.Context, cfg Config) (Result, error) {
	cfg, err := cfg.normalize()
	if err != nil {
		return Result{}, err
	}

	expectations, err := buildExpectations(cfg)
	if err != nil {
		return Result{}, err
	}

	connConfig, err := pgx.ParseConfig(cfg.Upstream)
	if err != nil {
		return Result{}, fmt.Errorf("invalid upstream: %w", err)
	}

	admin, err := withRetry(ctx, cfg.WaitPeriod, cfg.WaitTimeout, func(attemptCtx context.Context) (*pgx.Conn, error) {
		return pgx.ConnectConfig(attemptCtx, connConfig)
	})
	if err != nil {
		return Result{}, fmt.Errorf("connect to upstream: %w", err)
	}
	defer admin.Close(context.Background())

	if err := verifyVersion(ctx, admin, expectations.versions); err != nil {
		return Result{}, err
	}
	if err := verifyExtensions(ctx, admin, expectations.extensions); err != nil {
		return Result{}, err
	}

	result := Result{
		Host:     connConfig.Host,
		Port:     connConfig.Port,
		Database: cfg.Database,
	}

	var readWritePassword, readOnlyPassword string
	if cfg.NeedReadWrite {
		readWritePassword, err = generatePassword(rand.Reader)
		if err != nil {
			return Result{}, fmt.Errorf("generate read-write password: %w", err)
		}
		if err := ensureRole(ctx, admin, cfg.Username, readWritePassword); err != nil {
			return Result{}, fmt.Errorf("initialize read-write role %q: %w", cfg.Username, err)
		}
		result.UserName = cfg.Username
		result.Password = readWritePassword
	}
	if cfg.NeedReadOnly {
		readOnlyPassword, err = generatePassword(rand.Reader)
		if err != nil {
			return Result{}, fmt.Errorf("generate read-only password: %w", err)
		}
		if err := ensureRole(ctx, admin, cfg.ROUsername, readOnlyPassword); err != nil {
			return Result{}, fmt.Errorf("initialize read-only role %q: %w", cfg.ROUsername, err)
		}
		result.RoUser = cfg.ROUsername
		result.RoPassword = readOnlyPassword
	}

	if err := ensureDatabase(ctx, admin, cfg); err != nil {
		return Result{}, err
	}
	if cfg.NeedReadOnly {
		if err := applyReadOnlyGrants(ctx, connConfig, cfg); err != nil {
			return Result{}, err
		}
	}

	return result, nil
}

func (c Config) normalize() (Config, error) {
	if strings.TrimSpace(c.Upstream) == "" {
		return Config{}, fmt.Errorf("UPSTREAM is required")
	}
	if strings.TrimSpace(c.Database) == "" {
		return Config{}, fmt.Errorf("DATABASE is required")
	}
	if err := validateIdentifier("DATABASE", c.Database); err != nil {
		return Config{}, err
	}

	if c.Username == "" {
		c.Username = c.Database
	}
	if err := validateIdentifier("USERNAME", c.Username); err != nil {
		return Config{}, err
	}
	if c.ROUsername == "" {
		c.ROUsername = c.Username + "-ro"
	}
	if err := validateIdentifier("RO_USERNAME", c.ROUsername); err != nil {
		return Config{}, err
	}
	if c.NeedReadWrite && c.NeedReadOnly && c.Username == c.ROUsername {
		return Config{}, fmt.Errorf("USERNAME and RO_USERNAME must differ")
	}

	if c.WaitPeriod < 0 {
		return Config{}, fmt.Errorf("WAIT_PERIOD must not be negative")
	}
	if c.WaitTimeout < 0 {
		return Config{}, fmt.Errorf("WAIT_TIMEOUT must not be negative")
	}
	if c.WaitPeriod == 0 {
		c.WaitPeriod = defaultWaitPeriod
	}
	if c.WaitTimeout == 0 {
		c.WaitTimeout = defaultWaitTimeout
	}
	return c, nil
}

func validateIdentifier(label, value string) error {
	if value == "" {
		return fmt.Errorf("%s must not be empty", label)
	}
	if strings.ContainsRune(value, 0) {
		return fmt.Errorf("%s must not contain NUL", label)
	}
	return nil
}

func ensureRole(ctx context.Context, admin *pgx.Conn, role, password string) error {
	var exists bool
	err := admin.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)`, role).Scan(&exists)
	if err != nil {
		return err
	}
	statement := "CREATE ROLE " + quoteIdentifier(role) + " WITH LOGIN PASSWORD " + quoteLiteral(password)
	if exists {
		statement = "ALTER ROLE " + quoteIdentifier(role) + " WITH LOGIN PASSWORD " + quoteLiteral(password)
	}
	_, err = admin.Exec(ctx, statement)
	return err
}

func ensureDatabase(ctx context.Context, admin *pgx.Conn, cfg Config) error {
	var exists bool
	err := admin.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)`, cfg.Database).Scan(&exists)
	if err != nil {
		return fmt.Errorf("check Target Database: %w", err)
	}
	if !exists {
		if _, err := admin.Exec(ctx, "CREATE DATABASE "+quoteIdentifier(cfg.Database)); err != nil {
			return fmt.Errorf("create Target Database: %w", err)
		}
	}
	if cfg.NeedReadWrite {
		if _, err := admin.Exec(ctx, "ALTER DATABASE "+quoteIdentifier(cfg.Database)+" OWNER TO "+quoteIdentifier(cfg.Username)); err != nil {
			return fmt.Errorf("set Target Database owner: %w", err)
		}
	}
	return nil
}

func applyReadOnlyGrants(ctx context.Context, adminConfig *pgx.ConnConfig, cfg Config) error {
	targetConfig := adminConfig.Copy()
	targetConfig.Database = cfg.Database

	target, err := withRetry(ctx, cfg.WaitPeriod, cfg.WaitTimeout, func(attemptCtx context.Context) (*pgx.Conn, error) {
		return pgx.ConnectConfig(attemptCtx, targetConfig)
	})
	if err != nil {
		return fmt.Errorf("connect to Target Database: %w", err)
	}
	defer target.Close(context.Background())

	ro := quoteIdentifier(cfg.ROUsername)
	database := quoteIdentifier(cfg.Database)

	statements := []string{
		"GRANT CONNECT ON DATABASE " + database + " TO " + ro,
		"GRANT USAGE ON SCHEMA public TO " + ro,
		"GRANT SELECT ON ALL TABLES IN SCHEMA public TO " + ro,
		"GRANT SELECT ON ALL SEQUENCES IN SCHEMA public TO " + ro,
	}
	for _, statement := range statements {
		if _, err := target.Exec(ctx, statement); err != nil {
			return fmt.Errorf("apply read-only grants: %w", err)
		}
	}

	defaultPrivilegeOwner := adminConfig.User
	if cfg.NeedReadWrite {
		defaultPrivilegeOwner = cfg.Username
	}
	if defaultPrivilegeOwner == "" {
		// A connection without credentials is possible with peer
		// authentication. The current session user is the safest owner.
		if err := target.QueryRow(ctx, "SELECT current_user").Scan(&defaultPrivilegeOwner); err != nil {
			return fmt.Errorf("resolve default privilege owner: %w", err)
		}
	}
	owner := quoteIdentifier(defaultPrivilegeOwner)
	for _, object := range []string{"TABLES", "SEQUENCES"} {
		statement := "ALTER DEFAULT PRIVILEGES FOR ROLE " + owner + " IN SCHEMA public GRANT SELECT ON " + object + " TO " + ro
		if _, err := target.Exec(ctx, statement); err != nil {
			return fmt.Errorf("apply default read-only grants: %w", err)
		}
	}
	return nil
}

func quoteIdentifier(value string) string {
	return pgx.Identifier{value}.Sanitize()
}

func quoteLiteral(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "''") + "'"
}
