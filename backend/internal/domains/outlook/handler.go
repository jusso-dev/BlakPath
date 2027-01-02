package outlook

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	"github.com/jusso-dev/BlakPath/backend/internal/crypto"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
)

const maxWebhookBodyBytes = 1 << 20 // 1 MiB

var calendarViewPerms = []string{
	string(permissions.PermCalendarReadAny),
	string(permissions.PermCalendarCreate),
	string(permissions.PermCalendarUpdateAny),
	string(permissions.PermMeetingCreate),
	string(permissions.PermMeetingPackAccess),
}

// Handler serves the HTTP endpoints for Microsoft Outlook Calendar sync.
type Handler struct {
	Service *Service
	Auth    *middleware.Authenticator
}

// NewHandler constructs an Outlook HTTP Handler.
func NewHandler(svc *Service, auth *middleware.Authenticator) *Handler {
	return &Handler{
		Service: svc,
		Auth:    auth,
	}
}

// RegisterRoutes mounts authenticated management endpoints and the
// unauthenticated Microsoft Graph webhook receiver on r.
func (h *Handler) RegisterRoutes(r chi.Router) {
	// Authenticated, staff-MFA-protected management endpoints.
	r.Group(func(r chi.Router) {
		if h.Auth != nil {
			r.Use(h.Auth.RequireTenant)
			r.Use(h.Auth.RequireStaffMFA)
		}

		r.Get("/api/calendar/outlook", h.handleGetStatus)
		r.Post("/api/calendar/outlook/connect", h.handleConnect)
		r.Get("/api/calendar/outlook/callback", h.handleCallback)
		r.Patch("/api/calendar/outlook", h.handleUpdateSettings)
		r.Delete("/api/calendar/outlook", h.handleDisconnect)
		r.Post("/api/calendar/outlook/calendars", h.handleCreateCalendar)
		r.Post("/api/calendar/outlook/sync", h.handleSyncNow)
	})

	// Unauthenticated Microsoft Graph change notification receiver.
	// Exempted in middleware.MutationOriginExemptPrefixes; validates either
	// Graph's validationToken handshake or constant-time SHA-256(clientState).
	r.Post("/api/calendar/outlook/webhook", h.handleWebhook)
}

func hasCalendarAccess(tc *db.TenantContext) bool {
	if tc == nil {
		return false
	}
	for _, p := range calendarViewPerms {
		if tc.HasPermission(p) {
			return true
		}
	}
	return false
}

func decodeOptionalJSON(r *http.Request, dst any) error {
	if r.Body == nil {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 256<<10))
	if err != nil {
		return db.NewAppError(400, "INVALID_JSON", "Invalid request")
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return db.NewAppError(400, "INVALID_JSON", "Invalid request")
	}
	return nil
}

// GET /api/calendar/outlook (?includeCalendars=true)
func (h *Handler) handleGetStatus(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if !hasCalendarAccess(tc) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	configured, disabledReason := h.Service.cfg.Status()
	canConnect := tc.BreakGlassID == "" && hasCalendarAccess(tc)

	conn, err := h.Service.loadConnectionByUser(ctx, tc.OrganisationID, tc.UserID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	resp := struct {
		Configured     bool            `json:"configured"`
		DisabledReason string          `json:"disabledReason,omitempty"`
		CanConnect     bool            `json:"canConnect"`
		Connection     *ConnectionView `json:"connection"`
		Calendars      []GraphCalendar `json:"calendars,omitempty"`
		CalendarsError string          `json:"calendarsError,omitempty"`
		RecentRuns     []SyncRunView   `json:"recentRuns"`
	}{
		Configured:     configured,
		DisabledReason: disabledReason,
		CanConnect:     canConnect,
		Connection:     nil,
		RecentRuns:     []SyncRunView{},
	}

	if conn != nil {
		view, err := h.Service.buildConnectionView(ctx, tc.OrganisationID, conn)
		if err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		resp.Connection = view

		runs, err := h.Service.listRecentRuns(ctx, tc.OrganisationID, conn.ID, 10)
		if err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		resp.RecentRuns = runs

		if strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("includeCalendars")), "true") {
			tok, tokErr := h.Service.EnsureFreshToken(ctx, tc.OrganisationID, conn.ID)
			if tokErr != nil {
				resp.CalendarsError = sanitizeSyncError(tokErr)
			} else {
				cals, calErr := h.Service.graph.ListCalendars(ctx, tok)
				if calErr != nil {
					resp.CalendarsError = sanitizeSyncError(calErr)
				} else {
					resp.Calendars = cals
				}
			}
		}
	}

	w.Header().Set("Cache-Control", "no-store")
	middleware.WriteJSON(w, http.StatusOK, resp)
}

