package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

func assertPgSQLState(t *testing.T, err error, wantCode string, desc string) *pgconn.PgError {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: expected Postgres error %s, got nil", desc, wantCode)
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		t.Fatalf("%s: expected *pgconn.PgError (%s), got %T: %v", desc, wantCode, err, err)
	}
	if pgErr.Code != wantCode {
		t.Fatalf("%s: got SQLSTATE %s (%s), want %s", desc, pgErr.Code, pgErr.Message, wantCode)
	}
	return pgErr
}

func TestConsentRecordsImmutabilityTrigger(t *testing.T) {
	pool := openIsolationTestPool(t)
	ctx := context.Background()

	orgID := NewUUIDv7()
	subjectUserID := NewUUIDv7()
	recorderUserID := NewUUIDv7()
	consentID := NewUUIDv7()

	orgSlug := "test-consent-guard-" + orgID[:8]
	subjectEmail := fmt.Sprintf("consent-subject-%s@example.test", subjectUserID[:8])
	recorderEmail := fmt.Sprintf("consent-recorder-%s@example.test", recorderUserID[:8])

	// Ensure cleanup even on failure: org cascade removes consent_records first,
	// then ephemeral users can be deleted without violating ON DELETE RESTRICT.
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = pool.Exec(cleanupCtx, `DELETE FROM organisations WHERE id = $1`, orgID)
		_, _ = pool.Exec(cleanupCtx, `DELETE FROM users WHERE id = ANY($1)`, []string{subjectUserID, recorderUserID})
	})

	if _, err := pool.Exec(ctx, `
		INSERT INTO organisations (id, legal_name, slug, status)
		VALUES ($1, 'Consent Guard Test Org', $2, 'active')
	`, orgID, orgSlug); err != nil {
		t.Fatalf("insert ephemeral organisation: %v", err)
	}

	if _, err := pool.Exec(ctx, `
		INSERT INTO users (id, name, email, email_verified)
		VALUES
			($1, 'Consent Subject', $2, true),
			($3, 'Consent Recorder', $4, true)
	`, subjectUserID, subjectEmail, recorderUserID, recorderEmail); err != nil {
		t.Fatalf("insert ephemeral users: %v", err)
	}

	if _, err := pool.Exec(ctx, `
		INSERT INTO consent_records (
			id, organisation_id, subject_user_id, recorded_by_user_id,
			purpose, method, witness_name, guardian_name, guardian_relationship,
			status, notes, wording_version, wording_sha256, wording_snapshot
		) VALUES (
			$1, $2, $3, $4,
			'evidence-handling', 'verbal_witnessed', 'Witness One', 'Guardian One', 'parent',
			'granted', 'initial plaintext note', 'v1', 'abc123sha256', 'Initial consent wording snapshot'
		)
	`, consentID, orgID, subjectUserID, recorderUserID); err != nil {
		t.Fatalf("insert consent_records row: %v", err)
	}

	// 1. Direct DELETE FROM consent_records MUST be rejected by the DB trigger.
	_, err := pool.Exec(ctx, `DELETE FROM consent_records WHERE id = $1`, consentID)
	assertPgSQLState(t, err, "42501", "direct DELETE FROM consent_records")

	// 2. TRUNCATE consent_records CASCADE MUST be rejected by the DB trigger
	// (CASCADE bypasses the FK check from representative_authorisations so the
	// BEFORE TRUNCATE trigger itself is exercised).
	func() {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin tx for truncate test: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		_, err = tx.Exec(ctx, `TRUNCATE TABLE consent_records CASCADE`)
		assertPgSQLState(t, err, "42501", "TRUNCATE consent_records CASCADE")
	}()

	// 3. Immutable grant fields MUST NOT be modifiable via UPDATE.
	immutableCases := []struct {
		name string
		sql  string
		args []any
	}{
		{
			name: "purpose",
			sql:  `UPDATE consent_records SET purpose = 'communications' WHERE id = $1`,
			args: []any{consentID},
		},
		{
			name: "wording_sha256",
			sql:  `UPDATE consent_records SET wording_sha256 = 'tampered-hash' WHERE id = $1`,
			args: []any{consentID},
		},
		{
			name: "wording_snapshot",
			sql:  `UPDATE consent_records SET wording_snapshot = 'tampered snapshot' WHERE id = $1`,
			args: []any{consentID},
		},
		{
			name: "wording_version",
			sql:  `UPDATE consent_records SET wording_version = 'v99' WHERE id = $1`,
			args: []any{consentID},
		},
		{
			name: "method",
			sql:  `UPDATE consent_records SET method = 'signed_form' WHERE id = $1`,
			args: []any{consentID},
		},
		{
			name: "witness_name",
			sql:  `UPDATE consent_records SET witness_name = 'Altered Witness' WHERE id = $1`,
			args: []any{consentID},
		},
		{
			name: "guardian_name",
			sql:  `UPDATE consent_records SET guardian_name = 'Altered Guardian' WHERE id = $1`,
			args: []any{consentID},
		},
		{
			name: "guardian_relationship",
			sql:  `UPDATE consent_records SET guardian_relationship = 'advocate' WHERE id = $1`,
			args: []any{consentID},
		},
		{
			name: "granted_at",
			sql:  `UPDATE consent_records SET granted_at = now() - interval '1 day' WHERE id = $1`,
			args: []any{consentID},
		},
		{
			name: "created_at",
			sql:  `UPDATE consent_records SET created_at = now() - interval '1 day' WHERE id = $1`,
			args: []any{consentID},
		},
		{
			name: "recorded_by_user_id_while_user_exists",
			sql:  `UPDATE consent_records SET recorded_by_user_id = NULL WHERE id = $1`,
			args: []any{consentID},
		},
		{
			name: "notes_to_plaintext",
			sql:  `UPDATE consent_records SET notes = 'tampered plaintext note' WHERE id = $1`,
			args: []any{consentID},
		},
		{
			name: "notes_to_null",
			sql:  `UPDATE consent_records SET notes = NULL WHERE id = $1`,
			args: []any{consentID},
		},
		{
			name: "wording_snapshot_to_null",
			sql:  `UPDATE consent_records SET wording_snapshot = NULL WHERE id = $1`,
			args: []any{consentID},
		},
		{
			name: "witness_name_to_null",
			sql:  `UPDATE consent_records SET witness_name = NULL WHERE id = $1`,
			args: []any{consentID},
		},
		{
			name: "guardian_name_to_null",
			sql:  `UPDATE consent_records SET guardian_name = NULL WHERE id = $1`,
			args: []any{consentID},
		},
	}

	for _, tc := range immutableCases {
		t.Run("reject_update_"+tc.name, func(t *testing.T) {
			_, err := pool.Exec(ctx, tc.sql, tc.args...)
			assertPgSQLState(t, err, "42501", "UPDATE "+tc.name)
		})
	}

	// 3b. Previously NULL encrypted columns MUST NOT be populated after insert,
	// even with a ciphertext envelope.
	nullFieldsConsentID := NewUUIDv7()
	if _, err := pool.Exec(ctx, `
		INSERT INTO consent_records (
			id, organisation_id, subject_user_id, recorded_by_user_id,
			purpose, method, status
		) VALUES (
			$1, $2, $3, $4,
			'evidence-handling', 'verbal_witnessed', 'granted'
		)
	`, nullFieldsConsentID, orgID, subjectUserID, recorderUserID); err != nil {
		t.Fatalf("insert consent_records row with null encrypted fields: %v", err)
	}

	for _, col := range []string{"notes", "wording_snapshot", "witness_name", "guardian_name"} {
		t.Run("reject_null_to_ciphertext_"+col, func(t *testing.T) {
			_, err := pool.Exec(ctx, fmt.Sprintf(
				`UPDATE consent_records SET %s = '{"v":2,"kid":"local#1","iv":"iv","tag":"tag","wrappedDek":"dek","ciphertext":"ct"}' WHERE id = $1`,
				col,
			), nullFieldsConsentID)
			assertPgSQLState(t, err, "42501", "UPDATE NULL "+col+" to ciphertext")
		})
	}

	// 4. Allowed updates: encryption backfill/rewrap (plaintext -> enc: and JSON v2 envelope)
	// across all four tenant-encrypted columns (notes, wording_snapshot, witness_name, guardian_name),
	// plus withdrawal/expiry status updates MUST succeed.
	for _, col := range []string{"notes", "wording_snapshot", "witness_name", "guardian_name"} {
		t.Run("allow_rewrap_"+col, func(t *testing.T) {
			if _, err := pool.Exec(ctx, fmt.Sprintf(
				`UPDATE consent_records SET %s = 'enc:v1:sealed-%s', updated_at = now() WHERE id = $1`,
				col, col,
			), consentID); err != nil {
				t.Fatalf("rewrap %s plaintext -> enc: failed: %v", col, err)
			}

			if _, err := pool.Exec(ctx, fmt.Sprintf(
				`UPDATE consent_records SET %s = '{"v":2,"kid":"local#1","iv":"iv","tag":"tag","wrappedDek":"dek","ciphertext":"ct-%s"}', updated_at = now() WHERE id = $1`,
				col, col,
			), consentID); err != nil {
				t.Fatalf("rewrap %s enc: -> v2 json envelope failed: %v", col, err)
			}
		})
	}

	// Combined multi-column backfill/rewrap (matching backfillConsent) MUST succeed.
	if _, err := pool.Exec(ctx, `
		UPDATE consent_records
		SET
			notes = '{"v":2,"kid":"local#2","iv":"iv","tag":"tag","wrappedDek":"dek","ciphertext":"ct-notes-2"}',
			wording_snapshot = '{"v":2,"kid":"local#2","iv":"iv","tag":"tag","wrappedDek":"dek","ciphertext":"ct-wording-2"}',
			witness_name = '{"v":2,"kid":"local#2","iv":"iv","tag":"tag","wrappedDek":"dek","ciphertext":"ct-witness-2"}',
			guardian_name = '{"v":2,"kid":"local#2","iv":"iv","tag":"tag","wrappedDek":"dek","ciphertext":"ct-guardian-2"}',
			updated_at = now()
		WHERE id = $1
	`, consentID); err != nil {
		t.Fatalf("multi-column rewrap update failed: %v", err)
	}

	if _, err := pool.Exec(ctx, `
		UPDATE consent_records
		SET status = 'revoked', revoked_at = now(), updated_at = now()
		WHERE id = $1
	`, consentID); err != nil {
		t.Fatalf("status='revoked' update failed: %v", err)
	}

	if _, err := pool.Exec(ctx, `
		UPDATE consent_records
		SET status = 'withdrawn', expires_at = now() + interval '7 days', updated_at = now()
		WHERE id = $1
	`, consentID); err != nil {
		t.Fatalf("status='withdrawn' + expires_at update failed: %v", err)
	}

	// 5. Deleting the parent organisation MUST still cascade-delete consent_records cleanly.
	if _, err := pool.Exec(ctx, `DELETE FROM organisations WHERE id = $1`, orgID); err != nil {
		t.Fatalf("DELETE FROM organisations cascade failed: %v", err)
	}

	var remaining int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM consent_records WHERE id = $1`, consentID).Scan(&remaining); err != nil {
		t.Fatalf("verify consent_records cascade: %v", err)
	}
	if remaining != 0 {
		t.Fatalf("expected 0 consent_records after org cascade delete, got %d", remaining)
	}
}

func TestNullableOrgUniqueNullsNotDistinct(t *testing.T) {
	pool := openIsolationTestPool(t)
	ctx := context.Background()

	// Verify Postgres constraint definitions explicitly use NULLS NOT DISTINCT.
	for _, want := range []struct {
		table      string
		constraint string
	}{
		{"roles", "roles_org_slug_unique"},
		{"feature_flags", "feature_flags_org_key_unique"},
	} {
		var def string
		err := pool.QueryRow(ctx, `
			SELECT pg_get_constraintdef(c.oid)
			FROM pg_constraint c
			JOIN pg_class t ON t.oid = c.conrelid
			JOIN pg_namespace n ON n.oid = t.relnamespace
			WHERE n.nspname = 'public'
			  AND t.relname = $1
			  AND c.conname = $2
		`, want.table, want.constraint).Scan(&def)
		if err != nil {
			t.Fatalf("lookup constraint %s.%s: %v", want.table, want.constraint, err)
		}
		if !strings.Contains(strings.ToUpper(def), "NULLS NOT DISTINCT") {
			t.Fatalf("constraint %s.%s definition %q missing NULLS NOT DISTINCT", want.table, want.constraint, def)
		}
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	orgID := NewUUIDv7()
	if _, err := tx.Exec(ctx, `
		INSERT INTO organisations (id, legal_name, slug, status)
		VALUES ($1, 'NND Test Org', $2, 'active')
	`, orgID, "nnd-org-"+orgID[:8]); err != nil {
		t.Fatalf("insert ephemeral org: %v", err)
	}

	// Duplicate platform roles (organisation_id IS NULL) MUST fail with 23505.
	roleSlug := "nnd-platform-role-" + NewUUIDv7()[:8]
	if _, err := tx.Exec(ctx, `
		INSERT INTO roles (id, organisation_id, slug, name, is_system)
		VALUES ($1, NULL, $2, 'Platform Test Role 1', true)
	`, NewUUIDv7(), roleSlug); err != nil {
		t.Fatalf("insert first platform role: %v", err)
	}

	if _, err := tx.Exec(ctx, `SAVEPOINT dup_platform_role`); err != nil {
		t.Fatalf("savepoint dup_platform_role: %v", err)
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO roles (id, organisation_id, slug, name, is_system)
		VALUES ($1, NULL, $2, 'Platform Test Role 2', true)
	`, NewUUIDv7(), roleSlug)
	pgErr := assertPgSQLState(t, err, "23505", "duplicate platform role (organisation_id IS NULL)")
	if pgErr.ConstraintName != "roles_org_slug_unique" {
		t.Fatalf("duplicate platform role constraint = %q, want roles_org_slug_unique", pgErr.ConstraintName)
	}
	if _, err := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT dup_platform_role`); err != nil {
		t.Fatalf("rollback savepoint dup_platform_role: %v", err)
	}

	// Tenant-scoped role with the same slug MAY coexist with the platform role,
	// while a second role for the same tenant MUST fail with 23505.
	if _, err := tx.Exec(ctx, `
		INSERT INTO roles (id, organisation_id, slug, name, is_system)
		VALUES ($1, $2, $3, 'Tenant Test Role 1', false)
	`, NewUUIDv7(), orgID, roleSlug); err != nil {
		t.Fatalf("insert tenant role with same slug as platform role: %v", err)
	}

	if _, err := tx.Exec(ctx, `SAVEPOINT dup_tenant_role`); err != nil {
		t.Fatalf("savepoint dup_tenant_role: %v", err)
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO roles (id, organisation_id, slug, name, is_system)
		VALUES ($1, $2, $3, 'Tenant Test Role 2', false)
	`, NewUUIDv7(), orgID, roleSlug)
	assertPgSQLState(t, err, "23505", "duplicate tenant role")
	if _, err := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT dup_tenant_role`); err != nil {
		t.Fatalf("rollback savepoint dup_tenant_role: %v", err)
	}

	// Duplicate platform feature_flags (organisation_id IS NULL) MUST fail with 23505.
	flagKey := "nnd.platform.flag." + NewUUIDv7()[:8]
	if _, err := tx.Exec(ctx, `
		INSERT INTO feature_flags (id, organisation_id, key, enabled)
		VALUES ($1, NULL, $2, false)
	`, NewUUIDv7(), flagKey); err != nil {
		t.Fatalf("insert first platform feature flag: %v", err)
	}

	if _, err := tx.Exec(ctx, `SAVEPOINT dup_platform_flag`); err != nil {
		t.Fatalf("savepoint dup_platform_flag: %v", err)
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO feature_flags (id, organisation_id, key, enabled)
		VALUES ($1, NULL, $2, true)
	`, NewUUIDv7(), flagKey)
	pgErr = assertPgSQLState(t, err, "23505", "duplicate platform feature_flag (organisation_id IS NULL)")
	if pgErr.ConstraintName != "feature_flags_org_key_unique" {
		t.Fatalf("duplicate platform feature_flag constraint = %q, want feature_flags_org_key_unique", pgErr.ConstraintName)
	}
	if _, err := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT dup_platform_flag`); err != nil {
		t.Fatalf("rollback savepoint dup_platform_flag: %v", err)
	}

	// Tenant override with the same key MAY coexist with the platform default.
	if _, err := tx.Exec(ctx, `
		INSERT INTO feature_flags (id, organisation_id, key, enabled)
		VALUES ($1, $2, $3, true)
	`, NewUUIDv7(), orgID, flagKey); err != nil {
		t.Fatalf("insert tenant feature flag override: %v", err)
	}
}

func TestHotFKAndAuditIndexesExist(t *testing.T) {
	pool := openIsolationTestPool(t)
	ctx := context.Background()

	expected := []struct {
		table     string
		indexName string
		wantCols  string
	}{
		{
			table:     "evidence",
			indexName: "evidence_org_application_idx",
			wantCols:  "(organisation_id, application_id)",
		},
		{
			table:     "evidence",
			indexName: "evidence_application_id_idx",
			wantCols:  "(application_id)",
		},
		{
			table:     "decisions",
			indexName: "decisions_org_application_idx",
			wantCols:  "(organisation_id, application_id)",
		},
		{
			table:     "decisions",
			indexName: "decisions_application_id_idx",
			wantCols:  "(application_id)",
		},
		{
			table:     "application_assignments",
			indexName: "application_assignments_application_id_idx",
			wantCols:  "(application_id)",
		},
		{
			table:     "certificates",
			indexName: "certificates_org_decision_idx",
			wantCols:  "(organisation_id, decision_id)",
		},
		{
			table:     "organisation_domains",
			indexName: "organisation_domains_org_idx",
			wantCols:  "(organisation_id)",
		},
		{
			table:     "membership_roles",
			indexName: "membership_roles_role_idx",
			wantCols:  "(role_id)",
		},
		{
			table:     "accounts",
			indexName: "accounts_user_id_idx",
			wantCols:  "(user_id)",
		},
		{
			table:     "sessions",
			indexName: "sessions_user_id_idx",
			wantCols:  "(user_id)",
		},
		{
			table:     "verifications",
			indexName: "verifications_identifier_idx",
			wantCols:  "(identifier)",
		},
		{
			table:     "webhook_deliveries",
			indexName: "webhook_deliveries_org_endpoint_created_idx",
			wantCols:  "(organisation_id, endpoint_id, created_at)",
		},
		{
			table:     "audit_events",
			indexName: "audit_events_org_resource_timestamp_idx",
			wantCols:  "(organisation_id, resource_type, resource_id, \"timestamp\")",
		},
	}

	for _, tc := range expected {
		t.Run(tc.indexName, func(t *testing.T) {
			var indexDef string
			err := pool.QueryRow(ctx, `
				SELECT indexdef
				FROM pg_indexes
				WHERE schemaname = 'public'
				  AND tablename = $1
				  AND indexname = $2
			`, tc.table, tc.indexName).Scan(&indexDef)
			if err != nil {
				t.Fatalf("expected index %s on %s in pg_indexes: %v", tc.indexName, tc.table, err)
			}
			// Normalize quoted/unquoted column names for assertion stability.
			normDef := strings.ReplaceAll(indexDef, `"`, "")
			normCols := strings.ReplaceAll(tc.wantCols, `"`, "")
			if !strings.Contains(normDef, normCols) {
				t.Fatalf("index %s definition %q does not contain expected columns %q", tc.indexName, indexDef, tc.wantCols)
			}
		})
	}
}

