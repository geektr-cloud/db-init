package pgconfig

import (
	"flag"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"
)

func resolve(t *testing.T, args []string, env map[string]string) (Common, error) {
	t.Helper()
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var flags Flags
	flags.Register(fs)
	if err := fs.Parse(args); err != nil {
		return Common{}, err
	}
	lookup := func(name string) (string, bool) {
		value, ok := env[name]
		return value, ok
	}
	return flags.Resolve(fs, lookup)
}

func mustResolve(t *testing.T, args []string, env map[string]string) Common {
	t.Helper()
	common, err := resolve(t, args, env)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	return common
}

func TestDefaults(t *testing.T) {
	common := mustResolve(t, []string{
		"--upstream", "postgres://u:p@localhost/db",
		"--database", "app",
	}, nil)
	if common.Upstream != "postgres://u:p@localhost/db" || common.Database != "app" {
		t.Fatalf("upstream/database = %q/%q", common.Upstream, common.Database)
	}
	if common.Username != "app" || common.ROUsername != "app-ro" {
		t.Fatalf("roles = %q/%q", common.Username, common.ROUsername)
	}
	if common.WaitPeriod != time.Second || common.WaitTimeout != 30*time.Second {
		t.Fatalf("waits = %s/%s", common.WaitPeriod, common.WaitTimeout)
	}
	if common.ExpectedVersions != nil || common.ExpectedExtensions != nil {
		t.Fatalf("expectations = %#v/%#v", common.ExpectedVersions, common.ExpectedExtensions)
	}
}

func TestEnvironmentIsTrimmed(t *testing.T) {
	common := mustResolve(t, nil, map[string]string{
		"UPSTREAM":            "  postgres://env/db  ",
		"DATABASE":            "\tapp\n",
		"USERNAME":            "  writer  ",
		"RO_USERNAME":         "  reader  ",
		"EXPECTED_VERSIONS":   " 16, 17.1 , ",
		"EXPECTED_EXTENSIONS": " vector@0.8 ,, pg_trgm ",
	})
	if common.Upstream != "postgres://env/db" || common.Database != "app" {
		t.Fatalf("upstream/database = %q/%q", common.Upstream, common.Database)
	}
	if common.Username != "writer" || common.ROUsername != "reader" {
		t.Fatalf("roles = %q/%q", common.Username, common.ROUsername)
	}
	if !reflect.DeepEqual(common.ExpectedVersions, []string{"16", "17.1"}) {
		t.Fatalf("versions = %#v", common.ExpectedVersions)
	}
	if !reflect.DeepEqual(common.ExpectedExtensions, []string{"vector@0.8", "pg_trgm"}) {
		t.Fatalf("extensions = %#v", common.ExpectedExtensions)
	}
}

func TestEmptyEnvironmentValueIsUnset(t *testing.T) {
	common := mustResolve(t, nil, map[string]string{
		"UPSTREAM":          "postgres://env/db",
		"DATABASE":          "app",
		"USERNAME":          "   ",
		"RO_USERNAME":       "",
		"EXPECTED_VERSIONS": "  ",
	})
	if common.Username != "app" || common.ROUsername != "app-ro" {
		t.Fatalf("roles = %q/%q", common.Username, common.ROUsername)
	}
	if common.ExpectedVersions != nil {
		t.Fatalf("versions = %#v", common.ExpectedVersions)
	}
}

func TestFlagsOverrideEnvironment(t *testing.T) {
	common := mustResolve(t, []string{
		"--upstream", "postgres://flag/db",
		"--database", "flagdb",
		"--username", "flaguser",
		"--ro-username", "flagro",
		"--wait-period-seconds", "0.5",
		"--wait-timeout-seconds", "1.25",
		"--expected-extensions", "a,b",
	}, map[string]string{
		"UPSTREAM":             "postgres://env/db",
		"DATABASE":             "envdb",
		"USERNAME":             "envuser",
		"RO_USERNAME":          "envro",
		"WAIT_PERIOD_SECONDS":  "5",
		"WAIT_TIMEOUT_SECONDS": "6",
		"EXPECTED_VERSIONS":    "16",
		"EXPECTED_EXTENSIONS":  "vector",
	})
	if common.Upstream != "postgres://flag/db" || common.Database != "flagdb" {
		t.Fatalf("upstream/database = %q/%q", common.Upstream, common.Database)
	}
	if common.Username != "flaguser" || common.ROUsername != "flagro" {
		t.Fatalf("roles = %q/%q", common.Username, common.ROUsername)
	}
	if common.WaitPeriod != 500*time.Millisecond || common.WaitTimeout != 1250*time.Millisecond {
		t.Fatalf("waits = %s/%s", common.WaitPeriod, common.WaitTimeout)
	}
	if !reflect.DeepEqual(common.ExpectedVersions, []string{"16"}) {
		t.Fatalf("versions = %#v", common.ExpectedVersions)
	}
	if !reflect.DeepEqual(common.ExpectedExtensions, []string{"a", "b"}) {
		t.Fatalf("extensions = %#v", common.ExpectedExtensions)
	}
}

