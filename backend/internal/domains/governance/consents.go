package governance

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
)

var (
	validConsentMethods = map[string]bool{
		"signed_form":             true,
		"verbal_witnessed":        true,
		"online_portal":           true,
		"guardian_representative": true,
		"staff_recorded":          true,
	}
	validGuardianRelationships = map[string]bool{
		"parent":             true,
		"legal_guardian":     true,
		"advocate":           true,
		"elder_spokesperson": true,
		"other":              true,
	}
)

// ConsentRow represents a decrypted row from `consent_records`.
type ConsentRow struct {
	ID                   string     `json:"id"`
	OrganisationID       string     `json:"organisationId"`
	SubjectUserID        *string    `json:"subjectUserId"`
	ClientID             *string    `json:"clientId"`
	RecordedByUserID     *string    `json:"recordedByUserId"`
	Purpose              string     `json:"purpose"`
	Method               string     `json:"method"`
	WitnessName          *string    `json:"witnessName"`
	GuardianName         *string    `json:"guardianName"`
	GuardianRelationship *string    `json:"guardianRelationship"`
	Status               string     `json:"status"`
	GrantedAt            time.Time  `json:"grantedAt"`
	ExpiresAt            *time.Time `json:"expiresAt"`
	RevokedAt            *time.Time `json:"revokedAt"`
	Notes                *string    `json:"notes"`
	WordingVersion       *string    `json:"wordingVersion"`
	WordingSHA256        *string    `json:"wordingSha256"`
	WordingSnapshot      *string    `json:"wordingSnapshot"`
	CreatedAt            time.Time  `json:"createdAt"`
	UpdatedAt            time.Time  `json:"updatedAt"`
}

// RepresentativeRow represents a row from `representative_authorisations`.
type RepresentativeRow struct {
	ID                   string     `json:"id"`
	OrganisationID       string     `json:"organisationId"`
	SubjectUserID        string     `json:"subjectUserId"`
	RepresentativeUserID string     `json:"representativeUserId"`
	Purpose              string     `json:"purpose"`
	Status               string     `json:"status"`
	GrantedAt            *time.Time `json:"grantedAt"`
	ExpiresAt            *time.Time `json:"expiresAt"`
	RevokedAt            *time.Time `json:"revokedAt"`
	ConsentRecordID      *string    `json:"consentRecordId"`
	CreatedAt            time.Time  `json:"createdAt"`
	UpdatedAt            time.Time  `json:"updatedAt"`
}

func scanConsentRow(row pgx.Row) (ConsentRow, error) {
	var c ConsentRow
	err := row.Scan(
		&c.ID, &c.OrganisationID, &c.SubjectUserID, &c.ClientID, &c.RecordedByUserID,
		&c.Purpose, &c.Method, &c.WitnessName, &c.GuardianName, &c.GuardianRelationship,
		&c.Status, &c.GrantedAt, &c.ExpiresAt, &c.RevokedAt, &c.Notes,
		&c.WordingVersion, &c.WordingSHA256, &c.WordingSnapshot, &c.CreatedAt, &c.UpdatedAt,
	)
	return c, err
}

func scanRepresentativeRow(row pgx.Row) (RepresentativeRow, error) {
	var r RepresentativeRow
	err := row.Scan(
		&r.ID, &r.OrganisationID, &r.SubjectUserID, &r.RepresentativeUserID,
		&r.Purpose, &r.Status, &r.GrantedAt, &r.ExpiresAt, &r.RevokedAt,
		&r.ConsentRecordID, &r.CreatedAt, &r.UpdatedAt,
	)
	return r, err
}

