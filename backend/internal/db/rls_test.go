package db

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/jusso-dev/BlakPath/backend/internal/config"
)

func TestRLSEnabledAndForcedOnAllTenantTables(t *testing.T) {
	pool := openIsolationTestPool(t)
	ctx := context.Background()

	// 1. Verify blakpath_current_org_id() helper returns NULL when unset/empty
	//    and returns the UUID when set via set_config('app.org_id', ..., true).
	var unsetVal *string
	if err := pool.QueryRow(ctx, `SELECT public.blakpath_current_org_id()::text`).Scan(&unsetVal); err != nil {
		t.Fatalf("blakpath_current_org_id() when unset failed: %v", err)
	}
	if unsetVal != nil {
		t.Fatalf("blakpath_current_org_id() when unset = %q, want NULL", *unsetVal)
	}

	probeOrgID := NewUUIDv7()
	func() {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin tx: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()

		if _, err := tx.Exec(ctx, `SELECT set_config('app.org_id', $1, true)`, probeOrgID); err != nil {
			t.Fatalf("set_config app.org_id: %v", err)
		}
		var got string
		if err := tx.QueryRow(ctx, `SELECT public.blakpath_current_org_id()::text`).Scan(&got); err != nil {
			t.Fatalf("blakpath_current_org_id() when set failed: %v", err)
		}
		if got != probeOrgID {
			t.Fatalf("blakpath_current_org_id() = %q, want %q", got, probeOrgID)
		}

		if _, err := tx.Exec(ctx, `SELECT set_config('app.org_id', '', true)`); err != nil {
			t.Fatalf("set_config app.org_id empty: %v", err)
		}
		var emptyVal *string
		if err := tx.QueryRow(ctx, `SELECT public.blakpath_current_org_id()::text`).Scan(&emptyVal); err != nil {
			t.Fatalf("blakpath_current_org_id() when empty failed: %v", err)
		}
		if emptyVal != nil {
			t.Fatalf("blakpath_current_org_id() when empty = %q, want NULL", *emptyVal)
		}
	}()

	// 2. Assert EVERY base table in public with an organisation_id column has
	//    relrowsecurity = true, relforcerowsecurity = true, and a tenant_isolation policy.
	rows, err := pool.Query(ctx, `
		SELECT
			c.table_name,
			c.is_nullable,
			cls.relrowsecurity,
			cls.relforcerowsecurity,
			COALESCE(pol.policyname, ''),
			COALESCE(pol.qual, ''),
			COALESCE(pol.with_check, '')
		FROM information_schema.columns c
		INNER JOIN information_schema.tables t
			ON t.table_schema = c.table_schema
		   AND t.table_name = c.table_name
		INNER JOIN pg_namespace ns
			ON ns.nspname = c.table_schema
		INNER JOIN pg_class cls
			ON cls.relnamespace = ns.oid
		   AND cls.relname = c.table_name
		LEFT JOIN pg_policies pol
			ON pol.schemaname = c.table_schema
		   AND pol.tablename = c.table_name
		   AND pol.policyname = 'tenant_isolation'
		WHERE c.table_schema = 'public'
		  AND c.column_name = 'organisation_id'
		  AND t.table_type = 'BASE TABLE'
		ORDER BY c.table_name
	`)
	if err != nil {
		t.Fatalf("query tenant tables RLS metadata: %v", err)
	}
	defer rows.Close()

	var count int
	for rows.Next() {
		var (
			tableName  string
			isNullable string
			rlsEnabled bool
			rlsForced  bool
			policyName string
			qual       string
			withCheck  string
		)
		if err := rows.Scan(&tableName, &isNullable, &rlsEnabled, &rlsForced, &policyName, &qual, &withCheck); err != nil {
			t.Fatalf("scan RLS metadata row: %v", err)
		}
		count++

		if !rlsEnabled {
			t.Errorf("table %s: relrowsecurity = false, want true", tableName)
		}
		if !rlsForced {
			t.Errorf("table %s: relforcerowsecurity = false, want true", tableName)
		}
		if policyName != "tenant_isolation" {
			t.Errorf("table %s: missing tenant_isolation policy in pg_policies", tableName)
			continue
		}
		if !strings.Contains(qual, "blakpath_current_org_id()") {
			t.Errorf("table %s: tenant_isolation USING %q does not reference blakpath_current_org_id()", tableName, qual)
		}
		if !strings.Contains(withCheck, "blakpath_current_org_id()") {
			t.Errorf("table %s: tenant_isolation WITH CHECK %q does not reference blakpath_current_org_id()", tableName, withCheck)
		}
		if isNullable == "YES" {
			if !strings.Contains(strings.ToUpper(qual), "ORGANISATION_ID IS NULL") {
				t.Errorf("nullable-org table %s: tenant_isolation USING %q must permit organisation_id IS NULL", tableName, qual)
			}
		} else {
			if strings.Contains(strings.ToUpper(qual), "IS NULL") {
				t.Errorf("strict tenant table %s: tenant_isolation USING %q must not permit NULL organisation_id", tableName, qual)
			}
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate RLS metadata rows: %v", err)
	}
	if count == 0 {
		t.Fatal("expected tenant tables with organisation_id column, found 0")
	}
}

func TestRLSEnforcementNonSuperuserRole(t *testing.T) {
	pool := openIsolationTestPool(t)
	ctx := context.Background()

	suffix := strings.ReplaceAll(NewUUIDv7()[:8], "-", "")
	rlsRole := "rls_test_role_" + suffix

	orgA := NewUUIDv7()
	orgB := NewUUIDv7()
	userA := NewUUIDv7()
	userB := NewUUIDv7()

	type orgFixtures struct {
		orgID      string
		userID     string
		appID      string
		clientID   string
		meetingID  string
		consentID  string
		importID   string
		outlookID  string
		decisionID string
		certID     string
		flagID     string
	}

	fixA := orgFixtures{
		orgID:      orgA,
		userID:     userA,
		appID:      NewUUIDv7(),
		clientID:   NewUUIDv7(),
		meetingID:  NewUUIDv7(),
		consentID:  NewUUIDv7(),
		importID:   NewUUIDv7(),
		outlookID:  NewUUIDv7(),
		decisionID: NewUUIDv7(),
		certID:     NewUUIDv7(),
		flagID:     NewUUIDv7(),
	}
	fixB := orgFixtures{
		orgID:      orgB,
		userID:     userB,
		appID:      NewUUIDv7(),
		clientID:   NewUUIDv7(),
		meetingID:  NewUUIDv7(),
		consentID:  NewUUIDv7(),
		importID:   NewUUIDv7(),
		outlookID:  NewUUIDv7(),
		decisionID: NewUUIDv7(),
		certID:     NewUUIDv7(),
		flagID:     NewUUIDv7(),
	}
	platformFlagKey := "rls.platform.flag." + suffix
	platformFlagID := NewUUIDv7()

	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = pool.Exec(cleanupCtx, `DELETE FROM feature_flags WHERE id = $1`, platformFlagID)
		_, _ = pool.Exec(cleanupCtx, `DELETE FROM organisations WHERE id = ANY($1)`, []string{orgA, orgB})
		_, _ = pool.Exec(cleanupCtx, `DELETE FROM users WHERE id = ANY($1)`, []string{userA, userB})
		_, _ = pool.Exec(cleanupCtx, fmt.Sprintf(`DROP OWNED BY %s`, rlsRole))
		_, _ = pool.Exec(cleanupCtx, fmt.Sprintf(`DROP ROLE IF EXISTS %s`, rlsRole))
	})

	// Create a non-superuser NOBYPASSRLS role and grant access to the test tables.
	if _, err := pool.Exec(ctx, fmt.Sprintf(
		`CREATE ROLE %s NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS`,
		rlsRole,
	)); err != nil {
		t.Fatalf("create NOBYPASSRLS test role %s: %v", rlsRole, err)
	}
	if _, err := pool.Exec(ctx, fmt.Sprintf(`GRANT USAGE ON SCHEMA public TO %s`, rlsRole)); err != nil {
		t.Fatalf("grant schema usage: %v", err)
	}
	if _, err := pool.Exec(ctx, fmt.Sprintf(`GRANT EXECUTE ON FUNCTION public.blakpath_current_org_id() TO %s`, rlsRole)); err != nil {
		t.Fatalf("grant execute blakpath_current_org_id: %v", err)
	}
	if _, err := pool.Exec(ctx, fmt.Sprintf(
		`GRANT SELECT, INSERT, UPDATE ON organisations, users, applications, clients, meetings, consent_records, import_jobs, outlook_calendar_connections, decisions, certificates, feature_flags TO %s`,
		rlsRole,
	)); err != nil {
		t.Fatalf("grant table privileges to %s: %v", rlsRole, err)
	}

	// Seed fixtures in Org A and Org B as superuser.
	seedOrg := func(label string, f orgFixtures) {
		t.Helper()
		if _, err := pool.Exec(ctx, `
			INSERT INTO organisations (id, legal_name, slug, status)
			VALUES ($1, $2, $3, 'active')
		`, f.orgID, "RLS Test Org "+label, "rls-test-"+label+"-"+suffix); err != nil {
			t.Fatalf("insert org %s: %v", label, err)
		}
		if _, err := pool.Exec(ctx, `
			INSERT INTO users (id, name, email, email_verified)
			VALUES ($1, $2, $3, true)
		`, f.userID, "RLS User "+label, fmt.Sprintf("rls-%s-%s@example.test", label, suffix)); err != nil {
			t.Fatalf("insert user %s: %v", label, err)
		}
		if _, err := pool.Exec(ctx, `
			INSERT INTO applications (id, organisation_id, reference, applicant_name)
			VALUES ($1, $2, $3, $4)
		`, f.appID, f.orgID, "RLS-APP-"+label+"-"+suffix, "RLS Applicant "+label); err != nil {
			t.Fatalf("insert application %s: %v", label, err)
		}
		if _, err := pool.Exec(ctx, `
			INSERT INTO clients (id, organisation_id, display_name)
			VALUES ($1, $2, $3)
		`, f.clientID, f.orgID, "RLS Client "+label); err != nil {
			t.Fatalf("insert client %s: %v", label, err)
		}
		if _, err := pool.Exec(ctx, `
			INSERT INTO meetings (id, organisation_id, title, scheduled_start)
			VALUES ($1, $2, $3, now() + interval '1 day')
		`, f.meetingID, f.orgID, "RLS Meeting "+label); err != nil {
			t.Fatalf("insert meeting %s: %v", label, err)
		}
		if _, err := pool.Exec(ctx, `
			INSERT INTO consent_records (id, organisation_id, subject_user_id, purpose)
			VALUES ($1, $2, $3, 'evidence-handling')
		`, f.consentID, f.orgID, f.userID); err != nil {
			t.Fatalf("insert consent_record %s: %v", label, err)
		}
		if _, err := pool.Exec(ctx, `
			INSERT INTO import_jobs (id, organisation_id)
			VALUES ($1, $2)
		`, f.importID, f.orgID); err != nil {
			t.Fatalf("insert import_job %s: %v", label, err)
		}
		if _, err := pool.Exec(ctx, `
			INSERT INTO outlook_calendar_connections (
				id, organisation_id, user_id, microsoft_user_id,
				access_token_enc, refresh_token_enc, token_expires_at,
				scopes, outlook_calendar_id, outlook_calendar_name
			) VALUES (
				$1, $2, $3, $4,
				'enc:v1:access', 'enc:v1:refresh', now() + interval '1 hour',
				'Calendars.ReadWrite', $5, 'Committee Calendar'
			)
		`, f.outlookID, f.orgID, f.userID, "ms-user-"+label+"-"+suffix, "cal-"+label+"-"+suffix); err != nil {
			t.Fatalf("insert outlook_calendar_connection %s: %v", label, err)
		}
		if _, err := pool.Exec(ctx, `
			INSERT INTO decisions (id, organisation_id, application_id, proposed_outcome)
			VALUES ($1, $2, $3, 'confirmed')
		`, f.decisionID, f.orgID, f.appID); err != nil {
			t.Fatalf("insert decision %s: %v", label, err)
		}
		if _, err := pool.Exec(ctx, `
			INSERT INTO certificates (id, organisation_id, application_id, decision_id, reference, verification_code)
			VALUES ($1, $2, $3, $4, $5, $6)
		`, f.certID, f.orgID, f.appID, f.decisionID, "RLS-CERT-"+label+"-"+suffix, "verify-"+label+"-"+suffix); err != nil {
			t.Fatalf("insert certificate %s: %v", label, err)
		}
		if _, err := pool.Exec(ctx, `
			INSERT INTO feature_flags (id, organisation_id, key, enabled)
			VALUES ($1, $2, $3, true)
		`, f.flagID, f.orgID, platformFlagKey); err != nil {
			t.Fatalf("insert tenant feature_flag %s: %v", label, err)
		}
	}

	seedOrg("a", fixA)
	seedOrg("b", fixB)

	if _, err := pool.Exec(ctx, `
		INSERT INTO feature_flags (id, organisation_id, key, enabled)
		VALUES ($1, NULL, $2, false)
	`, platformFlagID, platformFlagKey); err != nil {
		t.Fatalf("insert platform feature_flag: %v", err)
	}

	strictTables := []struct {
		table  string
		idForA string
		idForB string
	}{
		{"applications", fixA.appID, fixB.appID},
		{"clients", fixA.clientID, fixB.clientID},
		{"meetings", fixA.meetingID, fixB.meetingID},
		{"consent_records", fixA.consentID, fixB.consentID},
		{"import_jobs", fixA.importID, fixB.importID},
		{"outlook_calendar_connections", fixA.outlookID, fixB.outlookID},
		{"certificates", fixA.certID, fixB.certID},
	}

	queryAllIDs := func(t *testing.T, tx pgx.Tx, table string) []string {
		t.Helper()
		rows, err := tx.Query(ctx, `SELECT id::text FROM `+table)
		if err != nil {
			t.Fatalf("predicate-less SELECT id FROM %s: %v", table, err)
		}
		defer rows.Close()
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				t.Fatalf("scan id from %s: %v", table, err)
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("rows.Err %s: %v", table, err)
		}
		return ids
	}

	// 1. Predicate-less SELECT with app.org_id = orgA returns ONLY Org A rows (0 Org B rows).
	t.Run("predicate_less_select_scoped_to_orgA", func(t *testing.T) {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin tx: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()

		if _, err := tx.Exec(ctx, fmt.Sprintf(`SET LOCAL ROLE %s`, rlsRole)); err != nil {
			t.Fatalf("SET LOCAL ROLE: %v", err)
		}
		if _, err := tx.Exec(ctx, `SELECT set_config('app.org_id', $1, true)`, orgA); err != nil {
			t.Fatalf("set_config app.org_id: %v", err)
		}

		for _, tc := range strictTables {
			ids := queryAllIDs(t, tx, tc.table)
			if len(ids) != 1 || ids[0] != tc.idForA {
				t.Errorf("table %s with app.org_id=orgA: got %v, want [%s] (must never include orgB=%s)", tc.table, ids, tc.idForA, tc.idForB)
			}
		}

		// Nullable-org table (feature_flags) sees platform row + Org A row, never Org B row.
		rows, err := tx.Query(ctx, `SELECT id::text FROM feature_flags WHERE key = $1`, platformFlagKey)
		if err != nil {
			t.Fatalf("query feature_flags: %v", err)
		}
		defer rows.Close()
		seen := map[string]bool{}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				t.Fatalf("scan feature_flags: %v", err)
			}
			seen[id] = true
		}
		if !seen[platformFlagID] || !seen[fixA.flagID] || seen[fixB.flagID] || len(seen) != 2 {
			t.Errorf("feature_flags with app.org_id=orgA: got %v, want {%s, %s} only", seen, platformFlagID, fixA.flagID)
		}
	})

	// 2. With NO app.org_id set (RESET app.org_id), predicate-less SELECT fails closed (0 rows).
	t.Run("fail_closed_when_app_org_id_unset", func(t *testing.T) {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin tx: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()

		if _, err := tx.Exec(ctx, fmt.Sprintf(`SET LOCAL ROLE %s`, rlsRole)); err != nil {
			t.Fatalf("SET LOCAL ROLE: %v", err)
		}
		if _, err := tx.Exec(ctx, `RESET app.org_id`); err != nil {
			t.Fatalf("RESET app.org_id: %v", err)
		}

		for _, tc := range strictTables {
			ids := queryAllIDs(t, tx, tc.table)
			if len(ids) != 0 {
				t.Errorf("table %s with unset app.org_id: got %d rows (%v), want 0 (fail-closed)", tc.table, len(ids), ids)
			}
		}

		// Nullable-org table with unset app.org_id sees ONLY platform rows (organisation_id IS NULL).
		var tenantFlagCount int
		if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM feature_flags WHERE organisation_id IS NOT NULL`).Scan(&tenantFlagCount); err != nil {
			t.Fatalf("count tenant feature_flags: %v", err)
		}
		if tenantFlagCount != 0 {
			t.Errorf("feature_flags with unset app.org_id exposed %d tenant rows, want 0", tenantFlagCount)
		}
	})

	// 3. Cross-tenant INSERT with organisation_id = orgB while app.org_id = orgA fails with 42501.
	t.Run("cross_tenant_insert_rejected_42501", func(t *testing.T) {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin tx: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()

		if _, err := tx.Exec(ctx, fmt.Sprintf(`SET LOCAL ROLE %s`, rlsRole)); err != nil {
			t.Fatalf("SET LOCAL ROLE: %v", err)
		}
		if _, err := tx.Exec(ctx, `SELECT set_config('app.org_id', $1, true)`, orgA); err != nil {
			t.Fatalf("set_config app.org_id: %v", err)
		}

		if _, err := tx.Exec(ctx, `SAVEPOINT sp_app`); err != nil {
			t.Fatalf("savepoint sp_app: %v", err)
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO applications (id, organisation_id, reference, applicant_name)
			VALUES ($1, $2, $3, 'Cross-tenant Forged Applicant')
		`, NewUUIDv7(), orgB, "FORGED-APP-"+suffix)
		assertPgSQLState(t, err, "42501", "cross-tenant INSERT into applications")
		if _, err := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT sp_app`); err != nil {
			t.Fatalf("rollback sp_app: %v", err)
		}

		if _, err := tx.Exec(ctx, `SAVEPOINT sp_client`); err != nil {
			t.Fatalf("savepoint sp_client: %v", err)
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO clients (id, organisation_id, display_name)
			VALUES ($1, $2, 'Cross-tenant Forged Client')
		`, NewUUIDv7(), orgB)
		assertPgSQLState(t, err, "42501", "cross-tenant INSERT into clients")
		if _, err := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT sp_client`); err != nil {
			t.Fatalf("rollback sp_client: %v", err)
		}

		if _, err := tx.Exec(ctx, `SAVEPOINT sp_import`); err != nil {
			t.Fatalf("savepoint sp_import: %v", err)
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO import_jobs (id, organisation_id)
			VALUES ($1, $2)
		`, NewUUIDv7(), orgB)
		assertPgSQLState(t, err, "42501", "cross-tenant INSERT into import_jobs")
		if _, err := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT sp_import`); err != nil {
			t.Fatalf("rollback sp_import: %v", err)
		}
	})

	// 4. TenantScope.WithTx sets app.org_id automatically so a NOBYPASSRLS role
	//    sees ONLY its own tenant's rows without manually configuring app.org_id.
	t.Run("TenantScope_WithTx_enforces_RLS_automatically", func(t *testing.T) {
		for _, pair := range []struct {
			name     string
			orgID    string
			wantForA bool
		}{
			{"orgA", orgA, true},
			{"orgB", orgB, false},
		} {
			t.Run(pair.name, func(t *testing.T) {
				scope := ScopeFor(pool, pair.orgID)
				if err := scope.WithTx(ctx, func(tx pgx.Tx) error {
					if _, err := tx.Exec(ctx, fmt.Sprintf(`SET LOCAL ROLE %s`, rlsRole)); err != nil {
						return fmt.Errorf("SET LOCAL ROLE: %w", err)
					}
					for _, tc := range strictTables {
						wantID := tc.idForB
						if pair.wantForA {
							wantID = tc.idForA
						}
						ids := queryAllIDs(t, tx, tc.table)
						if len(ids) != 1 || ids[0] != wantID {
							t.Errorf("TenantScope(%s).WithTx table %s: got %v, want [%s]", pair.name, tc.table, ids, wantID)
						}
					}

					// Cross-tenant write inside TenantScope.WithTx must also fail with 42501.
					otherOrgID := orgA
					if pair.wantForA {
						otherOrgID = orgB
					}
					if _, err := tx.Exec(ctx, `SAVEPOINT sp_cross`); err != nil {
						return fmt.Errorf("savepoint sp_cross: %w", err)
					}
					_, writeErr := tx.Exec(ctx, `
						INSERT INTO meetings (id, organisation_id, title, scheduled_start)
						VALUES ($1, $2, 'Cross-tenant Meeting', now() + interval '1 day')
					`, NewUUIDv7(), otherOrgID)
					assertPgSQLState(t, writeErr, "42501", "cross-tenant INSERT inside TenantScope.WithTx")
					if _, err := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT sp_cross`); err != nil {
						return fmt.Errorf("rollback sp_cross: %w", err)
					}
					return nil
				}); err != nil {
					t.Fatalf("scope(%s).WithTx: %v", pair.name, err)
				}
			})
		}
	})
}

