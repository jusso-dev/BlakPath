package applications

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
)

// Review represents a reviewer's observations record for the committee.
type Review struct {
	ID                string     `json:"id"`
	OrganisationID    string     `json:"organisationId"`
	ApplicationID     string     `json:"applicationId"`
	ReviewerUserID    *string    `json:"reviewerUserId"`
	Status            string     `json:"status"`
	Content           string     `json:"content"`
	FinalisedAt       *time.Time `json:"finalisedAt"`
	FinalisedByUserID *string    `json:"finalisedByUserId"`
	ReopenedAt        *time.Time `json:"reopenedAt"`
	CreatedAt         time.Time  `json:"createdAt"`
	UpdatedAt         time.Time  `json:"updatedAt"`
	Version           time.Time  `json:"version"`
	DeletedAt         *time.Time `json:"deletedAt"`
}

// ReviewComment represents a comment entry on a draft review.
type ReviewComment struct {
	ID             string     `json:"id"`
	OrganisationID string     `json:"organisationId"`
	ReviewID       string     `json:"reviewId"`
	AuthorUserID   *string    `json:"authorUserId"`
	Body           string     `json:"body"`
	CreatedAt      time.Time  `json:"createdAt"`
	UpdatedAt      time.Time  `json:"updatedAt"`
	DeletedAt      *time.Time `json:"deletedAt"`
}

const reviewChangedMsg = "This review changed while you were working. Refresh and try again."

const reviewSelectCols = `
	id, organisation_id, application_id, reviewer_user_id, status, content,
	finalised_at, finalised_by_user_id, reopened_at, created_at, updated_at,
	version, deleted_at,
	to_char(version AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"') AS version_text
`

func scanReviewWithVersion(row pgx.Row) (*Review, string, error) {
	var r Review
	var versionText string
	err := row.Scan(
		&r.ID, &r.OrganisationID, &r.ApplicationID, &r.ReviewerUserID, &r.Status, &r.Content,
		&r.FinalisedAt, &r.FinalisedByUserID, &r.ReopenedAt, &r.CreatedAt, &r.UpdatedAt,
		&r.Version, &r.DeletedAt, &versionText,
	)
	if err != nil {
		return nil, "", err
	}
	return &r, versionText, nil
}

func (h *Handler) loadReviewClaim(ctx context.Context, scope *db.TenantScope, id string) (*Review, string, error) {
	if !db.IsUUID(id) {
		return nil, "", nil
	}
	rev, versionText, err := scanReviewWithVersion(scope.QueryRow(ctx,
		`SELECT `+reviewSelectCols+`
		 FROM reviews
		 WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL
		 LIMIT 1`,
		scope.OrgID, id,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	return rev, versionText, nil
}

// CreateReview creates a draft review on a readable application.
func (h *Handler) CreateReview(ctx context.Context, applicationID, content string) (*Review, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requirePerm(tc, permissions.PermReviewCreate); err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	if err := scope.AssertWritable(); err != nil {
		return nil, err
	}

	trimmed := strings.TrimSpace(content)
	if trimmed == "" || len([]rune(trimmed)) > 20000 {
		return nil, db.ErrInvalidRequest()
	}

	if _, err := h.GetApplication(ctx, applicationID); err != nil {
		return nil, err
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	id := db.NewUUIDv7()
	rev, _, err := scanReviewWithVersion(tx.QueryRow(ctx,
		`INSERT INTO reviews (
			id, organisation_id, application_id, reviewer_user_id, status, content
		) VALUES ($1, $2, $3, $4, 'draft', $5)
		RETURNING `+reviewSelectCols,
		id, scope.OrgID, applicationID, tc.UserID, trimmed,
	))
	if err != nil {
		return nil, err
	}

	resID := rev.ID
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "review.started",
		ResourceType: "review",
		ResourceID:   &resID,
		Result:       audit.ResultSuccess,
		After: &audit.MetaInput{
			Data:  map[string]any{"applicationId": applicationID},
			Allow: []string{"applicationId"},
		},
	}); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return rev, nil
}

// FinaliseReview locks a draft review into the committee record.
func (h *Handler) FinaliseReview(ctx context.Context, reviewID string) (*Review, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requirePerm(tc, permissions.PermReviewFinalise); err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	if err := scope.AssertWritable(); err != nil {
		return nil, err
	}

	existing, versionText, err := h.loadReviewClaim(ctx, scope, reviewID)
	if err != nil {
		return nil, err
	}
	if existing == nil {
		return nil, permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied)
	}
	if existing.Status != "draft" {
		return nil, permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied, "This review cannot be finalised.")
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	saved, _, err := scanReviewWithVersion(tx.QueryRow(ctx,
		`UPDATE reviews
		 SET status = 'finalised', finalised_at = $1, finalised_by_user_id = $2,
		     version = clock_timestamp(), updated_at = now()
		 WHERE organisation_id = $3
		   AND id = $4
		   AND status = 'draft'
		   AND deleted_at IS NULL
		   AND to_char(version AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"') = $5
		 RETURNING `+reviewSelectCols,
		h.now(), tc.UserID, scope.OrgID, reviewID, versionText,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, db.ErrConcurrencyConflict(reviewChangedMsg)
	}
	if err != nil {
		return nil, err
	}

	resID := reviewID
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "review.completed",
		ResourceType: "review",
		ResourceID:   &resID,
		Result:       audit.ResultSuccess,
		Before:       &audit.MetaInput{Data: map[string]any{"status": "draft"}, Allow: []string{"status"}},
		After:        &audit.MetaInput{Data: map[string]any{"status": "finalised"}, Allow: []string{"status"}},
	}); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return saved, nil
}

