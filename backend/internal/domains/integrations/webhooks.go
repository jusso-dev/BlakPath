package integrations

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	"github.com/jusso-dev/BlakPath/backend/internal/crypto"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
)

// WebhookEvents is the closed allow-list of organisation-level webhook events.
var WebhookEvents = []string{
	"application.submitted",
	"decision.finalised",
	"certificate.signed",
	"certificate.revoked",
	"form.response_submitted",
	"evidence.scan_infected",
}

var webhookEventSet = func() map[string]struct{} {
	m := make(map[string]struct{}, len(WebhookEvents))
	for _, ev := range WebhookEvents {
		m[ev] = struct{}{}
	}
	return m
}()

// IsWebhookEvent reports whether ev is one of the 6 allowed webhook event types.
func IsWebhookEvent(ev string) bool {
	_, ok := webhookEventSet[ev]
	return ok
}

// WebhookEndpointView is the safe representation of a webhook endpoint (never contains secret).
type WebhookEndpointView struct {
	ID              string     `json:"id"`
	OrganisationID  string     `json:"organisationId"`
	URL             string     `json:"url"`
	Events          []string   `json:"events"`
	Active          bool       `json:"active"`
	CreatedByUserID *string    `json:"createdByUserId"`
	CreatedAt       time.Time  `json:"createdAt"`
	UpdatedAt       time.Time  `json:"updatedAt"`
	DeletedAt       *time.Time `json:"deletedAt"`
}

// WebhookDeliveryView represents one delivery attempt record.
type WebhookDeliveryView struct {
	ID               string          `json:"id"`
	OrganisationID   string          `json:"organisationId"`
	EndpointID       string          `json:"endpointId"`
	Event            string          `json:"event"`
	Payload          json.RawMessage `json:"payload"`
	Status           string          `json:"status"`
	Attempts         int             `json:"attempts"`
	LastResponseCode *int            `json:"lastResponseCode"`
	LastError        *string         `json:"lastError"`
	DeliveredAt      *time.Time      `json:"deliveredAt"`
	CreatedAt        time.Time       `json:"createdAt"`
	UpdatedAt        time.Time       `json:"updatedAt"`
}

// CreateWebhookInput is the request body for POST /api/webhooks.
type CreateWebhookInput struct {
	URL    string   `json:"url"`
	Events []string `json:"events"`
}

// ValidateCreateWebhookInput checks URL syntax, SSRF policy, and event allow-list.
func ValidateCreateWebhookInput(ctx context.Context, in CreateWebhookInput, denyCIDRs string, resolver HostResolver) (string, []string, error) {
	rawURL := strings.TrimSpace(in.URL)
	if len(in.Events) == 0 || len(in.Events) > 32 {
		return "", nil, db.ErrValidation()
	}
	events := make([]string, 0, len(in.Events))
	seen := make(map[string]struct{}, len(in.Events))
	for _, ev := range in.Events {
		if !IsWebhookEvent(ev) {
			return "", nil, db.ErrValidation()
		}
		if _, dup := seen[ev]; dup {
			continue
		}
		seen[ev] = struct{}{}
		events = append(events, ev)
	}
	if _, err := AssertPublicHTTPSDestination(ctx, rawURL, denyCIDRs, resolver); err != nil {
		return "", nil, db.ErrValidation()
	}
	return rawURL, events, nil
}

// GET /api/webhooks — list endpoints (never exposes signing secret).
func (h *Handler) handleListWebhooks(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := requirePerm(ctx, string(permissions.PermTenantConfigure))
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	rows, err := scope.Query(ctx,
		`SELECT id, organisation_id, url, events, active, created_by_user_id, created_at, updated_at, deleted_at
		 FROM webhook_endpoints
		 WHERE organisation_id = $1 AND deleted_at IS NULL
		 ORDER BY created_at DESC`,
		tc.OrganisationID,
	)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer rows.Close()

	items := make([]WebhookEndpointView, 0)
	for rows.Next() {
		var (
			item      WebhookEndpointView
			eventsRaw []byte
		)
		if err := rows.Scan(
			&item.ID, &item.OrganisationID, &item.URL, &eventsRaw, &item.Active,
			&item.CreatedByUserID, &item.CreatedAt, &item.UpdatedAt, &item.DeletedAt,
		); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		if len(eventsRaw) > 0 {
			_ = json.Unmarshal(eventsRaw, &item.Events)
		}
		if item.Events == nil {
			item.Events = []string{}
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
}

// POST /api/webhooks — register a public HTTPS webhook endpoint, sealing its signing secret.
func (h *Handler) handleCreateWebhook(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := requirePerm(ctx, string(permissions.PermTenantConfigure))
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	var in CreateWebhookInput
	if err := decodeJSONBody(r, &in); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	targetURL, events, err := ValidateCreateWebhookInput(ctx, in, h.denyCIDRs(), h.hostResolver)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if h.crypto == nil {
		middleware.WriteError(w, r, db.ErrTenantKeyUnavailable())
		return
	}
	id := db.NewUUIDv7()
	secret, err := crypto.GenerateWebhookSecret()
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	sealedSecret, err := h.crypto.SealField(ctx, tc.OrganisationID, "webhook_endpoints", "secret", id, secret)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	eventsJSON, err := json.Marshal(events)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx,
		`INSERT INTO webhook_endpoints (
			id, organisation_id, url, secret, events, active, created_by_user_id
		) VALUES ($1, $2, $3, $4, $5::jsonb, true, $6)`,
		id, tc.OrganisationID, targetURL, sealedSecret, string(eventsJSON), tc.UserID,
	); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "integration.connected",
		ResourceType: "integration",
		ResourceID:   &id,
		Result:       audit.ResultSuccess,
		After: &audit.MetaInput{
			Data:  map[string]any{"url": targetURL},
			Allow: []string{"url"},
		},
	}); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"id":     id,
		"url":    targetURL,
		"events": events,
		"secret": secret,
	})
}