func (h *Handler) openConsentRow(ctx context.Context, orgID string, c *ConsentRow) error {
	if h.crypto == nil {
		return nil
	}
	var err error
	if c.WordingSnapshot, err = h.crypto.OpenOptionalField(ctx, orgID, "consent_records", "wording_snapshot", c.ID, c.WordingSnapshot); err != nil {
		return err
	}
	if c.WitnessName, err = h.crypto.OpenOptionalField(ctx, orgID, "consent_records", "witness_name", c.ID, c.WitnessName); err != nil {
		return err
	}
	if c.GuardianName, err = h.crypto.OpenOptionalField(ctx, orgID, "consent_records", "guardian_name", c.ID, c.GuardianName); err != nil {
		return err
	}
	if c.Notes, err = h.crypto.OpenOptionalField(ctx, orgID, "consent_records", "notes", c.ID, c.Notes); err != nil {
		return err
	}
	return nil
}

func (h *Handler) refuseForeignConsentSubject(ctx context.Context, tc *db.TenantContext, subjectUserID *string, action string, resourceID *string, hasClientID bool) error {
	if !isApplicantOnlyRoleSet(tc.Roles) {
		return nil
	}
	if !hasClientID && subjectUserID != nil && *subjectUserID == tc.UserID {
		return nil
	}
	reason := "consent.subject_not_self"
	if h.pool != nil {
		_, _ = audit.RecordAudit(ctx, h.pool, audit.EventInput{
			Action:       action,
			ResourceType: "consent",
			ResourceID:   resourceID,
			Result:       audit.ResultDenied,
			Reason:       &reason,
		})
	}
	return db.ErrForbidden()
}

func (h *Handler) assertKnownAccount(ctx context.Context, scope *db.TenantScope, userID string) error {
	var id string
	err := scope.QueryRow(ctx, `
		SELECT u.id FROM users u
		WHERE u.id = $1
		  AND (
		    EXISTS (SELECT 1 FROM memberships m WHERE m.organisation_id = $2 AND m.user_id = u.id)
		    OR EXISTS (SELECT 1 FROM applications a WHERE a.organisation_id = $2 AND a.applicant_user_id = u.id AND a.deleted_at IS NULL)
		    OR EXISTS (SELECT 1 FROM clients c WHERE c.organisation_id = $2 AND c.linked_user_id = u.id AND c.deleted_at IS NULL)
		  )
		LIMIT 1
	`, userID, scope.OrgID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.ErrForbidden()
	}
	return err
}

func (h *Handler) assertTenantClient(ctx context.Context, scope *db.TenantScope, clientID string) error {
	var id string
	err := scope.QueryRow(ctx, `
		SELECT id FROM clients
		WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL
		LIMIT 1
	`, scope.OrgID, clientID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.ErrForbidden()
	}
	return err
}

func extractConsentWordingMeta(raw []byte) (version *string, digest *string, snapshotPlain *string) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil, nil
	}
	snap := string(trimmed)
	snapshotPlain = &snap

	var obj map[string]any
	if err := json.Unmarshal(trimmed, &obj); err == nil && obj != nil {
		if rv, ok := obj["version"]; ok && rv != nil {
			switch v := rv.(type) {
			case string:
				t := strings.TrimSpace(v)
				if t != "" {
					if runes := []rune(t); len(runes) > 40 {
						t = string(runes[:40])
					}
					version = &t
				}
			case float64:
				if b, err := json.Marshal(v); err == nil {
					vs := string(b)
					version = &vs
				}
			}
		}
		if body, ok := obj["body"].(string); ok {
			var title *string
			if t, ok := obj["title"].(string); ok {
				title = &t
			}
			type canon struct {
				Title   *string `json:"title"`
				Version *string `json:"version"`
				Body    string  `json:"body"`
			}
			var buf bytes.Buffer
			enc := json.NewEncoder(&buf)
			enc.SetEscapeHTML(false)
			_ = enc.Encode(canon{Title: title, Version: version, Body: body})
			sum := sha256.Sum256(bytes.TrimSuffix(buf.Bytes(), []byte("\n")))
			hexStr := hex.EncodeToString(sum[:])
			return version, &hexStr, snapshotPlain
		}
	}
	hashInput := trimmed
	var compact bytes.Buffer
	if err := json.Compact(&compact, trimmed); err == nil {
		hashInput = compact.Bytes()
	}
	sum := sha256.Sum256(hashInput)
	hexStr := hex.EncodeToString(sum[:])
	return version, &hexStr, snapshotPlain
}

