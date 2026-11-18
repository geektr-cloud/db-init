package proxy

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net"
	"strconv"
	"strings"
	"time"
)

// Config is the fully resolved pg-proxy configuration. Flag values override
// environment variables, which override defaults.
type Config struct {
	Upstream string
	Database string

	ExpectedVersions   []string
	ExpectedExtensions []string

	WaitPeriod  time.Duration
	WaitTimeout time.Duration

	Username   string
	ROUsername string

	FwdRW bool
	FwdRO bool

	Port      uint16
	ROPort    uint16
	ProbePort uint16
}

// LoopbackAddr returns the data listener address for port.
func LoopbackAddr(port uint16) string {
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(int(port)))
}

// ProbeAddr returns the readiness listener address for port.
func ProbeAddr(port uint16) string {
	return ":" + strconv.Itoa(int(port))
}

// ParseConfig resolves configuration from command line arguments and
// environment variables. It writes usage and parse errors to stderr.
func ParseConfig(args []string, lookupEnv func(string) (string, bool), stderr io.Writer) (Config, error) {
	if lookupEnv == nil {
		lookupEnv = func(string) (string, bool) { return "", false }
	}
	if stderr == nil {
		stderr = io.Discard
	}

	env := func(name string) (string, bool) {
		value, ok := lookupEnv(name)
		value = strings.TrimSpace(value)
		return value, ok && value != ""
	}

	fs := flag.NewFlagSet("pg-proxy", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintf(stderr, "Usage of pg-proxy:\n")
		fs.PrintDefaults()
	}

	upstream := fs.String("upstream", "", "upstream PostgreSQL connection string (env UPSTREAM, required)")
	database := fs.String("database", "", "target database name (env DATABASE, required)")
	username := fs.String("username", "", "read-write role name (env USERNAME, default DATABASE)")
	roUsername := fs.String("ro-username", "", "read-only role name (env RO_USERNAME, default <USERNAME>-ro)")
	fwdRW := fs.Bool("fwd-rw", false, "serve the read-write endpoint (env FWD_RW, default true)")
	fwdRO := fs.Bool("fwd-ro", false, "serve the read-only endpoint (env FWD_RO, default false)")
	port := fs.Uint64("port", 0, "read-write listener port (env PORT, default 5432)")
	roPort := fs.Uint64("ro-port", 0, "read-only listener port (env RO_PORT, default 6543)")
	probePort := fs.Uint64("probe-port", 0, "readiness probe listener port (env PROBE_PORT, default 7654)")
	waitPeriod := fs.Float64("wait-period-seconds", 0, "initialization retry period in seconds (env WAIT_PERIOD_SECONDS, default 1)")
	waitTimeout := fs.Float64("wait-timeout-seconds", 0, "initialization retry timeout in seconds (env WAIT_TIMEOUT_SECONDS, default 30)")

	var flagVersions listFlag
	var flagExtensions listFlag
	fs.Var(&flagVersions, "expected-versions", "comma-separated acceptable server version prefixes; repeatable (env EXPECTED_VERSIONS)")
	fs.Var(&flagExtensions, "expected-extensions", "comma-separated extension or extension@version items; repeatable (env EXPECTED_EXTENSIONS)")

	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}
	if fs.NArg() != 0 {
		return Config{}, fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}

	set := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })

	upstreamValue := effectiveString(set, "upstream", *upstream, env, "UPSTREAM", "")
	databaseValue := effectiveString(set, "database", *database, env, "DATABASE", "")
	usernameValue := effectiveString(set, "username", *username, env, "USERNAME", "")
	roUsernameValue := effectiveString(set, "ro-username", *roUsername, env, "RO_USERNAME", "")

	fwdRWValue, err := effectiveBool(set, "fwd-rw", *fwdRW, env, "FWD_RW", true)
	if err != nil {
		return Config{}, err
	}
	fwdROValue, err := effectiveBool(set, "fwd-ro", *fwdRO, env, "FWD_RO", false)
	if err != nil {
		return Config{}, err
	}

	portValue, err := effectivePort(set, "port", *port, env, "PORT", 5432)
	if err != nil {
		return Config{}, err
	}
	roPortValue, err := effectivePort(set, "ro-port", *roPort, env, "RO_PORT", 6543)
	if err != nil {
		return Config{}, err
	}
	probePortValue, err := effectivePort(set, "probe-port", *probePort, env, "PROBE_PORT", 7654)
	if err != nil {
		return Config{}, err
	}

	waitPeriodValue, err := effectiveSeconds(set, "wait-period-seconds", *waitPeriod, env, "WAIT_PERIOD_SECONDS", time.Second)
	if err != nil {
		return Config{}, err
	}
	waitTimeoutValue, err := effectiveSeconds(set, "wait-timeout-seconds", *waitTimeout, env, "WAIT_TIMEOUT_SECONDS", 30*time.Second)
	if err != nil {
		return Config{}, err
	}

	versions := flagVersions.values
	if !flagVersions.set {
		versions = splitList(effectiveString(set, "expected-versions", "", env, "EXPECTED_VERSIONS", ""))
	}
	extensions := flagExtensions.values
	if !flagExtensions.set {
		extensions = splitList(effectiveString(set, "expected-extensions", "", env, "EXPECTED_EXTENSIONS", ""))
	}

	if upstreamValue == "" {
		return Config{}, errors.New("UPSTREAM is required")
	}
	if databaseValue == "" {
		return Config{}, errors.New("DATABASE is required")
	}
	if usernameValue == "" {
		usernameValue = databaseValue
	}
	if roUsernameValue == "" {
		roUsernameValue = usernameValue + "-ro"
	}
	if !fwdRWValue && !fwdROValue {
		return Config{}, errors.New("at least one of FWD_RW or FWD_RO must be enabled")
	}

	return Config{
		Upstream:           upstreamValue,
		Database:           databaseValue,
		ExpectedVersions:   versions,
		ExpectedExtensions: extensions,
		WaitPeriod:         waitPeriodValue,
		WaitTimeout:        waitTimeoutValue,
		Username:           usernameValue,
		ROUsername:         roUsernameValue,
		FwdRW:              fwdRWValue,
		FwdRO:              fwdROValue,
		Port:               portValue,
		ROPort:             roPortValue,
		ProbePort:          probePortValue,
	}, nil
}

