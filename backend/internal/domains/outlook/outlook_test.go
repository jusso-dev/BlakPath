package outlook

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jusso-dev/BlakPath/backend/internal/config"
	"github.com/jusso-dev/BlakPath/backend/internal/crypto"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
	"github.com/jusso-dev/BlakPath/backend/internal/tenantcrypto"
)

func newTestGraphClient(serverURL string, client *http.Client) *GraphClient {
	u, _ := url.Parse(serverURL)
	g := NewGraphClient("", nil, WithHTTPClient(client), WithSleepFunc(func(context.Context, time.Duration) error { return nil }))
	g.oauthBaseURL = serverURL
	g.graphBaseURL = serverURL
	g.allowedOAuthHost = u.Hostname()
	g.allowedGraphHost = u.Hostname()
	g.allowHTTPTest = true
	return g
}

func TestPKCEAndReturnPathSanitization(t *testing.T) {
	verifier, challenge, err := GeneratePKCE()
	if err != nil {
		t.Fatalf("GeneratePKCE: %v", err)
	}
	if len(verifier) < 43 {
		t.Fatalf("verifier too short: %d", len(verifier))
	}
	sum := sha256.Sum256([]byte(verifier))
	wantChallenge := base64.RawURLEncoding.EncodeToString(sum[:])
	if challenge != wantChallenge {
		t.Fatalf("challenge mismatch: got %q, want %q", challenge, wantChallenge)
	}

	cases := map[string]string{
		"":                    "/meetings",
		"/meetings":           "/meetings",
		"/meetings?tab=cal":   "/meetings?tab=cal",
		"//evil.example":      "/meetings",
		"https://evil.test/x": "/meetings",
		"/bad\r\nHeader: x":   "/meetings",
		`/bad\path`:           "/meetings",
	}
	for in, want := range cases {
		if got := SanitizeReturnPath(in); got != want {
			t.Errorf("SanitizeReturnPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestHostAllowlistSSRFAndNoRedirects(t *testing.T) {
	if _, err := ValidateAllowedHostURL("https://graph.microsoft.com/v1.0/me", GraphHost, false); err != nil {
		t.Fatalf("expected valid graph URL, got %v", err)
	}
	if _, err := ValidateAllowedHostURL("https://login.microsoftonline.com/common/oauth2/v2.0/token", OAuthHost, false); err != nil {
		t.Fatalf("expected valid oauth URL, got %v", err)
	}

	badURLs := []string{
		"http://graph.microsoft.com/v1.0/me",
		"https://user:pass@graph.microsoft.com/v1.0/me",
		"https://graph.microsoft.com.evil.example/v1.0/me",
		"https://169.254.169.254/latest/meta-data",
		"https://127.0.0.1/v1.0/me",
		"https://localhost/v1.0/me",
		"https://evil.example/v1.0/me",
	}
	for _, raw := range badURLs {
		if _, err := ValidateAllowedHostURL(raw, GraphHost, false); !errors.Is(err, ErrHostNotAllowed) {
			t.Errorf("ValidateAllowedHostURL(%q) = %v, want ErrHostNotAllowed", raw, err)
		}
	}

	// Safe HTTP client refuses redirects.
	redirectSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://evil.example/steal", http.StatusFound)
	}))
	defer redirectSrv.Close()

	safeClient := NewSafeHTTPClient("", nil)
	if safeClient.CheckRedirect == nil {
		t.Fatal("expected CheckRedirect on safe HTTP client")
	}
	if err := safeClient.CheckRedirect(nil, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("CheckRedirect err = %v, want ErrUseLastResponse", err)
	}
	// Safe client refuses loopback dial directly.
	if _, err := safeClient.Get(redirectSrv.URL); err == nil {
		t.Fatal("expected safe HTTP client to reject loopback server")
	}

	// Delta query rejects off-allowlist @odata.nextLink.
	evilNextSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"value":           []any{},
			"@odata.nextLink": "https://evil.example/steal-token",
		})
	}))
	defer evilNextSrv.Close()

	g := newTestGraphClient(evilNextSrv.URL, evilNextSrv.Client())
	now := time.Now().UTC()
	_, err := g.CalendarViewDelta(context.Background(), "tok", "cal-1", now.Add(-time.Hour), now.Add(time.Hour), "")
	if !errors.Is(err, ErrHostNotAllowed) {
		t.Fatalf("expected ErrHostNotAllowed for evil nextLink, got %v", err)
	}

	// Delta query rejects off-allowlist decrypted deltaLink before making any HTTP call.
	_, err = g.CalendarViewDelta(context.Background(), "tok", "cal-1", now, now, "https://169.254.169.254/delta")
	if !errors.Is(err, ErrHostNotAllowed) {
		t.Fatalf("expected ErrHostNotAllowed for evil deltaLink, got %v", err)
	}
}

