package main

import (
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/geektr-cloud/db-init/internal/render"
)

const defaultOutputDir = "/outputs"

type config struct {
	upstream           string
	expectedVersions   []string
	expectedExtensions []string
	waitPeriod         time.Duration
	waitTimeout        time.Duration
	database           string
	username           string
	roUsername         string
	outputDir          string
	useDotEnv          bool
	useEnvTool         bool
	useScriptEnv       bool
	templates          []render.Template
}

type repeatedStrings []string

func (r *repeatedStrings) String() string { return strings.Join(*r, ",") }

func (r *repeatedStrings) Set(value string) error {
	*r = append(*r, value)
	return nil
}

type flagValues struct {
	upstream           string
	database           string
	username           string
	roUsername         string
	waitPeriod         int64
	waitTimeout        int64
	expectedVersions   string
	expectedExtensions string
	outputDir          string
	useDotEnv          bool
	useEnvTool         bool
	useScriptEnv       bool
	templates          repeatedStrings
}

func newFlagSet() (*flag.FlagSet, *flagValues) {
	fs := flag.NewFlagSet("pg-init", flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	values := &flagValues{}
	fs.StringVar(&values.upstream, "upstream", "", "PostgreSQL upstream URL (env UPSTREAM)")
	fs.StringVar(&values.database, "database", "", "Target Database name (env DATABASE)")
	fs.StringVar(&values.username, "username", "", "Read-write Role name (env USERNAME, default DATABASE)")
	fs.StringVar(&values.roUsername, "ro-username", "", "Read-only Role name (env RO_USERNAME, default <USERNAME>-ro)")
	fs.Int64Var(&values.waitPeriod, "wait-period-seconds", 0, "seconds between connection attempts (env WAIT_PERIOD_SECONDS, default 1)")
	fs.Int64Var(&values.waitTimeout, "wait-timeout-seconds", 0, "total connection wait in seconds (env WAIT_TIMEOUT_SECONDS, default 30)")
	fs.StringVar(&values.expectedVersions, "expected-versions", "", "comma-separated accepted server version prefixes (env EXPECTED_VERSIONS)")
	fs.StringVar(&values.expectedExtensions, "expected-extensions", "", "comma-separated extension or extension@version items (env EXPECTED_EXTENSIONS)")
	fs.StringVar(&values.outputDir, "output-dir", "", "Output Bundle directory (env OUTPUT_DIR, default /outputs)")
	fs.BoolVar(&values.useDotEnv, "use-dot-env", false, "write .env (env USE_DOT_ENV, default true)")
	fs.BoolVar(&values.useEnvTool, "use-env-tool", false, "write .env and dbenv (env USE_ENV_TOOL, default true)")
	fs.BoolVar(&values.useScriptEnv, "use-script-env", false, "write POSIX export env file (env USE_SCRIPT_ENV, default false)")
	fs.Var(&values.templates, "env-template", "NAME=TEMPLATE output template; repeatable and replaces ENV_TEMPLATE_* (env ENV_TEMPLATE_*)")
	return fs, values
}

func usageText() string {
	var b strings.Builder
	b.WriteString("Usage: pg-init [flags]\n\n")
	b.WriteString("Initializes PostgreSQL and writes the Output Bundle.\n\n")
	b.WriteString("Flags:\n")
	fs, _ := newFlagSet()
	fs.SetOutput(&b)
	fs.PrintDefaults()
	return b.String()
}

func parseConfig(args, environ []string) (config, error) {
	env := environment(environ)

	fs, flags := newFlagSet()
	if err := fs.Parse(args); err != nil {
		return config{}, err
	}
	if fs.NArg() > 0 {
		return config{}, fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}

	set := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })

	cfg := config{
		upstream:         effectiveString(set, "upstream", flags.upstream, env, "UPSTREAM", ""),
		database:         effectiveString(set, "database", flags.database, env, "DATABASE", ""),
		username:         effectiveString(set, "username", flags.username, env, "USERNAME", ""),
		roUsername:       effectiveString(set, "ro-username", flags.roUsername, env, "RO_USERNAME", ""),
		outputDir:        effectiveString(set, "output-dir", flags.outputDir, env, "OUTPUT_DIR", defaultOutputDir),
		expectedVersions: splitList(effectiveString(set, "expected-versions", flags.expectedVersions, env, "EXPECTED_VERSIONS", "")),
		expectedExtensions: splitList(effectiveString(
			set, "expected-extensions", flags.expectedExtensions, env, "EXPECTED_EXTENSIONS", "")),
	}

	var err error
	cfg.waitPeriod, err = effectiveSeconds(set, "wait-period-seconds", flags.waitPeriod, env, "WAIT_PERIOD_SECONDS", 1)
	if err != nil {
		return config{}, err
	}
	cfg.waitTimeout, err = effectiveSeconds(set, "wait-timeout-seconds", flags.waitTimeout, env, "WAIT_TIMEOUT_SECONDS", 30)
	if err != nil {
		return config{}, err
	}
	cfg.useDotEnv, err = effectiveBool(set, "use-dot-env", flags.useDotEnv, env, "USE_DOT_ENV", true)
	if err != nil {
		return config{}, err
	}
	cfg.useEnvTool, err = effectiveBool(set, "use-env-tool", flags.useEnvTool, env, "USE_ENV_TOOL", true)
	if err != nil {
		return config{}, err
	}
	cfg.useScriptEnv, err = effectiveBool(set, "use-script-env", flags.useScriptEnv, env, "USE_SCRIPT_ENV", false)
	if err != nil {
		return config{}, err
	}

	if cfg.useEnvTool {
		cfg.useDotEnv = true
	}

	var templates []render.Template
	if len(flags.templates) > 0 {
		templates, err = render.ParseTemplates(flags.templates)
	} else {
		templates, err = render.FromEnv(environ, "ENV_TEMPLATE_")
	}
	if err != nil {
		return config{}, err
	}
	cfg.templates = templates

	if err := cfg.validate(); err != nil {
		return config{}, err
	}
	return cfg, nil
}

