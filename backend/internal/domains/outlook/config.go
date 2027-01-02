// Package outlook implements bilateral 2-way Microsoft Outlook Calendar sync
// over Microsoft Graph v1.0, hardened to BlakPath's tenant isolation, KMS
// envelope encryption, SSRF protection, and committee confidentiality invariants.
package outlook

import (
	"regexp"
	"strings"
	"time"

	"github.com/jusso-dev/BlakPath/backend/internal/config"
	"github.com/jusso-dev/BlakPath/backend/internal/domains/integrations"
)

// OAuth & Microsoft Graph constants.
const (
	OAuthHost     = "login.microsoftonline.com"
	GraphHost     = "graph.microsoft.com"
	OAuthBaseURL  = "https://" + OAuthHost
	GraphBaseURL  = "https://" + GraphHost
	OutlookScopes = "openid profile email offline_access User.Read Calendars.ReadWrite"

	// Sync directions.
	SyncDirectionTwoWay   = "two_way"
	SyncDirectionPushOnly = "push_only"
	SyncDirectionPullOnly = "pull_only"

	// Connection statuses.
	StatusActive         = "active"
	StatusReauthRequired = "reauth_required"
	StatusError          = "error"
	StatusPaused         = "paused"

	// Linked entity types.
	EntityTypeCalendarEvent = "calendar_event"
	EntityTypeMeeting       = "meeting"

	// Item origins.
	OriginBlakPath = "blakpath"
	OriginOutlook  = "outlook"

	// Sync item states.
	SyncStateSynced        = "synced"
	SyncStatePendingPush   = "pending_push"
	SyncStatePendingDelete = "pending_delete"
	SyncStateRemoteDeleted = "remote_deleted"
	SyncStateConflict      = "conflict"
	SyncStateError         = "error"

	// Sync run triggers.
	TriggerManual      = "manual"
	TriggerScheduled   = "scheduled"
	TriggerWebhook     = "webhook"
	TriggerLocalChange = "local_change"
	TriggerInitial     = "initial"

	// Sync run statuses.
	RunStatusRunning   = "running"
	RunStatusCompleted = "completed"
	RunStatusFailed    = "failed"

	// Timing & safety bounds.
	OAuthStateTTL            = 10 * time.Minute
	TokenRefreshBuffer       = 5 * time.Minute
	SyncLockTTL              = 5 * time.Minute
	DeltaWindowPast          = 30 * 24 * time.Hour
	DeltaWindowFuture        = 365 * 24 * time.Hour
	DeltaWindowDriftReset    = 14 * 24 * time.Hour
	MaxDeltaPages            = 50
	MaxGraphRetries          = 3
	SubscriptionDuration     = 48 * time.Hour
	SubscriptionRenewBefore  = 24 * time.Hour
	DefaultReturnPath        = "/meetings"
	DefaultEventTimezone     = "Australia/Sydney"
	MaxErrorMessageLength    = 500
	MaxValidationTokenLength = 2048
)

var tenantIDRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

// Config holds resolved Outlook Calendar OAuth and Graph settings.
type Config struct {
	ClientID     string
	ClientSecret string
	TenantID     string
	RedirectURI  string
	WebhookURL   string
	DenyCIDRs    string
	AppURL       string
}

// ResolveConfig derives Outlook sync configuration from the global server config.
func ResolveConfig(cfg *config.Config) Config {
	if cfg == nil {
		return Config{TenantID: "common"}
	}
	tenant := strings.TrimSpace(cfg.MicrosoftOAuthTenantID)
	if tenant == "" {
		tenant = "common"
	}
	redirectURI := strings.TrimSpace(cfg.MicrosoftOAuthRedirectURI)
	if redirectURI == "" && strings.TrimSpace(cfg.AppURL) != "" {
		redirectURI = strings.TrimRight(strings.TrimSpace(cfg.AppURL), "/") + "/api/calendar/outlook/callback"
	}
	return Config{
		ClientID:     strings.TrimSpace(cfg.MicrosoftOAuthClientID),
		ClientSecret: strings.TrimSpace(cfg.MicrosoftOAuthClientSecret),
		TenantID:     tenant,
		RedirectURI:  redirectURI,
		WebhookURL:   strings.TrimSpace(cfg.MicrosoftGraphWebhookURL),
		DenyCIDRs:    cfg.WebhookDenyCIDRs,
		AppURL:       strings.TrimSpace(cfg.AppURL),
	}
}

// Status reports whether Outlook OAuth is fully configured and, if not, a
// client-safe reason explaining why it is disabled.
func (c Config) Status() (configured bool, disabledReason string) {
	if c.ClientID == "" || c.ClientSecret == "" {
		return false, "Microsoft Outlook Calendar sync is not configured for this environment."
	}
	if !tenantIDRe.MatchString(c.TenantID) {
		return false, "Microsoft Outlook OAuth tenant identifier is invalid."
	}
	if c.RedirectURI == "" {
		return false, "Microsoft Outlook OAuth redirect URI is not configured."
	}
	return true, ""
}

// WebhookEnabled reports whether a valid public HTTPS Microsoft Graph webhook
// notification URL is configured.
func (c Config) WebhookEnabled() bool {
	if c.WebhookURL == "" {
		return false
	}
	_, err := integrations.ValidatePublicHTTPSURL(c.WebhookURL, c.DenyCIDRs)
	return err == nil
}

// IsValidSyncDirection reports whether dir is one of the allowed sync directions.
func IsValidSyncDirection(dir string) bool {
	switch dir {
	case SyncDirectionTwoWay, SyncDirectionPushOnly, SyncDirectionPullOnly:
		return true
	default:
		return false
	}
}
