package db

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/jusso-dev/BlakPath/backend/internal/config"
)

func TestBuildPoolConfig(t *testing.T) {
	cfg := &config.Config{
		DatabaseURL:           "postgres://blakpath:blakpath@localhost:5432/blakpath_test",
		DatabasePoolMax:       10,
		DatabaseWorkerPoolMax: 33,
	}

	webCfg, err := BuildPoolConfig(cfg, RoleWeb)
	if err != nil {
		t.Fatalf("web BuildPoolConfig: %v", err)
	}
	if webCfg.ConnConfig.DefaultQueryExecMode != pgx.QueryExecModeSimpleProtocol {
		t.Errorf("expected QueryExecModeSimpleProtocol, got %v", webCfg.ConnConfig.DefaultQueryExecMode)
	}
	if webCfg.MaxConns != 10 {
		t.Errorf("web MaxConns = %d, want 10", webCfg.MaxConns)
	}
	if webCfg.ConnConfig.RuntimeParams["application_name"] != "blakpath-web" {
		t.Errorf("application_name = %q", webCfg.ConnConfig.RuntimeParams["application_name"])
	}
	if webCfg.ConnConfig.RuntimeParams["statement_timeout"] != "60000" {
		t.Errorf("statement_timeout = %q", webCfg.ConnConfig.RuntimeParams["statement_timeout"])
	}
	if webCfg.ConnConfig.RuntimeParams["lock_timeout"] != "10000" {
		t.Errorf("lock_timeout = %q", webCfg.ConnConfig.RuntimeParams["lock_timeout"])
	}
	if webCfg.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"] != "30000" {
		t.Errorf("idle_in_transaction_session_timeout = %q", webCfg.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"])
	}

	workerCfg, err := BuildPoolConfig(cfg, RoleWorker)
	if err != nil {
		t.Fatalf("worker BuildPoolConfig: %v", err)
	}
	if workerCfg.MaxConns != 33 || workerCfg.ConnConfig.RuntimeParams["application_name"] != "blakpath-worker" {
		t.Errorf("unexpected worker config: max=%d app=%q", workerCfg.MaxConns, workerCfg.ConnConfig.RuntimeParams["application_name"])
	}

	migCfg, err := BuildPoolConfig(cfg, RoleMigrate)
	if err != nil {
		t.Fatalf("migrate BuildPoolConfig: %v", err)
	}
	if migCfg.MaxConns != 1 || migCfg.ConnConfig.RuntimeParams["lock_timeout"] != "4000" {
		t.Errorf("unexpected migrate config: max=%d lock=%q", migCfg.MaxConns, migCfg.ConnConfig.RuntimeParams["lock_timeout"])
	}
}

func TestTenantContextAndScopeGuards(t *testing.T) {
	ctx := context.Background()
	if _, ok := GetTenantContext(ctx); ok {
		t.Fatal("expected empty context")
	}
	if _, err := RequireTenantContext(ctx); !errors.Is(err, ErrTenantContextMissing) {
		t.Fatalf("expected ErrTenantContextMissing, got %v", err)
	}

	orgA := NewUUIDv7()
	orgB := NewUUIDv7()
	tc := &TenantContext{
		OrganisationID: orgA,
		UserID:         NewUUIDv7(),
		MembershipID:   NewUUIDv7(),
		Permissions:    map[string]bool{"audit:view": true},
		Roles:          []string{"org-admin"},
		SessionID:      NewUUIDv7(),
		CorrelationID:  NewUUIDv7(),
		RequestID:      NewUUIDv7(),
		BreakGlassID:   NewUUIDv7(),
	}
	ctx = WithTenantContext(ctx, tc)

	got, ok := GetTenantContext(ctx)
	if !ok || got.OrganisationID != orgA || !got.HasPermission("audit:view") || got.HasPermission("case:delete") {
		t.Fatalf("unexpected TenantContext: %+v", got)
	}
	if got.ActingRole() != "org-admin" {
		t.Fatalf("ActingRole = %q", got.ActingRole())
	}

	scope, err := ScopeFromContext(ctx, nil)
	if err != nil {
		t.Fatalf("ScopeFromContext: %v", err)
	}
	if !scope.IsBreakGlassReadOnly() {
		t.Fatal("expected break-glass scope to be read-only")
	}
	if err := scope.AssertOwned(orgA); err != nil {
		t.Fatalf("AssertOwned(orgA): %v", err)
	}
	if err := scope.AssertOwned(orgB); !errors.Is(err, ErrTenantIsolation) {
		t.Fatalf("AssertOwned(orgB) = %v, want ErrTenantIsolation", err)
	}
	if _, err := scope.Exec(ctx, "DELETE FROM applications"); !errors.Is(err, ErrBreakGlassReadOnly) {
		t.Fatalf("Exec under break-glass = %v, want ErrBreakGlassReadOnly", err)
	}
	if _, err := scope.Begin(ctx); !errors.Is(err, ErrBreakGlassReadOnly) {
		t.Fatalf("Begin under break-glass = %v, want ErrBreakGlassReadOnly", err)
	}
	if _, err := scope.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadWrite}); !errors.Is(err, ErrBreakGlassReadOnly) {
		t.Fatalf("BeginTx ReadWrite under break-glass = %v, want ErrBreakGlassReadOnly", err)
	}
}

