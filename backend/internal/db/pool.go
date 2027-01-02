package db

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jusso-dev/BlakPath/backend/internal/config"
)

// PoolRole identifies the process profile for connection sizing and Postgres
// startup runtime parameters (matching src/db/postgres-options.ts).
type PoolRole string

const (
	RoleWeb     PoolRole = "web"
	RoleWorker  PoolRole = "worker"
	RoleMigrate PoolRole = "migrate"
)

// Session timeout defaults in milliseconds, sent on the Postgres startup
// packet so RDS Proxy multiplexing is never pinned by SET statements.
const (
	SessionStatementTimeoutMs           = 60_000
	SessionLockTimeoutMs                = 10_000
	SessionIdleInTransactionTimeoutMs   = 30_000
	MigrationStatementTimeoutMs         = 600_000
	MigrationLockTimeoutMs              = 4_000
	MigrationIdleInTransactionTimeoutMs = 120_000
	DefaultPoolConnectTimeout           = 10 * time.Second
	DefaultPoolMaxConnIdleTime          = 20 * time.Second
)

// DBTX is the shared query interface satisfied by *pgxpool.Pool, *pgxpool.Conn,
// and pgx.Tx.
type DBTX interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// BuildPoolConfig constructs an RDS-Proxy-safe pgxpool.Config using
// QueryExecModeSimpleProtocol (no prepared statements) and startup runtime
// parameters.
func BuildPoolConfig(cfg *config.Config, role PoolRole) (*pgxpool.Config, error) {
	if cfg == nil {
		return nil, errors.New("config is required")
	}
	if role == "" {
		role = RoleWeb
	}
	rawURL := cfg.DatabaseURL
	if role == RoleMigrate && cfg.DatabaseMigrationURL != "" {
		rawURL = cfg.DatabaseMigrationURL
	}
	if rawURL == "" {
		return nil, errors.New("DATABASE_URL is empty")
	}

	poolCfg, err := pgxpool.ParseConfig(rawURL)
	if err != nil {
		return nil, fmt.Errorf("parse database url: %w", err)
	}

	// RDS Proxy safe: never create named prepared statements.
	poolCfg.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	poolCfg.ConnConfig.ConnectTimeout = DefaultPoolConnectTimeout
	poolCfg.MaxConnIdleTime = DefaultPoolMaxConnIdleTime

	switch role {
	case RoleWorker:
		maxConns := cfg.DatabaseWorkerPoolMax
		if maxConns <= 0 {
			maxConns = config.DefaultWorkerPoolMax
		}
		poolCfg.MaxConns = int32(maxConns)
	case RoleMigrate:
		poolCfg.MaxConns = 1
	default:
		role = RoleWeb
		maxConns := cfg.DatabasePoolMax
		if maxConns <= 0 {
			maxConns = config.DefaultWebPoolMax
		}
		poolCfg.MaxConns = int32(maxConns)
	}

	if poolCfg.ConnConfig.RuntimeParams == nil {
		poolCfg.ConnConfig.RuntimeParams = make(map[string]string)
	}
	poolCfg.ConnConfig.RuntimeParams["application_name"] = "blakpath-" + string(role)
	if role == RoleMigrate {
		poolCfg.ConnConfig.RuntimeParams["statement_timeout"] = strconv.Itoa(MigrationStatementTimeoutMs)
		poolCfg.ConnConfig.RuntimeParams["lock_timeout"] = strconv.Itoa(MigrationLockTimeoutMs)
		poolCfg.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"] = strconv.Itoa(MigrationIdleInTransactionTimeoutMs)
	} else {
		poolCfg.ConnConfig.RuntimeParams["statement_timeout"] = strconv.Itoa(SessionStatementTimeoutMs)
		poolCfg.ConnConfig.RuntimeParams["lock_timeout"] = strconv.Itoa(SessionLockTimeoutMs)
		poolCfg.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"] = strconv.Itoa(SessionIdleInTransactionTimeoutMs)
	}

	if err := configureRDSBundleTLS(rawURL, poolCfg); err != nil {
		return nil, err
	}

	return poolCfg, nil
}

// NewPool opens a pgxpool.Pool with RDS-Proxy-safe simple protocol execution
// and verifies connectivity with Ping.
func NewPool(ctx context.Context, cfg *config.Config, role PoolRole) (*pgxpool.Pool, error) {
	poolCfg, err := BuildPoolConfig(cfg, role)
	if err != nil {
		return nil, err
	}
	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		return nil, fmt.Errorf("create pgx pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping database: %w", err)
	}
	return pool, nil
}

func configureRDSBundleTLS(rawURL string, poolCfg *pgxpool.Config) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil
	}
	mode := strings.ToLower(strings.TrimSpace(u.Query().Get("sslmode")))
	if mode == "" || mode == "disable" {
		return nil
	}
	switch mode {
	case "require", "verify-ca", "verify-full":
	default:
		return fmt.Errorf("DATABASE_URL sslmode=%s is not supported; use verify-full", mode)
	}

	// If an RDS global CA bundle is present in the repo/image, pin it and
	// verify the certificate chain and hostname (matching postgres-options.ts).
	caPath := findRDSCABundle()
	if caPath == "" {
		return nil
	}
	pemBytes, err := os.ReadFile(caPath)
	if err != nil {
		return fmt.Errorf("read RDS CA bundle: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pemBytes) {
		return fmt.Errorf("invalid RDS CA bundle at %s", caPath)
	}
	tlsCfg := &tls.Config{
		MinVersion: tls.VersionTLS12,
		RootCAs:    roots,
	}
	host := u.Hostname()
	if net.ParseIP(host) == nil {
		tlsCfg.ServerName = host
	}
	poolCfg.ConnConfig.TLSConfig = tlsCfg
	return nil
}

func findRDSCABundle() string {
	candidates := []string{
		filepath.Join("certs", "rds-global-bundle.pem"),
		filepath.Join("..", "certs", "rds-global-bundle.pem"),
	}
	for _, p := range candidates {
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p
		}
	}
	return ""
}
