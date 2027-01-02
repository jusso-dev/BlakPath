package outlook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jusso-dev/BlakPath/backend/internal/domains/integrations"
)

const (
	graphRequestTimeout = 30 * time.Second
	maxGraphBodyBytes   = 8 << 20 // 8 MiB response safety cap
	maxRetryAfterDelay  = 10 * time.Second
)

var (
	// ErrHostNotAllowed indicates a URL (including @odata.nextLink or deltaLink)
	// resolved to a host outside Microsoft's strict allowlist.
	ErrHostNotAllowed = errors.New("outlook: outbound host not allowed")
	// ErrReauthRequired indicates Microsoft rejected the OAuth grant and the user
	// must reconnect their Outlook account.
	ErrReauthRequired = errors.New("outlook: re-authentication required")
)

// GraphError captures structured error responses from Microsoft OAuth or Graph.
type GraphError struct {
	StatusCode int
	Code       string
	Message    string
	RetryAfter time.Duration
}

func (e *GraphError) Error() string {
	if e == nil {
		return ""
	}
	if e.Code != "" {
		return fmt.Sprintf("microsoft graph error %d (%s)", e.StatusCode, e.Code)
	}
	return fmt.Sprintf("microsoft graph error %d", e.StatusCode)
}

// IsAuthError reports whether the error indicates expired or revoked OAuth credentials.
func (e *GraphError) IsAuthError() bool {
	if e == nil {
		return false
	}
	if e.StatusCode == http.StatusUnauthorized {
		return true
	}
	code := strings.ToLower(strings.TrimSpace(e.Code))
	return code == "invalid_grant" || code == "interaction_required" || code == "invalidauthenticationtoken"
}

// IsNotFound reports HTTP 404 or ErrorItemNotFound.
func (e *GraphError) IsNotFound() bool {
	if e == nil {
		return false
	}
	return e.StatusCode == http.StatusNotFound || strings.EqualFold(e.Code, "ErrorItemNotFound")
}

// IsSyncStateReset reports whether Graph requires resetting the deltaLink and
// performing a full window resync (HTTP 410 or syncStateInvalid/NotFound).
func (e *GraphError) IsSyncStateReset() bool {
	if e == nil {
		return false
	}
	if e.StatusCode == http.StatusGone {
		return true
	}
	code := strings.ToLower(strings.TrimSpace(e.Code))
	return code == "syncstateinvalid" || code == "syncstatenotfound" || code == "resyncrequired"
}

// IsRetryable reports whether Graph returned a transient throttling or outage status.
func (e *GraphError) IsRetryable() bool {
	if e == nil {
		return false
	}
	return e.StatusCode == http.StatusTooManyRequests ||
		e.StatusCode == http.StatusServiceUnavailable ||
		e.StatusCode == http.StatusGatewayTimeout
}

// OAuthTokenResponse is returned by Microsoft's OAuth 2.0 token endpoint.
type OAuthTokenResponse struct {
	AccessToken      string `json:"access_token"`
	RefreshToken     string `json:"refresh_token"`
	TokenType        string `json:"token_type"`
	ExpiresIn        int    `json:"expires_in"`
	Scope            string `json:"scope"`
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description"`
}

// GraphUser is returned by GET /v1.0/me.
type GraphUser struct {
	ID                string `json:"id"`
	DisplayName       string `json:"displayName"`
	Mail              string `json:"mail"`
	UserPrincipalName string `json:"userPrincipalName"`
}

// EffectiveEmail returns Mail if set, falling back to UserPrincipalName.
func (u GraphUser) EffectiveEmail() string {
	if s := strings.TrimSpace(u.Mail); s != "" {
		return s
	}
	return strings.TrimSpace(u.UserPrincipalName)
}

// GraphCalendar represents an Outlook calendar returned by Graph.
type GraphCalendar struct {
	ID                string `json:"id"`
	Name              string `json:"name"`
	IsDefaultCalendar bool   `json:"isDefaultCalendar"`
	CanEdit           bool   `json:"canEdit"`
	Color             string `json:"color,omitempty"`
}

// GraphDateTimeZone matches Microsoft Graph's dateTimeTimeZone resource.
type GraphDateTimeZone struct {
	DateTime string `json:"dateTime"`
	TimeZone string `json:"timeZone"`
}

// GraphBody matches Microsoft Graph's itemBody resource.
type GraphBody struct {
	ContentType string `json:"contentType"`
	Content     string `json:"content"`
}