// POST /api/calendar/outlook/connect
func (h *Handler) handleConnect(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if !hasCalendarAccess(tc) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	var body struct {
		ReturnPath string `json:"returnPath"`
	}
	if err := decodeOptionalJSON(r, &body); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	authURL, err := h.Service.StartOAuth(ctx, body.ReturnPath)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	middleware.WriteJSON(w, http.StatusOK, map[string]string{"authorizeUrl": authURL})
}

// GET /api/calendar/outlook/callback
func (h *Handler) handleCallback(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	w.Header().Set("Cache-Control", "no-store")

	tc, err := db.RequireTenantContext(ctx)
	if err != nil || !hasCalendarAccess(tc) {
		http.Redirect(w, r, "/meetings?outlook=error&reason=unauthorized", http.StatusFound)
		return
	}

	q := r.URL.Query()
	if errParam := strings.TrimSpace(q.Get("error")); errParam != "" {
		reason := "oauth_denied"
		if errParam != "access_denied" {
			reason = "oauth_error"
		}
		http.Redirect(w, r, "/meetings?outlook=error&reason="+url.QueryEscape(reason), http.StatusFound)
		return
	}

	code := strings.TrimSpace(q.Get("code"))
	state := strings.TrimSpace(q.Get("state"))
	if code == "" || state == "" {
		http.Redirect(w, r, "/meetings?outlook=error&reason=invalid_callback", http.StatusFound)
		return
	}

	returnPath, _, errCode, err := h.Service.CompleteOAuth(ctx, code, state)
	if err != nil {
		if errCode == "" {
			errCode = "connect_failed"
		}
		http.Redirect(w, r, buildReturnURL(returnPath, "error", errCode), http.StatusFound)
		return
	}
	http.Redirect(w, r, buildReturnURL(returnPath, "connected", ""), http.StatusFound)
}