func TestGraphRetryOn429(t *testing.T) {
	attempts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		if attempts < 3 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error":{"code":"TooManyRequests","message":"throttled"}}`)
			return
		}
		_ = json.NewEncoder(w).Encode(GraphUser{ID: "u-1", DisplayName: "Test User", Mail: "test@example.org"})
	}))
	defer srv.Close()

	g := newTestGraphClient(srv.URL, srv.Client())
	me, err := g.GetMe(context.Background(), "access-tok")
	if err != nil {
		t.Fatalf("GetMe failed after retry: %v", err)
	}
	if me.ID != "u-1" || attempts != 3 {
		t.Fatalf("unexpected result me=%+v attempts=%d", me, attempts)
	}
}

func TestMapperConfidentialityPrivacyAndLoopPrevention(t *testing.T) {
	// HTML-wrapped Outlook body matches plain-text BlakPath hash for loop prevention.
	start := time.Date(2026, 7, 15, 1, 0, 0, 0, time.UTC)
	end := time.Date(2026, 7, 15, 2, 0, 0, 0, time.UTC)
	plainHash := CanonicalEventHash("Community Forum", "Bring notes & agenda\nRoom B", "Main Hall", start, &end, false, "scheduled")
	htmlHash := CanonicalEventHash("Community Forum", "<html><body><div>Bring notes &amp; agenda<br/>Room B</div></body></html>", "Main Hall", start, &end, false, "scheduled")
	if plainHash != htmlHash {
		t.Fatalf("HTML-wrapped echo hash mismatch: plain=%s html=%s", plainHash, htmlHash)
	}

	// Confidential committee meeting exports ONLY safe fields + static body.
	orgID := db.NewUUIDv7()
	meetingID := db.NewUUIDv7()
	loc := "Elders Boardroom"
	payload := MapMeetingToGraphPayload(orgID, MeetingRecord{
		ID:             meetingID,
		OrganisationID: orgID,
		Title:          "July Committee Sitting",
		ScheduledStart: start,
		ScheduledEnd:   &end,
		Location:       &loc,
		Status:         "scheduled",
	})
	bodyMap, ok := payload["body"].(map[string]any)
	if !ok || bodyMap["content"] != MeetingStaticBody {
		t.Fatalf("meeting body = %+v, want static %q", payload["body"], MeetingStaticBody)
	}
	rawJSON, _ := json.Marshal(payload)
	if !strings.Contains(string(rawJSON), "meeting:"+meetingID) || !strings.Contains(string(rawJSON), orgID) {
		t.Fatalf("meeting extended properties missing: %s", string(rawJSON))
	}

	// Extended properties round-trip.
	entType, entID, parsedOrg := ParseExtendedProperties([]GraphSingleValueExtendedProperty{
		{ID: strings.ToLower(ExtendedPropEntityID), Value: "meeting:" + meetingID},
		{ID: ExtendedPropOrgID, Value: orgID},
	})
	if entType != EntityTypeMeeting || entID != meetingID || parsedOrg != orgID {
		t.Fatalf("ParseExtendedProperties got (%q,%q,%q)", entType, entID, parsedOrg)
	}

	// Private/confidential Outlook items redact to "Busy (Outlook)".
	fields, redacted, err := MapGraphEventToLocal(GraphEvent{
		ID:          "outlook-priv-1",
		Subject:     "Private Medical Appointment",
		Body:        &GraphBody{ContentType: "html", Content: "<p>Sensitive detail</p>"},
		Location:    &GraphLocation{DisplayName: "Clinic"},
		Start:       &GraphDateTimeZone{DateTime: "2026-07-15T01:00:00.0000000", TimeZone: "UTC"},
		End:         &GraphDateTimeZone{DateTime: "2026-07-15T02:00:00.0000000", TimeZone: "UTC"},
		Sensitivity: "private",
	}, true)
	if err != nil {
		t.Fatalf("MapGraphEventToLocal: %v", err)
	}
	if !redacted || fields.Title != RedactedPrivateTitle || fields.Description != nil || fields.Location != nil {
		t.Fatalf("expected redacted private fields, got redacted=%v fields=%+v", redacted, fields)
	}
}

// ---------------------------------------------------------------------------
// Postgres Integration Tests
// ---------------------------------------------------------------------------

func openTestDB(t *testing.T) (*pgxpool.Pool, *tenantcrypto.Service, *config.Config) {
	t.Helper()
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		dbURL = "postgres://blakpath:blakpath@127.0.0.1:5432/blakpath"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Skipf("postgres unavailable: %v", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		t.Skipf("postgres ping failed: %v", err)
	}
	t.Cleanup(pool.Close)

	cfg := &config.Config{
		NodeEnv:                    "test",
		AppURL:                     "http://localhost:3000",
		MicrosoftOAuthClientID:     "ms-client-id",
		MicrosoftOAuthClientSecret: "ms-client-secret",
		MicrosoftOAuthTenantID:     "common",
		MicrosoftOAuthRedirectURI:  "http://localhost:3000/api/calendar/outlook/callback",
		MicrosoftGraphWebhookURL:   "https://app.blakpath.org.au/api/calendar/outlook/webhook",
	}
	tcSvc := tenantcrypto.NewService(pool, cfg, nil)
	return pool, tcSvc, cfg
}

