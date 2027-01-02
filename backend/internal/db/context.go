package db

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// TenantContext carries the authenticated, DB-verified tenancy boundary for a
// unit of work. It must only be constructed after confirming an active
// membership in Postgres — never from browser-supplied headers or params alone.
type TenantContext struct {
	OrganisationID   string
	UserID           string
	MembershipID     string
	Permissions      map[string]bool
	Roles            []string
	SessionID        string
	CorrelationID    string
	RequestID        string
	IPAddress        string
	UserAgent        string
	BreakGlassID     string
	BreakGlassReason string
}

// HasPermission reports whether the verified context includes perm.
func (tc *TenantContext) HasPermission(perm string) bool {
	if tc == nil || tc.Permissions == nil {
		return false
	}
	return tc.Permissions[perm]
}

// ActingRole returns the primary role slug for audit attribution, or empty
// string if the membership holds no roles.
func (tc *TenantContext) ActingRole() string {
	if tc == nil || len(tc.Roles) == 0 {
		return ""
	}
	return tc.Roles[0]
}

type tenantContextKey struct{}

// WithTenantContext attaches tc to ctx.
func WithTenantContext(ctx context.Context, tc *TenantContext) context.Context {
	return context.WithValue(ctx, tenantContextKey{}, tc)
}

// GetTenantContext extracts the active TenantContext, if present.
func GetTenantContext(ctx context.Context) (*TenantContext, bool) {
	if ctx == nil {
		return nil, false
	}
	tc, ok := ctx.Value(tenantContextKey{}).(*TenantContext)
	if !ok || tc == nil {
		return nil, false
	}
	return tc, true
}

// RequireTenantContext extracts the active TenantContext or returns
// ErrTenantContextMissing.
func RequireTenantContext(ctx context.Context) (*TenantContext, error) {
	tc, ok := GetTenantContext(ctx)
	if !ok {
		return nil, ErrTenantContextMissing
	}
	return tc, nil
}

// TenantScope wraps a database pool bound to a single verified organisation ID
// and enforces break-glass read-only guards on mutations.
type TenantScope struct {
	Pool       *pgxpool.Pool
	OrgID      string
	breakGlass bool
}

// ScopeFor constructs a writable TenantScope for a trusted organisation ID.
func ScopeFor(pool *pgxpool.Pool, orgID string) *TenantScope {
	return &TenantScope{
		Pool:  pool,
		OrgID: orgID,
	}
}

// ScopeFromContext derives a TenantScope from the ambient TenantContext.
// When a break-glass grant is active, the returned scope is strictly read-only.
func ScopeFromContext(ctx context.Context, pool *pgxpool.Pool) (*TenantScope, error) {
	tc, err := RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	return &TenantScope{
		Pool:       pool,
		OrgID:      tc.OrganisationID,
		breakGlass: tc.BreakGlassID != "",
	}, nil
}

// AssertOwned verifies that a fetched row's organisation_id matches this scope.
func (s *TenantScope) AssertOwned(orgID string) error {
	if s == nil || orgID != s.OrgID {
		return ErrTenantIsolation
	}
	return nil
}

// IsBreakGlassReadOnly reports whether this scope is constrained to read-only
// access under an active break-glass grant.
func (s *TenantScope) IsBreakGlassReadOnly() bool {
	return s != nil && s.breakGlass
}

// AssertWritable fails closed with ErrBreakGlassReadOnly when operating under
// a break-glass grant.
func (s *TenantScope) AssertWritable() error {
	if s.IsBreakGlassReadOnly() {
		return ErrBreakGlassReadOnly
	}
	return nil
}

// Exec executes a mutating statement unless the scope is break-glass read-only.
func (s *TenantScope) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if err := s.AssertWritable(); err != nil {
		return pgconn.CommandTag{}, err
	}
	return s.Pool.Exec(ctx, sql, args...)
}

// Query executes a read query against the underlying pool.
func (s *TenantScope) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return s.Pool.Query(ctx, sql, args...)
}

// QueryRow executes a single-row read query against the underlying pool.
func (s *TenantScope) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return s.Pool.QueryRow(ctx, sql, args...)
}

func (s *TenantScope) setTxOrgID(ctx context.Context, tx pgx.Tx) error {
	if s.OrgID == "" {
		return nil
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('app.org_id', $1, true)`, s.OrgID); err != nil {
		_ = tx.Rollback(ctx)
		return err
	}
	return nil
}

// Begin starts a read-write transaction scoped to this tenant (setting the
// transaction-local `app.org_id` GUC for RDS-Proxy-safe RLS enforcement)
// unless the scope is break-glass read-only, in which case
// ErrBreakGlassReadOnly is returned.
func (s *TenantScope) Begin(ctx context.Context) (pgx.Tx, error) {
	if err := s.AssertWritable(); err != nil {
		return nil, err
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.setTxOrgID(ctx, tx); err != nil {
		return nil, err
	}
	return tx, nil
}

// BeginTx starts a transaction with explicit options, setting the
// transaction-local `app.org_id` GUC for RDS-Proxy-safe RLS enforcement.
// Read-write transactions are refused with ErrBreakGlassReadOnly under a
// break-glass grant.
func (s *TenantScope) BeginTx(ctx context.Context, txOptions pgx.TxOptions) (pgx.Tx, error) {
	if txOptions.AccessMode != pgx.ReadOnly {
		if err := s.AssertWritable(); err != nil {
			return nil, err
		}
	}
	tx, err := s.Pool.BeginTx(ctx, txOptions)
	if err != nil {
		return nil, err
	}
	if err := s.setTxOrgID(ctx, tx); err != nil {
		return nil, err
	}
	return tx, nil
}

// WithTx executes fn inside a tenant-scoped read-write transaction with the
// transaction-local `app.org_id` GUC set. It commits when fn returns nil and
// rolls back on error or panic.
func (s *TenantScope) WithTx(ctx context.Context, fn func(pgx.Tx) error) error {
	tx, err := s.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// NewUUIDv7 generates a time-ordered UUIDv7 string matching the Postgres schema.
func NewUUIDv7() string {
	id, err := uuid.NewV7()
	if err != nil {
		return uuid.NewString()
	}
	return id.String()
}

// IsUUID reports whether s is a canonical hyphenated 36-character UUID.
func IsUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	if s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
		return false
	}
	_, err := uuid.Parse(s)
	return err == nil
}
