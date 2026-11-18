package initialize

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
)

type expectations struct {
	versions   []*regexp.Regexp
	extensions []extensionExpectation
}

type extensionExpectation struct {
	name        string
	versionExpr *regexp.Regexp
}

// prefixPattern converts "16" to ^16\..* and "17.1" to ^17\.1\..*.
func prefixPattern(prefix string) (*regexp.Regexp, error) {
	prefix = strings.TrimSpace(prefix)
	if prefix == "" {
		return nil, fmt.Errorf("empty version prefix")
	}
	if strings.ContainsRune(prefix, 0) {
		return nil, fmt.Errorf("version prefix must not contain NUL")
	}
	return regexp.Compile(`^` + regexp.QuoteMeta(prefix) + `\..*`)
}

func buildExpectations(cfg Config) (expectations, error) {
	var result expectations
	for _, version := range cfg.ExpectedVersions {
		expression, err := prefixPattern(version)
		if err != nil {
			return expectations{}, fmt.Errorf("invalid expected version %q: %w", version, err)
		}
		result.versions = append(result.versions, expression)
	}
	for _, item := range cfg.ExpectedExtensions {
		name, version, hasVersion := strings.Cut(strings.TrimSpace(item), "@")
		name = strings.TrimSpace(name)
		version = strings.TrimSpace(version)
		if name == "" {
			return expectations{}, fmt.Errorf("invalid expected extension %q: empty name", item)
		}
		if strings.ContainsRune(name, 0) {
			return expectations{}, fmt.Errorf("invalid expected extension %q: name contains NUL", item)
		}
		expectation := extensionExpectation{name: name}
		if hasVersion {
			expression, err := prefixPattern(version)
			if err != nil {
				return expectations{}, fmt.Errorf("invalid expected extension %q: %w", item, err)
			}
			expectation.versionExpr = expression
		}
		result.extensions = append(result.extensions, expectation)
	}
	return result, nil
}

func verifyVersion(ctx context.Context, admin *pgx.Conn, versions []*regexp.Regexp) error {
	if len(versions) == 0 {
		return nil
	}
	var version string
	if err := admin.QueryRow(ctx, "SHOW server_version").Scan(&version); err != nil {
		return fmt.Errorf("read server version: %w", err)
	}
	for _, expression := range versions {
		if expression.MatchString(version) {
			return nil
		}
	}
	prefixes := make([]string, 0, len(versions))
	for _, expression := range versions {
		prefixes = append(prefixes, expression.String())
	}
	return fmt.Errorf("server version %q does not match any expected version (%s)", version, strings.Join(prefixes, ", "))
}

func verifyExtensions(ctx context.Context, admin *pgx.Conn, expected []extensionExpectation) error {
	if len(expected) == 0 {
		return nil
	}
	rows, err := admin.Query(ctx, "SELECT extname, extversion FROM pg_extension")
	if err != nil {
		return fmt.Errorf("read installed extensions: %w", err)
	}
	defer rows.Close()

	installed := make(map[string]string)
	for rows.Next() {
		var name, version string
		if err := rows.Scan(&name, &version); err != nil {
			return fmt.Errorf("read installed extensions: %w", err)
		}
		installed[name] = version
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read installed extensions: %w", err)
	}

	for _, expectation := range expected {
		version, ok := installed[expectation.name]
		if !ok {
			return fmt.Errorf("expected extension %q is not installed", expectation.name)
		}
		if expectation.versionExpr != nil && !expectation.versionExpr.MatchString(version) {
			return fmt.Errorf("extension %q version %q does not match %s", expectation.name, version, expectation.versionExpr.String())
		}
	}
	return nil
}