func TestExplicitEmptyFlagClearsEnvironment(t *testing.T) {
	common := mustResolve(t, []string{
		"--upstream", "postgres://flag/db",
		"--database", "flagdb",
		"--expected-versions", "",
		"--expected-extensions", "",
	}, map[string]string{
		"EXPECTED_VERSIONS":   "16,17",
		"EXPECTED_EXTENSIONS": "vector",
	})
	if common.ExpectedVersions != nil || common.ExpectedExtensions != nil {
		t.Fatalf("expectations = %#v/%#v", common.ExpectedVersions, common.ExpectedExtensions)
	}
}

func TestRepeatedListFlagsReplaceThenAppend(t *testing.T) {
	common := mustResolve(t, []string{
		"--upstream", "postgres://u:p@localhost/db",
		"--database", "app",
		"--expected-versions", "16, 17",
		"--expected-versions", "18,,19",
		"--expected-extensions", "vector",
		"--expected-extensions", "pg_trgm, pgcrypto",
	}, map[string]string{
		"EXPECTED_VERSIONS":   "15",
		"EXPECTED_EXTENSIONS": "ignored",
	})
	if !reflect.DeepEqual(common.ExpectedVersions, []string{"16", "17", "18", "19"}) {
		t.Fatalf("versions = %#v", common.ExpectedVersions)
	}
	if !reflect.DeepEqual(common.ExpectedExtensions, []string{"vector", "pg_trgm", "pgcrypto"}) {
		t.Fatalf("extensions = %#v", common.ExpectedExtensions)
	}
}

func TestEnvironmentListsSplitAndTrim(t *testing.T) {
	common := mustResolve(t, nil, map[string]string{
		"UPSTREAM":            "postgres://u:p@localhost/db",
		"DATABASE":            "app",
		"EXPECTED_VERSIONS":   " 16 ,,17.1, ",
		"EXPECTED_EXTENSIONS": " , vector@0.8 , ",
	})
	if !reflect.DeepEqual(common.ExpectedVersions, []string{"16", "17.1"}) {
		t.Fatalf("versions = %#v", common.ExpectedVersions)
	}
	if !reflect.DeepEqual(common.ExpectedExtensions, []string{"vector@0.8"}) {
		t.Fatalf("extensions = %#v", common.ExpectedExtensions)
	}
}

func TestZeroWaitUsesDefaults(t *testing.T) {
	tests := []struct {
		name string
		args []string
		env  map[string]string
	}{
		{"flags", []string{"--wait-period-seconds", "0", "--wait-timeout-seconds", "0"}, nil},
		{"environment", nil, map[string]string{"WAIT_PERIOD_SECONDS": "0", "WAIT_TIMEOUT_SECONDS": "0.0"}},
		{"unset", nil, nil},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			args := append([]string{"--upstream", "postgres://u:p@localhost/db", "--database", "app"}, test.args...)
			common := mustResolve(t, args, test.env)
			if common.WaitPeriod != time.Second || common.WaitTimeout != 30*time.Second {
				t.Fatalf("waits = %s/%s", common.WaitPeriod, common.WaitTimeout)
			}
		})
	}
}

func TestFractionalWaitSeconds(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		env     map[string]string
		period  time.Duration
		timeout time.Duration
	}{
		{
			name:    "flags",
			args:    []string{"--wait-period-seconds", "0.5", "--wait-timeout-seconds", "1.25"},
			period:  500 * time.Millisecond,
			timeout: 1250 * time.Millisecond,
		},
		{
			name:    "environment",
			env:     map[string]string{"WAIT_PERIOD_SECONDS": "2.5", "WAIT_TIMEOUT_SECONDS": "0.1"},
			period:  2500 * time.Millisecond,
			timeout: 100 * time.Millisecond,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			args := append([]string{"--upstream", "postgres://u:p@localhost/db", "--database", "app"}, test.args...)
			common := mustResolve(t, args, test.env)
			if common.WaitPeriod != test.period || common.WaitTimeout != test.timeout {
				t.Fatalf("waits = %s/%s", common.WaitPeriod, common.WaitTimeout)
			}
		})
	}
}

