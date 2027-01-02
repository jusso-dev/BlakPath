package correspondence

import (
	"context"
	"encoding/json"
	"errors"
	"net/mail"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	"github.com/jusso-dev/BlakPath/backend/internal/crypto"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/pdf"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
	"github.com/jusso-dev/BlakPath/backend/internal/storage"
)

var (
	templateReadPerms = []string{
		string(permissions.PermCorrespondenceManageTemplates),
		string(permissions.PermCorrespondenceSend),
	}
	caseLetterReadPerms = []string{
		string(permissions.PermCorrespondenceSend),
		string(permissions.PermApplicationReadAny),
		string(permissions.PermApplicationReadAssigned),
	}
	operationalOrgStatuses = map[string]bool{
		"draft":      true,
		"onboarding": true,
		"active":     true,
	}
)

func hasAnyPerm(tc *db.TenantContext, perms ...string) bool {
	if tc == nil {
		return false
	}
	for _, p := range perms {
		if tc.HasPermission(p) {
			return true
		}
	}
	return false
}

func assertKnownMerge(tmpl string) error {
	if bad := UnknownMergeFields(tmpl); len(bad) > 0 {
		return newCorrespondenceError("unknown_merge_field", bad[0])
	}
	return nil
}

func (h *Handler) openTemplate(ctx context.Context, orgID string, t *Template) error {
	if h.Crypto == nil {
		return nil
	}
	var err error
	if t.SubjectTemplate, err = h.Crypto.OpenField(ctx, orgID, "correspondence_templates", "subject_template", t.ID, t.SubjectTemplate); err != nil {
		return err
	}
	if t.BodyTemplate, err = h.Crypto.OpenField(ctx, orgID, "correspondence_templates", "body_template", t.ID, t.BodyTemplate); err != nil {
		return err
	}
	return nil
}

func (h *Handler) openItem(ctx context.Context, orgID string, item *CorrespondenceItem) error {
	if h.Crypto == nil {
		return nil
	}
	var err error
	if item.SubjectTemplate, err = h.Crypto.OpenField(ctx, orgID, "correspondence_items", "subject_template", item.ID, item.SubjectTemplate); err != nil {
		return err
	}
	if item.BodyTemplate, err = h.Crypto.OpenField(ctx, orgID, "correspondence_items", "body_template", item.ID, item.BodyTemplate); err != nil {
		return err
	}
	if item.RenderedSubject, err = h.Crypto.OpenOptionalField(ctx, orgID, "correspondence_items", "rendered_subject", item.ID, item.RenderedSubject); err != nil {
		return err
	}
	if item.RenderedBody, err = h.Crypto.OpenOptionalField(ctx, orgID, "correspondence_items", "rendered_body", item.ID, item.RenderedBody); err != nil {
		return err
	}
	if item.RecipientName, err = h.Crypto.OpenOptionalField(ctx, orgID, "correspondence_items", "recipient_name", item.ID, item.RecipientName); err != nil {
		return err
	}
	if item.RecipientEmail, err = h.Crypto.OpenOptionalField(ctx, orgID, "correspondence_items", "recipient_email", item.ID, item.RecipientEmail); err != nil {
		return err
	}
	return nil
}

func (h *Handler) loadOrgName(ctx context.Context, orgID string) (string, string, error) {
	var legalName, status string
	var tradingName *string
	err := h.Pool.QueryRow(ctx,
		`SELECT legal_name, trading_name, status FROM organisations WHERE id = $1 LIMIT 1`,
		orgID,
	).Scan(&legalName, &tradingName, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", db.ErrForbidden()
	}
	if err != nil {
		return "", "", err
	}
	name := legalName
	if tradingName != nil && strings.TrimSpace(*tradingName) != "" {
		name = strings.TrimSpace(*tradingName)
	}
	return name, status, nil
}

func (h *Handler) templateNameTaken(ctx context.Context, scope *db.TenantScope, name, exceptID string) (bool, error) {
	var id string
	err := scope.QueryRow(ctx,
		`SELECT id FROM correspondence_templates
		 WHERE organisation_id = $1 AND name = $2
		 LIMIT 1`,
		scope.OrgID, name,
	).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return id != exceptID, nil
}