// ListConsents lists consent records for a portal user in the active org.
func (h *Handler) ListConsents(ctx context.Context, subjectUserID string) ([]ConsentRow, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requireAnyPerm(tc,
		permissions.PermApplicationCreate,
		permissions.PermApplicationUpdateIntake,
		permissions.PermApplicationAssign,
		permissions.PermApplicationReadAny,
		permissions.PermApplicationReadAssigned,
	); err != nil {
		return nil, err
	}
	if err := h.refuseForeignConsentSubject(ctx, tc, &subjectUserID, "consent.viewed", nil, false); err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		return nil, err
	}
	rows, err := scope.Query(ctx, `
		SELECT id, organisation_id, subject_user_id, client_id, recorded_by_user_id,
		       purpose, method, witness_name, guardian_name, guardian_relationship,
		       status, granted_at, expires_at, revoked_at, notes,
		       wording_version, wording_sha256, wording_snapshot, created_at, updated_at
		FROM consent_records
		WHERE organisation_id = $1 AND subject_user_id = $2
		ORDER BY granted_at ASC
	`, scope.OrgID, subjectUserID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ConsentRow, 0)
	for rows.Next() {
		c, err := scanConsentRow(rows)
		if err != nil {
			return nil, err
		}
		if err := h.openConsentRow(ctx, scope.OrgID, &c); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ListConsentsForClient lists consent records for a non-account client record.
func (h *Handler) ListConsentsForClient(ctx context.Context, clientID string) ([]ConsentRow, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requireAnyPerm(tc,
		permissions.PermApplicationCreate,
		permissions.PermApplicationUpdateIntake,
		permissions.PermApplicationAssign,
		permissions.PermApplicationReadAny,
		permissions.PermApplicationReadAssigned,
	); err != nil {
		return nil, err
	}
	if err := h.refuseForeignConsentSubject(ctx, tc, nil, "consent.viewed", nil, true); err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		return nil, err
	}
	if err := h.assertTenantClient(ctx, scope, clientID); err != nil {
		return nil, err
	}
	rows, err := scope.Query(ctx, `
		SELECT id, organisation_id, subject_user_id, client_id, recorded_by_user_id,
		       purpose, method, witness_name, guardian_name, guardian_relationship,
		       status, granted_at, expires_at, revoked_at, notes,
		       wording_version, wording_sha256, wording_snapshot, created_at, updated_at
		FROM consent_records
		WHERE organisation_id = $1 AND client_id = $2
		ORDER BY granted_at ASC
	`, scope.OrgID, clientID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ConsentRow, 0)
	for rows.Next() {
		c, err := scanConsentRow(rows)
		if err != nil {
			return nil, err
		}
		if err := h.openConsentRow(ctx, scope.OrgID, &c); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ListRepresentativeAuthorisations lists all representative authorisations in the org.
func (h *Handler) ListRepresentativeAuthorisations(ctx context.Context) ([]RepresentativeRow, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requireAnyPerm(tc, permissions.PermApplicationUpdateIntake, permissions.PermApplicationAssign); err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		return nil, err
	}
	rows, err := scope.Query(ctx, `
		SELECT id, organisation_id, subject_user_id, representative_user_id,
		       purpose, status, granted_at, expires_at, revoked_at,
		       consent_record_id, created_at, updated_at
		FROM representative_authorisations
		WHERE organisation_id = $1
		ORDER BY created_at DESC
	`, scope.OrgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]RepresentativeRow, 0)
	for rows.Next() {
		r, err := scanRepresentativeRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (h *Handler) handleListConsents(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	subject := q.Get("subject")
	client := q.Get("client")
	if (subject != "" && client != "") || (subject == "" && client == "") {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	if subject != "" {
		if !db.IsUUID(subject) {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		rows, err := h.ListConsents(r.Context(), subject)
		if err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		middleware.WriteJSON(w, http.StatusOK, map[string]any{"consents": rows})
		return
	}
	if !db.IsUUID(client) {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	rows, err := h.ListConsentsForClient(r.Context(), client)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"consents": rows})
}

func (h *Handler) handleRecordConsent(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := requireAnyPerm(tc,
		permissions.PermApplicationCreate,
		permissions.PermApplicationUpdateIntake,
		permissions.PermApplicationAssign,
	); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	var body struct {
		SubjectUserID        *string         `json:"subjectUserId"`
		ClientID             *string         `json:"clientId"`
		Purpose              string          `json:"purpose"`
		Method               *string         `json:"method"`
		WitnessName          *string         `json:"witnessName"`
		GuardianName         *string         `json:"guardianName"`
		GuardianRelationship *string         `json:"guardianRelationship"`
		ExpiresAt            json.RawMessage `json:"expiresAt"`
		Notes                *string         `json:"notes"`
	}
	if err := decodeJSON(r, &body); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	purpose := strings.TrimSpace(body.Purpose)
	if purpose == "" || utf8.RuneCountInString(purpose) > 200 {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	if body.SubjectUserID != nil && !db.IsUUID(*body.SubjectUserID) {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	if body.ClientID != nil && !db.IsUUID(*body.ClientID) {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	hasSubject := body.SubjectUserID != nil
	hasClient := body.ClientID != nil
	if !hasSubject && !hasClient {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}

	method := "staff_recorded"
	if isApplicantOnlyRoleSet(tc.Roles) {
		method = "online_portal"
	}
	if body.Method != nil && *body.Method != "" {
		if !validConsentMethods[*body.Method] {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		method = *body.Method
	}

	var witnessName, guardianName, guardianRel, notes *string
	if body.WitnessName != nil {
		v := strings.TrimSpace(*body.WitnessName)
		if v == "" || utf8.RuneCountInString(v) > 200 {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		witnessName = &v
	}
	if body.GuardianName != nil {
		v := strings.TrimSpace(*body.GuardianName)
		if v == "" || utf8.RuneCountInString(v) > 200 {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		guardianName = &v
	}
	if body.GuardianRelationship != nil && *body.GuardianRelationship != "" {
		if !validGuardianRelationships[*body.GuardianRelationship] {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		v := *body.GuardianRelationship
		guardianRel = &v
	}
	if method == "verbal_witnessed" && witnessName == nil {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	if method == "guardian_representative" && (guardianName == nil || guardianRel == nil) {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	if body.Notes != nil {
		v := strings.TrimSpace(*body.Notes)
		if utf8.RuneCountInString(v) > 2000 {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		notes = &v
	}
	expiresAt, ok := parseFlexTime(body.ExpiresAt)
	if !ok {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}

	if err := h.refuseForeignConsentSubject(ctx, tc, body.SubjectUserID, "consent.recorded", nil, hasClient); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if hasSubject && *body.SubjectUserID != tc.UserID {
		if err := h.assertKnownAccount(ctx, scope, *body.SubjectUserID); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
	}
	if hasClient {
		if err := h.assertTenantClient(ctx, scope, *body.ClientID); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
	}

	var wordingRaw []byte
	_ = scope.QueryRow(ctx, `SELECT consent_wording FROM organisation_settings WHERE organisation_id = $1 LIMIT 1`, scope.OrgID).Scan(&wordingRaw)
	wordingVer, wordingSHA, snapshotPlain := extractConsentWordingMeta(wordingRaw)

	id := db.NewUUIDv7()
	sealedSnapshot, sealedWitness, sealedGuardian, sealedNotes := snapshotPlain, witnessName, guardianName, notes
	if h.crypto != nil {
		if sealedSnapshot, err = h.crypto.SealOptionalField(ctx, scope.OrgID, "consent_records", "wording_snapshot", id, snapshotPlain); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		if sealedWitness, err = h.crypto.SealOptionalField(ctx, scope.OrgID, "consent_records", "witness_name", id, witnessName); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		if sealedGuardian, err = h.crypto.SealOptionalField(ctx, scope.OrgID, "consent_records", "guardian_name", id, guardianName); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		if sealedNotes, err = h.crypto.SealOptionalField(ctx, scope.OrgID, "consent_records", "notes", id, notes); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	row, err := scanConsentRow(tx.QueryRow(ctx, `
		INSERT INTO consent_records (
			id, organisation_id, subject_user_id, client_id, recorded_by_user_id,
			purpose, method, witness_name, guardian_name, guardian_relationship,
			status, expires_at, notes, wording_version, wording_sha256, wording_snapshot
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, 'granted', $11, $12, $13, $14, $15)
		RETURNING id, organisation_id, subject_user_id, client_id, recorded_by_user_id,
		          purpose, method, witness_name, guardian_name, guardian_relationship,
		          status, granted_at, expires_at, revoked_at, notes,
		          wording_version, wording_sha256, wording_snapshot, created_at, updated_at
	`, id, scope.OrgID, body.SubjectUserID, body.ClientID, tc.UserID,
		purpose, method, sealedWitness, sealedGuardian, guardianRel,
		expiresAt, sealedNotes, wordingVer, wordingSHA, sealedSnapshot))
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "consent.recorded",
		ResourceType: "consent",
		ResourceID:   &row.ID,
		Result:       audit.ResultSuccess,
		After: &audit.MetaInput{
			Data: map[string]any{
				"method":               method,
				"wordingVersion":       wordingVer,
				"wordingSha256":        wordingSHA,
				"guardianRelationship": guardianRel,
				"hasClient":            hasClient,
			},
			Allow: []string{"method", "wordingVersion", "wordingSha256", "guardianRelationship", "hasClient"},
		},
	}); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := h.openConsentRow(ctx, scope.OrgID, &row); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusCreated, map[string]any{"consent": row})
}

func (h *Handler) handleWithdrawConsent(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := requireAnyPerm(tc,
		permissions.PermApplicationCreate,
		permissions.PermApplicationUpdateIntake,
		permissions.PermApplicationAssign,
	); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	id := chi.URLParam(r, "id")
	if !db.IsUUID(id) {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if isApplicantOnlyRoleSet(tc.Roles) {
		var ownerID *string
		_ = scope.QueryRow(ctx, `
			SELECT subject_user_id FROM consent_records
			WHERE organisation_id = $1 AND id = $2 LIMIT 1
		`, scope.OrgID, id).Scan(&ownerID)
		if err := h.refuseForeignConsentSubject(ctx, tc, ownerID, "consent.withdrawn", &id, false); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	now := h.now()
	tag, err := tx.Exec(ctx, `
		UPDATE consent_records
		SET status = 'withdrawn', revoked_at = $1, updated_at = now()
		WHERE organisation_id = $2 AND id = $3 AND status <> 'withdrawn'
	`, now, scope.OrgID, id)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		var exists bool
		_ = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM consent_records WHERE organisation_id = $1 AND id = $2)`, scope.OrgID, id).Scan(&exists)
		if !exists {
			middleware.WriteError(w, r, db.ErrForbidden())
			return
		}
		_ = tx.Commit(ctx)
		middleware.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}

	repRows, err := tx.Query(ctx, `
		UPDATE representative_authorisations
		SET status = 'revoked', revoked_at = $1, updated_at = now()
		WHERE organisation_id = $2 AND consent_record_id = $3 AND status IN ('pending', 'active')
		RETURNING id
	`, now, scope.OrgID, id)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	var revokedRepIDs []string
	for repRows.Next() {
		var repID string
		if err := repRows.Scan(&repID); err != nil {
			repRows.Close()
			middleware.WriteError(w, r, err)
			return
		}
		revokedRepIDs = append(revokedRepIDs, repID)
	}
	repRows.Close()
	if err := repRows.Err(); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "consent.withdrawn",
		ResourceType: "consent",
		ResourceID:   &id,
		Result:       audit.ResultSuccess,
		After: &audit.MetaInput{
			Data:  map[string]any{"revokedRepresentativeCount": len(revokedRepIDs)},
			Allow: []string{"revokedRepresentativeCount"},
		},
	}); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	reason := "consent.withdrawn"
	for _, repID := range revokedRepIDs {
		rid := repID
		if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
			Action:       "representative.revoked",
			ResourceType: "representative_authorisation",
			ResourceID:   &rid,
			Result:       audit.ResultSuccess,
			Reason:       &reason,
		}); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
	}
	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (h *Handler) handleListRepresentatives(w http.ResponseWriter, r *http.Request) {
	list, err := h.ListRepresentativeAuthorisations(r.Context())
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"authorisations": list})
}

func (h *Handler) handleRequestRepresentative(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := requireAnyPerm(tc,
		permissions.PermApplicationCreate,
		permissions.PermApplicationUpdateIntake,
		permissions.PermApplicationAssign,
	); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	var body struct {
		SubjectUserID        string          `json:"subjectUserId"`
		RepresentativeUserID string          `json:"representativeUserId"`
		Purpose              string          `json:"purpose"`
		ConsentRecordID      string          `json:"consentRecordId"`
		ExpiresAt            json.RawMessage `json:"expiresAt"`
	}
	if err := decodeJSON(r, &body); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	purpose := strings.TrimSpace(body.Purpose)
	if !db.IsUUID(body.SubjectUserID) || !db.IsUUID(body.RepresentativeUserID) ||
		!db.IsUUID(body.ConsentRecordID) || purpose == "" || utf8.RuneCountInString(purpose) > 500 {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	expiresAt, ok := parseFlexTime(body.ExpiresAt)
	if !ok {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	if expiresAt != nil && !expiresAt.After(h.now()) {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	if body.SubjectUserID == body.RepresentativeUserID {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if isApplicantOnlyRoleSet(tc.Roles) && body.SubjectUserID != tc.UserID {
		reason := "representative.subject_not_self"
		if h.pool != nil {
			_, _ = audit.RecordAudit(ctx, h.pool, audit.EventInput{
				Action:       "representative.requested",
				ResourceType: "representative_authorisation",
				Result:       audit.ResultDenied,
				Reason:       &reason,
			})
		}
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	// Must have a valid LIVE granted consent record in consent_records.
	var liveID string
	err = scope.QueryRow(ctx, `
		SELECT id FROM consent_records
		WHERE organisation_id = $1
		  AND id = $2
		  AND subject_user_id = $3
		  AND purpose = 'representative-access'
		  AND status = 'granted'
		  AND revoked_at IS NULL
		  AND (expires_at IS NULL OR expires_at > $4)
		LIMIT 1
	`, scope.OrgID, body.ConsentRecordID, body.SubjectUserID, h.now()).Scan(&liveID)
	if errors.Is(err, pgx.ErrNoRows) {
		reason := "representative.no_live_consent"
		_, _ = audit.RecordAudit(ctx, h.pool, audit.EventInput{
			Action:       "representative.requested",
			ResourceType: "representative_authorisation",
			Result:       audit.ResultDenied,
			Reason:       &reason,
		})
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if err := h.assertKnownAccount(ctx, scope, body.RepresentativeUserID); err != nil {
		reason := "representative.unknown_account"
		_, _ = audit.RecordAudit(ctx, h.pool, audit.EventInput{
			Action:       "representative.requested",
			ResourceType: "representative_authorisation",
			Result:       audit.ResultDenied,
			Reason:       &reason,
		})
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	row, err := scanRepresentativeRow(tx.QueryRow(ctx, `
		INSERT INTO representative_authorisations (
			id, organisation_id, subject_user_id, representative_user_id,
			purpose, status, expires_at, consent_record_id
		) VALUES ($1, $2, $3, $4, $5, 'pending', $6, $7)
		RETURNING id, organisation_id, subject_user_id, representative_user_id,
		          purpose, status, granted_at, expires_at, revoked_at,
		          consent_record_id, created_at, updated_at
	`, db.NewUUIDv7(), scope.OrgID, body.SubjectUserID, body.RepresentativeUserID, purpose, expiresAt, body.ConsentRecordID))
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "representative.requested",
		ResourceType: "representative_authorisation",
		ResourceID:   &row.ID,
		Result:       audit.ResultSuccess,
	}); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusCreated, map[string]any{"authorisation": row})
}

func (h *Handler) handlePatchRepresentative(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := requireAnyPerm(tc,
		permissions.PermApplicationCreate,
		permissions.PermApplicationUpdateIntake,
		permissions.PermApplicationAssign,
	); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	id := chi.URLParam(r, "id")
	var body struct {
		Operation string `json:"operation"`
	}
	if err := decodeJSON(r, &body); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if body.Operation != "activate" && body.Operation != "revoke" {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	if !db.IsUUID(id) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if body.Operation == "revoke" {
		if isApplicantOnlyRoleSet(tc.Roles) {
			var subj string
			err := scope.QueryRow(ctx, `
				SELECT subject_user_id FROM representative_authorisations
				WHERE organisation_id = $1 AND id = $2 LIMIT 1
			`, scope.OrgID, id).Scan(&subj)
			if err != nil || subj != tc.UserID {
				reason := "representative.subject_not_self"
				_, _ = audit.RecordAudit(ctx, h.pool, audit.EventInput{
					Action:       "representative.revoked",
					ResourceType: "representative_authorisation",
					ResourceID:   &id,
					Result:       audit.ResultDenied,
					Reason:       &reason,
				})
				middleware.WriteError(w, r, db.ErrForbidden())
				return
			}
		}
		tx, err := scope.Begin(ctx)
		if err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()
		row, err := scanRepresentativeRow(tx.QueryRow(ctx, `
			UPDATE representative_authorisations
			SET status = 'revoked', revoked_at = $1, updated_at = now()
			WHERE organisation_id = $2 AND id = $3 AND status <> 'revoked'
			RETURNING id, organisation_id, subject_user_id, representative_user_id,
			          purpose, status, granted_at, expires_at, revoked_at,
			          consent_record_id, created_at, updated_at
		`, h.now(), scope.OrgID, id))
		if errors.Is(err, pgx.ErrNoRows) {
			row, err = scanRepresentativeRow(tx.QueryRow(ctx, `
				SELECT id, organisation_id, subject_user_id, representative_user_id,
				       purpose, status, granted_at, expires_at, revoked_at,
				       consent_record_id, created_at, updated_at
				FROM representative_authorisations
				WHERE organisation_id = $1 AND id = $2 LIMIT 1
			`, scope.OrgID, id))
			if errors.Is(err, pgx.ErrNoRows) {
				middleware.WriteError(w, r, db.ErrForbidden())
				return
			}
			if err != nil {
				middleware.WriteError(w, r, err)
				return
			}
			_ = tx.Commit(ctx)
			middleware.WriteJSON(w, http.StatusOK, map[string]any{"authorisation": row})
			return
		}
		if err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
			Action:       "representative.revoked",
			ResourceType: "representative_authorisation",
			ResourceID:   &id,
			Result:       audit.ResultSuccess,
		}); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		if err := tx.Commit(ctx); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		middleware.WriteJSON(w, http.StatusOK, map[string]any{"authorisation": row})
		return
	}

	// Activate path.
	existing, err := scanRepresentativeRow(scope.QueryRow(ctx, `
		SELECT id, organisation_id, subject_user_id, representative_user_id,
		       purpose, status, granted_at, expires_at, revoked_at,
		       consent_record_id, created_at, updated_at
		FROM representative_authorisations
		WHERE organisation_id = $1 AND id = $2 LIMIT 1
	`, scope.OrgID, id))
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && existing.Status != "pending") {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if isApplicantOnlyRoleSet(tc.Roles) && existing.SubjectUserID != tc.UserID {
		reason := "representative.subject_not_self"
		_, _ = audit.RecordAudit(ctx, h.pool, audit.EventInput{
			Action:       "representative.activated",
			ResourceType: "representative_authorisation",
			ResourceID:   &id,
			Result:       audit.ResultDenied,
			Reason:       &reason,
		})
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if existing.ExpiresAt != nil && !existing.ExpiresAt.After(h.now()) {
		reason := "representative.expired"
		_, _ = audit.RecordAudit(ctx, h.pool, audit.EventInput{
			Action:       "representative.activated",
			ResourceType: "representative_authorisation",
			ResourceID:   &id,
			Result:       audit.ResultDenied,
			Reason:       &reason,
		})
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if existing.ConsentRecordID == nil {
		reason := "representative.consent_lapsed"
		_, _ = audit.RecordAudit(ctx, h.pool, audit.EventInput{
			Action:       "representative.activated",
			ResourceType: "representative_authorisation",
			ResourceID:   &id,
			Result:       audit.ResultDenied,
			Reason:       &reason,
		})
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if err := h.assertKnownAccount(ctx, scope, existing.RepresentativeUserID); err != nil {
		reason := "representative.unknown_account"
		_, _ = audit.RecordAudit(ctx, h.pool, audit.EventInput{
			Action:       "representative.activated",
			ResourceType: "representative_authorisation",
			ResourceID:   &id,
			Result:       audit.ResultDenied,
			Reason:       &reason,
		})
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	now := h.now()
	var (
		cRevokedAt *time.Time
		cExpiresAt *time.Time
	)
	err = tx.QueryRow(ctx, `
		SELECT revoked_at, expires_at FROM consent_records
		WHERE organisation_id = $1 AND id = $2 AND subject_user_id = $3
		  AND purpose = 'representative-access' AND status = 'granted'
		FOR UPDATE
	`, scope.OrgID, *existing.ConsentRecordID, existing.SubjectUserID).Scan(&cRevokedAt, &cExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && (cRevokedAt != nil || (cExpiresAt != nil && !cExpiresAt.After(now)))) {
		_ = tx.Rollback(ctx)
		reason := "representative.consent_lapsed"
		_, _ = audit.RecordAudit(ctx, h.pool, audit.EventInput{
			Action:       "representative.activated",
			ResourceType: "representative_authorisation",
			ResourceID:   &id,
			Result:       audit.ResultDenied,
			Reason:       &reason,
		})
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	row, err := scanRepresentativeRow(tx.QueryRow(ctx, `
		UPDATE representative_authorisations
		SET status = 'active', granted_at = $1, updated_at = now()
		WHERE organisation_id = $2 AND id = $3 AND status = 'pending'
		  AND (expires_at IS NULL OR expires_at > $1)
		RETURNING id, organisation_id, subject_user_id, representative_user_id,
		          purpose, status, granted_at, expires_at, revoked_at,
		          consent_record_id, created_at, updated_at
	`, now, scope.OrgID, id))
	if errors.Is(err, pgx.ErrNoRows) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "representative.activated",
		ResourceType: "representative_authorisation",
		ResourceID:   &id,
		Result:       audit.ResultSuccess,
	}); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"authorisation": row})
}