type envFunc func(string) (string, bool)

func effectiveString(set map[string]bool, flagName, flagValue string, env envFunc, envName, fallback string) string {
	if set[flagName] {
		return flagValue
	}
	if value, ok := env(envName); ok {
		return value
	}
	return fallback
}

func effectiveBool(set map[string]bool, flagName string, flagValue bool, env envFunc, envName string, fallback bool) (bool, error) {
	if set[flagName] {
		return flagValue, nil
	}
	value, ok := env(envName)
	if !ok {
		return fallback, nil
	}
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return false, fmt.Errorf("%s must be a boolean: %w", envName, err)
	}
	return parsed, nil
}

func effectivePort(set map[string]bool, flagName string, flagValue uint64, env envFunc, envName string, fallback uint16) (uint16, error) {
	if set[flagName] {
		return checkedPort(flagName, flagValue)
	}
	value, ok := env(envName)
	if !ok {
		return fallback, nil
	}
	parsed, err := strconv.ParseUint(value, 10, 16)
	if err != nil {
		return 0, fmt.Errorf("%s must be a port number: %w", envName, err)
	}
	return uint16(parsed), nil
}

func checkedPort(name string, value uint64) (uint16, error) {
	if value > math.MaxUint16 {
		return 0, fmt.Errorf("%s must be a port number between 0 and 65535", name)
	}
	return uint16(value), nil
}

func effectiveSeconds(set map[string]bool, flagName string, flagValue float64, env envFunc, envName string, fallback time.Duration) (time.Duration, error) {
	if set[flagName] {
		return secondsDuration(flagName, flagValue)
	}
	value, ok := env(envName)
	if !ok {
		return fallback, nil
	}
	seconds, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return 0, fmt.Errorf("%s must be a number of seconds: %w", envName, err)
	}
	return secondsDuration(envName, seconds)
}

func secondsDuration(name string, seconds float64) (time.Duration, error) {
	if math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds < 0 {
		return 0, fmt.Errorf("%s must be a non-negative number of seconds", name)
	}
	if seconds > float64(math.MaxInt64)/float64(time.Second) {
		return 0, fmt.Errorf("%s is too large", name)
	}
	return time.Duration(seconds * float64(time.Second)), nil
}

func splitList(value string) []string {
	if value == "" {
		return nil
	}
	parts := strings.Split(value, ",")
	result := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part != "" {
			result = append(result, part)
		}
	}
	if len(result) == 0 {
		return nil
	}
	return result
}

type listFlag struct {
	values []string
	set    bool
}

func (f *listFlag) String() string {
	if f == nil {
		return ""
	}
	return strings.Join(f.values, ",")
}

func (f *listFlag) Set(value string) error {
	if !f.set {
		f.values = nil
		f.set = true
	}
	f.values = append(f.values, splitList(value)...)
	return nil
}