// GraphLocation matches Microsoft Graph's location resource.
type GraphLocation struct {
	DisplayName string `json:"displayName"`
}

// GraphEmailAddress matches Microsoft Graph's emailAddress resource.
type GraphEmailAddress struct {
	Name    string `json:"name,omitempty"`
	Address string `json:"address"`
}

// GraphResponseStatus matches Microsoft Graph's responseStatus resource.
type GraphResponseStatus struct {
	Response string `json:"response"`
	Time     string `json:"time,omitempty"`
}

// GraphAttendee matches Microsoft Graph's attendee resource.
type GraphAttendee struct {
	EmailAddress GraphEmailAddress    `json:"emailAddress"`
	Type         string               `json:"type,omitempty"`
	Status       *GraphResponseStatus `json:"status,omitempty"`
}

// GraphSingleValueExtendedProperty matches Microsoft Graph's MAPI extended property resource.
type GraphSingleValueExtendedProperty struct {
	ID    string `json:"id"`
	Value string `json:"value"`
}

// GraphRemoved represents Graph's `@removed` tombstone marker in delta responses.
type GraphRemoved struct {
	Reason string `json:"reason"`
}

// GraphEvent matches Microsoft Graph's calendar event resource.
type GraphEvent struct {
	ID                            string                             `json:"id"`
	ICalUId                       string                             `json:"iCalUId,omitempty"`
	ChangeKey                     string                             `json:"changeKey,omitempty"`
	Subject                       string                             `json:"subject"`
	Body                          *GraphBody                         `json:"body,omitempty"`
	Location                      *GraphLocation                     `json:"location,omitempty"`
	Start                         *GraphDateTimeZone                 `json:"start,omitempty"`
	End                           *GraphDateTimeZone                 `json:"end,omitempty"`
	IsAllDay                      bool                               `json:"isAllDay"`
	IsCancelled                   bool                               `json:"isCancelled"`
	Sensitivity                   string                             `json:"sensitivity,omitempty"`
	ShowAs                        string                             `json:"showAs,omitempty"`
	Type                          string                             `json:"type,omitempty"`
	LastModifiedDateTime          string                             `json:"lastModifiedDateTime,omitempty"`
	Attendees                     []GraphAttendee                    `json:"attendees,omitempty"`
	SingleValueExtendedProperties []GraphSingleValueExtendedProperty `json:"singleValueExtendedProperties,omitempty"`
	Removed                       *GraphRemoved                      `json:"@removed,omitempty"`
}

// GraphDeltaResponse aggregates all pages returned by calendarView/delta.
type GraphDeltaResponse struct {
	Events    []GraphEvent
	DeltaLink string
	Pages     int
}

// GraphSubscription matches Microsoft Graph's webhook subscription resource.
type GraphSubscription struct {
	ID                 string `json:"id"`
	Resource           string `json:"resource"`
	ChangeType         string `json:"changeType"`
	NotificationURL    string `json:"notificationUrl"`
	ExpirationDateTime string `json:"expirationDateTime"`
	ClientState        string `json:"clientState,omitempty"`
}