func (c config) validate() error {
	if strings.TrimSpace(c.upstream) == "" {
		return fmt.Errorf("UPSTREAM is required")
	}
	if strings.TrimSpace(c.database) == "" {
		return fmt.Errorf("DATABASE is required")
	}
	if strings.TrimSpace(c.outputDir) == "" {
		return fmt.Errorf("OUTPUT_DIR must not be empty")
	}
	if c.waitPeriod < 0 {
		return fmt.Errorf("WAIT_PERIOD_SECONDS must not be negative")
	}
	if c.waitTimeout < 0 {
		return fmt.Errorf("WAIT_TIMEOUT_SECONDS must not be negative")
	}
	return nil
}

func environment(environ []string) map[string]string {
	values := make(map[string]string, len(environ))
	for _, entry := range environ {
		key, value, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		values[key] = value
	}
	return values
}

func effectiveString(set map[string]bool, flagName, flagValue string, env map[string]string, envName, fallback string) string {
	if set[flagName] {
		return flagValue
	}
	if value, ok := env[envName]; ok {
		return value
	}
	return fallback
}

func effectiveSeconds(set map[string]bool, flagName string, flagValue int64, env map[string]string, envName string, fallback int64) (time.Duration, error) {
	seconds := fallback
	if set[flagName] {
		seconds = flagValue
	} else if raw, ok := env[envName]; ok {
		parsed, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
		if err != nil {
			return 0, fmt.Errorf("%s must be an integer number of seconds: %w", envName, err)
		}
		seconds = parsed
	}
	if seconds < 0 {
		return 0, fmt.Errorf("%s must not be negative", envName)
	}
	return time.Duration(seconds) * time.Second, nil
}

func effectiveBool(set map[string]bool, flagName string, flagValue bool, env map[string]string, envName string, fallback bool) (bool, error) {
	if set[flagName] {
		return flagValue, nil
	}
	if raw, ok := env[envName]; ok {
		value, err := strconv.ParseBool(strings.TrimSpace(raw))
		if err != nil {
			return false, fmt.Errorf("%s must be a boolean: %w", envName, err)
		}
		return value, nil
	}
	return fallback, nil
}

func splitList(value string) []string {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	parts := strings.Split(value, ",")
	result := make([]string, 0, len(parts))
	for _, part := range parts {
		if part = strings.TrimSpace(part); part != "" {
			result = append(result, part)
		}
	}
	return result
}
