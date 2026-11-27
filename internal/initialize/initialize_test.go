package initialize

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

func baseConfig() Config {
	return Config{
		Upstream:    "postgres://admin:admin@localhost:5432/postgres",
		Database:    "appdb",
		Username:    "appdb",
		ROUsername:  "appdb-ro",
		WaitPeriod:  time.Second,
		WaitTimeout: 30 * time.Second,
	}
}

func TestNormalizeAcceptsResolvedConfig(t *testing.T) {
	cfg, err := baseConfig().normalize()
	if err != nil {
		t.Fatalf("normalize: %v", err)
	}
	if cfg.Username != "appdb" || cfg.ROUsername != "appdb-ro" {
		t.Errorf("roles = %q/%q", cfg.Username, cfg.ROUsername)
	}
}

func TestNormalizeValidation(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Config)
	}{
		{"missing upstream", func(c *Config) { c.Upstream = "" }},
		{"missing database", func(c *Config) { c.Database = "" }},
		{"nul database", func(c *Config) { c.Database = "a\x00b" }},
		{"nul username", func(c *Config) { c.Username = "a\x00b" }},
		{"nul ro username", func(c *Config) { c.ROUsername = "a\x00b" }},
		{"negative wait period", func(c *Config) { c.WaitPeriod = -time.Second }},
		{"negative wait timeout", func(c *Config) { c.WaitTimeout = -time.Second }},
		{"zero wait period", func(c *Config) { c.WaitPeriod = 0 }},
		{"zero wait timeout", func(c *Config) { c.WaitTimeout = 0 }},
		{"missing read-write username", func(c *Config) { c.NeedReadWrite = true; c.Username = "" }},
		{"missing read-only username", func(c *Config) { c.NeedReadOnly = true; c.ROUsername = "" }},
		{"same roles", func(c *Config) { c.NeedReadWrite = true; c.NeedReadOnly = true; c.ROUsername = c.Username }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := baseConfig()
			test.mutate(&cfg)
			if _, err := cfg.normalize(); err == nil {
				t.Fatal("normalize succeeded, want error")
			}
		})
	}
}

func TestNormalizeKeepsExplicitValues(t *testing.T) {
	cfg := baseConfig()
	cfg.Username = "writer"
	cfg.ROUsername = "reader"
	cfg.WaitPeriod = 2 * time.Second
	cfg.WaitTimeout = 3 * time.Second
	got, err := cfg.normalize()
	if err != nil {
		t.Fatalf("normalize: %v", err)
	}
	if got.Username != "writer" || got.ROUsername != "reader" {
		t.Fatalf("unexpected roles: %#v", got)
	}
	if got.WaitPeriod != 2*time.Second || got.WaitTimeout != 3*time.Second {
		t.Fatalf("unexpected waits: %#v", got)
	}
}

func TestPrefixPattern(t *testing.T) {
	tests := []struct {
		prefix string
		match  []string
		reject []string
	}{
		{"16", []string{"16.4", "16.4 (Debian)"}, []string{"161.0", "17.1", "16"}},
		{"17.1", []string{"17.1.2", "17.1.0-rc1"}, []string{"17.10.1", "17.2.1", "17.1"}},
	}
	for _, test := range tests {
		expression, err := prefixPattern(test.prefix)
		if err != nil {
			t.Fatalf("prefixPattern(%q): %v", test.prefix, err)
		}
		for _, value := range test.match {
			if !expression.MatchString(value) {
				t.Errorf("%q should match %q", test.prefix, value)
			}
		}
		for _, value := range test.reject {
			if expression.MatchString(value) {
				t.Errorf("%q should not match %q", test.prefix, value)
			}
		}
	}
}

func TestPrefixPatternRejectsEmpty(t *testing.T) {
	if _, err := prefixPattern("  "); err == nil {
		t.Fatal("prefixPattern accepted empty prefix")
	}
}

func TestBuildExpectations(t *testing.T) {
	cfg := Config{
		ExpectedVersions:   []string{"16", " 17.1 "},
		ExpectedExtensions: []string{"vector", "pg_trgm@1.6"},
	}
	got, err := buildExpectations(cfg)
	if err != nil {
		t.Fatalf("buildExpectations: %v", err)
	}
	if len(got.versions) != 2 || len(got.extensions) != 2 {
		t.Fatalf("unexpected expectations: %#v", got)
	}
	if got.extensions[0].name != "vector" || got.extensions[0].versionExpr != nil {
		t.Errorf("unexpected first extension: %#v", got.extensions[0])
	}
	if got.extensions[1].name != "pg_trgm" || got.extensions[1].versionExpr == nil {
		t.Errorf("unexpected second extension: %#v", got.extensions[1])
	}
}

func TestBuildExpectationsRejectsInvalid(t *testing.T) {
	tests := []Config{
		{ExpectedVersions: []string{""}},
		{ExpectedExtensions: []string{""}},
		{ExpectedExtensions: []string{"@1.0"}},
		{ExpectedExtensions: []string{"vector@"}},
	}
	for _, cfg := range tests {
		if _, err := buildExpectations(cfg); err == nil {
			t.Errorf("buildExpectations(%#v) succeeded, want error", cfg)
		}
	}
}

func TestGeneratePassword(t *testing.T) {
	password, err := generatePassword(strings.NewReader(strings.Repeat("ab", 64)))
	if err != nil {
		t.Fatalf("generatePassword: %v", err)
	}
	if len(password) != passwordLength {
		t.Fatalf("length = %d, want %d", len(password), passwordLength)
	}
	for _, r := range password {
		if !strings.ContainsRune(passwordAlphabet, r) {
			t.Fatalf("unexpected character %q", r)
		}
	}
}