// NewSafeHTTPClient creates an HTTP client that enforces SSRF protections at
// dial time (blocking private/loopback/link-local/CGNAT/denyCIDRs) and refuses
// HTTP redirects.
func NewSafeHTTPClient(denyCIDRs string, resolver integrations.HostResolver) *http.Client {
	return &http.Client{
		Timeout: graphRequestTimeout,
		Transport: &http.Transport{
			DialContext:         integrations.SafeDialContext(denyCIDRs, resolver),
			TLSHandshakeTimeout: 10 * time.Second,
			MaxIdleConns:        32,
			IdleConnTimeout:     30 * time.Second,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// GraphClient calls Microsoft OAuth and Microsoft Graph v1.0 endpoints with
// strict host allowlisting, SSRF-protected transport, no redirects, and bounded
// retries on 429/503/504.
type GraphClient struct {
	httpClient       *http.Client
	oauthBaseURL     string
	graphBaseURL     string
	allowedOAuthHost string
	allowedGraphHost string
	allowHTTPTest    bool
	sleepFn          func(ctx context.Context, d time.Duration) error
}

// GraphClientOption customises a GraphClient (primarily for dependency injection in tests).
type GraphClientOption func(*GraphClient)

// WithHTTPClient injects a custom *http.Client (used by tests).
func WithHTTPClient(c *http.Client) GraphClientOption {
	return func(g *GraphClient) {
		if c != nil {
			g.httpClient = c
		}
	}
}

// WithSleepFunc overrides retry sleep behavior (used by tests).
func WithSleepFunc(fn func(ctx context.Context, d time.Duration) error) GraphClientOption {
	return func(g *GraphClient) {
		if fn != nil {
			g.sleepFn = fn
		}
	}
}

// NewGraphClient constructs a production GraphClient with strict allowlists
// (`login.microsoftonline.com` and `graph.microsoft.com`) and SSRF dialer.
func NewGraphClient(denyCIDRs string, resolver integrations.HostResolver, opts ...GraphClientOption) *GraphClient {
	g := &GraphClient{
		httpClient:       NewSafeHTTPClient(denyCIDRs, resolver),
		oauthBaseURL:     OAuthBaseURL,
		graphBaseURL:     GraphBaseURL,
		allowedOAuthHost: OAuthHost,
		allowedGraphHost: GraphHost,
		sleepFn:          defaultContextSleep,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(g)
		}
	}
	return g
}

func defaultContextSleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// ValidateAllowedHostURL verifies raw is a well-formed URL without userinfo,
// using HTTPS (unless allowHTTPTest is enabled for local test servers), whose
// normalised hostname exactly equals expectedHost.
func ValidateAllowedHostURL(raw, expectedHost string, allowHTTP bool) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u == nil {
		return nil, ErrHostNotAllowed
	}
	if u.User != nil {
		return nil, ErrHostNotAllowed
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && !(allowHTTP && scheme == "http") {
		return nil, ErrHostNotAllowed
	}
	host := integrations.NormalizeHost(u.Hostname())
	want := integrations.NormalizeHost(expectedHost)
	if host == "" || want == "" || host != want {
		return nil, ErrHostNotAllowed
	}
	return u, nil
}

func (g *GraphClient) validateOAuthURL(raw string) error {
	_, err := ValidateAllowedHostURL(raw, g.allowedOAuthHost, g.allowHTTPTest)
	return err
}

func (g *GraphClient) validateGraphURL(raw string) error {
	_, err := ValidateAllowedHostURL(raw, g.allowedGraphHost, g.allowHTTPTest)
	return err
}

// BuildAuthorizeURL builds the Microsoft OAuth 2.0 PKCE authorize URL on the
// strict OAuth host.
func (g *GraphClient) BuildAuthorizeURL(tenantID, clientID, redirectURI, state, codeChallenge string) (string, error) {
	if !tenantIDRe.MatchString(tenantID) {
		return "", errors.New("invalid Microsoft tenant ID")
	}
	raw := strings.TrimRight(g.oauthBaseURL, "/") + "/" + url.PathEscape(tenantID) + "/oauth2/v2.0/authorize"
	if err := g.validateOAuthURL(raw); err != nil {
		return "", err
	}
	q := url.Values{}
	q.Set("client_id", clientID)
	q.Set("response_type", "code")
	q.Set("redirect_uri", redirectURI)
	q.Set("response_mode", "query")
	q.Set("scope", OutlookScopes)
	q.Set("state", state)
	q.Set("code_challenge", codeChallenge)
	q.Set("code_challenge_method", "S256")
	q.Set("prompt", "select_account")
	return raw + "?" + q.Encode(), nil
}

// ExchangeCode exchanges an authorization code + PKCE verifier for OAuth tokens.
func (g *GraphClient) ExchangeCode(ctx context.Context, tenantID, clientID, clientSecret, redirectURI, code, codeVerifier string) (*OAuthTokenResponse, error) {
	form := url.Values{}
	form.Set("client_id", clientID)
	form.Set("client_secret", clientSecret)
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", redirectURI)
	form.Set("code_verifier", codeVerifier)
	form.Set("scope", OutlookScopes)
	return g.postOAuthToken(ctx, tenantID, form)
}

// RefreshToken exchanges a refresh token for fresh OAuth tokens.
func (g *GraphClient) RefreshToken(ctx context.Context, tenantID, clientID, clientSecret, refreshToken string) (*OAuthTokenResponse, error) {
	form := url.Values{}
	form.Set("client_id", clientID)
	form.Set("client_secret", clientSecret)
	form.Set("grant_type", "refresh_token")
	form.Set("refresh_token", refreshToken)
	form.Set("scope", OutlookScopes)
	return g.postOAuthToken(ctx, tenantID, form)
}

func (g *GraphClient) postOAuthToken(ctx context.Context, tenantID string, form url.Values) (*OAuthTokenResponse, error) {
	if !tenantIDRe.MatchString(tenantID) {
		return nil, errors.New("invalid Microsoft tenant ID")
	}
	endpoint := strings.TrimRight(g.oauthBaseURL, "/") + "/" + url.PathEscape(tenantID) + "/oauth2/v2.0/token"
	if err := g.validateOAuthURL(endpoint); err != nil {
		return nil, err
	}

	bodyBytes := []byte(form.Encode())
	respBody, status, retryAfter, err := g.doWithRetry(ctx, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Accept", "application/json")
		return req, nil
	})
	if err != nil {
		return nil, err
	}

	var tok OAuthTokenResponse
	_ = json.Unmarshal(respBody, &tok)
	if status < 200 || status >= 300 || tok.Error != "" {
		code := tok.Error
		if code == "" {
			code = http.StatusText(status)
		}
		return nil, &GraphError{
			StatusCode: status,
			Code:       code,
			Message:    tok.ErrorDescription,
			RetryAfter: retryAfter,
		}
	}
	if tok.AccessToken == "" {
		return nil, &GraphError{StatusCode: status, Code: "empty_access_token", Message: "OAuth response missing access_token"}
	}
	return &tok, nil
}

// GetMe loads the authenticated Microsoft user profile.
func (g *GraphClient) GetMe(ctx context.Context, accessToken string) (*GraphUser, error) {
	endpoint := strings.TrimRight(g.graphBaseURL, "/") + "/v1.0/me?$select=id,displayName,mail,userPrincipalName"
	var user GraphUser
	if err := g.doGraphJSON(ctx, http.MethodGet, endpoint, accessToken, nil, nil, &user); err != nil {
		return nil, err
	}
	return &user, nil
}

// ListCalendars lists the user's Outlook calendars.
func (g *GraphClient) ListCalendars(ctx context.Context, accessToken string) ([]GraphCalendar, error) {
	endpoint := strings.TrimRight(g.graphBaseURL, "/") + "/v1.0/me/calendars?$select=id,name,isDefaultCalendar,canEdit,color&$top=100"
	var resp struct {
		Value []GraphCalendar `json:"value"`
	}
	if err := g.doGraphJSON(ctx, http.MethodGet, endpoint, accessToken, nil, nil, &resp); err != nil {
		return nil, err
	}
	if resp.Value == nil {
		return []GraphCalendar{}, nil
	}
	return resp.Value, nil
}

// CreateCalendar creates a dedicated Outlook calendar (e.g., "BlakPath").
func (g *GraphClient) CreateCalendar(ctx context.Context, accessToken, name string) (*GraphCalendar, error) {
	endpoint := strings.TrimRight(g.graphBaseURL, "/") + "/v1.0/me/calendars"
	var cal GraphCalendar
	if err := g.doGraphJSON(ctx, http.MethodPost, endpoint, accessToken, map[string]string{"name": name}, nil, &cal); err != nil {
		return nil, err
	}
	return &cal, nil
}

// CalendarViewDelta fetches all pages of calendar changes from Microsoft Graph
// using either an existing deltaLink or a fresh [windowStart, windowEnd] window.
// Every initial URL, deltaLink, and @odata.nextLink is strictly validated against
// the Microsoft Graph host allowlist.
func (g *GraphClient) CalendarViewDelta(ctx context.Context, accessToken, calendarID string, windowStart, windowEnd time.Time, deltaLink string) (*GraphDeltaResponse, error) {
	var nextURL string
	if strings.TrimSpace(deltaLink) != "" {
		nextURL = strings.TrimSpace(deltaLink)
		if err := g.validateGraphURL(nextURL); err != nil {
			return nil, err
		}
	} else {
		q := url.Values{}
		q.Set("startDateTime", windowStart.UTC().Format(time.RFC3339))
		q.Set("endDateTime", windowEnd.UTC().Format(time.RFC3339))
		q.Set("$expand", fmt.Sprintf("singleValueExtendedProperties($filter=id eq '%s' or id eq '%s')", ExtendedPropEntityID, ExtendedPropOrgID))
		nextURL = strings.TrimRight(g.graphBaseURL, "/") + "/v1.0/me/calendars/" + url.PathEscape(calendarID) + "/calendarView/delta?" + q.Encode()
	}

	headers := map[string]string{
		"Prefer": `outlook.timezone="UTC", odata.maxpagesize=50`,
	}

	out := &GraphDeltaResponse{
		Events: make([]GraphEvent, 0),
	}

	for page := 0; page < MaxDeltaPages && nextURL != ""; page++ {
		if err := g.validateGraphURL(nextURL); err != nil {
			return nil, err
		}
		var pageResp struct {
			Value     []GraphEvent `json:"value"`
			NextLink  string       `json:"@odata.nextLink"`
			DeltaLink string       `json:"@odata.deltaLink"`
		}
		if err := g.doGraphJSON(ctx, http.MethodGet, nextURL, accessToken, nil, headers, &pageResp); err != nil {
			return nil, err
		}
		out.Pages++
		out.Events = append(out.Events, pageResp.Value...)
		if pageResp.DeltaLink != "" {
			if err := g.validateGraphURL(pageResp.DeltaLink); err != nil {
				return nil, err
			}
			out.DeltaLink = pageResp.DeltaLink
		}
		nextURL = strings.TrimSpace(pageResp.NextLink)
	}

	return out, nil
}

// CreateEvent creates a new event in the user's Outlook calendar.
func (g *GraphClient) CreateEvent(ctx context.Context, accessToken, calendarID string, payload map[string]any) (*GraphEvent, error) {
	endpoint := strings.TrimRight(g.graphBaseURL, "/") + "/v1.0/me/calendars/" + url.PathEscape(calendarID) + "/events"
	headers := map[string]string{"Prefer": `outlook.timezone="UTC"`}
	var ev GraphEvent
	if err := g.doGraphJSON(ctx, http.MethodPost, endpoint, accessToken, payload, headers, &ev); err != nil {
		return nil, err
	}
	return &ev, nil
}

// UpdateEvent patches an existing event in the user's Outlook calendar.
func (g *GraphClient) UpdateEvent(ctx context.Context, accessToken, calendarID, eventID string, payload map[string]any) (*GraphEvent, error) {
	endpoint := strings.TrimRight(g.graphBaseURL, "/") + "/v1.0/me/calendars/" + url.PathEscape(calendarID) + "/events/" + url.PathEscape(eventID)
	headers := map[string]string{"Prefer": `outlook.timezone="UTC"`}
	var ev GraphEvent
	if err := g.doGraphJSON(ctx, http.MethodPatch, endpoint, accessToken, payload, headers, &ev); err != nil {
		return nil, err
	}
	return &ev, nil
}

// DeleteEvent removes an event from the user's Outlook calendar.
func (g *GraphClient) DeleteEvent(ctx context.Context, accessToken, calendarID, eventID string) error {
	endpoint := strings.TrimRight(g.graphBaseURL, "/") + "/v1.0/me/calendars/" + url.PathEscape(calendarID) + "/events/" + url.PathEscape(eventID)
	return g.doGraphJSON(ctx, http.MethodDelete, endpoint, accessToken, nil, nil, nil)
}

// CreateSubscription registers a Graph change notification webhook subscription.
func (g *GraphClient) CreateSubscription(ctx context.Context, accessToken, calendarID, notificationURL, clientState string, expiresAt time.Time) (*GraphSubscription, error) {
	endpoint := strings.TrimRight(g.graphBaseURL, "/") + "/v1.0/subscriptions"
	body := map[string]any{
		"changeType":         "created,updated,deleted",
		"notificationUrl":    notificationURL,
		"resource":           "/me/calendars/" + url.PathEscape(calendarID) + "/events",
		"expirationDateTime": expiresAt.UTC().Format(time.RFC3339),
		"clientState":        clientState,
	}
	var sub GraphSubscription
	if err := g.doGraphJSON(ctx, http.MethodPost, endpoint, accessToken, body, nil, &sub); err != nil {
		return nil, err
	}
	return &sub, nil
}

// RenewSubscription extends an existing Graph webhook subscription.
func (g *GraphClient) RenewSubscription(ctx context.Context, accessToken, subscriptionID string, expiresAt time.Time) (*GraphSubscription, error) {
	endpoint := strings.TrimRight(g.graphBaseURL, "/") + "/v1.0/subscriptions/" + url.PathEscape(subscriptionID)
	body := map[string]any{
		"expirationDateTime": expiresAt.UTC().Format(time.RFC3339),
	}
	var sub GraphSubscription
	if err := g.doGraphJSON(ctx, http.MethodPatch, endpoint, accessToken, body, nil, &sub); err != nil {
		return nil, err
	}
	return &sub, nil
}

// DeleteSubscription cancels a Graph webhook subscription.
func (g *GraphClient) DeleteSubscription(ctx context.Context, accessToken, subscriptionID string) error {
	endpoint := strings.TrimRight(g.graphBaseURL, "/") + "/v1.0/subscriptions/" + url.PathEscape(subscriptionID)
	return g.doGraphJSON(ctx, http.MethodDelete, endpoint, accessToken, nil, nil, nil)
}

func (g *GraphClient) doGraphJSON(ctx context.Context, method, endpoint, accessToken string, body any, extraHeaders map[string]string, out any) error {
	if err := g.validateGraphURL(endpoint); err != nil {
		return err
	}
	var payloadBytes []byte
	if body != nil {
		var err error
		payloadBytes, err = json.Marshal(body)
		if err != nil {
			return fmt.Errorf("marshal graph request: %w", err)
		}
	}

	respBody, status, retryAfter, err := g.doWithRetry(ctx, func() (*http.Request, error) {
		var reader io.Reader
		if payloadBytes != nil {
			reader = bytes.NewReader(payloadBytes)
		}
		req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+accessToken)
		req.Header.Set("Accept", "application/json")
		if payloadBytes != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range extraHeaders {
			req.Header.Set(k, v)
		}
		return req, nil
	})
	if err != nil {
		return err
	}

	if status < 200 || status >= 300 {
		return parseGraphError(status, respBody, retryAfter)
	}
	if out != nil && len(bytes.TrimSpace(respBody)) > 0 {
		if err := json.Unmarshal(respBody, out); err != nil {
			return fmt.Errorf("decode graph response: %w", err)
		}
	}
	return nil
}

