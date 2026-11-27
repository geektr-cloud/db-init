// Package pgconfig resolves the configuration shared by pg-init and pg-proxy:
// command-line flags override environment variables, which override defaults.
package pgconfig

import (
	"flag"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultWaitPeriod is the default delay between connection attempts.
	DefaultWaitPeriod = time.Second
	// DefaultWaitTimeout is the default total time spent waiting for Upstream.
	DefaultWaitTimeout = 30 * time.Second
)

// Common is the configuration shared by both commands. Username and
// ROUsername are already resolved: USERNAME defaults to DATABASE and
// RO_USERNAME to <USERNAME>-ro.
type Common struct {
	Upstream           string
	Database           string
	Username           string
	ROUsername         string
	ExpectedVersions   []string
	ExpectedExtensions []string
	WaitPeriod         time.Duration
	WaitTimeout        time.Duration
}

// Flags registers the shared command-line flags. Resolve merges them with the
// environment and the common defaults.
type Flags struct {
	upstream           string
	database           string
	username           string
	roUsername         string
	waitPeriod         float64
	waitTimeout        float64
	expectedVersions   listValue
	expectedExtensions listValue
}

// Register adds the shared flags to fs.
func (f *Flags) Register(fs *flag.FlagSet) {
	fs.StringVar(&f.upstream, "upstream", "", "PostgreSQL upstream URL (env UPSTREAM, required)")
	fs.StringVar(&f.database, "database", "", "Target Database name (env DATABASE, required)")
	fs.StringVar(&f.username, "username", "", "Read-write Role name (env USERNAME, default DATABASE)")
	fs.StringVar(&f.roUsername, "ro-username", "", "Read-only Role name (env RO_USERNAME, default <USERNAME>-ro)")
	fs.Float64Var(&f.waitPeriod, "wait-period-seconds", 0, "seconds between connection attempts (env WAIT_PERIOD_SECONDS, default 1)")
	fs.Float64Var(&f.waitTimeout, "wait-timeout-seconds", 0, "total connection wait in seconds (env WAIT_TIMEOUT_SECONDS, default 30)")
	fs.Var(&f.expectedVersions, "expected-versions", "comma-separated accepted server version prefixes; repeatable, replaces EXPECTED_VERSIONS")
	fs.Var(&f.expectedExtensions, "expected-extensions", "comma-separated extension or extension@version items; repeatable, replaces EXPECTED_EXTENSIONS")
}

// Resolve merges parsed flags with environment values and defaults. Environment
// values are trimmed and an empty value counts as unset; an explicitly set
// flag, including an empty one, still wins.
func (f *Flags) Resolve(fs *flag.FlagSet, lookupEnv func(string) (string, bool)) (Common, error) {
	set := make(map[string]bool)
	fs.Visit(func(entry *flag.Flag) { set[entry.Name] = true })

	upstream := resolveString(set["upstream"], f.upstream, lookupEnv, "UPSTREAM", "")
	database := resolveString(set["database"], f.database, lookupEnv, "DATABASE", "")
	username := resolveString(set["username"], f.username, lookupEnv, "USERNAME", "")
	roUsername := resolveString(set["ro-username"], f.roUsername, lookupEnv, "RO_USERNAME", "")

	waitPeriod, err := resolveSeconds(set["wait-period-seconds"], f.waitPeriod, "wait-period-seconds", lookupEnv, "WAIT_PERIOD_SECONDS", DefaultWaitPeriod)
	if err != nil {
		return Common{}, err
	}
	waitTimeout, err := resolveSeconds(set["wait-timeout-seconds"], f.waitTimeout, "wait-timeout-seconds", lookupEnv, "WAIT_TIMEOUT_SECONDS", DefaultWaitTimeout)
	if err != nil {
		return Common{}, err
	}

	if strings.TrimSpace(upstream) == "" {
		return Common{}, fmt.Errorf("UPSTREAM is required")
	}
	if strings.TrimSpace(database) == "" {
		return Common{}, fmt.Errorf("DATABASE is required")
	}
	if username == "" {
		username = database
	}
	if roUsername == "" {
		roUsername = username + "-ro"
	}

	return Common{
		Upstream:           upstream,
		Database:           database,
		Username:           username,
		ROUsername:         roUsername,
		ExpectedVersions:   resolveList(f.expectedVersions, lookupEnv, "EXPECTED_VERSIONS"),
		ExpectedExtensions: resolveList(f.expectedExtensions, lookupEnv, "EXPECTED_EXTENSIONS"),
		WaitPeriod:         waitPeriod,
		WaitTimeout:        waitTimeout,
	}, nil
}

func resolveString(isSet bool, flagValue string, lookupEnv func(string) (string, bool), envName, fallback string) string {
	if isSet {
		return flagValue
	}
	if value, ok := environmentValue(lookupEnv, envName); ok {
		return value
	}
	return fallback
}

func environmentValue(lookupEnv func(string) (string, bool), name string) (string, bool) {
	if lookupEnv == nil {
		return "", false
	}
	value, ok := lookupEnv(name)
	if !ok {
		return "", false
	}
	value = strings.TrimSpace(value)
	if value == "" {
		return "", false
	}
	return value, true
}

func resolveList(flagValue listValue, lookupEnv func(string) (string, bool), envName string) []string {
	if flagValue.set {
		return flagValue.values
	}
	value, ok := environmentValue(lookupEnv, envName)
	if !ok {
		return nil
	}
	return splitList(value)
}

func resolveSeconds(isSet bool, flagValue float64, flagName string, lookupEnv func(string) (string, bool), envName string, fallback time.Duration) (time.Duration, error) {
	if isSet {
		return secondsDuration(flagName, flagValue, fallback)
	}
	value, ok := environmentValue(lookupEnv, envName)
	if !ok {
		return fallback, nil
	}
	seconds, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return 0, fmt.Errorf("%s must be a number of seconds: %w", envName, err)
	}
	return secondsDuration(envName, seconds, fallback)
}

func secondsDuration(name string, seconds float64, fallback time.Duration) (time.Duration, error) {
	if math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds < 0 {
		return 0, fmt.Errorf("%s must be a non-negative number of seconds", name)
	}
	if seconds > float64(math.MaxInt64)/float64(time.Second) {
		return 0, fmt.Errorf("%s is too large", name)
	}
	duration := time.Duration(seconds * float64(time.Second))
	if duration < 0 {
		return 0, fmt.Errorf("%s is too large", name)
	}
	if duration == 0 {
		if seconds == 0 {
			return fallback, nil
		}
		return 0, fmt.Errorf("%s must be at least 1ns", name)
	}
	return duration, nil
}

func splitList(value string) []string {
	parts := strings.Split(value, ",")
	result := make([]string, 0, len(parts))
	for _, part := range parts {
		if part = strings.TrimSpace(part); part != "" {
			result = append(result, part)
		}
	}
	if len(result) == 0 {
		return nil
	}
	return result
}

type listValue struct {
	values []string
	set    bool
}

func (v *listValue) String() string {
	if v == nil {
		return ""
	}
	return strings.Join(v.values, ",")
}

func (v *listValue) Set(value string) error {
	if !v.set {
		v.values = nil
		v.set = true
	}
	v.values = append(v.values, splitList(value)...)
	return nil
}