// ListTemplates returns all templates for the active organisation with sealed text opened.
func (h *Handler) ListTemplates(ctx context.Context) ([]Template, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if !hasAnyPerm(tc, templateReadPerms...) {
		return nil, db.ErrForbidden()
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	rows, err := scope.Query(ctx,
		`SELECT id, organisation_id, name, kind, subject_template, body_template,
		        active, created_by_user_id, created_at, updated_at
		 FROM correspondence_templates
		 WHERE organisation_id = $1
		 ORDER BY created_at DESC`,
		scope.OrgID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]Template, 0)
	for rows.Next() {
		var t Template
		if err := rows.Scan(
			&t.ID, &t.OrganisationID, &t.Name, &t.Kind, &t.SubjectTemplate,
			&t.BodyTemplate, &t.Active, &t.CreatedByUserID, &t.CreatedAt, &t.UpdatedAt,
		); err != nil {
			return nil, err
		}
		if err := h.openTemplate(ctx, scope.OrgID, &t); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// CreateTemplate creates a tenant correspondence template with sealed subject and body.
func (h *Handler) CreateTemplate(ctx context.Context, input CreateTemplateInput) (*Template, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if !tc.HasPermission(string(permissions.PermCorrespondenceManageTemplates)) {
		return nil, db.ErrForbidden()
	}
	name := strings.TrimSpace(input.Name)
	subj := strings.TrimSpace(input.SubjectTemplate)
	body := strings.TrimSpace(input.BodyTemplate)
	if name == "" || utf8.RuneCountInString(name) > 120 || !validKinds[input.Kind] ||
		subj == "" || utf8.RuneCountInString(subj) > 200 || body == "" || utf8.RuneCountInString(body) > 20000 {
		return nil, db.ErrValidation("Invalid request")
	}
	if err := assertKnownMerge(subj); err != nil {
		return nil, err
	}
	if err := assertKnownMerge(body); err != nil {
		return nil, err
	}

	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	taken, err := h.templateNameTaken(ctx, scope, name, "")
	if err != nil {
		return nil, err
	}
	if taken {
		return nil, newCorrespondenceError("duplicate_template_name")
	}

	id := db.NewUUIDv7()
	sealedSubj, sealedBody := subj, body
	if h.Crypto != nil {
		if sealedSubj, err = h.Crypto.SealField(ctx, scope.OrgID, "correspondence_templates", "subject_template", id, subj); err != nil {
			return nil, err
		}
		if sealedBody, err = h.Crypto.SealField(ctx, scope.OrgID, "correspondence_templates", "body_template", id, body); err != nil {
			return nil, err
		}
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var t Template
	err = tx.QueryRow(ctx,
		`INSERT INTO correspondence_templates (
			id, organisation_id, name, kind, subject_template, body_template, active, created_by_user_id
		) VALUES ($1, $2, $3, $4, $5, $6, true, $7)
		RETURNING id, organisation_id, name, kind, subject_template, body_template,
		          active, created_by_user_id, created_at, updated_at`,
		id, scope.OrgID, name, input.Kind, sealedSubj, sealedBody, tc.UserID,
	).Scan(&t.ID, &t.OrganisationID, &t.Name, &t.Kind, &t.SubjectTemplate,
		&t.BodyTemplate, &t.Active, &t.CreatedByUserID, &t.CreatedAt, &t.UpdatedAt)
	if err != nil {
		return nil, err
	}

	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "correspondence.template_created",
		ResourceType: "correspondence_template",
		ResourceID:   &t.ID,
		Result:       audit.ResultSuccess,
		After:        &audit.MetaInput{Data: map[string]any{"kind": t.Kind}, Allow: []string{"kind"}},
	}); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	t.SubjectTemplate = subj
	t.BodyTemplate = body
	return &t, nil
}

// UpdateTemplate edits a template with optional optimistic concurrency check (seenRevision).
func (h *Handler) UpdateTemplate(ctx context.Context, templateID string, input UpdateTemplateInput) (*Template, string, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, "", err
	}
	if !tc.HasPermission(string(permissions.PermCorrespondenceManageTemplates)) {
		return nil, "", db.ErrForbidden()
	}
	if !db.IsUUID(templateID) {
		return nil, "", db.ErrForbidden()
	}
	if input.Name == nil && input.SubjectTemplate == nil && input.BodyTemplate == nil && input.Active == nil {
		return nil, "", db.ErrValidation("Provide at least one field to update.")
	}
	var nextName *string
	if input.Name != nil {
		s := strings.TrimSpace(*input.Name)
		if s == "" || utf8.RuneCountInString(s) > 120 {
			return nil, "", db.ErrValidation("Invalid request")
		}
		nextName = &s
	}
	var nextSubj *string
	if input.SubjectTemplate != nil {
		s := strings.TrimSpace(*input.SubjectTemplate)
		if s == "" || utf8.RuneCountInString(s) > 200 {
			return nil, "", db.ErrValidation("Invalid request")
		}
		if err := assertKnownMerge(s); err != nil {
			return nil, "", err
		}
		nextSubj = &s
	}
	var nextBody *string
	if input.BodyTemplate != nil {
		s := strings.TrimSpace(*input.BodyTemplate)
		if s == "" || utf8.RuneCountInString(s) > 20000 {
			return nil, "", db.ErrValidation("Invalid request")
		}
		if err := assertKnownMerge(s); err != nil {
			return nil, "", err
		}
		nextBody = &s
	}

	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, "", err
	}
	var existing Template
	err = scope.QueryRow(ctx,
		`SELECT id, organisation_id, name, kind, subject_template, body_template,
		        active, created_by_user_id, created_at, updated_at
		 FROM correspondence_templates
		 WHERE organisation_id = $1 AND id = $2
		 LIMIT 1`,
		scope.OrgID, templateID,
	).Scan(&existing.ID, &existing.OrganisationID, &existing.Name, &existing.Kind,
		&existing.SubjectTemplate, &existing.BodyTemplate, &existing.Active,
		&existing.CreatedByUserID, &existing.CreatedAt, &existing.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", db.ErrForbidden()
	}
	if err != nil {
		return nil, "", err
	}

	rawExistingSubj := existing.SubjectTemplate
	rawExistingBody := existing.BodyTemplate

	opened := existing
	if err := h.openTemplate(ctx, scope.OrgID, &opened); err != nil {
		return nil, "", err
	}

	changedElsewhere := "Someone else changed this template after you opened it."
	if input.SeenRevision != nil {
		if *input.SeenRevision != TemplateRevision(opened.Name, opened.SubjectTemplate, opened.BodyTemplate, opened.Active) {
			return nil, "", db.ErrConcurrencyConflict(changedElsewhere)
		}
	}
	if nextName != nil {
		taken, err := h.templateNameTaken(ctx, scope, *nextName, templateID)
		if err != nil {
			return nil, "", err
		}
		if taken {
			return nil, "", newCorrespondenceError("duplicate_template_name")
		}
	}

	finalName := existing.Name
	if nextName != nil {
		finalName = *nextName
	}
	finalActive := existing.Active
	if input.Active != nil {
		finalActive = *input.Active
	}
	finalSubjPlain := opened.SubjectTemplate
	finalSubjStored := rawExistingSubj
	if nextSubj != nil {
		finalSubjPlain = *nextSubj
		finalSubjStored = *nextSubj
		if h.Crypto != nil {
			if finalSubjStored, err = h.Crypto.SealField(ctx, scope.OrgID, "correspondence_templates", "subject_template", templateID, *nextSubj); err != nil {
				return nil, "", err
			}
		}
	}
	finalBodyPlain := opened.BodyTemplate
	finalBodyStored := rawExistingBody
	if nextBody != nil {
		finalBodyPlain = *nextBody
		finalBodyStored = *nextBody
		if h.Crypto != nil {
			if finalBodyStored, err = h.Crypto.SealField(ctx, scope.OrgID, "correspondence_templates", "body_template", templateID, *nextBody); err != nil {
				return nil, "", err
			}
		}
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var saved Template
	err = tx.QueryRow(ctx,
		`UPDATE correspondence_templates
		 SET name = $1, subject_template = $2, body_template = $3, active = $4, updated_at = now()
		 WHERE organisation_id = $5 AND id = $6
		   AND name = $7 AND subject_template = $8 AND body_template = $9 AND active = $10
		 RETURNING id, organisation_id, name, kind, subject_template, body_template,
		           active, created_by_user_id, created_at, updated_at`,
		finalName, finalSubjStored, finalBodyStored, finalActive,
		scope.OrgID, templateID,
		existing.Name, rawExistingSubj, rawExistingBody, existing.Active,
	).Scan(&saved.ID, &saved.OrganisationID, &saved.Name, &saved.Kind, &saved.SubjectTemplate,
		&saved.BodyTemplate, &saved.Active, &saved.CreatedByUserID, &saved.CreatedAt, &saved.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", db.ErrConcurrencyConflict(changedElsewhere)
	}
	if err != nil {
		return nil, "", err
	}

	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "correspondence.template_updated",
		ResourceType: "correspondence_template",
		ResourceID:   &saved.ID,
		Result:       audit.ResultSuccess,
		After:        &audit.MetaInput{Data: map[string]any{"kind": saved.Kind, "active": saved.Active}, Allow: []string{"kind", "active"}},
	}); err != nil {
		return nil, "", err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, "", err
	}
	saved.SubjectTemplate = finalSubjPlain
	saved.BodyTemplate = finalBodyPlain
	rev := TemplateRevision(saved.Name, saved.SubjectTemplate, saved.BodyTemplate, saved.Active)
	return &saved, rev, nil
}

