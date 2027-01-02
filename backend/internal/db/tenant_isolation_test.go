package db

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jusso-dev/BlakPath/backend/internal/config"
)

const defaultIsolationTestDSN = "postgres://blakpath:blakpath@127.0.0.1:5432/blakpath"

func openIsolationTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = defaultIsolationTestDSN
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	pool, err := NewPool(ctx, &config.Config{
		DatabaseURL:     dsn,
		DatabasePoolMax: 4,
	}, RoleWeb)
	if err != nil {
		t.Skipf("Postgres not reachable at %s: %v", dsn, err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func TestTenantScopeBreakGlassReadOnlyGuards(t *testing.T) {
	orgID := NewUUIDv7()

	// Missing context fails closed.
	if _, err := ScopeFromContext(context.Background(), nil); !errors.Is(err, ErrTenantContextMissing) {
		t.Fatalf("ScopeFromContext(empty) = %v, want ErrTenantContextMissing", err)
	}
	if _, err := ScopeFromContext(nil, nil); !errors.Is(err, ErrTenantContextMissing) {
		t.Fatalf("ScopeFromContext(nil) = %v, want ErrTenantContextMissing", err)
	}

	// Normal (non-break-glass) TenantContext produces a writable scope.
	normalCtx := WithTenantContext(context.Background(), &TenantContext{
		OrganisationID: orgID,
		UserID:         NewUUIDv7(),
		MembershipID:   NewUUIDv7(),
	})
	normalScope, err := ScopeFromContext(normalCtx, nil)
	if err != nil {
		t.Fatalf("ScopeFromContext(normal): %v", err)
	}
	if normalScope.IsBreakGlassReadOnly() {
		t.Fatal("normal scope should not be break-glass read-only")
	}
	if err := normalScope.AssertWritable(); err != nil {
		t.Fatalf("normalScope.AssertWritable() = %v, want nil", err)
	}

	// ScopeFor produces a writable scope for the specified org.
	directScope := ScopeFor(nil, orgID)
	if directScope.OrgID != orgID || directScope.IsBreakGlassReadOnly() {
		t.Fatalf("unexpected ScopeFor result: %+v", directScope)
	}
	if err := directScope.AssertWritable(); err != nil {
		t.Fatalf("directScope.AssertWritable() = %v, want nil", err)
	}

	// Active break-glass grant enforces strict read-only mode on all write entrypoints.
	bgCtx := WithTenantContext(context.Background(), &TenantContext{
		OrganisationID:   orgID,
		UserID:           NewUUIDv7(),
		BreakGlassID:     NewUUIDv7(),
		BreakGlassReason: "support incident #42",
	})
	bgScope, err := ScopeFromContext(bgCtx, nil)
	if err != nil {
		t.Fatalf("ScopeFromContext(break-glass): %v", err)
	}
	if !bgScope.IsBreakGlassReadOnly() {
		t.Fatal("break-glass scope must report IsBreakGlassReadOnly() == true")
	}
	if err := bgScope.AssertWritable(); !errors.Is(err, ErrBreakGlassReadOnly) {
		t.Fatalf("AssertWritable() = %v, want ErrBreakGlassReadOnly", err)
	}
	if appErr, ok := AsAppError(bgScope.AssertWritable()); !ok || appErr.HTTPStatus != 403 || appErr.Code != "BREAK_GLASS_READ_ONLY" {
		t.Fatalf("unexpected break-glass AppError: %+v", appErr)
	}
	if _, err := bgScope.Exec(bgCtx, "UPDATE applications SET status = 'archived' WHERE organisation_id = $1", orgID); !errors.Is(err, ErrBreakGlassReadOnly) {
		t.Fatalf("bgScope.Exec = %v, want ErrBreakGlassReadOnly", err)
	}
	if _, err := bgScope.Begin(bgCtx); !errors.Is(err, ErrBreakGlassReadOnly) {
		t.Fatalf("bgScope.Begin = %v, want ErrBreakGlassReadOnly", err)
	}
	if _, err := bgScope.BeginTx(bgCtx, pgx.TxOptions{AccessMode: pgx.ReadWrite}); !errors.Is(err, ErrBreakGlassReadOnly) {
		t.Fatalf("bgScope.BeginTx(ReadWrite) = %v, want ErrBreakGlassReadOnly", err)
	}
	// Zero-value TxOptions defaults to read-write in Postgres and MUST also be refused.
	if _, err := bgScope.BeginTx(bgCtx, pgx.TxOptions{}); !errors.Is(err, ErrBreakGlassReadOnly) {
		t.Fatalf("bgScope.BeginTx(zero) = %v, want ErrBreakGlassReadOnly", err)
	}
	withTxCalled := false
	if err := bgScope.WithTx(bgCtx, func(pgx.Tx) error {
		withTxCalled = true
		return nil
	}); !errors.Is(err, ErrBreakGlassReadOnly) {
		t.Fatalf("bgScope.WithTx = %v, want ErrBreakGlassReadOnly", err)
	}
	if withTxCalled {
		t.Fatal("bgScope.WithTx invoked callback under break-glass read-only scope")
	}
}

func TestTenantScopeAssertOwned(t *testing.T) {
	orgA := NewUUIDv7()
	orgB := NewUUIDv7()
	scopeA := ScopeFor(nil, orgA)

	if err := scopeA.AssertOwned(orgA); err != nil {
		t.Fatalf("AssertOwned(orgA) = %v, want nil", err)
	}
	if err := scopeA.AssertOwned(orgB); !errors.Is(err, ErrTenantIsolation) {
		t.Fatalf("AssertOwned(orgB) = %v, want ErrTenantIsolation", err)
	}
	if err := scopeA.AssertOwned(""); !errors.Is(err, ErrTenantIsolation) {
		t.Fatalf("AssertOwned(empty) = %v, want ErrTenantIsolation", err)
	}

	var nilScope *TenantScope
	if err := nilScope.AssertOwned(orgA); !errors.Is(err, ErrTenantIsolation) {
		t.Fatalf("nilScope.AssertOwned(orgA) = %v, want ErrTenantIsolation", err)
	}
	if nilScope.IsBreakGlassReadOnly() {
		t.Fatal("nilScope.IsBreakGlassReadOnly() should be false")
	}
}

func TestTenantScopeBreakGlassReadOnlyTxAllowedPostgres(t *testing.T) {
	pool := openIsolationTestPool(t)
	ctx := context.Background()

	var orgID string
	if err := pool.QueryRow(ctx, `SELECT id FROM organisations WHERE slug = 'dev-org' LIMIT 1`).Scan(&orgID); err != nil {
		t.Skipf("seeded dev-org not present: %v", err)
	}

	bgCtx := WithTenantContext(ctx, &TenantContext{
		OrganisationID:   orgID,
		UserID:           NewUUIDv7(),
		BreakGlassID:     NewUUIDv7(),
		BreakGlassReason: "read-only break-glass verification",
	})
	bgScope, err := ScopeFromContext(bgCtx, pool)
	if err != nil {
		t.Fatalf("ScopeFromContext: %v", err)
	}

	// Write entrypoints are refused before hitting Postgres.
	if _, err := bgScope.Exec(bgCtx, `UPDATE organisations SET updated_at = now() WHERE id = $1`, orgID); !errors.Is(err, ErrBreakGlassReadOnly) {
		t.Fatalf("bgScope.Exec = %v, want ErrBreakGlassReadOnly", err)
	}
	if _, err := bgScope.Begin(bgCtx); !errors.Is(err, ErrBreakGlassReadOnly) {
		t.Fatalf("bgScope.Begin = %v, want ErrBreakGlassReadOnly", err)
	}
	if _, err := bgScope.BeginTx(bgCtx, pgx.TxOptions{AccessMode: pgx.ReadWrite}); !errors.Is(err, ErrBreakGlassReadOnly) {
		t.Fatalf("bgScope.BeginTx(ReadWrite) = %v, want ErrBreakGlassReadOnly", err)
	}

	// Direct reads through QueryRow/Query succeed under break-glass.
	var slug string
	if err := bgScope.QueryRow(bgCtx, `SELECT slug FROM organisations WHERE id = $1`, bgScope.OrgID).Scan(&slug); err != nil {
		t.Fatalf("bgScope.QueryRow: %v", err)
	}
	if slug != "dev-org" {
		t.Fatalf("slug = %q, want dev-org", slug)
	}

	// Explicit ReadOnly transaction MUST succeed under break-glass, and Postgres itself
	// enforces read-only at the SQL level (SQLSTATE 25006).
	roTx, err := bgScope.BeginTx(bgCtx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("bgScope.BeginTx(ReadOnly) failed: %v", err)
	}
	defer func() { _ = roTx.Rollback(bgCtx) }()

	var appCount int
	if err := roTx.QueryRow(bgCtx, `SELECT COUNT(*) FROM applications WHERE organisation_id = $1`, bgScope.OrgID).Scan(&appCount); err != nil {
		t.Fatalf("read inside ReadOnly tx failed: %v", err)
	}
	_, writeErr := roTx.Exec(bgCtx, `UPDATE organisations SET updated_at = now() WHERE id = $1`, bgScope.OrgID)
	if writeErr == nil {
		t.Fatal("expected Postgres to refuse UPDATE inside ReadOnly transaction")
	}
	var pgErr *pgconn.PgError
	if !errors.As(writeErr, &pgErr) || pgErr.Code != "25006" {
		t.Fatalf("expected SQLSTATE 25006 (read_only_sql_transaction), got %v", writeErr)
	}
}

func TestPostgresCrossTenantIsolationSeededOrgs(t *testing.T) {
	pool := openIsolationTestPool(t)
	ctx := context.Background()

	var orgAID, orgBID string
	if err := pool.QueryRow(ctx, `SELECT id FROM organisations WHERE slug = 'dev-org' LIMIT 1`).Scan(&orgAID); err != nil {
		t.Skipf("seeded dev-org not found: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT id FROM organisations WHERE slug = 'dev-org-b' LIMIT 1`).Scan(&orgBID); err != nil {
		t.Skipf("seeded dev-org-b not found: %v", err)
	}
	if orgAID == orgBID {
		t.Fatalf("dev-org and dev-org-b resolved to identical ID %s", orgAID)
	}

	ctxA := WithTenantContext(ctx, &TenantContext{OrganisationID: orgAID, UserID: NewUUIDv7()})
	ctxB := WithTenantContext(ctx, &TenantContext{OrganisationID: orgBID, UserID: NewUUIDv7()})

	scopeA, err := ScopeFromContext(ctxA, pool)
	if err != nil {
		t.Fatalf("ScopeFromContext(dev-org): %v", err)
	}
	scopeB, err := ScopeFromContext(ctxB, pool)
	if err != nil {
		t.Fatalf("ScopeFromContext(dev-org-b): %v", err)
	}

	// Verify applications are strictly partitioned across dev-org and dev-org-b.
	fetchIDs := func(scope *TenantScope, table string) []string {
		t.Helper()
		rows, err := scope.Query(ctx, `SELECT id, organisation_id FROM `+table+` WHERE organisation_id = $1`, scope.OrgID)
		if err != nil {
			t.Fatalf("query %s for %s: %v", table, scope.OrgID, err)
		}
		defer rows.Close()
		var ids []string
		for rows.Next() {
			var id, rowOrgID string
			if err := rows.Scan(&id, &rowOrgID); err != nil {
				t.Fatalf("scan %s: %v", table, err)
			}
			if err := scope.AssertOwned(rowOrgID); err != nil {
				t.Fatalf("%s row %s failed AssertOwned: %v", table, id, err)
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("rows.Err %s: %v", table, err)
		}
		return ids
	}

	for _, table := range []string{"applications", "clients"} {
		t.Run(table+"_isolation", func(t *testing.T) {
			idsA := fetchIDs(scopeA, table)
			idsB := fetchIDs(scopeB, table)
			if len(idsA) == 0 || len(idsB) == 0 {
				t.Skipf("table %s missing seeded rows for dev-org (%d) or dev-org-b (%d)", table, len(idsA), len(idsB))
			}

			// Row sets must be completely disjoint.
			setA := make(map[string]struct{}, len(idsA))
			for _, id := range idsA {
				setA[id] = struct{}{}
			}
			for _, id := range idsB {
				if _, overlap := setA[id]; overlap {
					t.Fatalf("row %s in %s appeared in both dev-org and dev-org-b", id, table)
				}
			}

			// Cross-tenant scoped reads MUST return pgx.ErrNoRows.
			var leaked string
			err := scopeB.QueryRow(ctxB, `SELECT id FROM `+table+` WHERE id = $1 AND organisation_id = $2`, idsA[0], scopeB.OrgID).Scan(&leaked)
			if !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("dev-org-b read dev-org %s row %s: got (%q, %v), want pgx.ErrNoRows", table, idsA[0], leaked, err)
			}
			err = scopeA.QueryRow(ctxA, `SELECT id FROM `+table+` WHERE id = $1 AND organisation_id = $2`, idsB[0], scopeA.OrgID).Scan(&leaked)
			if !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("dev-org read dev-org-b %s row %s: got (%q, %v), want pgx.ErrNoRows", table, idsB[0], leaked, err)
			}

			// AssertOwned rejects the opposing org's ownership.
			if err := scopeB.AssertOwned(scopeA.OrgID); !errors.Is(err, ErrTenantIsolation) {
				t.Fatalf("scopeB.AssertOwned(orgA) = %v, want ErrTenantIsolation", err)
			}

			// Cross-tenant scoped UPDATE inside a rolled-back tx MUST affect 0 rows.
			tx, err := scopeB.Begin(ctxB)
			if err != nil {
				t.Fatalf("scopeB.Begin: %v", err)
			}
			defer func() { _ = tx.Rollback(ctxB) }()

			tag, err := tx.Exec(ctxB, `UPDATE `+table+` SET updated_at = now() WHERE id = $1 AND organisation_id = $2`, idsA[0], scopeB.OrgID)
			if err != nil {
				t.Fatalf("cross-tenant UPDATE %s: %v", table, err)
			}
			if tag.RowsAffected() != 0 {
				t.Fatalf("cross-tenant UPDATE %s affected %d rows, want 0", table, tag.RowsAffected())
			}
		})
	}
}

func TestTenantScopeTransactionLocalOrgID(t *testing.T) {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = defaultIsolationTestDSN
	}
	dialCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	// Use a single-connection pool so post-commit/post-rollback checks reuse the
	// exact same Postgres backend session, proving set_config(..., true) is
	// strictly transaction-local (RDS-Proxy-safe) and never leaks across txs.
	pool, err := NewPool(dialCtx, &config.Config{
		DatabaseURL:     dsn,
		DatabasePoolMax: 1,
	}, RoleWeb)
	if err != nil {
		t.Skipf("Postgres not reachable at %s: %v", dsn, err)
	}
	t.Cleanup(pool.Close)

	ctx := context.Background()
	orgA := NewUUIDv7()
	orgB := NewUUIDv7()
	scopeA := ScopeFor(pool, orgA)
	scopeB := ScopeFor(pool, orgB)

	assertPoolOrgIDEmpty := func(t *testing.T, phase string) {
		t.Helper()
		var got string
		if err := pool.QueryRow(ctx, `SELECT COALESCE(current_setting('app.org_id', true), '')`).Scan(&got); err != nil {
			t.Fatalf("%s: read current_setting outside tx: %v", phase, err)
		}
		if got != "" {
			t.Fatalf("%s: app.org_id leaked outside tx = %q, want empty", phase, got)
		}
	}

	t.Run("Begin_Commit_resets_GUC", func(t *testing.T) {
		tx, err := scopeA.Begin(ctx)
		if err != nil {
			t.Fatalf("scopeA.Begin: %v", err)
		}
		var got string
		if err := tx.QueryRow(ctx, `SELECT current_setting('app.org_id', true)`).Scan(&got); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("query current_setting inside Begin: %v", err)
		}
		if got != orgA {
			_ = tx.Rollback(ctx)
			t.Fatalf("inside Begin: app.org_id = %q, want %q", got, orgA)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("tx.Commit: %v", err)
		}
		assertPoolOrgIDEmpty(t, "after Begin Commit")
	})

	t.Run("Begin_Rollback_resets_GUC", func(t *testing.T) {
		tx, err := scopeB.Begin(ctx)
		if err != nil {
			t.Fatalf("scopeB.Begin: %v", err)
		}
		var got string
		if err := tx.QueryRow(ctx, `SELECT current_setting('app.org_id', true)`).Scan(&got); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("query current_setting inside Begin: %v", err)
		}
		if got != orgB {
			_ = tx.Rollback(ctx)
			t.Fatalf("inside Begin: app.org_id = %q, want %q", got, orgB)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatalf("tx.Rollback: %v", err)
		}
		assertPoolOrgIDEmpty(t, "after Begin Rollback")
	})

	t.Run("BeginTx_ReadOnly_sets_and_resets_GUC", func(t *testing.T) {
		// Verify under break-glass read-only scope as well.
		bgCtx := WithTenantContext(ctx, &TenantContext{
			OrganisationID:   orgA,
			UserID:           NewUUIDv7(),
			BreakGlassID:     NewUUIDv7(),
			BreakGlassReason: "verify read-only app.org_id",
		})
		bgScope, err := ScopeFromContext(bgCtx, pool)
		if err != nil {
			t.Fatalf("ScopeFromContext: %v", err)
		}
		tx, err := bgScope.BeginTx(bgCtx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatalf("bgScope.BeginTx(ReadOnly): %v", err)
		}
		var got string
		if err := tx.QueryRow(bgCtx, `SELECT current_setting('app.org_id', true)`).Scan(&got); err != nil {
			_ = tx.Rollback(bgCtx)
			t.Fatalf("query current_setting inside BeginTx(ReadOnly): %v", err)
		}
		if got != orgA {
			_ = tx.Rollback(bgCtx)
			t.Fatalf("inside BeginTx(ReadOnly): app.org_id = %q, want %q", got, orgA)
		}
		if err := tx.Commit(bgCtx); err != nil {
			t.Fatalf("ReadOnly tx.Commit: %v", err)
		}
		assertPoolOrgIDEmpty(t, "after BeginTx(ReadOnly) Commit")
	})

	t.Run("WithTx_Commit_and_Rollback_reset_GUC", func(t *testing.T) {
		if err := scopeA.WithTx(ctx, func(tx pgx.Tx) error {
			var got string
			if err := tx.QueryRow(ctx, `SELECT current_setting('app.org_id', true)`).Scan(&got); err != nil {
				return err
			}
			if got != orgA {
				t.Fatalf("inside WithTx (commit): app.org_id = %q, want %q", got, orgA)
			}
			return nil
		}); err != nil {
			t.Fatalf("scopeA.WithTx commit: %v", err)
		}
		assertPoolOrgIDEmpty(t, "after WithTx Commit")

		sentinel := errors.New("intentional rollback")
		err := scopeB.WithTx(ctx, func(tx pgx.Tx) error {
			var got string
			if err := tx.QueryRow(ctx, `SELECT current_setting('app.org_id', true)`).Scan(&got); err != nil {
				return err
			}
			if got != orgB {
				t.Fatalf("inside WithTx (rollback): app.org_id = %q, want %q", got, orgB)
			}
			return sentinel
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("scopeB.WithTx rollback = %v, want %v", err, sentinel)
		}
		assertPoolOrgIDEmpty(t, "after WithTx Rollback")
	})
}