func seedOrgAndUser(t *testing.T, pool *pgxpool.Pool) (orgID, userID string, tc *db.TenantContext) {
	t.Helper()
	ctx := context.Background()
	orgID = db.NewUUIDv7()
	userID = db.NewUUIDv7()
	slug := "outlook-test-" + orgID[:8]
	email := "user-" + userID[:8] + "@example.test"

	if _, err := pool.Exec(ctx,
		`INSERT INTO organisations (id, slug, legal_name, status) VALUES ($1, $2, 'Outlook Test Org', 'active')`,
		orgID, slug,
	); err != nil {
		t.Fatalf("insert org: %v", err)
	}
	if _, err := pool.Exec(ctx,
		`INSERT INTO users (id, name, email, email_verified) VALUES ($1, 'Test Staff', $2, true)`,
		userID, email,
	); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM organisations WHERE id = $1`, orgID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})

	tc = &db.TenantContext{
		OrganisationID: orgID,
		UserID:         userID,
		MembershipID:   db.NewUUIDv7(),
		Permissions: map[string]bool{
			string(permissions.PermCalendarReadAny):   true,
			string(permissions.PermCalendarCreate):    true,
			string(permissions.PermCalendarUpdateAny): true,
			string(permissions.PermCalendarDeleteAny): true,
			string(permissions.PermMeetingCreate):     true,
			string(permissions.PermMeetingPackAccess): true,
		},
		Roles:         []string{"staff"},
		SessionID:     db.NewUUIDv7(),
		CorrelationID: db.NewUUIDv7(),
		RequestID:     db.NewUUIDv7(),
	}
	return orgID, userID, tc
}

type mockGraphServer struct {
	mu              sync.Mutex
	srv             *httptest.Server
	events          map[string]GraphEvent
	deltaEvents     []GraphEvent
	forceDelta410   bool
	forceRefresh401 bool
	refreshCount    int
	createdEvents   []map[string]any
	updatedEvents   []map[string]any
	deletedEventIDs []string
	lastSubClientSt string
	lastSubID       string
	subDeletedIDs   []string
	nextCreatedSeq  int
}

func newMockGraphServer(t *testing.T) *mockGraphServer {
	t.Helper()
	m := &mockGraphServer{
		events: make(map[string]GraphEvent),
	}
	m.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		defer m.mu.Unlock()

		path := r.URL.Path
		switch {
		case strings.HasSuffix(path, "/oauth2/v2.0/token"):
			_ = r.ParseForm()
			grant := r.FormValue("grant_type")
			if grant == "refresh_token" {
				m.refreshCount++
				if m.forceRefresh401 {
					w.WriteHeader(http.StatusBadRequest)
					_ = json.NewEncoder(w).Encode(map[string]string{
						"error":             "invalid_grant",
						"error_description": "Token revoked",
					})
					return
				}
				_ = json.NewEncoder(w).Encode(OAuthTokenResponse{
					AccessToken:  "refreshed-access-token",
					RefreshToken: "refreshed-refresh-token",
					ExpiresIn:    3600,
					Scope:        OutlookScopes,
				})
				return
			}
			_ = json.NewEncoder(w).Encode(OAuthTokenResponse{
				AccessToken:  "initial-access-token",
				RefreshToken: "initial-refresh-token",
				ExpiresIn:    3600,
				Scope:        OutlookScopes,
			})

		case path == "/v1.0/me":
			_ = json.NewEncoder(w).Encode(GraphUser{
				ID:          "ms-user-1",
				DisplayName: "Aunty Mary",
				Mail:        "mary@org.example.au",
			})

		case path == "/v1.0/me/calendars" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"value": []GraphCalendar{
					{ID: "cal-default", Name: "Calendar", IsDefaultCalendar: true, CanEdit: true},
				},
			})

		case path == "/v1.0/me/calendars" && r.Method == http.MethodPost:
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(GraphCalendar{
				ID: "cal-blakpath", Name: body["name"], CanEdit: true,
			})

		case strings.Contains(path, "/calendarView/delta"):
			if m.forceDelta410 && strings.Contains(r.URL.RawQuery, "deltatoken=stale") {
				m.forceDelta410 = false
				w.WriteHeader(http.StatusGone)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"error": map[string]string{"code": "syncStateInvalid", "message": "delta token expired"},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"value":            m.deltaEvents,
				"@odata.deltaLink": m.srv.URL + "/v1.0/me/calendars/cal-default/calendarView/delta?deltatoken=fresh-1",
			})

		case strings.HasSuffix(path, "/events") && r.Method == http.MethodPost:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			m.createdEvents = append(m.createdEvents, body)
			m.nextCreatedSeq++
			id := "outlook-ev-" + string(rune('0'+m.nextCreatedSeq))
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(GraphEvent{
				ID:                   id,
				ICalUId:              "ical-" + id,
				ChangeKey:            "ck-" + id + "-1",
				LastModifiedDateTime: time.Now().UTC().Format(time.RFC3339),
			})

		case strings.Contains(path, "/events/") && r.Method == http.MethodPatch:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			m.updatedEvents = append(m.updatedEvents, body)
			parts := strings.Split(path, "/events/")
			evID := parts[len(parts)-1]
			_ = json.NewEncoder(w).Encode(GraphEvent{
				ID:                   evID,
				ChangeKey:            "ck-" + evID + "-2",
				LastModifiedDateTime: time.Now().UTC().Format(time.RFC3339),
			})

		case strings.Contains(path, "/events/") && r.Method == http.MethodDelete:
			parts := strings.Split(path, "/events/")
			m.deletedEventIDs = append(m.deletedEventIDs, parts[len(parts)-1])
			w.WriteHeader(http.StatusNoContent)

		case path == "/v1.0/subscriptions" && r.Method == http.MethodPost:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			m.lastSubClientSt, _ = body["clientState"].(string)
			m.lastSubID = "sub-" + db.NewUUIDv7()[:8]
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(GraphSubscription{
				ID:                 m.lastSubID,
				ExpirationDateTime: time.Now().UTC().Add(48 * time.Hour).Format(time.RFC3339),
			})

		case strings.HasPrefix(path, "/v1.0/subscriptions/") && r.Method == http.MethodDelete:
			m.subDeletedIDs = append(m.subDeletedIDs, strings.TrimPrefix(path, "/v1.0/subscriptions/"))
			w.WriteHeader(http.StatusNoContent)

		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(m.srv.Close)
	return m
}

func TestOutlookOAuthBilateralSyncConfidentialityAndWebhookIntegration(t *testing.T) {
	pool, tcSvc, cfg := openTestDB(t)
	orgID, userID, tc := seedOrgAndUser(t, pool)
	ctx := db.WithTenantContext(context.Background(), tc)

	mock := newMockGraphServer(t)
	graphClient := newTestGraphClient(mock.srv.URL, mock.srv.Client())

	var webhookEnqueued []string
	svc := NewService(ServiceOptions{
		Pool:   pool,
		Config: cfg,
		Crypto: tcSvc,
		Graph:  graphClient,
		EnqueueConnSync: func(_ context.Context, oID, cID, mode, _ string) error {
			webhookEnqueued = append(webhookEnqueued, oID+":"+cID+":"+mode)
			return nil
		},
	})
	handler := NewHandler(svc, nil)

	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.URL.Path != "/api/calendar/outlook/webhook" {
				req = req.WithContext(db.WithTenantContext(req.Context(), tc))
			}
			next.ServeHTTP(w, req)
		})
	})
	handler.RegisterRoutes(r)

	// 1. POST /api/calendar/outlook/connect -> authorizeUrl + encrypted PKCE verifier.
	connectRec := httptest.NewRecorder()
	r.ServeHTTP(connectRec, httptest.NewRequest(http.MethodPost, "/api/calendar/outlook/connect", bytes.NewBufferString(`{"returnPath":"/meetings"}`)))
	if connectRec.Code != http.StatusOK {
		t.Fatalf("connect status = %d body = %s", connectRec.Code, connectRec.Body.String())
	}
	var connectBody struct {
		AuthorizeURL string `json:"authorizeUrl"`
	}
	if err := json.Unmarshal(connectRec.Body.Bytes(), &connectBody); err != nil {
		t.Fatalf("decode connect: %v", err)
	}
	parsedAuth, err := url.Parse(connectBody.AuthorizeURL)
	if err != nil {
		t.Fatalf("parse authorizeUrl: %v", err)
	}
	rawState := parsedAuth.Query().Get("state")
	if rawState == "" || parsedAuth.Query().Get("code_challenge_method") != "S256" {
		t.Fatalf("authorizeUrl missing state/PKCE: %s", connectBody.AuthorizeURL)
	}

	// Verify code_verifier_enc is KMS-sealed in DB (not plaintext).
	var storedVerifier string
	if err := pool.QueryRow(ctx,
		`SELECT code_verifier_enc FROM outlook_calendar_oauth_states WHERE organisation_id = $1 AND user_id = $2`,
		orgID, userID,
	).Scan(&storedVerifier); err != nil {
		t.Fatalf("read oauth state: %v", err)
	}
	if !crypto.IsEnvelopeString(storedVerifier) {
		t.Fatalf("code_verifier_enc is not envelope-encrypted: %q", storedVerifier)
	}

	// 2. GET /api/calendar/outlook/callback -> 302 redirect + sealed tokens + webhook sub.
	cbRec := httptest.NewRecorder()
	r.ServeHTTP(cbRec, httptest.NewRequest(http.MethodGet, "/api/calendar/outlook/callback?code=auth-code-1&state="+url.QueryEscape(rawState), nil))
	if cbRec.Code != http.StatusFound || cbRec.Header().Get("Location") != "/meetings?outlook=connected" {
		t.Fatalf("callback status=%d location=%q", cbRec.Code, cbRec.Header().Get("Location"))
	}

	// Replaying the same state must fail (single-use).
	cbReplay := httptest.NewRecorder()
	r.ServeHTTP(cbReplay, httptest.NewRequest(http.MethodGet, "/api/calendar/outlook/callback?code=auth-code-1&state="+url.QueryEscape(rawState), nil))
	if !strings.Contains(cbReplay.Header().Get("Location"), "outlook=error&reason=state_invalid") {
		t.Fatalf("expected state_invalid on replay, got %q", cbReplay.Header().Get("Location"))
	}

	// Verify tokens are envelope-encrypted in DB (never plaintext).
	var connID, accessEnc, refreshEnc string
	if err := pool.QueryRow(ctx,
		`SELECT id, access_token_enc, refresh_token_enc FROM outlook_calendar_connections WHERE organisation_id = $1 AND user_id = $2`,
		orgID, userID,
	).Scan(&connID, &accessEnc, &refreshEnc); err != nil {
		t.Fatalf("read connection: %v", err)
	}
	if !crypto.IsEnvelopeString(accessEnc) || !crypto.IsEnvelopeString(refreshEnc) {
		t.Fatalf("OAuth tokens must be KMS-sealed envelopes")
	}
	if strings.Contains(accessEnc, "initial-access-token") || strings.Contains(refreshEnc, "initial-refresh-token") {
		t.Fatalf("plaintext tokens leaked into database!")
	}

	// 3. Seed a local calendar_event AND a confidential committee meeting (with secret minutes/notes).
	now := time.Now().UTC().Truncate(time.Second)
	evID := db.NewUUIDv7()
	if _, err := pool.Exec(ctx,
		`INSERT INTO calendar_events (id, organisation_id, title, description, location, start_at, end_at, all_day, timezone, status, created_by_user_id)
		 VALUES ($1, $2, 'Community BBQ', 'Bring chairs', 'Park', $3, $4, false, 'Australia/Sydney', 'scheduled', $5)`,
		evID, orgID, now.Add(24*time.Hour), now.Add(25*time.Hour), userID,
	); err != nil {
		t.Fatalf("insert calendar event: %v", err)
	}
	meetingID := db.NewUUIDv7()
	if _, err := pool.Exec(ctx,
		`INSERT INTO meetings (id, organisation_id, title, scheduled_start, scheduled_end, location, status, notes, minutes, quorum_note, created_by_user_id)
		 VALUES ($1, $2, 'Committee Sitting #42', $3, $4, 'Boardroom', 'scheduled', 'CONFIDENTIAL_NOTES_XYZ', 'CONFIDENTIAL_MINUTES_ABC', 'CONFIDENTIAL_QUORUM_123', $5)`,
		meetingID, orgID, now.Add(48*time.Hour), now.Add(50*time.Hour), userID,
	); err != nil {
		t.Fatalf("insert meeting: %v", err)
	}

	// Prepare inbound Outlook events: 1 normal, 1 private, 1 seriesMaster (must skip).
	mock.mu.Lock()
	mock.deltaEvents = []GraphEvent{
		{
			ID:                   "remote-normal-1",
			ChangeKey:            "ck-norm-1",
			Subject:              "External Partner Call",
			Body:                 &GraphBody{ContentType: "html", Content: "<p>Agenda item 1</p>"},
			Location:             &GraphLocation{DisplayName: "Teams"},
			Start:                &GraphDateTimeZone{DateTime: now.Add(72 * time.Hour).Format("2006-01-02T15:04:05"), TimeZone: "UTC"},
			End:                  &GraphDateTimeZone{DateTime: now.Add(73 * time.Hour).Format("2006-01-02T15:04:05"), TimeZone: "UTC"},
			Sensitivity:          "normal",
			LastModifiedDateTime: now.Format(time.RFC3339),
		},
		{
			ID:                   "remote-private-1",
			ChangeKey:            "ck-priv-1",
			Subject:              "SUPER_PRIVATE_DOCTOR_VISIT",
			Body:                 &GraphBody{ContentType: "text", Content: "Private health info"},
			Location:             &GraphLocation{DisplayName: "Secret Clinic"},
			Start:                &GraphDateTimeZone{DateTime: now.Add(96 * time.Hour).Format("2006-01-02T15:04:05"), TimeZone: "UTC"},
			End:                  &GraphDateTimeZone{DateTime: now.Add(97 * time.Hour).Format("2006-01-02T15:04:05"), TimeZone: "UTC"},
			Sensitivity:          "private",
			LastModifiedDateTime: now.Format(time.RFC3339),
		},
		{
			ID:                   "remote-master-1",
			Type:                 "seriesMaster",
			Subject:              "Weekly Standup Master",
			Start:                &GraphDateTimeZone{DateTime: now.Add(120 * time.Hour).Format("2006-01-02T15:04:05"), TimeZone: "UTC"},
			End:                  &GraphDateTimeZone{DateTime: now.Add(121 * time.Hour).Format("2006-01-02T15:04:05"), TimeZone: "UTC"},
			LastModifiedDateTime: now.Format(time.RFC3339),
		},
	}
	mock.mu.Unlock()

	// 4. POST /api/calendar/outlook/sync -> pushes 2 (1 event + 1 meeting), pulls 2 (normal + redacted private), skips seriesMaster!
	syncRec := httptest.NewRecorder()
	r.ServeHTTP(syncRec, httptest.NewRequest(http.MethodPost, "/api/calendar/outlook/sync", bytes.NewBufferString(`{}`)))
	if syncRec.Code != http.StatusOK {
		t.Fatalf("sync status=%d body=%s", syncRec.Code, syncRec.Body.String())
	}
	var syncResp struct {
		Run        SyncRunView    `json:"run"`
		Connection ConnectionView `json:"connection"`
	}
	if err := json.Unmarshal(syncRec.Body.Bytes(), &syncResp); err != nil {
		t.Fatalf("decode sync: %v", err)
	}
	if syncResp.Run.PulledCreated != 2 || syncResp.Run.PushedCreated != 2 || syncResp.Run.SkippedCount < 1 {
		t.Fatalf("unexpected sync counts: %+v", syncResp.Run)
	}
	if syncResp.Connection.SyncedEventCount != 3 || syncResp.Connection.SyncedMeetingCount != 1 {
		t.Fatalf("unexpected synced counts: events=%d meetings=%d", syncResp.Connection.SyncedEventCount, syncResp.Connection.SyncedMeetingCount)
	}

	// Verify confidential meeting fields NEVER appeared in ANY outbound Graph payload!
	mock.mu.Lock()
	createdRaw, _ := json.Marshal(mock.createdEvents)
	mock.mu.Unlock()
	for _, secret := range []string{"CONFIDENTIAL_NOTES_XYZ", "CONFIDENTIAL_MINUTES_ABC", "CONFIDENTIAL_QUORUM_123"} {
		if strings.Contains(string(createdRaw), secret) {
			t.Fatalf("CONFIDENTIALITY VIOLATION: %q leaked to Microsoft Graph payload!", secret)
		}
	}
	if !strings.Contains(string(createdRaw), MeetingStaticBody) {
		t.Fatalf("expected static meeting body in Graph payload: %s", string(createdRaw))
	}

	// Verify private Outlook event was stored redacted as "Busy (Outlook)" with nil description/location.
	var privTitle string
	var privDesc, privLoc *string
	if err := pool.QueryRow(ctx,
		`SELECT e.title, e.description, e.location
		 FROM calendar_events e
		 INNER JOIN outlook_calendar_sync_items si ON si.calendar_event_id = e.id
		 WHERE e.organisation_id = $1 AND si.outlook_event_id = 'remote-private-1'`,
		orgID,
	).Scan(&privTitle, &privDesc, &privLoc); err != nil {
		t.Fatalf("query redacted private event: %v", err)
	}
	if privTitle != RedactedPrivateTitle || privDesc != nil || privLoc != nil {
		t.Fatalf("private event not redacted: title=%q desc=%v loc=%v", privTitle, privDesc, privLoc)
	}

	// 5. Second sync: verify loop prevention + private item NEVER pushed back over Outlook's title!
	mock.mu.Lock()
	beforeUpdates := len(mock.updatedEvents)
	mock.deltaEvents = []GraphEvent{
		{
			ID:                   "outlook-ev-1",
			ChangeKey:            "ck-echo-new",
			Subject:              "Community BBQ",
			Body:                 &GraphBody{ContentType: "html", Content: "<html><body><p>Bring chairs</p></body></html>"},
			Location:             &GraphLocation{DisplayName: "Park"},
			Start:                &GraphDateTimeZone{DateTime: now.Add(24 * time.Hour).Format("2006-01-02T15:04:05"), TimeZone: "UTC"},
			End:                  &GraphDateTimeZone{DateTime: now.Add(25 * time.Hour).Format("2006-01-02T15:04:05"), TimeZone: "UTC"},
			LastModifiedDateTime: now.Add(time.Minute).Format(time.RFC3339),
		},
	}
	mock.mu.Unlock()

	run2, err := svc.SyncConnection(ctx, orgID, connID, SyncOptions{Trigger: TriggerManual})
	if err != nil {
		t.Fatalf("second sync: %v", err)
	}
	if run2.PulledUpdated != 0 || run2.PushedUpdated != 0 || run2.PushedCreated != 0 {
		t.Fatalf("expected zero churn on loop-prevention sync, got %+v", run2)
	}
	mock.mu.Lock()
	afterUpdates := len(mock.updatedEvents)
	mock.mu.Unlock()
	if afterUpdates != beforeUpdates {
		t.Fatalf("expected no Graph PATCH calls on echo/private sync")
	}

	// 6. Inbound @removed on committee meeting MUST NOT delete/cancel `meetings` row!
	var meetingOutlookID string
	if err := pool.QueryRow(ctx,
		`SELECT outlook_event_id FROM outlook_calendar_sync_items WHERE organisation_id = $1 AND meeting_id = $2`,
		orgID, meetingID,
	).Scan(&meetingOutlookID); err != nil {
		t.Fatalf("find meeting sync item: %v", err)
	}
	mock.mu.Lock()
	mock.deltaEvents = []GraphEvent{
		{ID: meetingOutlookID, Removed: &GraphRemoved{Reason: "deleted"}},
		{ID: "remote-normal-1", Removed: &GraphRemoved{Reason: "deleted"}},
	}
	mock.mu.Unlock()

	run3, err := svc.SyncConnection(ctx, orgID, connID, SyncOptions{Trigger: TriggerManual})
	if err != nil {
		t.Fatalf("delete sync: %v", err)
	}
	if run3.PulledDeleted != 2 {
		t.Fatalf("expected PulledDeleted=2, got %+v", run3)
	}
	var mStatus string
	var mDeletedAt *time.Time
	if err := pool.QueryRow(ctx,
		`SELECT status, deleted_at FROM meetings WHERE organisation_id = $1 AND id = $2`,
		orgID, meetingID,
	).Scan(&mStatus, &mDeletedAt); err != nil {
		t.Fatalf("query meeting after outlook delete: %v", err)
	}
	if mStatus != "scheduled" || mDeletedAt != nil {
		t.Fatalf("GOVERNANCE VIOLATION: meeting modified on Outlook delete! status=%q deletedAt=%v", mStatus, mDeletedAt)
	}
	var mSyncState string
	if err := pool.QueryRow(ctx,
		`SELECT sync_state FROM outlook_calendar_sync_items WHERE organisation_id = $1 AND meeting_id = $2`,
		orgID, meetingID,
	).Scan(&mSyncState); err != nil {
		t.Fatalf("query meeting sync_state: %v", err)
	}
	if mSyncState != SyncStateRemoteDeleted {
		t.Fatalf("expected meeting sync_state=remote_deleted, got %q", mSyncState)
	}

	// Normal calendar_event SHOULD be soft-deleted on Outlook @removed.
	var normDeletedAt *time.Time
	if err := pool.QueryRow(ctx,
		`SELECT e.deleted_at
		 FROM calendar_events e
		 INNER JOIN outlook_calendar_sync_items si ON si.calendar_event_id = e.id
		 WHERE e.organisation_id = $1 AND si.outlook_event_id = 'remote-normal-1'`,
		orgID,
	).Scan(&normDeletedAt); err != nil {
		t.Fatalf("query normal event after delete: %v", err)
	}
	if normDeletedAt == nil {
		t.Fatalf("expected remote-normal-1 calendar_event to be soft-deleted")
	}

	// 7. Delta 410 syncStateInvalid recovery test.
	staleEnc, _ := tcSvc.SealField(ctx, orgID, "outlook_calendar_connections", "delta_link_enc", connID, mock.srv.URL+"/v1.0/me/calendars/cal-default/calendarView/delta?deltatoken=stale")
	_, _ = pool.Exec(ctx, `UPDATE outlook_calendar_connections SET delta_link_enc = $1 WHERE organisation_id = $2 AND id = $3`, staleEnc, orgID, connID)
	mock.mu.Lock()
	mock.forceDelta410 = true
	mock.deltaEvents = nil
	mock.mu.Unlock()
	if _, err := svc.SyncConnection(ctx, orgID, connID, SyncOptions{Trigger: TriggerManual}); err != nil {
		t.Fatalf("expected automatic recovery on 410 syncStateInvalid, got %v", err)
	}

	// 8. Webhook validationToken handshake & constant-time clientState verification.
	valRec := httptest.NewRecorder()
	r.ServeHTTP(valRec, httptest.NewRequest(http.MethodPost, "/api/calendar/outlook/webhook?validationToken=hello-graph-123", nil))
	if valRec.Code != http.StatusOK || valRec.Body.String() != "hello-graph-123" || !strings.HasPrefix(valRec.Header().Get("Content-Type"), "text/plain") {
		t.Fatalf("webhook validation handshake failed: code=%d ct=%q body=%q", valRec.Code, valRec.Header().Get("Content-Type"), valRec.Body.String())
	}

	mock.mu.Lock()
	subID := mock.lastSubID
	subState := mock.lastSubClientSt
	mock.mu.Unlock()

	webhookEnqueued = nil
	// Wrong clientState -> 202 accepted:0 (not enqueued).
	badWH := httptest.NewRecorder()
	r.ServeHTTP(badWH, httptest.NewRequest(http.MethodPost, "/api/calendar/outlook/webhook", bytes.NewBufferString(
		`{"value":[{"subscriptionId":"`+subID+`","clientState":"wrong-secret","changeType":"updated"}]}`,
	)))
	if badWH.Code != http.StatusAccepted || len(webhookEnqueued) != 0 {
		t.Fatalf("bad clientState should not enqueue: code=%d enqueued=%v", badWH.Code, webhookEnqueued)
	}

	// Valid clientState -> 202 accepted:1 + IDs-only job enqueued.
	goodWH := httptest.NewRecorder()
	r.ServeHTTP(goodWH, httptest.NewRequest(http.MethodPost, "/api/calendar/outlook/webhook", bytes.NewBufferString(
		`{"value":[{"subscriptionId":"`+subID+`","clientState":"`+subState+`","changeType":"updated"}]}`,
	)))
	if goodWH.Code != http.StatusAccepted || len(webhookEnqueued) != 1 || webhookEnqueued[0] != orgID+":"+connID+":webhook" {
		t.Fatalf("good webhook failed: code=%d enqueued=%v", goodWH.Code, webhookEnqueued)
	}

	// 9. GET /api/calendar/outlook?includeCalendars=true + PATCH settings + POST calendars.
	getRec := httptest.NewRecorder()
	r.ServeHTTP(getRec, httptest.NewRequest(http.MethodGet, "/api/calendar/outlook?includeCalendars=true", nil))
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET status=%d body=%s", getRec.Code, getRec.Body.String())
	}
	var statusResp map[string]any
	_ = json.Unmarshal(getRec.Body.Bytes(), &statusResp)
	if statusResp["configured"] != true || statusResp["canConnect"] != true {
		t.Fatalf("unexpected GET status payload: %+v", statusResp)
	}

	patchRec := httptest.NewRecorder()
	r.ServeHTTP(patchRec, httptest.NewRequest(http.MethodPatch, "/api/calendar/outlook", bytes.NewBufferString(`{"syncDirection":"push_only","importPrivateAsBusy":false}`)))
	if patchRec.Code != http.StatusOK {
		t.Fatalf("PATCH status=%d body=%s", patchRec.Code, patchRec.Body.String())
	}

	createCalRec := httptest.NewRecorder()
	r.ServeHTTP(createCalRec, httptest.NewRequest(http.MethodPost, "/api/calendar/outlook/calendars", bytes.NewBufferString(`{"name":"BlakPath Committee"}`)))
	if createCalRec.Code != http.StatusCreated {
		t.Fatalf("POST calendars status=%d body=%s", createCalRec.Code, createCalRec.Body.String())
	}

	// 10. Sync lock contention returns 409 CONFLICT.
	_, _ = pool.Exec(ctx, `UPDATE outlook_calendar_connections SET sync_lock_until = $1 WHERE organisation_id = $2 AND id = $3`, time.Now().UTC().Add(5*time.Minute), orgID, connID)
	lockedRec := httptest.NewRecorder()
	r.ServeHTTP(lockedRec, httptest.NewRequest(http.MethodPost, "/api/calendar/outlook/sync", bytes.NewBufferString(`{}`)))
	if lockedRec.Code != http.StatusConflict {
		t.Fatalf("expected 409 when locked, got %d body=%s", lockedRec.Code, lockedRec.Body.String())
	}
	_, _ = pool.Exec(ctx, `UPDATE outlook_calendar_connections SET sync_lock_until = NULL WHERE organisation_id = $1 AND id = $2`, orgID, connID)

	// 11. Token refresh invalid_grant transitions connection to reauth_required.
	_, _ = pool.Exec(ctx, `UPDATE outlook_calendar_connections SET token_expires_at = $1 WHERE organisation_id = $2 AND id = $3`, time.Now().UTC().Add(-time.Minute), orgID, connID)
	mock.mu.Lock()
	mock.forceRefresh401 = true
	mock.mu.Unlock()
	if _, err := svc.EnsureFreshToken(ctx, orgID, connID); !errors.Is(err, ErrReauthRequired) {
		t.Fatalf("expected ErrReauthRequired on invalid_grant, got %v", err)
	}
	var connStatus string
	_ = pool.QueryRow(ctx, `SELECT status FROM outlook_calendar_connections WHERE organisation_id = $1 AND id = $2`, orgID, connID).Scan(&connStatus)
	if connStatus != StatusReauthRequired {
		t.Fatalf("expected connection status=reauth_required, got %q", connStatus)
	}

	// 12. DELETE /api/calendar/outlook disconnects cleanly.
	delRec := httptest.NewRecorder()
	r.ServeHTTP(delRec, httptest.NewRequest(http.MethodDelete, "/api/calendar/outlook", nil))
	if delRec.Code != http.StatusOK {
		t.Fatalf("DELETE status=%d body=%s", delRec.Code, delRec.Body.String())
	}

	// Verify all 6 required audit actions were recorded for this org.
	wantActions := []string{
		"calendar.outlook_oauth_started",
		"calendar.outlook_connected",
		"calendar.outlook_settings_updated",
		"calendar.outlook_calendar_created",
		"calendar.outlook_synced",
		"calendar.outlook_disconnected",
	}
	for _, action := range wantActions {
		var count int
		if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM audit_events WHERE organisation_id = $1 AND action = $2`, orgID, action).Scan(&count); err != nil {
			t.Fatalf("query audit %s: %v", action, err)
		}
		if count == 0 {
			t.Errorf("missing expected audit event %q", action)
		}
	}
}
