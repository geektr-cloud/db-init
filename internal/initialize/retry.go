package initialize

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// withRetry attempts work until it succeeds, a permanent error occurs, or the
// total timeout expires.
func withRetry[T any](ctx context.Context, period, timeout time.Duration, attempt func(context.Context) (T, error)) (T, error) {
	var zero T

	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var lastErr error
	for {
		value, err := attempt(waitCtx)
		if err == nil {
			return value, nil
		}
		lastErr = err

		if ctx.Err() != nil {
			return zero, ctx.Err()
		}
		if waitCtx.Err() != nil {
			return zero, fmt.Errorf("timed out after %s waiting for upstream: %w", timeout, lastErr)
		}
		if !isRetryable(err) {
			return zero, err
		}

		timer := time.NewTimer(period)
		select {
		case <-waitCtx.Done():
			timer.Stop()
			return zero, fmt.Errorf("timed out after %s waiting for upstream: %w", timeout, lastErr)
		case <-timer.C:
		}
	}
}

// isRetryable reports whether err is a temporary network failure. Server,
// authentication, TLS verification, and configuration errors are permanent.
func isRetryable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}

	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return isRetryablePgError(pgErr)
	}
	var parseErr *pgconn.ParseConfigError
	if errors.As(err, &parseErr) {
		return false
	}
	var certErr *tls.CertificateVerificationError
	if errors.As(err, &certErr) {
		return false
	}
	var unknownAuthority x509.UnknownAuthorityError
	if errors.As(err, &unknownAuthority) {
		return false
	}
	var hostnameErr x509.HostnameError
	if errors.As(err, &hostnameErr) {
		return false
	}
	var invalidCert x509.CertificateInvalidError
	if errors.As(err, &invalidCert) {
		return false
	}

	var errno syscall.Errno
	if errors.As(err, &errno) {
		return isRetryableErrno(errno)
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return netErr.Timeout() || netErr.Temporary()
	}
	return false
}

func isRetryablePgError(pgErr *pgconn.PgError) bool {
	if pgErr == nil {
		return false
	}
	if strings.HasPrefix(pgErr.Code, "08") {
		return true
	}
	switch pgErr.Code {
	case "57P01", // admin_shutdown
		"57P02", // crash_shutdown
		"57P03", // cannot_connect_now
		"53300": // too_many_connections
		return true
	default:
		return false
	}
}

func isRetryableErrno(errno syscall.Errno) bool {
	switch errno {
	case syscall.ECONNREFUSED,
		syscall.ECONNRESET,
		syscall.ECONNABORTED,
		syscall.ETIMEDOUT,
		syscall.EHOSTUNREACH,
		syscall.ENETUNREACH,
		syscall.EPIPE:
		return true
	default:
		return false
	}
}