// DELETE /api/webhooks/{id} — deactivate and soft-delete a webhook endpoint.
func (h *Handler) handleDeleteWebhook(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := requirePerm(ctx, string(permissions.PermTenantConfigure))
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	id := chi.URLParam(r, "id")
	if !db.IsUUID(id) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var deletedID string
	err = tx.QueryRow(ctx,
		`UPDATE webhook_endpoints
		 SET active = false, deleted_at = $1, updated_at = $1
		 WHERE organisation_id = $2 AND id = $3 AND deleted_at IS NULL
		 RETURNING id`,
		h.now(), tc.OrganisationID, id,
	).Scan(&deletedID)
	if errors.Is(err, pgx.ErrNoRows) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "integration.disconnected",
		ResourceType: "integration",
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
	middleware.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// POST /api/webhooks/{id}/rotate — rotate the signing secret (5m step-up).
func (h *Handler) handleRotateWebhook(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := requirePerm(ctx, string(permissions.PermTenantConfigure))
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	id := chi.URLParam(r, "id")
	if !db.IsUUID(id) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if h.crypto == nil {
		middleware.WriteError(w, r, db.ErrTenantKeyUnavailable())
		return
	}

	secret, err := crypto.GenerateWebhookSecret()
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	sealedSecret, err := h.crypto.SealField(ctx, tc.OrganisationID, "webhook_endpoints", "secret", id, secret)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var rotatedID string
	err = tx.QueryRow(ctx,
		`UPDATE webhook_endpoints
		 SET secret = $1, updated_at = $2
		 WHERE organisation_id = $3 AND id = $4 AND deleted_at IS NULL
		 RETURNING id`,
		sealedSecret, h.now(), tc.OrganisationID, id,
	).Scan(&rotatedID)
	if errors.Is(err, pgx.ErrNoRows) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "integration.credentials_rotated",
		ResourceType: "integration",
		ResourceID:   &rotatedID,
		Result:       audit.ResultSuccess,
	}); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	middleware.WriteJSON(w, http.StatusOK, map[string]string{
		"id":     rotatedID,
		"secret": secret,
	})
}

const (
	// DefaultWebhookDeliveriesLimit is the default page size for listing
	// deliveries on a single webhook endpoint.
	DefaultWebhookDeliveriesLimit = 50
	// MaxWebhookDeliveriesLimit is the hard upper bound on per-endpoint
	// webhook delivery history returned in a single request.
	MaxWebhookDeliveriesLimit = 100
)

const listWebhookDeliveriesSQL = `SELECT id, organisation_id, endpoint_id, event, payload, status, attempts,
		        last_response_code, last_error, delivered_at, created_at, updated_at
		 FROM webhook_deliveries
		 WHERE organisation_id = $1 AND endpoint_id = $2
		 ORDER BY created_at DESC, id DESC
		 LIMIT $3`

type webhookRowsQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func parseWebhookDeliveriesLimit(raw string) int {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return DefaultWebhookDeliveriesLimit
	}
	n, err := strconv.Atoi(trimmed)
	if err != nil || n <= 0 {
		return DefaultWebhookDeliveriesLimit
	}
	if n > MaxWebhookDeliveriesLimit {
		return MaxWebhookDeliveriesLimit
	}
	return n
}