func TestTenantScopeAutoRLSNonSuperuser(t *testing.T) {
	adminPool := openIsolationTestPool(t)
	ctx := context.Background()

	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = defaultIsolationTestDSN
	}
	parsedURL, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("parse DATABASE_URL: %v", err)
	}

	suffix := strings.ReplaceAll(NewUUIDv7()[:8], "-", "")
	rlsRole := "rls_scope_role_" + suffix
	rlsPassword := "rls_scope_pw_" + suffix

	orgA := NewUUIDv7()
	orgB := NewUUIDv7()
	appA := NewUUIDv7()
	appB := NewUUIDv7()
	clientA := NewUUIDv7()
	clientB := NewUUIDv7()

	var dbName string
	if err := adminPool.QueryRow(ctx, `SELECT current_database()`).Scan(&dbName); err != nil {
		t.Fatalf("current_database(): %v", err)
	}

	if _, err := adminPool.Exec(ctx, fmt.Sprintf(
		`CREATE ROLE %s LOGIN PASSWORD '%s' NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS`,
		rlsRole, rlsPassword,
	)); err != nil {
		t.Fatalf("create LOGIN NOBYPASSRLS role %s: %v", rlsRole, err)
	}

	// Register admin cleanup before opening rolePool (t.Cleanup runs LIFO, so
	// rolePool.Close runs first and frees active sessions before DROP ROLE).
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = adminPool.Exec(cleanupCtx, `DELETE FROM organisations WHERE id = ANY($1)`, []string{orgA, orgB})
		_, _ = adminPool.Exec(cleanupCtx, fmt.Sprintf(`REVOKE CONNECT ON DATABASE %s FROM %s`, pgx.Identifier{dbName}.Sanitize(), rlsRole))
		_, _ = adminPool.Exec(cleanupCtx, fmt.Sprintf(`DROP OWNED BY %s`, rlsRole))
		_, _ = adminPool.Exec(cleanupCtx, fmt.Sprintf(`DROP ROLE IF EXISTS %s`, rlsRole))
	})

	for _, stmt := range []string{
		fmt.Sprintf(`GRANT CONNECT ON DATABASE %s TO %s`, pgx.Identifier{dbName}.Sanitize(), rlsRole),
		fmt.Sprintf(`GRANT USAGE ON SCHEMA public TO %s`, rlsRole),
		fmt.Sprintf(`GRANT EXECUTE ON FUNCTION public.blakpath_current_org_id() TO %s`, rlsRole),
		fmt.Sprintf(`GRANT SELECT, INSERT, UPDATE, DELETE ON organisations, applications, clients, meetings TO %s`, rlsRole),
	} {
		if _, err := adminPool.Exec(ctx, stmt); err != nil {
			t.Fatalf("grant %q: %v", stmt, err)
		}
	}

	// Seed Org A and Org B fixtures as superuser.
	for _, org := range []struct {
		label, orgID, appID, clientID string
	}{
		{"a", orgA, appA, clientA},
		{"b", orgB, appB, clientB},
	} {
		if _, err := adminPool.Exec(ctx, `
			INSERT INTO organisations (id, legal_name, slug, status)
			VALUES ($1, $2, $3, 'active')
		`, org.orgID, "AutoRLS Org "+org.label, "auto-rls-"+org.label+"-"+suffix); err != nil {
			t.Fatalf("seed org %s: %v", org.label, err)
		}
		if _, err := adminPool.Exec(ctx, `
			INSERT INTO applications (id, organisation_id, reference, applicant_name)
			VALUES ($1, $2, $3, $4)
		`, org.appID, org.orgID, "AUTORLS-APP-"+org.label+"-"+suffix, "AutoRLS Applicant "+org.label); err != nil {
			t.Fatalf("seed application %s: %v", org.label, err)
		}
		if _, err := adminPool.Exec(ctx, `
			INSERT INTO clients (id, organisation_id, display_name)
			VALUES ($1, $2, $3)
		`, org.clientID, org.orgID, "AutoRLS Client "+org.label); err != nil {
			t.Fatalf("seed client %s: %v", org.label, err)
		}
	}

	// Open a dedicated single-connection pool authenticating directly as the
	// NOBYPASSRLS role. Max=1 also proves no method leaks a connection or leaves
	// app.org_id set on the pooled session.
	roleURL := *parsedURL
	roleURL.User = url.UserPassword(rlsRole, rlsPassword)
	dialCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rolePool, err := NewPool(dialCtx, &config.Config{
		DatabaseURL:     roleURL.String(),
		DatabasePoolMax: 1,
	}, RoleWeb)
	if err != nil {
		t.Fatalf("connect NOBYPASSRLS pool as %s: %v", rlsRole, err)
	}
	t.Cleanup(rolePool.Close)

	scopeA := ScopeFor(rolePool, orgA)
	scopeB := ScopeFor(rolePool, orgB)

	assertSessionOrgIDEmpty := func(t *testing.T, phase string) {
		t.Helper()
		var got string
		if err := rolePool.QueryRow(ctx, `SELECT COALESCE(current_setting('app.org_id', true), '')`).Scan(&got); err != nil {
			t.Fatalf("%s: read current_setting on rolePool: %v", phase, err)
		}
		if got != "" {
			t.Fatalf("%s: app.org_id leaked onto pooled session = %q, want empty", phase, got)
		}
	}

	t.Run("raw_pool_fails_closed_without_app_org_id", func(t *testing.T) {
		var count int
		if err := rolePool.QueryRow(ctx, `SELECT COUNT(*) FROM applications`).Scan(&count); err != nil {
			t.Fatalf("raw rolePool count applications: %v", err)
		}
		if count != 0 {
			t.Fatalf("raw rolePool saw %d applications without app.org_id, want 0", count)
		}
	})

	t.Run("Query_auto_scopes_and_releases_connection", func(t *testing.T) {
		rows, err := scopeA.Query(ctx, `SELECT id::text FROM applications`)
		if err != nil {
			t.Fatalf("scopeA.Query(applications): %v", err)
		}
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				t.Fatalf("scan application id: %v", err)
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("rows.Err: %v", err)
		}
		// Close is idempotent after exhaustion.
		rows.Close()
		if len(ids) != 1 || ids[0] != appA {
			t.Fatalf("scopeA.Query(applications) = %v, want [%s]", ids, appA)
		}
		assertSessionOrgIDEmpty(t, "after scopeA.Query exhaustion")

		// Early Close before exhaustion must also cleanly release the tx/conn.
		earlyRows, err := scopeB.Query(ctx, `SELECT id::text FROM applications`)
		if err != nil {
			t.Fatalf("scopeB.Query(applications): %v", err)
		}
		earlyRows.Close()
		assertSessionOrgIDEmpty(t, "after scopeB.Query early Close")
	})

	t.Run("QueryRow_auto_scopes_reads_and_returning_writes", func(t *testing.T) {
		var gotAppID string
		if err := scopeA.QueryRow(ctx, `SELECT id::text FROM applications`).Scan(&gotAppID); err != nil {
			t.Fatalf("scopeA.QueryRow(applications): %v", err)
		}
		if gotAppID != appA {
			t.Fatalf("scopeA.QueryRow(applications) = %q, want %q", gotAppID, appA)
		}
		assertSessionOrgIDEmpty(t, "after scopeA.QueryRow read")

		// Cross-tenant lookup by Org B's primary key returns pgx.ErrNoRows under RLS.
		var crossID string
		err := scopeA.QueryRow(ctx, `SELECT id::text FROM applications WHERE id = $1`, appB).Scan(&crossID)
		if !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("scopeA.QueryRow(orgB app) = (%q, %v), want pgx.ErrNoRows", crossID, err)
		}
		assertSessionOrgIDEmpty(t, "after scopeA.QueryRow ErrNoRows")

		// Writable scope supports INSERT ... RETURNING via QueryRow and commits it.
		createdClientID := NewUUIDv7()
		var returnedID string
		if err := scopeA.QueryRow(ctx, `
			INSERT INTO clients (id, organisation_id, display_name)
			VALUES ($1, $2, 'QueryRow Returning Client')
			RETURNING id::text
		`, createdClientID, orgA).Scan(&returnedID); err != nil {
			t.Fatalf("scopeA.QueryRow(INSERT RETURNING): %v", err)
		}
		if returnedID != createdClientID {
			t.Fatalf("INSERT RETURNING id = %q, want %q", returnedID, createdClientID)
		}
		assertSessionOrgIDEmpty(t, "after scopeA.QueryRow INSERT RETURNING")

		// Confirm the INSERT ... RETURNING committed and is visible to scopeA.
		var persistedName string
		if err := scopeA.QueryRow(ctx, `SELECT display_name FROM clients WHERE id = $1`, createdClientID).Scan(&persistedName); err != nil {
			t.Fatalf("read back QueryRow-inserted client: %v", err)
		}
		if persistedName != "QueryRow Returning Client" {
			t.Fatalf("persisted display_name = %q, want QueryRow Returning Client", persistedName)
		}

		// Cross-tenant INSERT ... RETURNING via QueryRow fails with 42501.
		var forgedID string
		forgedErr := scopeA.QueryRow(ctx, `
			INSERT INTO clients (id, organisation_id, display_name)
			VALUES ($1, $2, 'Forged QueryRow Client')
			RETURNING id::text
		`, NewUUIDv7(), orgB).Scan(&forgedID)
		assertPgSQLState(t, forgedErr, "42501", "cross-tenant QueryRow INSERT RETURNING")
		assertSessionOrgIDEmpty(t, "after cross-tenant QueryRow INSERT RETURNING")
	})

	t.Run("Exec_auto_scopes_and_blocks_cross_tenant_writes", func(t *testing.T) {
		// Same-tenant INSERT via scopeA.Exec succeeds and commits.
		execClientID := NewUUIDv7()
		tag, err := scopeA.Exec(ctx, `
			INSERT INTO clients (id, organisation_id, display_name)
			VALUES ($1, $2, 'Exec Scoped Client')
		`, execClientID, orgA)
		if err != nil {
			t.Fatalf("scopeA.Exec(same-tenant INSERT): %v", err)
		}
		if tag.RowsAffected() != 1 {
			t.Fatalf("scopeA.Exec RowsAffected = %d, want 1", tag.RowsAffected())
		}
		assertSessionOrgIDEmpty(t, "after scopeA.Exec same-tenant INSERT")

		// Cross-tenant INSERT via scopeA.Exec fails with RLS 42501.
		_, crossInsertErr := scopeA.Exec(ctx, `
			INSERT INTO clients (id, organisation_id, display_name)
			VALUES ($1, $2, 'Cross-tenant Exec Client')
		`, NewUUIDv7(), orgB)
		assertPgSQLState(t, crossInsertErr, "42501", "cross-tenant scopeA.Exec INSERT")
		assertSessionOrgIDEmpty(t, "after cross-tenant scopeA.Exec INSERT")

		// Predicate-less cross-tenant UPDATE targeting Org B's row by ID affects 0 rows.
		updTag, err := scopeA.Exec(ctx, `
			UPDATE applications SET applicant_name = 'Tampered By Org A' WHERE id = $1
		`, appB)
		if err != nil {
			t.Fatalf("scopeA.Exec(cross-tenant UPDATE): %v", err)
		}
		if updTag.RowsAffected() != 0 {
			t.Fatalf("cross-tenant UPDATE affected %d rows, want 0", updTag.RowsAffected())
		}
		var orgBName string
		if err := adminPool.QueryRow(ctx, `SELECT applicant_name FROM applications WHERE id = $1`, appB).Scan(&orgBName); err != nil {
			t.Fatalf("verify orgB application untouched: %v", err)
		}
		if orgBName != "AutoRLS Applicant b" {
			t.Fatalf("orgB applicant_name = %q, want unchanged", orgBName)
		}
		assertSessionOrgIDEmpty(t, "after cross-tenant scopeA.Exec UPDATE")
	})

	t.Run("WithTx_auto_scopes_directly_on_NOBYPASSRLS_pool", func(t *testing.T) {
		if err := scopeB.WithTx(ctx, func(tx pgx.Tx) error {
			var id string
			if err := tx.QueryRow(ctx, `SELECT id::text FROM applications`).Scan(&id); err != nil {
				return err
			}
			if id != appB {
				t.Errorf("scopeB.WithTx saw app %q, want %q", id, appB)
			}
			return nil
		}); err != nil {
			t.Fatalf("scopeB.WithTx: %v", err)
		}
		assertSessionOrgIDEmpty(t, "after scopeB.WithTx")
	})

	t.Run("BreakGlassReadOnly_auto_scopes_reads_and_blocks_writes", func(t *testing.T) {
		bgCtx := WithTenantContext(ctx, &TenantContext{
			OrganisationID:   orgA,
			UserID:           NewUUIDv7(),
			BreakGlassID:     NewUUIDv7(),
			BreakGlassReason: "verify auto-RLS break-glass read-only",
		})
		bgScope, err := ScopeFromContext(bgCtx, rolePool)
		if err != nil {
			t.Fatalf("ScopeFromContext(break-glass): %v", err)
		}

		var gotAppID string
		if err := bgScope.QueryRow(bgCtx, `SELECT id::text FROM applications`).Scan(&gotAppID); err != nil {
			t.Fatalf("bgScope.QueryRow(applications): %v", err)
		}
		if gotAppID != appA {
			t.Fatalf("bgScope.QueryRow(applications) = %q, want %q", gotAppID, appA)
		}
		assertSessionOrgIDEmpty(t, "after bgScope.QueryRow")

		// Mutating QueryRow under break-glass runs in a Postgres READ ONLY tx -> 25006.
		var blockedID string
		roErr := bgScope.QueryRow(bgCtx, `
			INSERT INTO clients (id, organisation_id, display_name)
			VALUES ($1, $2, 'Break-Glass Blocked')
			RETURNING id::text
		`, NewUUIDv7(), orgA).Scan(&blockedID)
		assertPgSQLState(t, roErr, "25006", "break-glass QueryRow INSERT RETURNING")
		assertSessionOrgIDEmpty(t, "after bgScope.QueryRow blocked write")

		if _, err := bgScope.Exec(bgCtx, `UPDATE applications SET applicant_name = 'No' WHERE id = $1`, appA); !errors.Is(err, ErrBreakGlassReadOnly) {
			t.Fatalf("bgScope.Exec = %v, want ErrBreakGlassReadOnly", err)
		}
	})
}