func buildReturnURL(basePath, status, reason string) string {
	p := SanitizeReturnPath(basePath)
	u, err := url.Parse(p)
	if err != nil {
		u = &url.URL{Path: DefaultReturnPath}
	}
	q := u.Query()
	q.Set("outlook", status)
	if reason != "" {
		q.Set("reason", reason)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// PATCH /api/calendar/outlook
func (h *Handler) handleUpdateSettings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if !hasCalendarAccess(tc) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	scope, err := db.ScopeFromContext(ctx, h.Service.pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := scope.AssertWritable(); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	var body struct {
		OutlookCalendarID    *string `json:"outlookCalendarId"`
		OutlookCalendarName  *string `json:"outlookCalendarName"`
		SyncDirection        *string `json:"syncDirection"`
		SyncEvents           *bool   `json:"syncEvents"`
		SyncMeetings         *bool   `json:"syncMeetings"`
		IncludeOrgWideEvents *bool   `json:"includeOrgWideEvents"`
		ImportPrivateAsBusy  *bool   `json:"importPrivateAsBusy"`
	}
	if err := decodeOptionalJSON(r, &body); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	conn, err := h.Service.loadConnectionByUser(ctx, scope.OrgID, tc.UserID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if conn == nil {
		middleware.WriteError(w, r, db.ErrNotFound("Outlook connection not found"))
		return
	}

	nextCalID := conn.OutlookCalendarID
	nextCalName := conn.OutlookCalendarName
	calendarChanged := false
	if body.OutlookCalendarID != nil {
		id := strings.TrimSpace(*body.OutlookCalendarID)
		if id == "" || len(id) > 500 {
			middleware.WriteError(w, r, db.ErrValidation("Invalid Outlook calendar ID"))
			return
		}
		if id != conn.OutlookCalendarID {
			calendarChanged = true
			nextCalID = id
		}
	}
	if body.OutlookCalendarName != nil {
		name := strings.TrimSpace(*body.OutlookCalendarName)
		if name == "" || len(name) > 200 {
			middleware.WriteError(w, r, db.ErrValidation("Invalid Outlook calendar name"))
			return
		}
		nextCalName = name
	}

	nextDir := conn.SyncDirection
	if body.SyncDirection != nil {
		d := strings.TrimSpace(*body.SyncDirection)
		if !IsValidSyncDirection(d) {
			middleware.WriteError(w, r, db.ErrValidation("Invalid syncDirection"))
			return
		}
		nextDir = d
	}
	nextSyncEvents := conn.SyncEvents
	if body.SyncEvents != nil {
		nextSyncEvents = *body.SyncEvents
	}
	nextSyncMeetings := conn.SyncMeetings
	if body.SyncMeetings != nil {
		nextSyncMeetings = *body.SyncMeetings
	}
	nextOrgWide := conn.IncludeOrgWideEvents
	if body.IncludeOrgWideEvents != nil {
		nextOrgWide = *body.IncludeOrgWideEvents
	}
	nextPrivate := conn.ImportPrivateAsBusy
	if body.ImportPrivateAsBusy != nil {
		nextPrivate = *body.ImportPrivateAsBusy
	}

	now := h.Service.now()
	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if calendarChanged {
		if _, err := tx.Exec(ctx,
			`UPDATE outlook_calendar_connections
			 SET outlook_calendar_id = $1, outlook_calendar_name = $2,
			     sync_direction = $3, sync_events = $4, sync_meetings = $5,
			     include_org_wide_events = $6, import_private_as_busy = $7,
			     delta_link_enc = NULL, delta_window_start = NULL, delta_window_end = NULL,
			     subscription_id = NULL, subscription_client_state_hash = NULL, subscription_expires_at = NULL,
			     updated_at = $8
			 WHERE organisation_id = $9 AND id = $10`,
			nextCalID, nextCalName, nextDir, nextSyncEvents, nextSyncMeetings,
			nextOrgWide, nextPrivate, now, scope.OrgID, conn.ID,
		); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
	} else {
		if _, err := tx.Exec(ctx,
			`UPDATE outlook_calendar_connections
			 SET outlook_calendar_name = $1,
			     sync_direction = $2, sync_events = $3, sync_meetings = $4,
			     include_org_wide_events = $5, import_private_as_busy = $6,
			     updated_at = $7
			 WHERE organisation_id = $8 AND id = $9`,
			nextCalName, nextDir, nextSyncEvents, nextSyncMeetings,
			nextOrgWide, nextPrivate, now, scope.OrgID, conn.ID,
		); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
	}

	auditReason := "outlook.settings_updated"
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "calendar.outlook_settings_updated",
		ResourceType: "outlook_calendar",
		ResourceID:   &conn.ID,
		Result:       audit.ResultSuccess,
		Reason:       &auditReason,
		After: &audit.MetaInput{
			Data: map[string]any{
				"syncDirection":        nextDir,
				"syncEvents":           nextSyncEvents,
				"syncMeetings":         nextSyncMeetings,
				"includeOrgWideEvents": nextOrgWide,
				"importPrivateAsBusy":  nextPrivate,
				"calendarChanged":      calendarChanged,
			},
			Allow: []string{
				"syncDirection", "syncEvents", "syncMeetings",
				"includeOrgWideEvents", "importPrivateAsBusy", "calendarChanged",
			},
		},
	}); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if calendarChanged {
		h.Service.deleteWebhookSubscriptionBestEffort(ctx, scope.OrgID, conn.ID, conn.SubscriptionID)
		if h.Service.cfg.WebhookEnabled() {
			if tok, err := h.Service.EnsureFreshToken(ctx, scope.OrgID, conn.ID); err == nil {
				_ = h.Service.ensureWebhookSubscription(ctx, scope.OrgID, conn.ID, tok, nextCalID)
			}
		}
	}

	updated, err := h.Service.loadConnectionByID(ctx, scope.OrgID, conn.ID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	view, err := h.Service.buildConnectionView(ctx, scope.OrgID, updated)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"connection": view})
}