type explainPlanNode struct {
	NodeType  string            `json:"Node Type"`
	IndexName string            `json:"Index Name"`
	Plans     []explainPlanNode `json:"Plans"`
}

func planUsesIndex(node explainPlanNode, wantIndex string) bool {
	if strings.Contains(node.NodeType, "Index") && node.IndexName == wantIndex {
		return true
	}
	for _, child := range node.Plans {
		if planUsesIndex(child, wantIndex) {
			return true
		}
	}
	return false
}

func TestHotFKIndexesUsedByPlanner(t *testing.T) {
	pool := openIsolationTestPool(t)
	ctx := context.Background()

	probeUUID := NewUUIDv7()
	cases := []struct {
		name      string
		query     string
		arg       any
		wantIndex string
	}{
		{
			name:      "sessions_user_id",
			query:     `EXPLAIN (FORMAT JSON) SELECT id FROM sessions WHERE user_id = $1`,
			arg:       probeUUID,
			wantIndex: "sessions_user_id_idx",
		},
		{
			name:      "accounts_user_id",
			query:     `EXPLAIN (FORMAT JSON) SELECT id FROM accounts WHERE user_id = $1`,
			arg:       probeUUID,
			wantIndex: "accounts_user_id_idx",
		},
		{
			name:      "verifications_identifier",
			query:     `EXPLAIN (FORMAT JSON) SELECT id FROM verifications WHERE identifier = $1`,
			arg:       "probe@example.test",
			wantIndex: "verifications_identifier_idx",
		},
		{
			name:      "evidence_application_id",
			query:     `EXPLAIN (FORMAT JSON) SELECT id FROM evidence WHERE application_id = $1`,
			arg:       probeUUID,
			wantIndex: "evidence_application_id_idx",
		},
		{
			name:      "decisions_application_id",
			query:     `EXPLAIN (FORMAT JSON) SELECT id FROM decisions WHERE application_id = $1`,
			arg:       probeUUID,
			wantIndex: "decisions_application_id_idx",
		},
		{
			name:      "organisation_domains_organisation_id",
			query:     `EXPLAIN (FORMAT JSON) SELECT id FROM organisation_domains WHERE organisation_id = $1`,
			arg:       probeUUID,
			wantIndex: "organisation_domains_org_idx",
		},
		{
			name:      "application_assignments_application_id",
			query:     `EXPLAIN (FORMAT JSON) SELECT id FROM application_assignments WHERE application_id = $1`,
			arg:       probeUUID,
			wantIndex: "application_assignments_application_id_idx",
		},
		{
			name:      "membership_roles_role_id",
			query:     `EXPLAIN (FORMAT JSON) SELECT id FROM membership_roles WHERE role_id = $1`,
			arg:       probeUUID,
			wantIndex: "membership_roles_role_idx",
		},
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Discourage seqscans on small local dev tables so Postgres picks any usable index.
	if _, err := tx.Exec(ctx, `SET LOCAL enable_seqscan = off`); err != nil {
		t.Fatalf("SET LOCAL enable_seqscan = off: %v", err)
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var rawJSON []byte
			if err := tx.QueryRow(ctx, tc.query, tc.arg).Scan(&rawJSON); err != nil {
				t.Fatalf("EXPLAIN %s: %v", tc.name, err)
			}
			var plans []struct {
				Plan explainPlanNode `json:"Plan"`
			}
			if err := json.Unmarshal(rawJSON, &plans); err != nil {
				t.Fatalf("unmarshal EXPLAIN JSON for %s: %v (%s)", tc.name, err, string(rawJSON))
			}
			if len(plans) == 0 || !planUsesIndex(plans[0].Plan, tc.wantIndex) {
				t.Fatalf("EXPLAIN plan for %s did not use index %s; got plan: %s", tc.name, tc.wantIndex, string(rawJSON))
			}
		})
	}
}