func TestGeneratePasswordRejectsBias(t *testing.T) {
	// 0xff and 0xfe exceed the unbiased limit and must be discarded.
	input := strings.Repeat("\xff", 64) + strings.Repeat("\xfe", 64) + strings.Repeat("a", 64)
	password, err := generatePassword(strings.NewReader(input))
	if err != nil {
		t.Fatalf("generatePassword: %v", err)
	}
	// 'a' is 0x61; 0x61 % 62 maps to alphabet index 35.
	want := strings.Repeat(string(passwordAlphabet[0x61%len(passwordAlphabet)]), passwordLength)
	if password != want {
		t.Fatalf("password = %q, want %q", password, want)
	}
}

func TestGeneratePasswordError(t *testing.T) {
	if _, err := generatePassword(errReader{}); err == nil {
		t.Fatal("generatePassword succeeded, want error")
	}
	if _, err := generatePassword(nil); err == nil {
		t.Fatal("generatePassword(nil) succeeded, want error")
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("entropy failure") }

func TestIsRetryable(t *testing.T) {
	refused := &net.OpError{
		Op:  "dial",
		Net: "tcp",
		Err: os.NewSyscallError("connect", syscall.ECONNREFUSED),
	}
	permission := &net.OpError{
		Op:  "dial",
		Net: "tcp",
		Err: os.NewSyscallError("connect", syscall.EACCES),
	}
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"refused", refused, true},
		{"reset", &net.OpError{Op: "read", Err: syscall.ECONNRESET}, true},
		{"permission", permission, false},
		{"dns", &net.DNSError{Err: "no such host", Name: "db"}, true},
		{"timeout", timeoutError{}, true},
		{"pg error", &pgconn.PgError{Code: "28P01"}, false},
		{"pg error wrapped", errors.Join(errors.New("outer"), &pgconn.PgError{Code: "3D000"}), false},
		{"canceled", context.Canceled, false},
		{"deadline", context.DeadlineExceeded, false},
		{"x509", x509.UnknownAuthorityError{}, false},
		{"unknown", errors.New("boom"), false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := isRetryable(test.err); got != test.want {
				t.Fatalf("isRetryable = %v, want %v", got, test.want)
			}
		})
	}
}

type timeoutError struct{}

func (timeoutError) Error() string   { return "timeout" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

func TestIsRetryablePgError(t *testing.T) {
	tests := []struct {
		code string
		want bool
	}{
		{"08000", true}, // connection_exception
		{"08001", true}, // sqlclient_unable_to_establish_sqlconnection
		{"08003", true}, // connection_does_not_exist
		{"08004", true}, // sqlserver_rejected_establishment_of_sqlconnection
		{"08006", true}, // connection_failure
		{"08007", true}, // transaction_resolution_unknown
		{"08P01", true}, // protocol_violation
		{"57P01", true}, // admin_shutdown
		{"57P02", true}, // crash_shutdown
		{"57P03", true}, // cannot_connect_now
		{"53300", true}, // too_many_connections
		{"28P01", false},
		{"3D000", false},
		{"42501", false},
		{"23505", false},
		{"40001", false},
		{"XX000", false},
	}
	for _, test := range tests {
		t.Run(test.code, func(t *testing.T) {
			pgErr := &pgconn.PgError{Code: test.code}
			if got := isRetryablePgError(pgErr); got != test.want {
				t.Fatalf("isRetryablePgError(%s) = %v, want %v", test.code, got, test.want)
			}
			if got := isRetryable(pgErr); got != test.want {
				t.Fatalf("isRetryable(%s) = %v, want %v", test.code, got, test.want)
			}
			if got := isRetryable(fmt.Errorf("wrapped: %w", pgErr)); got != test.want {
				t.Fatalf("isRetryable(wrapped %s) = %v, want %v", test.code, got, test.want)
			}
		})
	}
	if isRetryablePgError(nil) {
		t.Fatal("isRetryablePgError(nil) = true")
	}
}

func TestWithRetrySucceedsAfterTemporaryFailures(t *testing.T) {
	attempts := 0
	value, err := withRetry(context.Background(), time.Millisecond, time.Second, func(context.Context) (string, error) {
		attempts++
		if attempts < 3 {
			return "", syscall.ECONNREFUSED
		}
		return "ok", nil
	})
	if err != nil {
		t.Fatalf("withRetry: %v", err)
	}
	if value != "ok" || attempts != 3 {
		t.Fatalf("value = %q attempts = %d", value, attempts)
	}
}

func TestWithRetryStopsOnPermanentError(t *testing.T) {
	attempts := 0
	_, err := withRetry(context.Background(), time.Millisecond, time.Second, func(context.Context) (string, error) {
		attempts++
		return "", &pgconn.PgError{Code: "28P01", Message: "bad password"}
	})
	if err == nil {
		t.Fatal("withRetry succeeded, want error")
	}
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1", attempts)
	}
}

func TestWithRetryTimesOut(t *testing.T) {
	attempts := 0
	_, err := withRetry(context.Background(), 5*time.Millisecond, 20*time.Millisecond, func(context.Context) (string, error) {
		attempts++
		return "", syscall.ECONNREFUSED
	})
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("unexpected error: %v", err)
	}
	if attempts == 0 {
		t.Fatal("attempt was never called")
	}
}

func TestWithRetryHonorsCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := withRetry(ctx, time.Millisecond, time.Second, func(context.Context) (string, error) {
		return "", syscall.ECONNREFUSED
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want context.Canceled", err)
	}
}

func TestQuoteIdentifier(t *testing.T) {
	got := quoteIdentifier(`weird"name`)
	want := `"weird""name"`
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestQuoteLiteral(t *testing.T) {
	if got := quoteLiteral("a'b"); got != "'a''b'" {
		t.Fatalf("got %q", got)
	}
}
