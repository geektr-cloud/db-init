package main

import (
	"context"
	"errors"
	"flag"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/geektr-cloud/db-init/internal/render"
)

func parseArgs(t *testing.T, args, environ []string) config {
	t.Helper()
	cfg, err := parseConfig(args, environ)
	if err != nil {
		t.Fatalf("parseConfig: %v", err)
	}
	return cfg
}

func TestParseConfigDefaults(t *testing.T) {
	cfg := parseArgs(t, []string{"--upstream", "postgres://u:p@localhost/db", "--database", "app"}, nil)
	if cfg.waitPeriod != time.Second || cfg.waitTimeout != 30*time.Second {
		t.Errorf("waits = %s/%s", cfg.waitPeriod, cfg.waitTimeout)
	}
	if cfg.outputDir != "/outputs" {
		t.Errorf("outputDir = %q", cfg.outputDir)
	}
	if !cfg.useDotEnv || !cfg.useEnvTool || cfg.useScriptEnv {
		t.Errorf("output selection = %v/%v/%v", cfg.useDotEnv, cfg.useEnvTool, cfg.useScriptEnv)
	}
	if len(cfg.templates) != 0 {
		t.Errorf("templates = %#v", cfg.templates)
	}
}

func TestParseConfigEnvironment(t *testing.T) {
	environ := []string{
		"UPSTREAM=postgres://env/db",
		"DATABASE=envdb",
		"USERNAME=envuser",
		"RO_USERNAME=envro",
		"WAIT_PERIOD_SECONDS=5",
		"WAIT_TIMEOUT_SECONDS=6",
		"EXPECTED_VERSIONS=16, 17.1",
		"EXPECTED_EXTENSIONS=vector@0.8, pg_trgm",
		"OUTPUT_DIR=/env-outputs",
		"USE_DOT_ENV=false",
		"USE_ENV_TOOL=false",
		"USE_SCRIPT_ENV=true",
	}
	cfg := parseArgs(t, nil, environ)
	if cfg.upstream != "postgres://env/db" || cfg.database != "envdb" {
		t.Errorf("upstream/database = %q/%q", cfg.upstream, cfg.database)
	}
	if cfg.username != "envuser" || cfg.roUsername != "envro" {
		t.Errorf("roles = %q/%q", cfg.username, cfg.roUsername)
	}
	if cfg.waitPeriod != 5*time.Second || cfg.waitTimeout != 6*time.Second {
		t.Errorf("waits = %s/%s", cfg.waitPeriod, cfg.waitTimeout)
	}
	if !reflect.DeepEqual(cfg.expectedVersions, []string{"16", "17.1"}) {
		t.Errorf("versions = %#v", cfg.expectedVersions)
	}
	if !reflect.DeepEqual(cfg.expectedExtensions, []string{"vector@0.8", "pg_trgm"}) {
		t.Errorf("extensions = %#v", cfg.expectedExtensions)
	}
	if cfg.outputDir != "/env-outputs" {
		t.Errorf("outputDir = %q", cfg.outputDir)
	}
	if cfg.useDotEnv || cfg.useEnvTool || !cfg.useScriptEnv {
		t.Errorf("output selection = %v/%v/%v", cfg.useDotEnv, cfg.useEnvTool, cfg.useScriptEnv)
	}
}

func TestParseConfigFlagsOverrideEnvironment(t *testing.T) {
	environ := []string{
		"UPSTREAM=postgres://env/db",
		"DATABASE=envdb",
		"WAIT_PERIOD_SECONDS=5",
		"WAIT_TIMEOUT_SECONDS=6",
		"USE_DOT_ENV=false",
		"USE_ENV_TOOL=false",
	}
	cfg := parseArgs(t, []string{
		"--upstream", "postgres://flag/db",
		"--database", "flagdb",
		"--username", "flaguser",
		"--ro-username", "flagro",
		"--wait-period-seconds", "7",
		"--wait-timeout-seconds", "8",
		"--use-dot-env=true",
		"--use-env-tool=false",
	}, environ)
	if cfg.upstream != "postgres://flag/db" || cfg.database != "flagdb" {
		t.Errorf("upstream/database = %q/%q", cfg.upstream, cfg.database)
	}
	if cfg.username != "flaguser" || cfg.roUsername != "flagro" {
		t.Errorf("roles = %q/%q", cfg.username, cfg.roUsername)
	}
	if cfg.waitPeriod != 7*time.Second || cfg.waitTimeout != 8*time.Second {
		t.Errorf("waits = %s/%s", cfg.waitPeriod, cfg.waitTimeout)
	}
	if !cfg.useDotEnv || cfg.useEnvTool {
		t.Errorf("output selection = %v/%v", cfg.useDotEnv, cfg.useEnvTool)
	}
}

func TestParseConfigEnvTemplates(t *testing.T) {
	environ := []string{
		"UPSTREAM=postgres://u:p@localhost/db",
		"DATABASE=app",
		"ENV_TEMPLATE_Z=z",
		"ENV_TEMPLATE_A=a",
	}
	cfg := parseArgs(t, nil, environ)
	if len(cfg.templates) != 2 || cfg.templates[0].Name != "A" || cfg.templates[1].Name != "Z" {
		t.Fatalf("templates = %#v", cfg.templates)
	}

	cfg = parseArgs(t, []string{
		"--env-template", "B=b",
		"--env-template", "C=c",
	}, environ)
	if len(cfg.templates) != 2 || cfg.templates[0].Name != "B" || cfg.templates[1].Name != "C" {
		t.Fatalf("flag templates did not replace environment: %#v", cfg.templates)
	}
}

