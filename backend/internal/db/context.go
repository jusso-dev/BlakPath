package db

import (
	"context"
	"sync"
	"time"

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

const txCleanupTimeout = 5 * time.Second

func rollbackTx(ctx context.Context, tx pgx.Tx) {
	if tx == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), txCleanupTimeout)
	defer cancel()
	_ = tx.Rollback(cleanupCtx)
}

func (s *TenantScope) queryTxOptions() pgx.TxOptions {
	if s.IsBreakGlassReadOnly() {
		return pgx.TxOptions{AccessMode: pgx.ReadOnly}
	}
	return pgx.TxOptions{}
}

type errRow struct {
	err error
}

func (r errRow) Scan(...any) error {
	return r.err
}

type txRow struct {
	ctx      context.Context
	tx       pgx.Tx
	row      pgx.Row
	readOnly bool
	done     bool
}

func (r *txRow) Scan(dest ...any) error {
	if r.done {
		return pgx.ErrTxClosed
	}
	r.done = true
	committed := false
	defer func() {
		if !committed {
			rollbackTx(r.ctx, r.tx)
		}
	}()
	if err := r.row.Scan(dest...); err != nil {
		return err
	}
	if r.readOnly {
		return nil
	}
	commitCtx := r.ctx
	if commitCtx == nil {
		commitCtx = context.Background()
	}
	if err := r.tx.Commit(commitCtx); err != nil {
		return err
	}
	committed = true
	return nil
}

type txRows struct {
	pgx.Rows
	ctx       context.Context
	tx        pgx.Tx
	readOnly  bool
	closeOnce sync.Once
	commitErr error
}

func (r *txRows) finish(commit bool) {
	r.closeOnce.Do(func() {
		r.Rows.Close()
		if commit && !r.readOnly && r.Rows.Err() == nil {
			commitCtx := r.ctx
			if commitCtx == nil {
				commitCtx = context.Background()
			}
			if err := r.tx.Commit(commitCtx); err != nil {
				r.commitErr = err
				rollbackTx(r.ctx, r.tx)
			}
			return
		}
		rollbackTx(r.ctx, r.tx)
	})
}

func (r *txRows) Close() {
	r.finish(false)
}

func (r *txRows) Next() bool {
	if r.Rows.Next() {
		return true
	}
	r.finish(r.Rows.Err() == nil)
	return false
}

func (r *txRows) Scan(dest ...any) error {
	if err := r.Rows.Scan(dest...); err != nil {
		r.finish(false)
		return err
	}
	return nil
}

func (r *txRows) Values() ([]any, error) {
	vals, err := r.Rows.Values()
	if err != nil {
		r.finish(false)
		return nil, err
	}
	return vals, nil
}

func (r *txRows) Err() error {
	if err := r.Rows.Err(); err != nil {
		return err
	}
	return r.commitErr
}

// Exec executes a mutating statement unless the scope is break-glass read-only.
// When OrgID is set, Exec runs inside a transaction with transaction-local
// `app.org_id` bound so Postgres RLS is enforced cleanly even behind RDS Proxy.
func (s *TenantScope) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if err := s.AssertWritable(); err != nil {
		return pgconn.CommandTag{}, err
	}
	if s.OrgID == "" {
		return s.Pool.Exec(ctx, sql, args...)
	}
	tx, err := s.Begin(ctx)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	committed := false
	defer func() {
		if !committed {
			rollbackTx(ctx, tx)
		}
	}()
	tag, err := tx.Exec(ctx, sql, args...)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return pgconn.CommandTag{}, err
	}
	committed = true
	return tag, nil
}

// Query executes a query against the underlying pool. When OrgID is set, it
// binds transaction-local `app.org_id` inside a transaction that is released
// automatically once the returned pgx.Rows is exhausted or closed. Break-glass
// scopes always execute in a PostgreSQL READ ONLY transaction.
func (s *TenantScope) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if s.OrgID == "" {
		return s.Pool.Query(ctx, sql, args...)
	}
	txOpts := s.queryTxOptions()
	tx, err := s.BeginTx(ctx, txOpts)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		rollbackTx(ctx, tx)
		return nil, err
	}
	return &txRows{
		Rows:     rows,
		ctx:      ctx,
		tx:       tx,
		readOnly: txOpts.AccessMode == pgx.ReadOnly,
	}, nil
}

// QueryRow executes a single-row query against the underlying pool. When OrgID
// is set, it binds transaction-local `app.org_id` inside a transaction that is
// committed (or rolled back for break-glass read-only / error paths) when Scan
// completes.
func (s *TenantScope) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if s.OrgID == "" {
		return s.Pool.QueryRow(ctx, sql, args...)
	}
	txOpts := s.queryTxOptions()
	tx, err := s.BeginTx(ctx, txOpts)
	if err != nil {
		return errRow{err: err}
	}
	return &txRow{
		ctx:      ctx,
		tx:       tx,
		row:      tx.QueryRow(ctx, sql, args...),
		readOnly: txOpts.AccessMode == pgx.ReadOnly,
	}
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
