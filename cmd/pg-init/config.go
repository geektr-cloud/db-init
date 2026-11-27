package main

import (
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/geektr-cloud/db-init/internal/pgconfig"
	"github.com/geektr-cloud/db-init/internal/render"
)

const defaultOutputDir = "/outputs"

type config struct {
	pgconfig.Common
	outputDir    string
	useDotEnv    bool
	useEnvTool   bool
	useScriptEnv bool
	templates    []render.Template
}

type repeatedStrings []string

func (r *repeatedStrings) String() string { return strings.Join(*r, ",") }

func (r *repeatedStrings) Set(value string) error {
	*r = append(*r, value)
	return nil
}

type flagValues struct {
	common       pgconfig.Flags
	outputDir    string
	useDotEnv    bool
	useEnvTool   bool
	useScriptEnv bool
	templates    repeatedStrings
}

func newFlagSet() (*flag.FlagSet, *flagValues) {
	fs := flag.NewFlagSet("pg-init", flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	values := &flagValues{}
	values.common.Register(fs)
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
	fs, flags := newFlagSet()
	if err := fs.Parse(args); err != nil {
		return config{}, err
	}
	if fs.NArg() > 0 {
		return config{}, fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}

	env := environment(environ)
	common, err := flags.common.Resolve(fs, func(name string) (string, bool) {
		value, ok := env[name]
		return value, ok
	})
	if err != nil {
		return config{}, err
	}

	set := make(map[string]bool)
	fs.Visit(func(entry *flag.Flag) { set[entry.Name] = true })

	cfg := config{
		Common:    common,
		outputDir: effectiveString(set, "output-dir", flags.outputDir, env, "OUTPUT_DIR", defaultOutputDir),
	}
	if cfg.useDotEnv, err = effectiveBool(set, "use-dot-env", flags.useDotEnv, env, "USE_DOT_ENV", true); err != nil {
		return config{}, err
	}
	if cfg.useEnvTool, err = effectiveBool(set, "use-env-tool", flags.useEnvTool, env, "USE_ENV_TOOL", true); err != nil {
		return config{}, err
	}
	if cfg.useScriptEnv, err = effectiveBool(set, "use-script-env", flags.useScriptEnv, env, "USE_SCRIPT_ENV", false); err != nil {
		return config{}, err
	}
	if cfg.useEnvTool {
		cfg.useDotEnv = true
	}

	if len(flags.templates) > 0 {
		cfg.templates, err = render.ParseTemplates(flags.templates)
	} else {
		cfg.templates, err = render.FromEnv(environ, "ENV_TEMPLATE_")
	}
	if err != nil {
		return config{}, err
	}

	if err := cfg.validate(); err != nil {
		return config{}, err
	}
	return cfg, nil
}

func (c config) validate() error {
	if strings.TrimSpace(c.outputDir) == "" {
		return fmt.Errorf("OUTPUT_DIR must not be empty")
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

// effectiveString resolves a pg-init-specific value without trimming the
// environment, keeping specialized values such as OUTPUT_DIR untouched.
func effectiveString(set map[string]bool, flagName, flagValue string, env map[string]string, envName, fallback string) string {
	if set[flagName] {
		return flagValue
	}
	if value, ok := env[envName]; ok {
		return value
	}
	return fallback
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