// DELETE /api/calendar/outlook
func (h *Handler) handleDisconnect(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if !hasCalendarAccess(tc) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	scope, err := db.ScopeFromContext(ctx, h.Service.pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := scope.AssertWritable(); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	conn, err := h.Service.loadConnectionByUser(ctx, scope.OrgID, tc.UserID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if conn == nil {
		middleware.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}

	h.Service.deleteWebhookSubscriptionBestEffort(ctx, scope.OrgID, conn.ID, conn.SubscriptionID)

	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx,
		`DELETE FROM outlook_calendar_connections
		 WHERE organisation_id = $1 AND id = $2 AND user_id = $3`,
		scope.OrgID, conn.ID, tc.UserID,
	); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	auditReason := "outlook.disconnected"
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "calendar.outlook_disconnected",
		ResourceType: "outlook_calendar",
		ResourceID:   &conn.ID,
		Result:       audit.ResultSuccess,
		Reason:       &auditReason,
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

// POST /api/calendar/outlook/calendars
func (h *Handler) handleCreateCalendar(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if !hasCalendarAccess(tc) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	scope, err := db.ScopeFromContext(ctx, h.Service.pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := scope.AssertWritable(); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	var body struct {
		Name string `json:"name"`
	}
	if err := decodeOptionalJSON(r, &body); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	calName := strings.TrimSpace(body.Name)
	if calName == "" {
		calName = "BlakPath"
	}
	if len(calName) > 120 {
		middleware.WriteError(w, r, db.ErrValidation("Calendar name is too long"))
		return
	}

	conn, err := h.Service.loadConnectionByUser(ctx, scope.OrgID, tc.UserID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if conn == nil {
		middleware.WriteError(w, r, db.ErrNotFound("Outlook connection not found"))
		return
	}

	tok, err := h.Service.EnsureFreshToken(ctx, scope.OrgID, conn.ID)
	if err != nil {
		if errors.Is(err, ErrReauthRequired) {
			middleware.WriteError(w, r, db.NewAppError(401, "OUTLOOK_REAUTH_REQUIRED", "Reconnect your Microsoft Outlook account."))
			return
		}
		middleware.WriteError(w, r, err)
		return
	}

	created, err := h.Service.graph.CreateCalendar(ctx, tok, calName)
	if err != nil {
		middleware.WriteError(w, r, db.NewAppError(502, "OUTLOOK_GRAPH_ERROR", sanitizeSyncError(err)))
		return
	}

	oldSubID := conn.SubscriptionID
	now := h.Service.now()

	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx,
		`UPDATE outlook_calendar_connections
		 SET outlook_calendar_id = $1, outlook_calendar_name = $2,
		     delta_link_enc = NULL, delta_window_start = NULL, delta_window_end = NULL,
		     subscription_id = NULL, subscription_client_state_hash = NULL, subscription_expires_at = NULL,
		     updated_at = $3
		 WHERE organisation_id = $4 AND id = $5`,
		created.ID, created.Name, now, scope.OrgID, conn.ID,
	); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	auditReason := "outlook.calendar_created"
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "calendar.outlook_calendar_created",
		ResourceType: "outlook_calendar",
		ResourceID:   &conn.ID,
		Result:       audit.ResultSuccess,
		Reason:       &auditReason,
	}); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	h.Service.deleteWebhookSubscriptionBestEffort(ctx, scope.OrgID, conn.ID, oldSubID)
	if h.Service.cfg.WebhookEnabled() {
		_ = h.Service.ensureWebhookSubscription(ctx, scope.OrgID, conn.ID, tok, created.ID)
	}

	updated, err := h.Service.loadConnectionByID(ctx, scope.OrgID, conn.ID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	view, err := h.Service.buildConnectionView(ctx, scope.OrgID, updated)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusCreated, map[string]any{
		"calendar":   created,
		"connection": view,
	})
}

// POST /api/calendar/outlook/sync
func (h *Handler) handleSyncNow(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if !hasCalendarAccess(tc) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	scope, err := db.ScopeFromContext(ctx, h.Service.pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := scope.AssertWritable(); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	var body struct {
		FullResync bool `json:"fullResync"`
	}
	if err := decodeOptionalJSON(r, &body); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	conn, err := h.Service.loadConnectionByUser(ctx, scope.OrgID, tc.UserID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if conn == nil {
		middleware.WriteError(w, r, db.ErrNotFound("Outlook connection not found"))
		return
	}

	run, syncErr := h.Service.SyncConnection(ctx, scope.OrgID, conn.ID, SyncOptions{
		Trigger:    TriggerManual,
		FullResync: body.FullResync,
	})
	if errors.Is(syncErr, ErrSyncInProgress) {
		middleware.WriteError(w, r, ErrSyncInProgress)
		return
	}
	if errors.Is(syncErr, ErrReauthRequired) {
		if run != nil {
			h.Service.RecordSyncAudit(ctx, conn.ID, run)
		}
		middleware.WriteError(w, r, db.NewAppError(401, "OUTLOOK_REAUTH_REQUIRED", "Reconnect your Microsoft Outlook account."))
		return
	}
	if run != nil {
		h.Service.RecordSyncAudit(ctx, conn.ID, run)
	}
	if syncErr != nil && run == nil {
		middleware.WriteError(w, r, syncErr)
		return
	}

	updated, err := h.Service.loadConnectionByID(ctx, scope.OrgID, conn.ID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	view, err := h.Service.buildConnectionView(ctx, scope.OrgID, updated)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	status := http.StatusOK
	if syncErr != nil {
		status = http.StatusBadGateway
	}
	middleware.WriteJSON(w, status, map[string]any{
		"run":        run,
		"connection": view,
	})
}

type webhookSubRecord struct {
	ConnectionID    string
	OrganisationID  string
	ClientStateHash string
	Status          string
}

// lookupConnectionBySubscriptionID resolves an unauthenticated Microsoft Graph
// webhook subscriptionId to its tenant connection so clientState can be verified
// in constant time. Resolves the routing organisation_id via the minimal
// SECURITY DEFINER helper blakpath_lookup_outlook_subscription_org, then reads
// the connection record under db.ScopeFor(pool, orgID) (RLS-enforced).
func (h *Handler) lookupConnectionBySubscriptionID(ctx context.Context, subID string) (*webhookSubRecord, error) {
	var resolvedOrgID *string
	if err := h.Service.pool.QueryRow(ctx, `SELECT public.blakpath_lookup_outlook_subscription_org($1)::text`, subID).Scan(&resolvedOrgID); err != nil {
		return nil, err
	}
	if resolvedOrgID == nil || *resolvedOrgID == "" {
		return nil, nil
	}

	var rec webhookSubRecord
	var hash *string
	err := db.ScopeFor(h.Service.pool, *resolvedOrgID).QueryRow(ctx,
		`SELECT id, organisation_id, subscription_client_state_hash, status
		 FROM outlook_calendar_connections
		 WHERE organisation_id = $1 AND subscription_id = $2
		 LIMIT 1`,
		*resolvedOrgID, subID,
	).Scan(&rec.ConnectionID, &rec.OrganisationID, &hash, &rec.Status)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if hash != nil {
		rec.ClientStateHash = *hash
	}
	return &rec, nil
}

// POST /api/calendar/outlook/webhook (unauthenticated Graph webhook receiver).
func (h *Handler) handleWebhook(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")

	// 1. Microsoft Graph subscription validation handshake.
	if token := r.URL.Query().Get("validationToken"); token != "" {
		if len(token) > MaxValidationTokenLength {
			middleware.WriteError(w, r, db.ErrValidation("Invalid validationToken"))
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, token)
		return
	}

	// 2. Graph change notification batch.
	var payload struct {
		Value []struct {
			SubscriptionID string `json:"subscriptionId"`
			ClientState    string `json:"clientState"`
			ChangeType     string `json:"changeType"`
			Resource       string `json:"resource"`
		} `json:"value"`
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxWebhookBodyBytes))
	if err != nil || len(strings.TrimSpace(string(raw))) == 0 {
		middleware.WriteJSON(w, http.StatusAccepted, map[string]int{"accepted": 0})
		return
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		middleware.WriteError(w, r, db.ErrValidation("Invalid webhook payload"))
		return
	}

	ctx := r.Context()
	corrID := middleware.GetCorrelationID(ctx)
	if corrID == "" {
		corrID = db.NewUUIDv7()
	}

	seenConns := make(map[string]struct{})
	accepted := 0
	for _, n := range payload.Value {
		subID := strings.TrimSpace(n.SubscriptionID)
		clientState := strings.TrimSpace(n.ClientState)
		if subID == "" || clientState == "" {
			continue
		}
		rec, err := h.lookupConnectionBySubscriptionID(ctx, subID)
		if err != nil || rec == nil || rec.Status != StatusActive || rec.ClientStateHash == "" {
			continue
		}
		gotHash := crypto.SHA256Hex(clientState)
		if !crypto.ConstantTimeEqual(gotHash, rec.ClientStateHash) {
			continue
		}
		if _, dup := seenConns[rec.ConnectionID]; dup {
			continue
		}
		seenConns[rec.ConnectionID] = struct{}{}
		accepted++
		if h.Service.enqueueConnSync != nil {
			_ = h.Service.enqueueConnSync(ctx, rec.OrganisationID, rec.ConnectionID, "webhook", corrID)
		}
	}

	middleware.WriteJSON(w, http.StatusAccepted, map[string]int{"accepted": accepted})
}