func TestGovernanceRecordsSurviveUserDelete(t *testing.T) {
	pool := openIsolationTestPool(t)
	ctx := context.Background()

	orgID := NewUUIDv7()
	appID := NewUUIDv7()
	decisionID := NewUUIDv7()
	voteID := NewUUIDv7()
	conflictID := NewUUIDv7()
	consentID := NewUUIDv7()

	voterID := NewUUIDv7()
	declarerID := NewUUIDv7()
	consentSubjectID := NewUUIDv7()
	consentRecorderID := NewUUIDv7()
	unreferencedID := NewUUIDv7()

	suffix := orgID[:8]

	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = pool.Exec(cleanupCtx, `DELETE FROM organisations WHERE id = $1`, orgID)
		_, _ = pool.Exec(cleanupCtx, `DELETE FROM users WHERE id = ANY($1)`, []string{
			voterID, declarerID, consentSubjectID, consentRecorderID, unreferencedID,
		})
	})

	if _, err := pool.Exec(ctx, `
		INSERT INTO organisations (id, legal_name, slug, status)
		VALUES ($1, 'Governance Delete Guard Org', $2, 'active')
	`, orgID, "gov-del-guard-"+suffix); err != nil {
		t.Fatalf("insert org: %v", err)
	}

	for _, u := range []struct {
		id    string
		label string
	}{
		{voterID, "voter"},
		{declarerID, "declarer"},
		{consentSubjectID, "consent-subject"},
		{consentRecorderID, "consent-recorder"},
		{unreferencedID, "unreferenced"},
	} {
		if _, err := pool.Exec(ctx, `
			INSERT INTO users (id, name, email, email_verified)
			VALUES ($1, $2, $3, true)
		`, u.id, "Gov Test "+u.label, fmt.Sprintf("gov-%s-%s@example.test", u.label, suffix)); err != nil {
			t.Fatalf("insert user %s: %v", u.label, err)
		}
	}

	if _, err := pool.Exec(ctx, `
		INSERT INTO applications (id, organisation_id, reference, applicant_name)
		VALUES ($1, $2, $3, 'Governance Applicant')
	`, appID, orgID, "GOV-APP-"+suffix); err != nil {
		t.Fatalf("insert application: %v", err)
	}

	if _, err := pool.Exec(ctx, `
		INSERT INTO decisions (id, organisation_id, application_id, proposed_outcome)
		VALUES ($1, $2, $3, 'confirmed')
	`, decisionID, orgID, appID); err != nil {
		t.Fatalf("insert decision: %v", err)
	}

	if _, err := pool.Exec(ctx, `
		INSERT INTO decision_votes (id, organisation_id, decision_id, voter_user_id, choice)
		VALUES ($1, $2, $3, $4, 'for')
	`, voteID, orgID, decisionID, voterID); err != nil {
		t.Fatalf("insert decision_vote: %v", err)
	}

	if _, err := pool.Exec(ctx, `
		INSERT INTO conflict_declarations (id, organisation_id, application_id, declared_by_user_id)
		VALUES ($1, $2, $3, $4)
	`, conflictID, orgID, appID, declarerID); err != nil {
		t.Fatalf("insert conflict_declaration: %v", err)
	}

	if _, err := pool.Exec(ctx, `
		INSERT INTO consent_records (id, organisation_id, subject_user_id, recorded_by_user_id, purpose)
		VALUES ($1, $2, $3, $4, 'evidence-handling')
	`, consentID, orgID, consentSubjectID, consentRecorderID); err != nil {
		t.Fatalf("insert consent_record: %v", err)
	}

	// 1. Deleting a user who cast a decision_votes row MUST be rejected with FK violation (23503).
	_, err := pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, voterID)
	assertPgSQLState(t, err, "23503", "DELETE user referenced by decision_votes.voter_user_id")

	// 2. Deleting a user who filed a conflict_declarations row MUST be rejected with FK violation (23503).
	_, err = pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, declarerID)
	assertPgSQLState(t, err, "23503", "DELETE user referenced by conflict_declarations.declared_by_user_id")

	// 3. Deleting a user referenced by consent_records.subject_user_id MUST be rejected with FK violation (23503),
	//    preserving both the append-only consent ledger and consent_subject_or_client_chk.
	_, err = pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, consentSubjectID)
	assertPgSQLState(t, err, "23503", "DELETE user referenced by consent_records.subject_user_id")

	// 4. Deleting a user referenced only by consent_records.recorded_by_user_id (ON DELETE SET NULL)
	//    MUST succeed and preserve the consent record with recorded_by_user_id IS NULL.
	if _, err := pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, consentRecorderID); err != nil {
		t.Fatalf("DELETE user referenced by consent_records.recorded_by_user_id failed: %v", err)
	}
	var recorderAfter *string
	if err := pool.QueryRow(ctx, `SELECT recorded_by_user_id::text FROM consent_records WHERE id = $1`, consentID).Scan(&recorderAfter); err != nil {
		t.Fatalf("verify consent_record survived recorder delete: %v", err)
	}
	if recorderAfter != nil {
		t.Fatalf("consent_records.recorded_by_user_id = %q after recorder delete, want NULL", *recorderAfter)
	}

	// 5. Verify all three governance records still exist intact.
	var voteCount, conflictCount, consentCount int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM decision_votes WHERE id = $1`, voteID).Scan(&voteCount); err != nil || voteCount != 1 {
		t.Fatalf("decision_votes row did not survive: count=%d err=%v", voteCount, err)
	}
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM conflict_declarations WHERE id = $1`, conflictID).Scan(&conflictCount); err != nil || conflictCount != 1 {
		t.Fatalf("conflict_declarations row did not survive: count=%d err=%v", conflictCount, err)
	}
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM consent_records WHERE id = $1 AND subject_user_id = $2`, consentID, consentSubjectID).Scan(&consentCount); err != nil || consentCount != 1 {
		t.Fatalf("consent_records row did not survive: count=%d err=%v", consentCount, err)
	}

	// 6. Deleting an unreferenced user MUST still succeed cleanly.
	if _, err := pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, unreferencedID); err != nil {
		t.Fatalf("DELETE unreferenced user failed: %v", err)
	}
}

func TestSameTenantCompositeForeignKeysRejectCrossOrgLinks(t *testing.T) {
	pool := openIsolationTestPool(t)
	ctx := context.Background()

	orgA := NewUUIDv7()
	orgB := NewUUIDv7()
	userID := NewUUIDv7()

	appA := NewUUIDv7()
	meetingA := NewUUIDv7()

	appB := NewUUIDv7()
	meetingB := NewUUIDv7()
	decisionB := NewUUIDv7()

	suffix := orgA[:8]

	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = pool.Exec(cleanupCtx, `DELETE FROM organisations WHERE id = ANY($1)`, []string{orgA, orgB})
		_, _ = pool.Exec(cleanupCtx, `DELETE FROM users WHERE id = $1`, userID)
	})

	if _, err := pool.Exec(ctx, `
		INSERT INTO organisations (id, legal_name, slug, status)
		VALUES
			($1, 'Composite FK Org A', $2, 'active'),
			($3, 'Composite FK Org B', $4, 'active')
	`, orgA, "comp-fk-a-"+suffix, orgB, "comp-fk-b-"+suffix); err != nil {
		t.Fatalf("insert ephemeral organisations: %v", err)
	}

	if _, err := pool.Exec(ctx, `
		INSERT INTO users (id, name, email, email_verified)
		VALUES ($1, 'Composite FK Actor', $2, true)
	`, userID, fmt.Sprintf("comp-fk-%s@example.test", suffix)); err != nil {
		t.Fatalf("insert ephemeral user: %v", err)
	}

	// Seed valid parents in Org A (for cross-org secondary-FK tests) and Org B (target of cross-org links).
	if _, err := pool.Exec(ctx, `
		INSERT INTO applications (id, organisation_id, reference, applicant_name)
		VALUES
			($1, $2, $3, 'Org A Applicant'),
			($4, $5, $6, 'Org B Applicant')
	`, appA, orgA, "COMP-A-"+suffix, appB, orgB, "COMP-B-"+suffix); err != nil {
		t.Fatalf("insert applications: %v", err)
	}

	if _, err := pool.Exec(ctx, `
		INSERT INTO meetings (id, organisation_id, title, scheduled_start)
		VALUES
			($1, $2, 'Org A Meeting', now()),
			($3, $4, 'Org B Meeting', now())
	`, meetingA, orgA, meetingB, orgB); err != nil {
		t.Fatalf("insert meetings: %v", err)
	}

	if _, err := pool.Exec(ctx, `
		INSERT INTO decisions (id, organisation_id, application_id, meeting_id, proposed_outcome)
		VALUES ($1, $2, $3, $4, 'confirmed')
	`, decisionB, orgB, appB, meetingB); err != nil {
		t.Fatalf("insert Org B decision: %v", err)
	}

	// Every cross-tenant child INSERT (organisation_id = orgA referencing Org B's parent)
	// MUST fail at the Postgres FK layer with SQLSTATE 23503 even as superuser bypassing RLS.
	crossOrgCases := []struct {
		name           string
		wantConstraint string
		sql            string
		args           []any
	}{
		{
			name:           "application_assignments_cross_org_application",
			wantConstraint: "application_assignments_org_application_same_org_fk",
			sql: `
				INSERT INTO application_assignments (id, organisation_id, application_id, assignee_user_id)
				VALUES ($1, $2, $3, $4)
			`,
			args: []any{NewUUIDv7(), orgA, appB, userID},
		},
		{
			name:           "application_notes_cross_org_application",
			wantConstraint: "application_notes_org_application_same_org_fk",
			sql: `
				INSERT INTO application_notes (id, organisation_id, application_id, body)
				VALUES ($1, $2, $3, 'cross-org note')
			`,
			args: []any{NewUUIDv7(), orgA, appB},
		},
		{
			name:           "application_status_history_cross_org_application",
			wantConstraint: "application_status_history_org_application_same_org_fk",
			sql: `
				INSERT INTO application_status_history (id, organisation_id, application_id, to_status, action)
				VALUES ($1, $2, $3, 'submitted', 'submit')
			`,
			args: []any{NewUUIDv7(), orgA, appB},
		},
		{
			name:           "evidence_cross_org_application",
			wantConstraint: "evidence_org_application_same_org_fk",
			sql: `
				INSERT INTO evidence (id, organisation_id, application_id, file_name, declared_content_type, size_bytes)
				VALUES ($1, $2, $3, 'doc.pdf', 'application/pdf', 128)
			`,
			args: []any{NewUUIDv7(), orgA, appB},
		},
		{
			name:           "evidence_requests_cross_org_application",
			wantConstraint: "evidence_requests_org_application_same_org_fk",
			sql: `
				INSERT INTO evidence_requests (id, organisation_id, application_id, description)
				VALUES ($1, $2, $3, 'cross-org evidence request')
			`,
			args: []any{NewUUIDv7(), orgA, appB},
		},
		{
			name:           "reviews_cross_org_application",
			wantConstraint: "reviews_org_application_same_org_fk",
			sql: `
				INSERT INTO reviews (id, organisation_id, application_id, content)
				VALUES ($1, $2, $3, 'cross-org review')
			`,
			args: []any{NewUUIDv7(), orgA, appB},
		},
		{
			name:           "decisions_cross_org_application",
			wantConstraint: "decisions_org_application_same_org_fk",
			sql: `
				INSERT INTO decisions (id, organisation_id, application_id, proposed_outcome)
				VALUES ($1, $2, $3, 'confirmed')
			`,
			args: []any{NewUUIDv7(), orgA, appB},
		},
		{
			name:           "decisions_cross_org_meeting",
			wantConstraint: "decisions_org_meeting_same_org_fk",
			sql: `
				INSERT INTO decisions (id, organisation_id, application_id, meeting_id, proposed_outcome)
				VALUES ($1, $2, $3, $4, 'confirmed')
			`,
			args: []any{NewUUIDv7(), orgA, appA, meetingB},
		},
		{
			name:           "meeting_agenda_items_cross_org_meeting",
			wantConstraint: "meeting_agenda_items_org_meeting_same_org_fk",
			sql: `
				INSERT INTO meeting_agenda_items (id, organisation_id, meeting_id, application_id)
				VALUES ($1, $2, $3, $4)
			`,
			args: []any{NewUUIDv7(), orgA, meetingB, appA},
		},
		{
			name:           "meeting_agenda_items_cross_org_application",
			wantConstraint: "meeting_agenda_items_org_application_same_org_fk",
			sql: `
				INSERT INTO meeting_agenda_items (id, organisation_id, meeting_id, application_id)
				VALUES ($1, $2, $3, $4)
			`,
			args: []any{NewUUIDv7(), orgA, meetingA, appB},
		},
		{
			name:           "meeting_attendance_cross_org_meeting",
			wantConstraint: "meeting_attendance_org_meeting_same_org_fk",
			sql: `
				INSERT INTO meeting_attendance (id, organisation_id, meeting_id, user_id, present)
				VALUES ($1, $2, $3, $4, true)
			`,
			args: []any{NewUUIDv7(), orgA, meetingB, userID},
		},
		{
			name:           "conflict_declarations_cross_org_meeting",
			wantConstraint: "conflict_declarations_org_meeting_same_org_fk",
			sql: `
				INSERT INTO conflict_declarations (id, organisation_id, application_id, meeting_id, declared_by_user_id)
				VALUES ($1, $2, $3, $4, $5)
			`,
			args: []any{NewUUIDv7(), orgA, appA, meetingB, userID},
		},
		{
			name:           "conflict_declarations_cross_org_application",
			wantConstraint: "conflict_declarations_org_application_same_org_fk",
			sql: `
				INSERT INTO conflict_declarations (id, organisation_id, application_id, declared_by_user_id)
				VALUES ($1, $2, $3, $4)
			`,
			args: []any{NewUUIDv7(), orgA, appB, userID},
		},
		{
			name:           "decision_votes_cross_org_decision",
			wantConstraint: "decision_votes_org_decision_same_org_fk",
			sql: `
				INSERT INTO decision_votes (id, organisation_id, decision_id, voter_user_id, choice)
				VALUES ($1, $2, $3, $4, 'for')
			`,
			args: []any{NewUUIDv7(), orgA, decisionB, userID},
		},
		{
			name:           "certificates_cross_org_application",
			wantConstraint: "certificates_org_application_same_org_fk",
			sql: `
				INSERT INTO certificates (id, organisation_id, application_id, decision_id, reference, verification_code)
				VALUES ($1, $2, $3, $4, $5, $6)
			`,
			args: []any{NewUUIDv7(), orgA, appB, decisionB, "CERT-XA-" + suffix, "verify-xa-" + suffix},
		},
		{
			name:           "certificates_cross_org_decision",
			wantConstraint: "certificates_org_decision_same_org_fk",
			sql: `
				INSERT INTO certificates (id, organisation_id, application_id, decision_id, reference, verification_code)
				VALUES ($1, $2, $3, $4, $5, $6)
			`,
			args: []any{NewUUIDv7(), orgA, appA, decisionB, "CERT-XD-" + suffix, "verify-xd-" + suffix},
		},
	}

	for _, tc := range crossOrgCases {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			_, err := pool.Exec(ctx, tc.sql, tc.args...)
			pgErr := assertPgSQLState(t, err, "23503", tc.name)
			if pgErr.ConstraintName != tc.wantConstraint {
				t.Fatalf("%s: got constraint %q, want %q", tc.name, pgErr.ConstraintName, tc.wantConstraint)
			}
		})
	}

	// Valid same-tenant child rows (organisation_id = orgB) MUST succeed,
	// including nullable parent references (evidence.application_id IS NULL, conflict_declarations.meeting_id IS NULL).
	t.Run("allow_same_org_child_rows", func(t *testing.T) {
		if _, err := pool.Exec(ctx, `
			INSERT INTO application_assignments (id, organisation_id, application_id, assignee_user_id)
			VALUES ($1, $2, $3, $4)
		`, NewUUIDv7(), orgB, appB, userID); err != nil {
			t.Fatalf("same-org application_assignments insert failed: %v", err)
		}

		if _, err := pool.Exec(ctx, `
			INSERT INTO application_notes (id, organisation_id, application_id, body)
			VALUES ($1, $2, $3, 'same-org note')
		`, NewUUIDv7(), orgB, appB); err != nil {
			t.Fatalf("same-org application_notes insert failed: %v", err)
		}

		if _, err := pool.Exec(ctx, `
			INSERT INTO evidence (id, organisation_id, application_id, file_name, declared_content_type, size_bytes)
			VALUES
				($1, $2, $3, 'linked.pdf', 'application/pdf', 256),
				($4, $2, NULL, 'unlinked-form.pdf', 'application/pdf', 256)
		`, NewUUIDv7(), orgB, appB, NewUUIDv7()); err != nil {
			t.Fatalf("same-org evidence insert failed: %v", err)
		}

		if _, err := pool.Exec(ctx, `
			INSERT INTO reviews (id, organisation_id, application_id, content)
			VALUES ($1, $2, $3, 'same-org review')
		`, NewUUIDv7(), orgB, appB); err != nil {
			t.Fatalf("same-org reviews insert failed: %v", err)
		}

		if _, err := pool.Exec(ctx, `
			INSERT INTO meeting_agenda_items (id, organisation_id, meeting_id, application_id)
			VALUES ($1, $2, $3, $4)
		`, NewUUIDv7(), orgB, meetingB, appB); err != nil {
			t.Fatalf("same-org meeting_agenda_items insert failed: %v", err)
		}

		conflictWithMeetingID := NewUUIDv7()
		if _, err := pool.Exec(ctx, `
			INSERT INTO conflict_declarations (id, organisation_id, application_id, meeting_id, declared_by_user_id)
			VALUES
				($1, $2, $3, $4, $5),
				($6, $2, $3, NULL, $5)
		`, conflictWithMeetingID, orgB, appB, meetingB, userID, NewUUIDv7()); err != nil {
			t.Fatalf("same-org conflict_declarations insert failed: %v", err)
		}

		if _, err := pool.Exec(ctx, `
			INSERT INTO decision_votes (id, organisation_id, decision_id, voter_user_id, choice)
			VALUES ($1, $2, $3, $4, 'for')
		`, NewUUIDv7(), orgB, decisionB, userID); err != nil {
			t.Fatalf("same-org decision_votes insert failed: %v", err)
		}

		if _, err := pool.Exec(ctx, `
			INSERT INTO certificates (id, organisation_id, application_id, decision_id, reference, verification_code)
			VALUES ($1, $2, $3, $4, $5, $6)
		`, NewUUIDv7(), orgB, appB, decisionB, "CERT-OK-"+suffix, "verify-ok-"+suffix); err != nil {
			t.Fatalf("same-org certificates insert failed: %v", err)
		}

		// Deleting the meeting MUST null out meeting_id on conflict_declarations and decisions
		// without violating organisation_id NOT NULL (ON DELETE SET NULL ("meeting_id")).
		if _, err := pool.Exec(ctx, `DELETE FROM meetings WHERE id = $1`, meetingB); err != nil {
			t.Fatalf("DELETE same-org meeting failed: %v", err)
		}

		var conflictMeetingAfter, decisionMeetingAfter *string
		if err := pool.QueryRow(ctx, `SELECT meeting_id::text FROM conflict_declarations WHERE id = $1`, conflictWithMeetingID).Scan(&conflictMeetingAfter); err != nil {
			t.Fatalf("query conflict_declarations after meeting delete: %v", err)
		}
		if conflictMeetingAfter != nil {
			t.Fatalf("conflict_declarations.meeting_id = %q after meeting delete, want NULL", *conflictMeetingAfter)
		}
		if err := pool.QueryRow(ctx, `SELECT meeting_id::text FROM decisions WHERE id = $1`, decisionB).Scan(&decisionMeetingAfter); err != nil {
			t.Fatalf("query decisions after meeting delete: %v", err)
		}
		if decisionMeetingAfter != nil {
			t.Fatalf("decisions.meeting_id = %q after meeting delete, want NULL", *decisionMeetingAfter)
		}
	})
}
