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

	"github.com/geektr-cloud/db-init/internal/pgconfig"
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

	var commonFlags pgconfig.Flags
	commonFlags.Register(fs)

	fwdRW := fs.Bool("fwd-rw", false, "serve the read-write endpoint (env FWD_RW, default true)")
	fwdRO := fs.Bool("fwd-ro", false, "serve the read-only endpoint (env FWD_RO, default false)")
	port := fs.Uint64("port", 0, "read-write listener port (env PORT, default 5432)")
	roPort := fs.Uint64("ro-port", 0, "read-only listener port (env RO_PORT, default 6543)")
	probePort := fs.Uint64("probe-port", 0, "readiness probe listener port (env PROBE_PORT, default 7654)")

	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}
	if fs.NArg() != 0 {
		return Config{}, fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}

	set := make(map[string]bool)
	fs.Visit(func(entry *flag.Flag) { set[entry.Name] = true })

	common, err := commonFlags.Resolve(fs, env)
	if err != nil {
		return Config{}, err
	}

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

	if !fwdRWValue && !fwdROValue {
		return Config{}, errors.New("at least one of FWD_RW or FWD_RO must be enabled")
	}

	return Config{
		Upstream:           common.Upstream,
		Database:           common.Database,
		ExpectedVersions:   common.ExpectedVersions,
		ExpectedExtensions: common.ExpectedExtensions,
		WaitPeriod:         common.WaitPeriod,
		WaitTimeout:        common.WaitTimeout,
		Username:           common.Username,
		ROUsername:         common.ROUsername,
		FwdRW:              fwdRWValue,
		FwdRO:              fwdROValue,
		Port:               portValue,
		ROPort:             roPortValue,
		ProbePort:          probePortValue,
	}, nil
}

type envFunc func(string) (string, bool)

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