func listWebhookDeliveries(ctx context.Context, q webhookRowsQuerier, orgID, endpointID string, limit int) ([]WebhookDeliveryView, error) {
	if limit <= 0 {
		limit = DefaultWebhookDeliveriesLimit
	}
	if limit > MaxWebhookDeliveriesLimit {
		limit = MaxWebhookDeliveriesLimit
	}
	rows, err := q.Query(ctx, listWebhookDeliveriesSQL, orgID, endpointID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := make([]WebhookDeliveryView, 0)
	for rows.Next() {
		var d WebhookDeliveryView
		if err := rows.Scan(
			&d.ID, &d.OrganisationID, &d.EndpointID, &d.Event, &d.Payload,
			&d.Status, &d.Attempts, &d.LastResponseCode, &d.LastError,
			&d.DeliveredAt, &d.CreatedAt, &d.UpdatedAt,
		); err != nil {
			return nil, err
		}
		items = append(items, d)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return items, nil
}

// GET /api/webhooks/{id}/deliveries — list recent deliveries for an endpoint (bounded).
func (h *Handler) handleListWebhookDeliveries(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if _, err := requirePerm(ctx, string(permissions.PermTenantConfigure)); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	endpointID := chi.URLParam(r, "id")
	if !db.IsUUID(endpointID) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	limit := parseWebhookDeliveriesLimit(r.URL.Query().Get("limit"))
	items, err := listWebhookDeliveries(ctx, scope, scope.OrgID, endpointID, limit)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
}

// POST /api/webhooks/{id}/deliveries/{deliveryId}/redeliver — manually re-queue a settled delivery (5m step-up).
func (h *Handler) handleRedeliverWebhook(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := requirePerm(ctx, string(permissions.PermTenantConfigure))
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	endpointID := chi.URLParam(r, "id")
	deliveryID := chi.URLParam(r, "deliveryId")
	if !db.IsUUID(endpointID) || !db.IsUUID(deliveryID) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	var existingEndpointID string
	err = scope.QueryRow(ctx,
		`SELECT id FROM webhook_endpoints
		 WHERE organisation_id = $1 AND id = $2 AND active = true AND deleted_at IS NULL
		 LIMIT 1`,
		tc.OrganisationID, endpointID,
	).Scan(&existingEndpointID)
	if errors.Is(err, pgx.ErrNoRows) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var (
		resetID  string
		event    string
		status   string
		attempts int
	)
	err = tx.QueryRow(ctx,
		`UPDATE webhook_deliveries
		 SET status = 'pending', attempts = 0, last_error = NULL,
		     last_response_code = NULL, delivered_at = NULL, updated_at = $1
		 WHERE organisation_id = $2 AND id = $3 AND endpoint_id = $4 AND status <> 'pending'
		 RETURNING id, event, status, attempts`,
		h.now(), tc.OrganisationID, deliveryID, endpointID,
	).Scan(&resetID, &event, &status, &attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "integration.redelivery_requested",
		ResourceType: "integration",
		ResourceID:   &endpointID,
		Result:       audit.ResultSuccess,
		After: &audit.MetaInput{
			Data:  map[string]any{"deliveryId": deliveryID, "event": event},
			Allow: []string{"deliveryId", "event"},
		},
	}); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if h.enqueuer != nil {
		if err := h.enqueuer.EnqueueWebhookDelivery(ctx, tc.OrganisationID, deliveryID, tc.CorrelationID); err != nil {
			h.logger.Warn("webhook redeliver enqueue failed; left pending for sweeper",
				slog.String("organisationId", tc.OrganisationID),
				slog.String("deliveryId", deliveryID),
			)
		}
	}

	middleware.WriteJSON(w, http.StatusAccepted, map[string]any{
		"id":       resetID,
		"status":   status,
		"attempts": attempts,
	})
}

// EmitWebhookEvent records pending webhook_deliveries for active endpoints
// subscribed to event and best-effort enqueues them on the worker.
func EmitWebhookEvent(ctx context.Context, pool *pgxpool.Pool, enqueuer WebhookEnqueuer, orgID, event string, payload map[string]any, correlationID string) error {
	if pool == nil || !IsWebhookEvent(event) {
		return nil
	}
	if correlationID == "" {
		correlationID = db.NewUUIDv7()
	}
	scope := db.ScopeFor(pool, orgID)
	rows, err := scope.Query(ctx,
		`SELECT id, events FROM webhook_endpoints
		 WHERE organisation_id = $1 AND active = true AND deleted_at IS NULL`,
		orgID,
	)
	if err != nil {
		return err
	}
	type sub struct {
		id     string
		events []string
	}
	var subs []sub
	for rows.Next() {
		var (
			s         sub
			eventsRaw []byte
		)
		if err := rows.Scan(&s.id, &eventsRaw); err != nil {
			rows.Close()
			return err
		}
		_ = json.Unmarshal(eventsRaw, &s.events)
		subs = append(subs, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	payloadJSON, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	for _, ep := range subs {
		matched := false
		for _, ev := range ep.events {
			if ev == event {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		deliveryID := db.NewUUIDv7()
		if _, err := scope.Exec(ctx,
			`INSERT INTO webhook_deliveries (id, organisation_id, endpoint_id, event, payload, status)
			 VALUES ($1, $2, $3, $4, $5::jsonb, 'pending')`,
			deliveryID, orgID, ep.id, event, string(payloadJSON),
		); err != nil {
			continue
		}
		if enqueuer != nil {
			_ = enqueuer.EnqueueWebhookDelivery(ctx, orgID, deliveryID, correlationID)
		}
	}
	return nil
}