func TestUUIDHelpersAndErrors(t *testing.T) {
	id1 := NewUUIDv7()
	id2 := NewUUIDv7()
	if !IsUUID(id1) || !IsUUID(id2) {
		t.Fatalf("generated UUIDv7s invalid: %q %q", id1, id2)
	}
	if id1 == id2 {
		t.Fatalf("UUIDv7 collision: %q", id1)
	}
	if IsUUID("not-a-uuid") || IsUUID("550e8400e29b41d4a716446655440000") {
		t.Fatal("IsUUID accepted invalid format")
	}

	conflicts := []ResourceConflict{{ID: id1, Title: "Panel Meeting", StartAt: time.Now().UTC()}}
	err := ErrResourceConflict(conflicts)
	appErr, ok := AsAppError(err)
	if !ok || appErr.HTTPStatus != 409 || appErr.Code != "RESOURCE_CONFLICT" || len(appErr.Conflicts) != 1 {
		t.Fatalf("unexpected AppError: %+v", appErr)
	}
	if ErrTenantKeyLocked().HTTPStatus != 423 || ErrTenantKeyUnavailable().HTTPStatus != 503 {
		t.Fatal("unexpected tenant key statuses")
	}
	if ErrRateLimited(0).RetryAfter != 1 {
		t.Fatal("RetryAfter should clamp to 1")
	}
}

func TestNewPoolIntegration(t *testing.T) {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://blakpath:blakpath@localhost:5432/blakpath_test"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	cfg := &config.Config{
		DatabaseURL:     dsn,
		DatabasePoolMax: 5,
	}
	pool, err := NewPool(ctx, cfg, RoleWeb)
	if err != nil {
		t.Skipf("Postgres not available at %s: %v", dsn, err)
	}
	defer pool.Close()

	var appName, stmtTimeout, lockTimeout, idleTimeout string
	if err := pool.QueryRow(ctx, "SHOW application_name").Scan(&appName); err != nil {
		t.Fatalf("SHOW application_name: %v", err)
	}
	if err := pool.QueryRow(ctx, "SHOW statement_timeout").Scan(&stmtTimeout); err != nil {
		t.Fatalf("SHOW statement_timeout: %v", err)
	}
	if err := pool.QueryRow(ctx, "SHOW lock_timeout").Scan(&lockTimeout); err != nil {
		t.Fatalf("SHOW lock_timeout: %v", err)
	}
	if err := pool.QueryRow(ctx, "SHOW idle_in_transaction_session_timeout").Scan(&idleTimeout); err != nil {
		t.Fatalf("SHOW idle_in_transaction_session_timeout: %v", err)
	}
	if appName != "blakpath-web" {
		t.Errorf("application_name = %q, want blakpath-web", appName)
	}
	if stmtTimeout != "1min" && stmtTimeout != "60000ms" && stmtTimeout != "60s" {
		t.Errorf("unexpected statement_timeout = %q", stmtTimeout)
	}
	if lockTimeout != "10s" && lockTimeout != "10000ms" {
		t.Errorf("unexpected lock_timeout = %q", lockTimeout)
	}
	if idleTimeout != "30s" && idleTimeout != "30000ms" {
		t.Errorf("unexpected idle_in_transaction_session_timeout = %q", idleTimeout)
	}
}