func TestParseConfigInvalid(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		environ []string
	}{
		{"missing upstream", []string{"--database", "db"}, nil},
		{"missing database", []string{"--upstream", "postgres://u:p@localhost/db"}, nil},
		{"bad wait period env", []string{"--upstream", "postgres://u:p@localhost/db", "--database", "db"}, []string{"WAIT_PERIOD_SECONDS=abc"}},
		{"negative wait period", []string{"--upstream", "x", "--database", "db", "--wait-period-seconds", "-1"}, nil},
		{"bad bool env", []string{"--upstream", "x", "--database", "db"}, []string{"USE_DOT_ENV=maybe"}},
		{"malformed template", []string{"--upstream", "x", "--database", "db", "--env-template", "NOEQUALS"}, nil},
		{"duplicate template", []string{"--upstream", "x", "--database", "db", "--env-template", "A=1", "--env-template", "A=2"}, nil},
		{"unexpected argument", []string{"--upstream", "x", "--database", "db", "extra"}, nil},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := parseConfig(test.args, test.environ); err == nil {
				t.Fatal("parseConfig succeeded, want error")
			}
		})
	}
}

func TestParseConfigHelp(t *testing.T) {
	for _, arg := range []string{"-h", "--help"} {
		if _, err := parseConfig([]string{arg}, nil); !errors.Is(err, flag.ErrHelp) {
			t.Errorf("parseConfig(%q) error = %v, want flag.ErrHelp", arg, err)
		}
	}
}

func TestUsageTextIncludesFlags(t *testing.T) {
	text := usageText()
	for _, want := range []string{
		"Usage: pg-init [flags]",
		"-upstream",
		"-database",
		"-username",
		"-ro-username",
		"-wait-period-seconds",
		"-wait-timeout-seconds",
		"-expected-versions",
		"-expected-extensions",
		"-output-dir",
		"-use-dot-env",
		"-use-env-tool",
		"-use-script-env",
		"-env-template",
		"ENV_TEMPLATE_*",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("usage does not contain %q:\n%s", want, text)
		}
	}
}

func TestParseConfigErrorStaysConcise(t *testing.T) {
	_, err := parseConfig([]string{"--not-a-flag"}, nil)
	if err == nil {
		t.Fatal("parseConfig succeeded, want error")
	}
	if errors.Is(err, flag.ErrHelp) {
		t.Fatal("unknown flag was treated as help")
	}
	if strings.Contains(err.Error(), "Usage:") {
		t.Fatalf("parse error includes full usage: %v", err)
	}
}

func TestRunHelpSucceeds(t *testing.T) {
	if err := run(context.Background(), []string{"--help"}, nil, nil); err != nil {
		t.Fatalf("run(--help): %v", err)
	}
}

func TestParseConfigAllowsNoOutputs(t *testing.T) {
	cfg := parseArgs(t, []string{
		"--upstream", "postgres://u:p@localhost/db",
		"--database", "app",
		"--use-dot-env=false",
		"--use-env-tool=false",
		"--use-script-env=false",
	}, nil)
	if cfg.useDotEnv || cfg.useEnvTool || cfg.useScriptEnv {
		t.Fatalf("output selection = %v/%v/%v, want all false", cfg.useDotEnv, cfg.useEnvTool, cfg.useScriptEnv)
	}
}

func TestUseEnvToolForcesDotEnv(t *testing.T) {
	cfg := parseArgs(t, []string{
		"--upstream", "x",
		"--database", "db",
		"--use-dot-env=false",
		"--use-env-tool=true",
	}, nil)
	if !cfg.useDotEnv {
		t.Fatal("USE_ENV_TOOL did not force USE_DOT_ENV")
	}
}

func TestBuildFiles(t *testing.T) {
	cfg := config{useDotEnv: true, useScriptEnv: true, useEnvTool: true}
	assignments := []render.Assignment{
		{Name: "A", Value: "one"},
		{Name: "B", Value: "two"},
	}
	files, err := buildFiles(cfg, assignments, []byte("dbenv-binary"))
	if err != nil {
		t.Fatalf("buildFiles: %v", err)
	}
	if len(files) != 3 {
		t.Fatalf("files = %#v", files)
	}
	if files[0].Name != ".env" || string(files[0].Data) != "A=\"one\"\nB=\"two\"\n" {
		t.Errorf(".env = %#v", files[0])
	}
	if files[0].Mode != 0o444 || files[1].Mode != 0o444 || files[2].Mode != 0o555 {
		t.Errorf("modes = %o/%o/%o", files[0].Mode, files[1].Mode, files[2].Mode)
	}
	if files[1].Name != "env" || !strings.Contains(string(files[1].Data), "export A='one'") {
		t.Errorf("env = %#v", files[1])
	}
	if files[2].Name != "dbenv" || string(files[2].Data) != "dbenv-binary" {
		t.Errorf("dbenv = %#v", files[2])
	}
}

func TestBuildFilesRequiresEmbeddedBinary(t *testing.T) {
	cfg := config{useDotEnv: true, useEnvTool: true}
	if _, err := buildFiles(cfg, nil, nil); err == nil {
		t.Fatal("buildFiles succeeded without embedded dbenv")
	}
}

func TestBuildFilesSelectsOutputs(t *testing.T) {
	files, err := buildFiles(config{useScriptEnv: true}, []render.Assignment{{Name: "A", Value: "1"}}, nil)
	if err != nil {
		t.Fatalf("buildFiles: %v", err)
	}
	if len(files) != 1 || files[0].Name != "env" {
		t.Fatalf("files = %#v", files)
	}
}
