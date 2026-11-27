package proxy

import (
	"bytes"
	"errors"
	"flag"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestParseConfigDefaults(t *testing.T) {
	env := map[string]string{
		"UPSTREAM": "postgres://admin:secret@db:5432/postgres",
		"DATABASE": "app",
	}
	cfg, err := ParseConfig(nil, lookupEnv(env), io.Discard)
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if cfg.Username != "app" || cfg.ROUsername != "app-ro" {
		t.Fatalf("roles = %q/%q, want app/app-ro", cfg.Username, cfg.ROUsername)
	}
	if !cfg.FwdRW || cfg.FwdRO {
		t.Fatalf("forwarding = rw:%v ro:%v, want rw:true ro:false", cfg.FwdRW, cfg.FwdRO)
	}
	if cfg.Port != 5432 || cfg.ROPort != 6543 || cfg.ProbePort != 7654 {
		t.Fatalf("ports = %d/%d/%d", cfg.Port, cfg.ROPort, cfg.ProbePort)
	}
	if cfg.WaitPeriod != time.Second || cfg.WaitTimeout != 30*time.Second {
		t.Fatalf("waits = %s/%s", cfg.WaitPeriod, cfg.WaitTimeout)
	}
	if cfg.ExpectedVersions != nil || cfg.ExpectedExtensions != nil {
		t.Fatalf("expectations = %v/%v, want nil", cfg.ExpectedVersions, cfg.ExpectedExtensions)
	}
}

func TestParseConfigEnvOverrides(t *testing.T) {
	env := map[string]string{
		"UPSTREAM":             "postgres://admin:secret@db:5432/postgres",
		"DATABASE":             "app",
		"FWD_RW":               "false",
		"FWD_RO":               "true",
		"PORT":                 "1111",
		"RO_PORT":              "2222",
		"PROBE_PORT":           "3333",
		"WAIT_PERIOD_SECONDS":  "2.5",
		"WAIT_TIMEOUT_SECONDS": "9",
		"EXPECTED_VERSIONS":    "16, 17.1",
		"EXPECTED_EXTENSIONS":  "vector@0.8, pgcrypto",
	}
	cfg, err := ParseConfig(nil, lookupEnv(env), io.Discard)
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if cfg.FwdRW || !cfg.FwdRO {
		t.Fatalf("forwarding = rw:%v ro:%v", cfg.FwdRW, cfg.FwdRO)
	}
	if cfg.Port != 1111 || cfg.ROPort != 2222 || cfg.ProbePort != 3333 {
		t.Fatalf("ports = %d/%d/%d", cfg.Port, cfg.ROPort, cfg.ProbePort)
	}
	if cfg.WaitPeriod != 2500*time.Millisecond || cfg.WaitTimeout != 9*time.Second {
		t.Fatalf("waits = %s/%s", cfg.WaitPeriod, cfg.WaitTimeout)
	}
	if !reflect.DeepEqual(cfg.ExpectedVersions, []string{"16", "17.1"}) {
		t.Fatalf("versions = %v", cfg.ExpectedVersions)
	}
	if !reflect.DeepEqual(cfg.ExpectedExtensions, []string{"vector@0.8", "pgcrypto"}) {
		t.Fatalf("extensions = %v", cfg.ExpectedExtensions)
	}
}

func TestParseConfigFlagsOverrideEnv(t *testing.T) {
	env := map[string]string{
		"UPSTREAM":            "postgres://admin:secret@db:5432/postgres",
		"DATABASE":            "app",
		"USERNAME":            "envuser",
		"PORT":                "1111",
		"EXPECTED_VERSIONS":   "16",
		"EXPECTED_EXTENSIONS": "vector",
	}
	cfg, err := ParseConfig([]string{
		"--username=flagu",
		"--port=1234",
		"--ro-port=2345",
		"--probe-port=3456",
		"--fwd-rw=false",
		"--fwd-ro=true",
		"--wait-period-seconds=3",
		"--wait-timeout-seconds=4",
		"--expected-versions=15,17",
		"--expected-extensions=pgcrypto",
	}, lookupEnv(env), io.Discard)
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if cfg.Username != "flagu" || cfg.ROUsername != "flagu-ro" {
		t.Fatalf("roles = %q/%q", cfg.Username, cfg.ROUsername)
	}
	if cfg.Port != 1234 || cfg.ROPort != 2345 || cfg.ProbePort != 3456 {
		t.Fatalf("ports = %d/%d/%d", cfg.Port, cfg.ROPort, cfg.ProbePort)
	}
	if cfg.FwdRW || !cfg.FwdRO {
		t.Fatalf("forwarding = rw:%v ro:%v", cfg.FwdRW, cfg.FwdRO)
	}
	if cfg.WaitPeriod != 3*time.Second || cfg.WaitTimeout != 4*time.Second {
		t.Fatalf("waits = %s/%s", cfg.WaitPeriod, cfg.WaitTimeout)
	}
	if !reflect.DeepEqual(cfg.ExpectedVersions, []string{"15", "17"}) {
		t.Fatalf("versions = %v, want env replaced by flags", cfg.ExpectedVersions)
	}
	if !reflect.DeepEqual(cfg.ExpectedExtensions, []string{"pgcrypto"}) {
		t.Fatalf("extensions = %v", cfg.ExpectedExtensions)
	}
}

func TestParseConfigValidFlagIgnoresInvalidEnv(t *testing.T) {
	env := map[string]string{
		"UPSTREAM":             "postgres://admin:secret@db:5432/postgres",
		"DATABASE":             "app",
		"FWD_RW":               "not-a-bool",
		"PORT":                 "not-a-port",
		"WAIT_TIMEOUT_SECONDS": "not-seconds",
	}
	cfg, err := ParseConfig([]string{
		"--fwd-rw=false",
		"--fwd-ro=true",
		"--port=6000",
		"--wait-timeout-seconds=5",
	}, lookupEnv(env), io.Discard)
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if cfg.FwdRW || !cfg.FwdRO || cfg.Port != 6000 || cfg.WaitTimeout != 5*time.Second {
		t.Fatalf("cfg = %+v", cfg)
	}
}

func TestParseConfigErrors(t *testing.T) {
	base := map[string]string{
		"UPSTREAM": "postgres://admin:secret@db:5432/postgres",
		"DATABASE": "app",
	}
	tests := []struct {
		name string
		env  map[string]string
		args []string
		want string
	}{
		{name: "both endpoints disabled", env: base, args: []string{"--fwd-rw=false", "--fwd-ro=false"}, want: "FWD_RW"},
		{name: "invalid env bool", env: mergeEnv(base, "FWD_RO", "maybe"), want: "FWD_RO"},
		{name: "invalid env port", env: mergeEnv(base, "PORT", "99999"), want: "PORT"},
		{name: "invalid flag port", env: base, args: []string{"--port=70000"}, want: "port"},
		{name: "unexpected argument", env: base, args: []string{"extra"}, want: "unexpected arguments"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := ParseConfig(test.args, lookupEnv(test.env), io.Discard)
			if err == nil {
				t.Fatal("expected error")
			}
			if !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %q, want substring %q", err, test.want)
			}
		})
	}
}

func TestParseConfigHelpDoesNotLeakUpstreamPassword(t *testing.T) {
	env := map[string]string{
		"UPSTREAM": "postgres://admin:sup3r-secret@db:5432/postgres",
		"DATABASE": "app",
	}
	var output bytes.Buffer
	_, err := ParseConfig([]string{"--help"}, lookupEnv(env), &output)
	if !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("err = %v, want flag.ErrHelp", err)
	}
	if strings.Contains(output.String(), "sup3r-secret") {
		t.Fatal("usage output leaked the upstream password")
	}
}

func lookupEnv(env map[string]string) func(string) (string, bool) {
	return func(key string) (string, bool) {
		value, ok := env[key]
		return value, ok
	}
}

func mergeEnv(env map[string]string, key, value string) map[string]string {
	merged := make(map[string]string, len(env)+1)
	for k, v := range env {
		merged[k] = v
	}
	merged[key] = value
	return merged
}