// SeedStarterTemplates idempotently inserts any built-in starter templates not already present by name.
func (h *Handler) SeedStarterTemplates(ctx context.Context) ([]Template, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if !tc.HasPermission(string(permissions.PermCorrespondenceManageTemplates)) {
		return nil, db.ErrForbidden()
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}

	created := make([]Template, 0)
	for _, st := range StarterTemplates {
		taken, err := h.templateNameTaken(ctx, scope, st.Name, "")
		if err != nil {
			return nil, err
		}
		if taken {
			continue
		}
		t, err := h.CreateTemplate(ctx, CreateTemplateInput{
			Name:            st.Name,
			Kind:            st.Kind,
			SubjectTemplate: st.SubjectTemplate,
			BodyTemplate:    st.BodyTemplate,
		})
		if err != nil {
			return nil, err
		}
		created = append(created, *t)
	}
	return created, nil
}

type loadedApp struct {
	ID                     string
	Reference              string
	ApplicantUserID        *string
	ApplicantName          string
	Intake                 map[string]any
	CommunicationsPausedAt *time.Time
}

func (h *Handler) loadReadableApp(ctx context.Context, scope *db.TenantScope, tc *db.TenantContext, appID string) (*loadedApp, error) {
	if !db.IsUUID(appID) {
		return nil, db.ErrForbidden()
	}
	var (
		app                   loadedApp
		storedName            string
		storedIntake          []byte
		currentAssigneeUserID *string
		clientID              *string
	)
	err := scope.QueryRow(ctx,
		`SELECT id, reference, applicant_user_id, applicant_name, intake,
		        current_assignee_user_id, client_id, communications_paused_at
		 FROM applications
		 WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL
		 LIMIT 1`,
		scope.OrgID, appID,
	).Scan(&app.ID, &app.Reference, &app.ApplicantUserID, &storedName, &storedIntake,
		&currentAssigneeUserID, &clientID, &app.CommunicationsPausedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, db.ErrForbidden()
	}
	if err != nil {
		return nil, err
	}

	readable := tc.HasPermission(string(permissions.PermApplicationReadAny))
	if !readable && tc.HasPermission(string(permissions.PermApplicationReadAssigned)) {
		if currentAssigneeUserID != nil && *currentAssigneeUserID == tc.UserID {
			readable = true
		} else {
			var assigned bool
			if err := scope.QueryRow(ctx,
				`SELECT EXISTS (
					SELECT 1 FROM application_assignments
					WHERE organisation_id = $1 AND application_id = $2
					  AND assignee_user_id = $3 AND status = 'active'
				)`,
				scope.OrgID, appID, tc.UserID,
			).Scan(&assigned); err == nil && assigned {
				readable = true
			}
			if !readable && clientID != nil && *clientID != "" {
				var inTeam bool
				if err := scope.QueryRow(ctx,
					`SELECT EXISTS (
						SELECT 1 FROM clients c
						INNER JOIN team_memberships tm
							ON tm.organisation_id = c.organisation_id AND tm.team_id = c.assigned_team_id
						WHERE c.organisation_id = $1 AND c.id = $2 AND c.deleted_at IS NULL
						  AND tm.user_id = $3
					)`,
					scope.OrgID, *clientID, tc.UserID,
				).Scan(&inTeam); err == nil && inTeam {
					readable = true
				}
			}
		}
	}
	if !readable {
		return nil, db.ErrForbidden()
	}

	app.ApplicantName = storedName
	if h.Crypto != nil {
		if app.ApplicantName, err = h.Crypto.OpenField(ctx, scope.OrgID, "applications", "applicant_name", appID, storedName); err != nil {
			return nil, err
		}
	}
	if len(storedIntake) > 0 && string(storedIntake) != "null" {
		if h.Crypto != nil {
			if err := h.Crypto.OpenJSON(ctx, scope.OrgID, "applications", "intake", appID, storedIntake, &app.Intake); err != nil {
				_ = json.Unmarshal(storedIntake, &app.Intake)
			}
		} else {
			_ = json.Unmarshal(storedIntake, &app.Intake)
		}
	}
	return &app, nil
}

const corrItemCols = `
	id, organisation_id, application_id, template_id, kind, channel, status,
	subject_template, body_template, rendered_subject, rendered_body,
	recipient_name, recipient_email, message_id, decision_id,
	evidence_request_id, certificate_id, due_at, portal_token_hash,
	portal_expires_at, pdf_object_key, sent_by_user_id, sent_at,
	created_by_user_id, created_at, updated_at`

func scanCorrItem(row pgx.Row) (CorrespondenceItem, error) {
	var c CorrespondenceItem
	err := row.Scan(
		&c.ID, &c.OrganisationID, &c.ApplicationID, &c.TemplateID, &c.Kind,
		&c.Channel, &c.Status, &c.SubjectTemplate, &c.BodyTemplate,
		&c.RenderedSubject, &c.RenderedBody, &c.RecipientName, &c.RecipientEmail,
		&c.MessageID, &c.DecisionID, &c.EvidenceRequestID, &c.CertificateID,
		&c.DueAt, &c.PortalTokenHash, &c.PortalExpiresAt, &c.PDFObjectKey,
		&c.SentByUserID, &c.SentAt, &c.CreatedByUserID, &c.CreatedAt, &c.UpdatedAt,
	)
	return c, err
}