// ReopenReview moves a finalised review back to draft.
func (h *Handler) ReopenReview(ctx context.Context, reviewID string) (*Review, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requirePerm(tc, permissions.PermReviewFinalise); err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	if err := scope.AssertWritable(); err != nil {
		return nil, err
	}

	existing, versionText, err := h.loadReviewClaim(ctx, scope, reviewID)
	if err != nil {
		return nil, err
	}
	if existing == nil {
		return nil, permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied)
	}
	if existing.Status != "finalised" {
		return nil, permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied, "This review is not finalised.")
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	saved, _, err := scanReviewWithVersion(tx.QueryRow(ctx,
		`UPDATE reviews
		 SET status = 'draft', reopened_at = $1,
		     version = clock_timestamp(), updated_at = now()
		 WHERE organisation_id = $2
		   AND id = $3
		   AND status = 'finalised'
		   AND deleted_at IS NULL
		   AND to_char(version AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"') = $4
		 RETURNING `+reviewSelectCols,
		h.now(), scope.OrgID, reviewID, versionText,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, db.ErrConcurrencyConflict(reviewChangedMsg)
	}
	if err != nil {
		return nil, err
	}

	resID := reviewID
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "review.reopened",
		ResourceType: "review",
		ResourceID:   &resID,
		Result:       audit.ResultSuccess,
	}); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return saved, nil
}