func (g *GraphClient) doWithRetry(ctx context.Context, buildReq func() (*http.Request, error)) ([]byte, int, time.Duration, error) {
	var (
		respBody   []byte
		status     int
		retryAfter time.Duration
	)
	for attempt := 0; attempt <= MaxGraphRetries; attempt++ {
		req, err := buildReq()
		if err != nil {
			return nil, 0, 0, err
		}
		resp, err := g.httpClient.Do(req)
		if err != nil {
			return nil, 0, 0, err
		}
		respBody, readErr := io.ReadAll(io.LimitReader(resp.Body, maxGraphBodyBytes))
		_ = resp.Body.Close()
		if readErr != nil {
			return nil, resp.StatusCode, 0, readErr
		}
		status = resp.StatusCode
		retryAfter = parseRetryAfter(resp.Header.Get("Retry-After"))

		if (status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable || status == http.StatusGatewayTimeout) && attempt < MaxGraphRetries {
			delay := retryAfter
			if delay <= 0 {
				delay = 500 * time.Millisecond * time.Duration(1<<attempt)
			}
			if delay > maxRetryAfterDelay {
				delay = maxRetryAfterDelay
			}
			if err := g.sleepFn(ctx, delay); err != nil {
				return nil, status, retryAfter, err
			}
			continue
		}
		return respBody, status, retryAfter, nil
	}
	return respBody, status, retryAfter, nil
}

func parseRetryAfter(raw string) time.Duration {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0
	}
	if secs, err := strconv.Atoi(s); err == nil && secs > 0 {
		d := time.Duration(secs) * time.Second
		if d > maxRetryAfterDelay {
			return maxRetryAfterDelay
		}
		return d
	}
	if t, err := http.ParseTime(s); err == nil {
		d := time.Until(t)
		if d > 0 {
			if d > maxRetryAfterDelay {
				return maxRetryAfterDelay
			}
			return d
		}
	}
	return 0
}

func parseGraphError(status int, body []byte, retryAfter time.Duration) *GraphError {
	var envelope struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &envelope)
	code := strings.TrimSpace(envelope.Error.Code)
	if code == "" {
		code = http.StatusText(status)
	}
	return &GraphError{
		StatusCode: status,
		Code:       code,
		Message:    truncateString(strings.TrimSpace(envelope.Error.Message), 300),
		RetryAfter: retryAfter,
	}
}