// ListCorrespondence lists all case letters on an application for staff.
func (h *Handler) ListCorrespondence(ctx context.Context, applicationID string) ([]CorrespondenceItemView, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if !hasAnyPerm(tc, caseLetterReadPerms...) {
		return nil, db.ErrForbidden()
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	app, err := h.loadReadableApp(ctx, scope, tc, applicationID)
	if err != nil {
		return nil, err
	}

	rows, err := scope.Query(ctx,
		`SELECT `+corrItemCols+`
		 FROM correspondence_items
		 WHERE organisation_id = $1 AND application_id = $2
		 ORDER BY created_at DESC`,
		scope.OrgID, applicationID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := make([]CorrespondenceItem, 0)
	hasSentEmail := false
	for rows.Next() {
		item, err := scanCorrItem(rows)
		if err != nil {
			return nil, err
		}
		if err := h.openItem(ctx, scope.OrgID, &item); err != nil {
			return nil, err
		}
		if item.Channel == "email" && item.Status == "sent" && item.PortalExpiresAt != nil {
			hasSentEmail = true
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	var orgName string
	if hasSentEmail {
		orgName, _, err = h.loadOrgName(ctx, scope.OrgID)
		if err != nil {
			return nil, err
		}
	}

	views := make([]CorrespondenceItemView, len(items))
	for i, item := range items {
		var emailText *string
		if item.Channel == "email" && item.Status == "sent" && item.PortalExpiresAt != nil {
			var due *string
			if item.DueAt != nil {
				d := FormatCorrespondenceDate(*item.DueAt)
				due = &d
			}
			m := MinimiseEmail(item.Kind, orgName, app.Reference, "[secure link]", FormatCorrespondenceDate(*item.PortalExpiresAt), due)
			txt := m.Text
			emailText = &txt
		}
		views[i] = CorrespondenceItemView{
			CorrespondenceItem: item,
			EmailText:          emailText,
		}
	}
	return views, nil
}

type decisionFacts struct {
	ID           string
	Status       string
	FinalOutcome *string
	FinalisedAt  *time.Time
}

type evidenceFacts struct {
	ID          string
	Description string
	DueAt       *time.Time
}

type certFacts struct {
	ID           string
	Status       string
	Reference    string
	PDFObjectKey *string
}

func (h *Handler) loadDecisionFacts(ctx context.Context, scope *db.TenantScope, appID, decID string) (*decisionFacts, error) {
	var f decisionFacts
	var rowAppID string
	err := scope.QueryRow(ctx,
		`SELECT id, application_id, status, final_outcome, finalised_at
		 FROM decisions WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL LIMIT 1`,
		scope.OrgID, decID,
	).Scan(&f.ID, &rowAppID, &f.Status, &f.FinalOutcome, &f.FinalisedAt)
	if errors.Is(err, pgx.ErrNoRows) || rowAppID != appID {
		return nil, db.ErrForbidden()
	}
	if err != nil {
		return nil, err
	}
	return &f, nil
}

func (h *Handler) loadEvidenceFacts(ctx context.Context, scope *db.TenantScope, appID, reqID string) (*evidenceFacts, error) {
	var f evidenceFacts
	var rowAppID string
	err := scope.QueryRow(ctx,
		`SELECT id, application_id, description, due_at
		 FROM evidence_requests WHERE organisation_id = $1 AND id = $2 LIMIT 1`,
		scope.OrgID, reqID,
	).Scan(&f.ID, &rowAppID, &f.Description, &f.DueAt)
	if errors.Is(err, pgx.ErrNoRows) || rowAppID != appID {
		return nil, db.ErrForbidden()
	}
	if err != nil {
		return nil, err
	}
	return &f, nil
}

func (h *Handler) loadCertFacts(ctx context.Context, scope *db.TenantScope, appID, certID string) (*certFacts, error) {
	var f certFacts
	var rowAppID string
	err := scope.QueryRow(ctx,
		`SELECT id, application_id, status, reference, pdf_object_key
		 FROM certificates WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL LIMIT 1`,
		scope.OrgID, certID,
	).Scan(&f.ID, &rowAppID, &f.Status, &f.Reference, &f.PDFObjectKey)
	if errors.Is(err, pgx.ErrNoRows) || rowAppID != appID {
		return nil, db.ErrForbidden()
	}
	if err != nil {
		return nil, err
	}
	return &f, nil
}

func buildMergeValues(applicantName, appRef, orgName string, dec *decisionFacts, ev *evidenceFacts, cert *certFacts, portalURL string) map[string]string {
	vals := map[string]string{
		"applicant.name":        applicantName,
		"application.reference": appRef,
		"organisation.name":     orgName,
		"decision.outcome":      "",
		"decision.finalised_on": "",
		"evidence.due_date":     "",
		"evidence.summary":      "",
		"certificate.reference": "",
		"portal.url":            portalURL,
	}
	if dec != nil {
		vals["decision.outcome"] = OutcomeLabel(dec.FinalOutcome)
		if dec.FinalisedAt != nil {
			vals["decision.finalised_on"] = FormatCorrespondenceDate(*dec.FinalisedAt)
		}
	}
	if ev != nil {
		vals["evidence.summary"] = ev.Description
		if ev.DueAt != nil {
			vals["evidence.due_date"] = FormatCorrespondenceDate(*ev.DueAt)
		}
	}
	if cert != nil {
		vals["certificate.reference"] = cert.Reference
	}
	return vals
}

func (h *Handler) resolveRecipientEmail(ctx context.Context, app *loadedApp, override *string) (*string, error) {
	if override != nil && strings.TrimSpace(*override) != "" {
		e := strings.TrimSpace(*override)
		return &e, nil
	}
	if app.ApplicantUserID != nil && *app.ApplicantUserID != "" {
		var addr string
		if err := h.Pool.QueryRow(ctx, `SELECT email FROM users WHERE id = $1 LIMIT 1`, *app.ApplicantUserID).Scan(&addr); err == nil {
			addr = strings.TrimSpace(addr)
			if addr != "" {
				return &addr, nil
			}
		}
	}
	return EmailFromIntake(app.Intake), nil
}

func (h *Handler) isEmailSuppressed(ctx context.Context, addr string) (bool, error) {
	hash := crypto.SHA256Hex(strings.ToLower(strings.TrimSpace(addr)))
	var exists bool
	err := h.Pool.QueryRow(ctx,
		`SELECT EXISTS (
			SELECT 1 FROM email_suppressions
			WHERE address_hash = $1 AND cleared_at IS NULL
		)`,
		hash,
	).Scan(&exists)
	return exists, err
}

// DraftCorrespondence prepares a draft case letter and returns the staff preview without sending.
func (h *Handler) DraftCorrespondence(ctx context.Context, applicationID string, input DraftCorrespondenceInput) (*DraftCorrespondenceResult, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if !tc.HasPermission(string(permissions.PermCorrespondenceSend)) {
		return nil, db.ErrForbidden()
	}
	if !validKinds[input.Kind] || !validChannels[input.Channel] {
		return nil, db.ErrValidation("Invalid request")
	}
	if !MaySendKind(input.Kind, tc.Permissions) {
		return nil, db.ErrForbidden()
	}
	if input.TemplateID != nil && *input.TemplateID != "" && !db.IsUUID(*input.TemplateID) {
		return nil, db.ErrValidation("Invalid request")
	}
	if input.DecisionID != nil && *input.DecisionID != "" && !db.IsUUID(*input.DecisionID) {
		return nil, db.ErrValidation("Invalid request")
	}
	if input.EvidenceRequestID != nil && *input.EvidenceRequestID != "" && !db.IsUUID(*input.EvidenceRequestID) {
		return nil, db.ErrValidation("Invalid request")
	}
	if input.CertificateID != nil && *input.CertificateID != "" && !db.IsUUID(*input.CertificateID) {
		return nil, db.ErrValidation("Invalid request")
	}
	if input.RecipientEmail != nil && strings.TrimSpace(*input.RecipientEmail) != "" {
		e := strings.TrimSpace(*input.RecipientEmail)
		if len(e) > 320 {
			return nil, db.ErrValidation("Invalid request")
		}
		if parsed, err := mail.ParseAddress(e); err != nil || parsed.Address != e {
			return nil, db.ErrValidation("Invalid request")
		}
	}

	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	app, err := h.loadReadableApp(ctx, scope, tc, applicationID)
	if err != nil {
		return nil, err
	}

	var dec *decisionFacts
	if input.DecisionID != nil && *input.DecisionID != "" {
		dec, err = h.loadDecisionFacts(ctx, scope, applicationID, *input.DecisionID)
		if err != nil {
			return nil, err
		}
	}
	var ev *evidenceFacts
	if input.EvidenceRequestID != nil && *input.EvidenceRequestID != "" {
		ev, err = h.loadEvidenceFacts(ctx, scope, applicationID, *input.EvidenceRequestID)
		if err != nil {
			return nil, err
		}
	}
	var cert *certFacts
	if input.CertificateID != nil && *input.CertificateID != "" {
		cert, err = h.loadCertFacts(ctx, scope, applicationID, *input.CertificateID)
		if err != nil {
			return nil, err
		}
	}

	if input.Kind == "outcome" && dec == nil {
		return nil, newCorrespondenceError("related_record_required")
	}
	if input.Kind == "evidence_request" && ev == nil {
		return nil, newCorrespondenceError("related_record_required")
	}
	if (input.Kind == "certificate" || input.Kind == "revocation") && cert == nil {
		return nil, newCorrespondenceError("related_record_required")
	}

	var subjTmpl, bodyTmpl string
	if input.SubjectTemplate != nil {
		subjTmpl = strings.TrimSpace(*input.SubjectTemplate)
		if utf8.RuneCountInString(subjTmpl) > 200 {
			return nil, db.ErrValidation("Invalid request")
		}
	}
	if input.BodyTemplate != nil {
		bodyTmpl = strings.TrimSpace(*input.BodyTemplate)
		if utf8.RuneCountInString(bodyTmpl) > 20000 {
			return nil, db.ErrValidation("Invalid request")
		}
	}

	var templateID *string
	if input.TemplateID != nil && *input.TemplateID != "" {
		var tmpl Template
		err := scope.QueryRow(ctx,
			`SELECT id, organisation_id, name, kind, subject_template, body_template,
			        active, created_by_user_id, created_at, updated_at
			 FROM correspondence_templates
			 WHERE organisation_id = $1 AND id = $2 LIMIT 1`,
			scope.OrgID, *input.TemplateID,
		).Scan(&tmpl.ID, &tmpl.OrganisationID, &tmpl.Name, &tmpl.Kind, &tmpl.SubjectTemplate,
			&tmpl.BodyTemplate, &tmpl.Active, &tmpl.CreatedByUserID, &tmpl.CreatedAt, &tmpl.UpdatedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, db.ErrForbidden()
		}
		if err != nil {
			return nil, err
		}
		if err := h.openTemplate(ctx, scope.OrgID, &tmpl); err != nil {
			return nil, err
		}
		if !tmpl.Active {
			return nil, newCorrespondenceError("template_inactive")
		}
		if tmpl.Kind != input.Kind {
			return nil, newCorrespondenceError("template_kind_mismatch")
		}
		tid := tmpl.ID
		templateID = &tid
		if subjTmpl == "" {
			subjTmpl = tmpl.SubjectTemplate
		}
		if bodyTmpl == "" {
			bodyTmpl = tmpl.BodyTemplate
		}
	}
	if subjTmpl == "" || bodyTmpl == "" {
		starter, ok := starterFor(input.Kind)
		if !ok {
			return nil, db.ErrValidation("Invalid request")
		}
		if subjTmpl == "" {
			subjTmpl = starter.SubjectTemplate
		}
		if bodyTmpl == "" {
			bodyTmpl = starter.BodyTemplate
		}
	}
	if err := assertKnownMerge(subjTmpl); err != nil {
		return nil, err
	}
	if err := assertKnownMerge(bodyTmpl); err != nil {
		return nil, err
	}

	orgName, _, err := h.loadOrgName(ctx, scope.OrgID)
	if err != nil {
		return nil, err
	}
	recipientEmail, err := h.resolveRecipientEmail(ctx, app, input.RecipientEmail)
	if err != nil {
		return nil, err
	}
	vals := buildMergeValues(app.ApplicantName, app.Reference, orgName, dec, ev, cert, PreviewPortalText)
	var dueDateStr *string
	if ev != nil && ev.DueAt != nil {
		d := FormatCorrespondenceDate(*ev.DueAt)
		dueDateStr = &d
	}
	preview := CorrespondencePreview{
		Subject: RenderMerge(subjTmpl, vals),
		Body:    RenderMerge(bodyTmpl, vals),
	}
	if input.Channel == "email" {
		m := MinimiseEmail(
			input.Kind, orgName, app.Reference, PreviewPortalText,
			FormatCorrespondenceDate(time.Now().UTC().Add(PortalLinkDays*24*time.Hour)),
			dueDateStr,
		)
		preview.Email = &m
	}

	id := db.NewUUIDv7()
	recName := app.ApplicantName
	recNamePtr := &recName
	sealedSubj, sealedBody := subjTmpl, bodyTmpl
	sealedRecName, sealedRecEmail := recNamePtr, recipientEmail
	if h.Crypto != nil {
		if sealedSubj, err = h.Crypto.SealField(ctx, scope.OrgID, "correspondence_items", "subject_template", id, subjTmpl); err != nil {
			return nil, err
		}
		if sealedBody, err = h.Crypto.SealField(ctx, scope.OrgID, "correspondence_items", "body_template", id, bodyTmpl); err != nil {
			return nil, err
		}
		if sealedRecName, err = h.Crypto.SealOptionalField(ctx, scope.OrgID, "correspondence_items", "recipient_name", id, recNamePtr); err != nil {
			return nil, err
		}
		if sealedRecEmail, err = h.Crypto.SealOptionalField(ctx, scope.OrgID, "correspondence_items", "recipient_email", id, recipientEmail); err != nil {
			return nil, err
		}
	}

	var decIDPtr, evIDPtr, certIDPtr *string
	var dueAt *time.Time
	if dec != nil {
		decIDPtr = &dec.ID
	}
	if ev != nil {
		evIDPtr = &ev.ID
		dueAt = ev.DueAt
	}
	if cert != nil {
		certIDPtr = &cert.ID
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	stored, err := scanCorrItem(tx.QueryRow(ctx,
		`INSERT INTO correspondence_items (
			id, organisation_id, application_id, template_id, kind, channel, status,
			subject_template, body_template, recipient_name, recipient_email,
			decision_id, evidence_request_id, certificate_id, due_at, created_by_user_id
		) VALUES ($1, $2, $3, $4, $5, $6, 'draft', $7, $8, $9, $10, $11, $12, $13, $14, $15)
		RETURNING `+corrItemCols,
		id, scope.OrgID, applicationID, templateID, input.Kind, input.Channel,
		sealedSubj, sealedBody, sealedRecName, sealedRecEmail,
		decIDPtr, evIDPtr, certIDPtr, dueAt, tc.UserID,
	))
	if err != nil {
		return nil, err
	}

	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "correspondence.drafted",
		ResourceType: "correspondence",
		ResourceID:   &stored.ID,
		Result:       audit.ResultSuccess,
		After: &audit.MetaInput{
			Data:  map[string]any{"kind": stored.Kind, "channel": stored.Channel, "applicationId": applicationID},
			Allow: []string{"kind", "channel", "applicationId"},
		},
	}); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	stored.SubjectTemplate = subjTmpl
	stored.BodyTemplate = bodyTmpl
	stored.RecipientName = recNamePtr
	stored.RecipientEmail = recipientEmail
	return &DraftCorrespondenceResult{
		Item:    stored,
		Preview: preview,
	}, nil
}

// SendCorrespondence explicitly dispatches a draft case letter after checking all send gates.
func (h *Handler) SendCorrespondence(ctx context.Context, correspondenceID, expectedApplicationID string) (*CorrespondenceItem, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if !tc.HasPermission(string(permissions.PermCorrespondenceSend)) {
		return nil, db.ErrForbidden()
	}
	if !db.IsUUID(correspondenceID) {
		return nil, db.ErrForbidden()
	}
	if expectedApplicationID != "" && !db.IsUUID(expectedApplicationID) {
		return nil, db.ErrForbidden()
	}

	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	existing, err := scanCorrItem(scope.QueryRow(ctx,
		`SELECT `+corrItemCols+`
		 FROM correspondence_items
		 WHERE organisation_id = $1 AND id = $2
		 LIMIT 1`,
		scope.OrgID, correspondenceID,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, db.ErrForbidden()
	}
	if err != nil {
		return nil, err
	}
	if expectedApplicationID != "" && !strings.EqualFold(existing.ApplicationID, expectedApplicationID) {
		return nil, db.ErrForbidden()
	}
	if !MaySendKind(existing.Kind, tc.Permissions) {
		return nil, db.ErrForbidden()
	}
	if err := h.openItem(ctx, scope.OrgID, &existing); err != nil {
		return nil, err
	}

	app, err := h.loadReadableApp(ctx, scope, tc, existing.ApplicationID)
	if err != nil {
		return nil, err
	}
	var dec *decisionFacts
	if existing.DecisionID != nil {
		dec, err = h.loadDecisionFacts(ctx, scope, existing.ApplicationID, *existing.DecisionID)
		if err != nil {
			return nil, err
		}
	}
	var ev *evidenceFacts
	if existing.EvidenceRequestID != nil {
		ev, err = h.loadEvidenceFacts(ctx, scope, existing.ApplicationID, *existing.EvidenceRequestID)
		if err != nil {
			return nil, err
		}
	}
	var cert *certFacts
	if existing.CertificateID != nil {
		cert, err = h.loadCertFacts(ctx, scope, existing.ApplicationID, *existing.CertificateID)
		if err != nil {
			return nil, err
		}
	}
	orgName, _, err := h.loadOrgName(ctx, scope.OrgID)
	if err != nil {
		return nil, err
	}

	token, err := crypto.NanoID(36)
	if err != nil {
		return nil, err
	}
	tokenHash := crypto.SHA256Hex(token)
	appURL := "http://localhost:3000"
	if h.Cfg != nil && h.Cfg.AppURL != "" {
		appURL = strings.TrimRight(h.Cfg.AppURL, "/")
	}
	portalURL := appURL + "/c/" + token
	expiresAt := time.Now().UTC().Add(PortalLinkDays * 24 * time.Hour)

	deliveryVals := buildMergeValues(app.ApplicantName, app.Reference, orgName, dec, ev, cert, portalURL)
	storedVals := buildMergeValues(app.ApplicantName, app.Reference, orgName, dec, ev, cert, StoredPortalText)

	missing := append(
		BlankMergeFields(existing.SubjectTemplate, deliveryVals),
		BlankMergeFields(existing.BodyTemplate, deliveryVals)...,
	)

	var decStatus, certStatus *string
	var evDue *time.Time
	if dec != nil {
		decStatus = &dec.Status
	}
	if cert != nil {
		certStatus = &cert.Status
	}
	if ev != nil {
		evDue = ev.DueAt
	}
	hasRelated := existing.Kind == "general" ||
		(existing.Kind == "outcome" && dec != nil) ||
		(existing.Kind == "evidence_request" && ev != nil) ||
		((existing.Kind == "certificate" || existing.Kind == "revocation") && cert != nil)

	if block := SendBlock(SendFacts{
		Kind:                 existing.Kind,
		Status:               existing.Status,
		Channel:              existing.Channel,
		CommunicationsPaused: app.CommunicationsPausedAt != nil,
		DecisionStatus:       decStatus,
		CertificateStatus:    certStatus,
		EvidenceDueAt:        evDue,
		RecipientEmail:       existing.RecipientEmail,
		MissingMergeFields:   missing,
		HasRelatedRecord:     hasRelated,
	}); block != "" {
		if block == "communications_paused" {
			h.recordSendBlockedAudit(ctx, existing.ID, existing.Kind, existing.Channel, existing.ApplicationID, block)
		}
		return nil, newCorrespondenceError(block)
	}

	renderedSubj := RenderMerge(existing.SubjectTemplate, storedVals)
	renderedBody := RenderMerge(existing.BodyTemplate, storedVals)
	deliverySubj := RenderMerge(existing.SubjectTemplate, deliveryVals)
	deliveryBody := RenderMerge(existing.BodyTemplate, deliveryVals)

	var dueDateStr *string
	if ev != nil && ev.DueAt != nil {
		d := FormatCorrespondenceDate(*ev.DueAt)
		dueDateStr = &d
	}
	expiresOn := FormatCorrespondenceDate(expiresAt)

	var pdfKey *string
	if existing.Channel == "letter" {
		pdfBytes, err := pdf.RenderLetterPDF(pdf.LetterRenderInput{
			OrganisationName:     orgName,
			Subject:              deliverySubj,
			Body:                 deliveryBody,
			ApplicationReference: app.Reference,
		})
		if err != nil {
			return nil, err
		}
		key, err := storage.ObjectKey(scope.OrgID, "correspondence", existing.ID+"-"+tokenHash[:12]+".pdf")
		if err != nil {
			return nil, err
		}
		if h.Storage == nil {
			return nil, db.NewAppError(500, "INTERNAL_ERROR", "Internal error")
		}
		if err := h.Storage.PutObjectBytes(ctx, storage.PutObjectParams{
			Bucket:      h.Storage.EvidenceBucket(),
			Key:         key,
			Body:        pdfBytes,
			ContentType: "application/pdf",
			OrgID:       scope.OrgID,
		}); err != nil {
			return nil, err
		}
		pdfKey = &key
	} else if existing.RecipientEmail != nil {
		suppressed, err := h.isEmailSuppressed(ctx, *existing.RecipientEmail)
		if err != nil {
			return nil, err
		}
		if suppressed {
			return nil, newCorrespondenceError("email_suppressed")
		}
	}

	sealedRendSubj, sealedRendBody := renderedSubj, renderedBody
	if h.Crypto != nil {
		if sealedRendSubj, err = h.Crypto.SealField(ctx, scope.OrgID, "correspondence_items", "rendered_subject", existing.ID, renderedSubj); err != nil {
			return nil, err
		}
		if sealedRendBody, err = h.Crypto.SealField(ctx, scope.OrgID, "correspondence_items", "rendered_body", existing.ID, renderedBody); err != nil {
			return nil, err
		}
	}

	var msgID, sealedMsgTo, sealedMsgSubj, sealedMsgText string
	hasMsg := false
	if existing.Channel == "email" && existing.RecipientEmail != nil {
		minMail := MinimiseEmail(existing.Kind, orgName, app.Reference, portalURL, expiresOn, dueDateStr)
		msgID = db.NewUUIDv7()
		sealedMsgTo, sealedMsgSubj, sealedMsgText = *existing.RecipientEmail, minMail.Subject, minMail.Text
		if h.Crypto != nil {
			if sealedMsgTo, err = h.Crypto.SealField(ctx, scope.OrgID, "correspondence_messages", "recipient", msgID, *existing.RecipientEmail); err != nil {
				return nil, err
			}
			if sealedMsgSubj, err = h.Crypto.SealField(ctx, scope.OrgID, "correspondence_messages", "subject", msgID, minMail.Subject); err != nil {
				return nil, err
			}
			if sealedMsgText, err = h.Crypto.SealField(ctx, scope.OrgID, "correspondence_messages", "text_body", msgID, minMail.Text); err != nil {
				return nil, err
			}
		}
		hasMsg = true
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		if pdfKey != nil && h.Storage != nil {
			_ = h.Storage.DeleteObject(ctx, h.Storage.EvidenceBucket(), *pdfKey)
		}
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Re-check Sorry Business communication pause atomically against the live
	// application row so a pause activated concurrently cannot be bypassed.
	var livePausedAt *time.Time
	err = tx.QueryRow(ctx,
		`SELECT communications_paused_at
		 FROM applications
		 WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL
		 FOR SHARE`,
		scope.OrgID, existing.ApplicationID,
	).Scan(&livePausedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		if pdfKey != nil && h.Storage != nil {
			_ = h.Storage.DeleteObject(ctx, h.Storage.EvidenceBucket(), *pdfKey)
		}
		return nil, db.ErrForbidden()
	}
	if err != nil {
		if pdfKey != nil && h.Storage != nil {
			_ = h.Storage.DeleteObject(ctx, h.Storage.EvidenceBucket(), *pdfKey)
		}
		return nil, err
	}
	if livePausedAt != nil {
		_ = tx.Rollback(ctx)
		if pdfKey != nil && h.Storage != nil {
			_ = h.Storage.DeleteObject(ctx, h.Storage.EvidenceBucket(), *pdfKey)
		}
		h.recordSendBlockedAudit(ctx, existing.ID, existing.Kind, existing.Channel, existing.ApplicationID, "communications_paused")
		return nil, newCorrespondenceError("communications_paused")
	}

	sent, err := scanCorrItem(tx.QueryRow(ctx,
		`UPDATE correspondence_items
		 SET status = 'sent',
		     rendered_subject = $1,
		     rendered_body = $2,
		     portal_token_hash = $3,
		     portal_expires_at = $4,
		     pdf_object_key = $5,
		     sent_by_user_id = $6,
		     sent_at = now(),
		     updated_at = now()
		 WHERE organisation_id = $7 AND id = $8 AND status = 'draft'
		 RETURNING `+corrItemCols,
		sealedRendSubj, sealedRendBody, tokenHash, expiresAt, pdfKey, tc.UserID,
		scope.OrgID, correspondenceID,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		if pdfKey != nil && h.Storage != nil {
			_ = h.Storage.DeleteObject(ctx, h.Storage.EvidenceBucket(), *pdfKey)
		}
		return nil, newCorrespondenceError("not_draft")
	}
	if err != nil {
		return nil, err
	}

	if hasMsg {
		if _, err := tx.Exec(ctx,
			`INSERT INTO correspondence_messages (id, organisation_id, recipient, subject, text_body, html_body, awaiting_delivery)
			 VALUES ($1, $2, $3, $4, $5, NULL, true)`,
			msgID, scope.OrgID, sealedMsgTo, sealedMsgSubj, sealedMsgText,
		); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx,
			`UPDATE correspondence_items SET message_id = $1, updated_at = now()
			 WHERE organisation_id = $2 AND id = $3`,
			msgID, scope.OrgID, correspondenceID,
		); err != nil {
			return nil, err
		}
		sent.MessageID = &msgID
	}

	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "correspondence.sent",
		ResourceType: "correspondence",
		ResourceID:   &sent.ID,
		Result:       audit.ResultSuccess,
		After: &audit.MetaInput{
			Data:  map[string]any{"kind": sent.Kind, "channel": sent.Channel, "applicationId": sent.ApplicationID},
			Allow: []string{"kind", "channel", "applicationId"},
		},
	}); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	if hasMsg && h.EnqueueLetter != nil {
		_ = h.EnqueueLetter(ctx, scope.OrgID, tc.CorrelationID, msgID)
	}

	sent.SubjectTemplate = existing.SubjectTemplate
	sent.BodyTemplate = existing.BodyTemplate
	sent.RenderedSubject = &renderedSubj
	sent.RenderedBody = &renderedBody
	sent.RecipientName = existing.RecipientName
	sent.RecipientEmail = existing.RecipientEmail
	return &sent, nil
}

// GetLetterDownloadURL mints a presigned URL for a sent printed letter PDF.
func (h *Handler) GetLetterDownloadURL(ctx context.Context, correspondenceID string) (*storage.PresignedDownload, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if !hasAnyPerm(tc, caseLetterReadPerms...) {
		return nil, db.ErrForbidden()
	}
	if !db.IsUUID(correspondenceID) {
		return nil, db.ErrForbidden()
	}

	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	item, err := scanCorrItem(scope.QueryRow(ctx,
		`SELECT `+corrItemCols+`
		 FROM correspondence_items
		 WHERE organisation_id = $1 AND id = $2
		 LIMIT 1`,
		scope.OrgID, correspondenceID,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, db.ErrForbidden()
	}
	if err != nil {
		return nil, err
	}
	if _, err := h.loadReadableApp(ctx, scope, tc, item.ApplicationID); err != nil {
		return nil, err
	}
	if item.PDFObjectKey == nil || *item.PDFObjectKey == "" || item.Status != "sent" {
		return nil, newCorrespondenceError("letter_not_ready")
	}
	if h.Storage == nil {
		return nil, db.NewAppError(500, "INTERNAL_ERROR", "Internal error")
	}

	signed, err := h.Storage.PresignDownload(ctx, storage.PresignDownloadParams{
		OrgID:    scope.OrgID,
		Key:      *item.PDFObjectKey,
		FileName: "letter-" + item.ID + ".pdf",
	})
	if err != nil {
		return nil, err
	}

	_, _ = audit.RecordAudit(ctx, h.Pool, audit.EventInput{
		Action:       "correspondence.downloaded",
		ResourceType: "correspondence",
		ResourceID:   &item.ID,
		Result:       audit.ResultSuccess,
		After:        &audit.MetaInput{Data: map[string]any{"channel": "letter"}, Allow: []string{"channel"}},
	})
	return signed, nil
}

func (h *Handler) loadByToken(ctx context.Context, token string) (*CorrespondenceItem, string, error) {
	if len(token) < 20 || len(token) > 80 {
		return nil, "", nil
	}
	tokenHash := crypto.SHA256Hex(token)
	var resolvedOrgID *string
	if err := h.Pool.QueryRow(ctx, `SELECT public.blakpath_lookup_correspondence_token_org($1)::text`, tokenHash).Scan(&resolvedOrgID); err != nil {
		return nil, "", err
	}
	if resolvedOrgID == nil || *resolvedOrgID == "" {
		return nil, "", nil
	}

	scope := db.ScopeFor(h.Pool, *resolvedOrgID)
	item, err := scanCorrItem(scope.QueryRow(ctx,
		`SELECT `+corrItemCols+`
		 FROM correspondence_items
		 WHERE organisation_id = $1 AND portal_token_hash = $2
		 LIMIT 1`,
		*resolvedOrgID, tokenHash,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	if item.Status != "sent" || item.PortalExpiresAt == nil || !item.PortalExpiresAt.After(time.Now().UTC()) {
		return nil, "", nil
	}
	if item.RenderedSubject == nil || item.RenderedBody == nil {
		return nil, "", nil
	}

	// Ensure organisation is operational and application is not soft-deleted.
	orgName, orgStatus, err := h.loadOrgName(ctx, item.OrganisationID)
	if err != nil || !operationalOrgStatuses[orgStatus] {
		return nil, "", nil
	}
	var appLive bool
	if err := scope.QueryRow(ctx,
		`SELECT EXISTS (
			SELECT 1 FROM applications
			WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL
		)`,
		item.OrganisationID, item.ApplicationID,
	).Scan(&appLive); err != nil || !appLive {
		return nil, "", err
	}

	if err := h.openItem(ctx, item.OrganisationID, &item); err != nil {
		return nil, "", err
	}
	return &item, orgName, nil
}

// GetPublicCorrespondence loads an applicant correspondence letter by bearer token (for pagedata).
func (h *Handler) GetPublicCorrespondence(ctx context.Context, token string) (*PublicCorrespondenceView, error) {
	item, orgName, err := h.loadByToken(ctx, token)
	if err != nil || item == nil {
		return nil, err
	}

	certAvailable := false
	if item.Kind == "certificate" && item.CertificateID != nil {
		var status string
		var key *string
		if err := db.ScopeFor(h.Pool, item.OrganisationID).QueryRow(ctx,
			`SELECT status, pdf_object_key FROM certificates
			 WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL LIMIT 1`,
			item.OrganisationID, *item.CertificateID,
		).Scan(&status, &key); err == nil {
			certAvailable = status == "signed" && key != nil && *key != ""
		}
	}

	orgID := item.OrganisationID
	actingRole := "applicant"
	_, _ = audit.RecordAudit(ctx, h.Pool, audit.EventInput{
		Action:         "correspondence.viewed",
		ResourceType:   "correspondence",
		ResourceID:     &item.ID,
		Result:         audit.ResultSuccess,
		OrganisationID: &orgID,
		ActingRole:     &actingRole,
		After:          &audit.MetaInput{Data: map[string]any{"channel": "portal"}, Allow: []string{"channel"}},
	})

	subj := ""
	if item.RenderedSubject != nil {
		subj = *item.RenderedSubject
	}
	body := ""
	if item.RenderedBody != nil {
		body = *item.RenderedBody
	}
	exp := ""
	if item.PortalExpiresAt != nil {
		exp = item.PortalExpiresAt.UTC().Format("2006-01-02T15:04:05.000Z")
	}

	return &PublicCorrespondenceView{
		OrganisationName:     orgName,
		Subject:              subj,
		Body:                 body,
		ExpiresAt:            exp,
		Kind:                 item.Kind,
		CertificateAvailable: certAvailable,
	}, nil
}

// GetPublicCertificateDownloadURL resolves a time-limited certificate download URL from a correspondence token.
func (h *Handler) GetPublicCertificateDownloadURL(ctx context.Context, token string) (string, error) {
	item, _, err := h.loadByToken(ctx, token)
	if err != nil || item == nil {
		return "", err
	}
	if item.Kind != "certificate" || item.CertificateID == nil {
		return "", nil
	}

	var (
		certID  string
		status  string
		pdfKey  *string
		certRef string
	)
	err = db.ScopeFor(h.Pool, item.OrganisationID).QueryRow(ctx,
		`SELECT id, status, pdf_object_key, reference FROM certificates
		 WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL
		 LIMIT 1`,
		item.OrganisationID, *item.CertificateID,
	).Scan(&certID, &status, &pdfKey, &certRef)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if status != "signed" || pdfKey == nil || *pdfKey == "" {
		return "", nil
	}
	if h.Storage == nil {
		return "", nil
	}

	signed, err := h.Storage.PresignDownload(ctx, storage.PresignDownloadParams{
		OrgID:    item.OrganisationID,
		Key:      *pdfKey,
		FileName: certRef + ".pdf",
	})
	if err != nil {
		return "", err
	}

	orgID := item.OrganisationID
	actingRole := "applicant"
	_, _ = audit.RecordAudit(ctx, h.Pool, audit.EventInput{
		Action:         "certificate.downloaded",
		ResourceType:   "certificate",
		ResourceID:     &certID,
		Result:         audit.ResultSuccess,
		OrganisationID: &orgID,
		ActingRole:     &actingRole,
		After:          &audit.MetaInput{Data: map[string]any{"via": "correspondence"}, Allow: []string{"via"}},
	})
	return signed.URL, nil
}

func (h *Handler) recordSendBlockedAudit(ctx context.Context, correspondenceID, kind, channel, applicationID, block string) {
	if h.Pool == nil {
		return
	}
	reason := "correspondence." + block
	resID := correspondenceID
	_, _ = audit.RecordAudit(ctx, h.Pool, audit.EventInput{
		Action:       "correspondence.send_blocked",
		ResourceType: "correspondence",
		ResourceID:   &resID,
		Result:       audit.ResultDenied,
		Reason:       &reason,
		After: &audit.MetaInput{
			Data: map[string]any{
				"kind":          kind,
				"channel":       channel,
				"applicationId": applicationID,
				"block":         block,
			},
			Allow: []string{"kind", "channel", "applicationId", "block"},
		},
	})
}