func TestInvalidWaitValues(t *testing.T) {
	tests := []struct {
		name string
		args []string
		env  map[string]string
		want string
	}{
		{"negative flag", []string{"--wait-period-seconds=-1"}, nil, "wait-period-seconds"},
		{"negative env", nil, map[string]string{"WAIT_PERIOD_SECONDS": "-1"}, "WAIT_PERIOD_SECONDS"},
		{"NaN flag", []string{"--wait-period-seconds=NaN"}, nil, "wait-period-seconds"},
		{"NaN env", nil, map[string]string{"WAIT_TIMEOUT_SECONDS": "NaN"}, "WAIT_TIMEOUT_SECONDS"},
		{"infinity flag", []string{"--wait-timeout-seconds=+Inf"}, nil, "wait-timeout-seconds"},
		{"negative infinity env", nil, map[string]string{"WAIT_TIMEOUT_SECONDS": "-Inf"}, "WAIT_TIMEOUT_SECONDS"},
		{"overflow flag", []string{"--wait-timeout-seconds=1e300"}, nil, "wait-timeout-seconds"},
		{"overflow env", nil, map[string]string{"WAIT_PERIOD_SECONDS": "1e300"}, "WAIT_PERIOD_SECONDS"},
		{"sub-nanosecond flag", []string{"--wait-period-seconds=1e-10"}, nil, "must be at least 1ns"},
		{"sub-nanosecond env", nil, map[string]string{"WAIT_TIMEOUT_SECONDS": "1e-10"}, "must be at least 1ns"},
		{"unparsable env", nil, map[string]string{"WAIT_PERIOD_SECONDS": "abc"}, "WAIT_PERIOD_SECONDS"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			args := append([]string{"--upstream", "postgres://u:p@localhost/db", "--database", "app"}, test.args...)
			_, err := resolve(t, args, test.env)
			if err == nil {
				t.Fatal("Resolve succeeded, want error")
			}
			if !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %q, want substring %q", err, test.want)
			}
		})
	}
}

func TestRequiredValues(t *testing.T) {
	tests := []struct {
		name string
		args []string
		env  map[string]string
		want string
	}{
		{"missing upstream", []string{"--database", "app"}, nil, "UPSTREAM"},
		{"missing database", []string{"--upstream", "postgres://u:p@localhost/db"}, nil, "DATABASE"},
		{"whitespace upstream env", nil, map[string]string{"UPSTREAM": "  ", "DATABASE": "app"}, "UPSTREAM"},
		{"empty database flag wins over env", []string{"--upstream", "postgres://u:p@localhost/db", "--database", ""}, map[string]string{"DATABASE": "app"}, "DATABASE"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := resolve(t, test.args, test.env)
			if err == nil {
				t.Fatal("Resolve succeeded, want error")
			}
			if !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %q, want substring %q", err, test.want)
			}
		})
	}
}

func TestRoleDerivation(t *testing.T) {
	tests := []struct {
		name     string
		args     []string
		env      map[string]string
		username string
		ro       string
	}{
		{"defaults", nil, nil, "app", "app-ro"},
		{"database flag", []string{"--database", "flagdb"}, nil, "flagdb", "flagdb-ro"},
		{"username environment", nil, map[string]string{"USERNAME": "writer"}, "writer", "writer-ro"},
		{"username flag", []string{"--username", "flaguser"}, map[string]string{"USERNAME": "envuser"}, "flaguser", "flaguser-ro"},
		{"username flag keeps read-only environment", []string{"--username", "flaguser"}, map[string]string{"RO_USERNAME": "reader"}, "flaguser", "reader"},
		{"explicit read-only environment", nil, map[string]string{"RO_USERNAME": "reader"}, "app", "reader"},
		{"explicit read-only flag", []string{"--ro-username", "reader"}, nil, "app", "reader"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			args := append([]string{"--upstream", "postgres://u:p@localhost/db", "--database", "app"}, test.args...)
			common := mustResolve(t, args, test.env)
			if common.Username != test.username || common.ROUsername != test.ro {
				t.Fatalf("roles = %q/%q, want %q/%q", common.Username, common.ROUsername, test.username, test.ro)
			}
		})
	}
}