// AddReviewComment appends a comment to a draft review.
func (h *Handler) AddReviewComment(ctx context.Context, reviewID, body string) (*ReviewComment, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requirePerm(tc, permissions.PermReviewCreate); err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	if err := scope.AssertWritable(); err != nil {
		return nil, err
	}

	trimmed := strings.TrimSpace(body)
	if trimmed == "" || len([]rune(trimmed)) > 5000 {
		return nil, db.ErrInvalidRequest()
	}

	existing, _, err := h.loadReviewClaim(ctx, scope, reviewID)
	if err != nil {
		return nil, err
	}
	if existing == nil {
		return nil, permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied)
	}
	if existing.Status != "draft" {
		return nil, permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied, "This review is finalised.")
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var openID string
	err = tx.QueryRow(ctx,
		`SELECT id FROM reviews
		 WHERE organisation_id = $1 AND id = $2 AND status = 'draft' AND deleted_at IS NULL
		 FOR SHARE`,
		scope.OrgID, reviewID,
	).Scan(&openID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, db.ErrConcurrencyConflict(reviewChangedMsg)
	}
	if err != nil {
		return nil, err
	}

	commentID := db.NewUUIDv7()
	var c ReviewComment
	err = tx.QueryRow(ctx,
		`INSERT INTO review_comments (
			id, organisation_id, review_id, author_user_id, body
		) VALUES ($1, $2, $3, $4, $5)
		RETURNING id, organisation_id, review_id, author_user_id, body, created_at, updated_at, deleted_at`,
		commentID, scope.OrgID, reviewID, tc.UserID, trimmed,
	).Scan(&c.ID, &c.OrganisationID, &c.ReviewID, &c.AuthorUserID, &c.Body, &c.CreatedAt, &c.UpdatedAt, &c.DeletedAt)
	if err != nil {
		return nil, err
	}

	resID := reviewID
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "review.comment_added",
		ResourceType: "review",
		ResourceID:   &resID,
		Result:       audit.ResultSuccess,
	}); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &c, nil
}

// ListReviewsForApplication lists live reviews on a readable application.
func (h *Handler) ListReviewsForApplication(ctx context.Context, applicationID string) ([]Review, error) {
	if _, err := h.GetApplication(ctx, applicationID); err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	rows, err := scope.Query(ctx,
		`SELECT `+reviewSelectCols+`
		 FROM reviews
		 WHERE organisation_id = $1 AND application_id = $2 AND deleted_at IS NULL
		 ORDER BY created_at DESC`,
		scope.OrgID, applicationID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]Review, 0)
	for rows.Next() {
		rev, _, err := scanReviewWithVersion(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *rev)
	}
	return out, rows.Err()
}

// ListReviewComments lists comments on a review whose parent application is readable.
func (h *Handler) ListReviewComments(ctx context.Context, reviewID string) ([]ReviewComment, error) {
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	rev, _, err := h.loadReviewClaim(ctx, scope, reviewID)
	if err != nil {
		return nil, err
	}
	if rev == nil {
		return nil, permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied)
	}
	if _, err := h.GetApplication(ctx, rev.ApplicationID); err != nil {
		return nil, err
	}

	rows, err := scope.Query(ctx,
		`SELECT id, organisation_id, review_id, author_user_id, body, created_at, updated_at, deleted_at
		 FROM review_comments
		 WHERE organisation_id = $1 AND review_id = $2 AND deleted_at IS NULL
		 ORDER BY created_at DESC`,
		scope.OrgID, reviewID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]ReviewComment, 0)
	for rows.Next() {
		var c ReviewComment
		if err := rows.Scan(&c.ID, &c.OrganisationID, &c.ReviewID, &c.AuthorUserID, &c.Body, &c.CreatedAt, &c.UpdatedAt, &c.DeletedAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------------------
// HTTP Handlers
// ---------------------------------------------------------------------------

func (h *Handler) handleCreateReview(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var req struct {
		Content string `json:"content"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeDomainError(w, r, err)
		return
	}
	rev, err := h.CreateReview(r.Context(), id, req.Content)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusCreated, map[string]any{"review": rev})
}

func (h *Handler) handlePatchReview(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var req struct {
		Operation string `json:"operation"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeDomainError(w, r, err)
		return
	}
	var (
		rev *Review
		err error
	)
	switch req.Operation {
	case "finalise":
		rev, err = h.FinaliseReview(r.Context(), id)
	case "reopen":
		rev, err = h.ReopenReview(r.Context(), id)
	default:
		writeDomainError(w, r, db.ErrInvalidRequest())
		return
	}
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"review": rev})
}

func (h *Handler) handleAddReviewComment(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var req struct {
		Body string `json:"body"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeDomainError(w, r, err)
		return
	}
	comment, err := h.AddReviewComment(r.Context(), id, req.Body)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"comment": map[string]any{
			"id":        comment.ID,
			"body":      comment.Body,
			"createdAt": formatTimeISO(comment.CreatedAt),
		},
	})
}
