package proxy

import (
	"strings"

	"github.com/jackc/pgx/v5"
)

// buildUpstreamConfig copies the parsed upstream configuration and overrides
// the identity used for this proxy session. Client runtime parameters are
// merged on top of parameters parsed from UPSTREAM, but the client can never
// override the authenticated user or target database, and pgx-internal _pq_
// parameters are dropped.
func buildUpstreamConfig(base *pgx.ConnConfig, user, password, database string, clientParams map[string]string) *pgx.ConnConfig {
	cfg := base.Copy()
	cfg.User = user
	cfg.Password = password
	cfg.Database = database
	// The proxy only understands protocol 3.0 startup. Keep the upstream
	// handshake pinned to the same version even if pgx changes its default.
	cfg.MaxProtocolVersion = "3.0"

	params := make(map[string]string, len(cfg.RuntimeParams)+len(clientParams))
	for key, value := range cfg.RuntimeParams {
		if strings.HasPrefix(key, "_pq_") || key == "user" || key == "database" {
			continue
		}
		params[key] = value
	}
	for key, value := range clientParams {
		if strings.HasPrefix(key, "_pq_") || key == "user" || key == "database" {
			continue
		}
		params[key] = value
	}
	cfg.RuntimeParams = params
	return cfg
}
