package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/joho/godotenv"
)

// Default pool sizes aligned with src/db/connection-budget.ts.
const (
	DefaultWebPoolMax    = 10
	DefaultWorkerPoolMax = 33
)

var (
	auditDBRolePattern   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,62}$`)
	snsTopicARNPattern   = regexp.MustCompile(`^arn:aws:sns:[a-z0-9-]+:\d{12}:[A-Za-z0-9_-]+$`)
	oauthTenantIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
)

// Config holds centralised, validated server configuration loaded from
// environment variables. Secrets are never included in validation errors.
type Config struct {
	Port      int
	NodeEnv   string
	AppURL    string
	AppRegion string

	// Database
	DatabaseURL           string
	DatabaseMigrationURL  string
	DatabasePoolMax       int
	DatabaseWorkerPoolMax int
	BlakPathProcess       string
	AuditDBAppRole        string

	// Redis
	RedisURL string

	// Auth & session
	BetterAuthSecret        string
	BetterAuthURL           string
	StaffIdleTimeoutMinutes int
	OriginVerifySecret      string

	// Encryption & KMS
	EncryptionMasterKey string
	EncryptionLocalKey  string
	PlatformKMSKeyARN   string
	KMSEndpoint         string

	// Certificate of Aboriginality signing
	CoASigningKeyID       string
	CoASigningLocalKeyPEM string
	CoASigningAlgorithm   string

	// S3 object storage
	S3Region              string
	S3Endpoint            string
	S3ForcePathStyle      bool
	S3AccessKeyID         string
	S3SecretAccessKey     string
	S3BucketQuarantine    string
	S3BucketEvidence      string
	S3BucketAuditAnchors  string
	S3KMSKeyID            string
	AuditAnchorObjectLock bool
	AuditAnchorRetention  int
	AuditAnchorSigningKey string
	AuditAnchorHMACKey    string

	// Antivirus
	ClamAVHost string
	ClamAVPort int

	// Email
	SMTPHost               string
	SMTPPort               int
	SMTPFrom               string
	EmailTransport         string
	SESConfigurationSet    string
	EmailSendRatePerSecond int
	EmailWebhookSecret     string
	EmailSNSTopicARN       string

	// Feature flags & SSO
	AIFeaturesEnabled    bool
	MCPRateLimitPerMin   int
	SSOEntraClientID     string
	SSOEntraClientSecret string
	SSOStateSecret       string

	// Microsoft Outlook Calendar sync
	MicrosoftOAuthClientID     string
	MicrosoftOAuthClientSecret string
	MicrosoftOAuthTenantID     string
	MicrosoftOAuthRedirectURI  string
	MicrosoftGraphWebhookURL   string

	// Operational / bootstrap
	PilotBootstrapToken string
	AllowDevSeed        string
	OperatorOncallEmail string
	WebhookDenyCIDRs    string
	LogLevel            string
	FrontendDistDir     string
}

// IsProduction returns true when NODE_ENV is "production".
func (c *Config) IsProduction() bool {
	return c != nil && c.NodeEnv == "production"
}

// IsDevelopment returns true when NODE_ENV is "development".
func (c *Config) IsDevelopment() bool {
	return c != nil && c.NodeEnv == "development"
}

// IsTest returns true when NODE_ENV is "test".
func (c *Config) IsTest() bool {
	return c != nil && c.NodeEnv == "test"
}

// AppOrigin returns scheme://host for APP_URL (matching JS new URL(APP_URL).origin).
func (c *Config) AppOrigin() (string, error) {
	u, err := url.Parse(c.AppURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", errors.New("APP_URL must be a valid URL with scheme and host")
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host), nil
}

// Load reads optional .env files (without overriding existing environment
// variables) and parses configuration from the process environment.
func Load() (*Config, error) {
	_ = godotenv.Load()
	return LoadFrom(os.LookupEnv)
}

// LoadFrom parses and validates configuration using the supplied lookup
// function. This is pure and safe for concurrent unit tests.
func LoadFrom(lookup func(string) (string, bool)) (*Config, error) {
	var issues []string
	addIssue := func(key, msg string) {
		issues = append(issues, fmt.Sprintf("  - %s: %s", key, msg))
	}

	getStr := func(key, def string) string {
		if v, ok := lookup(key); ok && v != "" {
			return v
		}
		return def
	}

	getInt := func(key string, def int) int {
		v, ok := lookup(key)
		if !ok || strings.TrimSpace(v) == "" {
			return def
		}
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			addIssue(key, "must be an integer")
			return def
		}
		return n
	}

	getBool := func(key string, def bool) bool {
		v, ok := lookup(key)
		if !ok || strings.TrimSpace(v) == "" {
			return def
		}
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "true", "1":
			return true
		case "false", "0":
			return false
		default:
			addIssue(key, "must be true, false, 1, or 0")
			return def
		}
	}

	cfg := &Config{
		Port:      getInt("PORT", 3000),
		NodeEnv:   getStr("NODE_ENV", "development"),
		AppURL:    getStr("APP_URL", "http://localhost:3000"),
		AppRegion: getStr("APP_REGION", "ap-southeast-2"),

		DatabaseURL:           getStr("DATABASE_URL", ""),
		DatabaseMigrationURL:  getStr("DATABASE_MIGRATION_URL", ""),
		DatabasePoolMax:       getInt("DATABASE_POOL_MAX", DefaultWebPoolMax),
		DatabaseWorkerPoolMax: getInt("DATABASE_WORKER_POOL_MAX", DefaultWorkerPoolMax),
		BlakPathProcess:       getStr("BLAKPATH_PROCESS", "web"),
		AuditDBAppRole:        getStr("AUDIT_DB_APP_ROLE", "blakpath_app"),

		RedisURL: getStr("REDIS_URL", ""),

		BetterAuthSecret:        getStr("BETTER_AUTH_SECRET", ""),
		BetterAuthURL:           getStr("BETTER_AUTH_URL", "http://localhost:3000"),
		StaffIdleTimeoutMinutes: getInt("STAFF_IDLE_TIMEOUT_MINUTES", 30),
		OriginVerifySecret:      getStr("ORIGIN_VERIFY_SECRET", ""),

		EncryptionMasterKey: getStr("ENCRYPTION_MASTER_KEY", ""),
		EncryptionLocalKey:  getStr("ENCRYPTION_LOCAL_KEY", ""),
		PlatformKMSKeyARN:   getStr("PLATFORM_KMS_KEY_ARN", ""),
		KMSEndpoint:         getStr("KMS_ENDPOINT", ""),

		CoASigningKeyID:       getStr("COA_SIGNING_KEY_ID", ""),
		CoASigningLocalKeyPEM: getStr("COA_SIGNING_LOCAL_KEY_PEM", ""),
		CoASigningAlgorithm:   getStr("COA_SIGNING_ALGORITHM", ""),

		S3Region:              getStr("S3_REGION", "ap-southeast-2"),
		S3Endpoint:            getStr("S3_ENDPOINT", ""),
		S3ForcePathStyle:      getBool("S3_FORCE_PATH_STYLE", true),
		S3AccessKeyID:         getStr("S3_ACCESS_KEY_ID", ""),
		S3SecretAccessKey:     getStr("S3_SECRET_ACCESS_KEY", ""),
		S3BucketQuarantine:    getStr("S3_BUCKET_QUARANTINE", "blakpath-quarantine"),
		S3BucketEvidence:      getStr("S3_BUCKET_EVIDENCE", "blakpath-evidence"),
		S3BucketAuditAnchors:  getStr("S3_BUCKET_AUDIT_ANCHORS", "blakpath-audit-anchors"),
		S3KMSKeyID:            getStr("S3_KMS_KEY_ID", ""),
		AuditAnchorObjectLock: getBool("AUDIT_ANCHOR_OBJECT_LOCK", false),
		AuditAnchorRetention:  getInt("AUDIT_ANCHOR_RETENTION_DAYS", 2555),
		AuditAnchorSigningKey: getStr("AUDIT_ANCHOR_SIGNING_KEY_ID", ""),
		AuditAnchorHMACKey:    getStr("AUDIT_ANCHOR_HMAC_KEY", ""),

		ClamAVHost: getStr("CLAMAV_HOST", "localhost"),
		ClamAVPort: getInt("CLAMAV_PORT", 3310),

		SMTPHost:               getStr("SMTP_HOST", "localhost"),
		SMTPPort:               getInt("SMTP_PORT", 1025),
		SMTPFrom:               getStr("SMTP_FROM", "BlakPath <no-reply@blakpath.local>"),
		EmailTransport:         getStr("EMAIL_TRANSPORT", "smtp"),
		SESConfigurationSet:    getStr("SES_CONFIGURATION_SET", ""),
		EmailSendRatePerSecond: getInt("EMAIL_SEND_RATE_PER_SECOND", 10),
		EmailWebhookSecret:     getStr("EMAIL_WEBHOOK_SECRET", ""),
		EmailSNSTopicARN:       getStr("EMAIL_SNS_TOPIC_ARN", ""),

		AIFeaturesEnabled:    getBool("AI_FEATURES_ENABLED", false),
		MCPRateLimitPerMin:   getInt("MCP_RATE_LIMIT_PER_MINUTE", 60),
		SSOEntraClientID:     getStr("SSO_ENTRA_CLIENT_ID", ""),
		SSOEntraClientSecret: getStr("SSO_ENTRA_CLIENT_SECRET", ""),
		SSOStateSecret:       getStr("SSO_STATE_SECRET", ""),

		MicrosoftOAuthClientID:     getStr("MICROSOFT_OAUTH_CLIENT_ID", ""),
		MicrosoftOAuthClientSecret: getStr("MICROSOFT_OAUTH_CLIENT_SECRET", ""),
		MicrosoftOAuthTenantID:     getStr("MICROSOFT_OAUTH_TENANT_ID", "common"),
		MicrosoftOAuthRedirectURI:  getStr("MICROSOFT_OAUTH_REDIRECT_URI", ""),
		MicrosoftGraphWebhookURL:   getStr("MICROSOFT_GRAPH_WEBHOOK_URL", ""),

		PilotBootstrapToken: getStr("PILOT_BOOTSTRAP_TOKEN", ""),
		AllowDevSeed:        getStr("ALLOW_DEV_SEED", ""),
		OperatorOncallEmail: getStr("OPERATOR_ONCALL_EMAIL", ""),
		WebhookDenyCIDRs:    getStr("WEBHOOK_DENY_CIDRS", ""),
		LogLevel:            getStr("LOG_LEVEL", "info"),
		FrontendDistDir:     getStr("FRONTEND_DIST_DIR", "../frontend/dist"),
	}

	if cfg.Port < 1 || cfg.Port > 65535 {
		addIssue("PORT", "must be between 1 and 65535")
	}

	switch cfg.NodeEnv {
	case "development", "test", "production":
	default:
		addIssue("NODE_ENV", "must be development, test, or production")
	}

	if !isValidURL(cfg.AppURL) {
		addIssue("APP_URL", "must be a valid URL")
	}
	if !isValidURL(cfg.BetterAuthURL) {
		addIssue("BETTER_AUTH_URL", "must be a valid URL")
	}
	if cfg.DatabaseURL == "" || !isValidURL(cfg.DatabaseURL) {
		addIssue("DATABASE_URL", "must be a valid URL")
	}
	if cfg.DatabaseMigrationURL != "" && !isValidURL(cfg.DatabaseMigrationURL) {
		addIssue("DATABASE_MIGRATION_URL", "must be a valid URL")
	}
	if cfg.DatabasePoolMax <= 0 {
		addIssue("DATABASE_POOL_MAX", "must be positive")
	}
	if cfg.DatabaseWorkerPoolMax <= 0 {
		addIssue("DATABASE_WORKER_POOL_MAX", "must be positive")
	}
	if !auditDBRolePattern.MatchString(cfg.AuditDBAppRole) {
		addIssue("AUDIT_DB_APP_ROLE", "must be a valid Postgres role identifier")
	}
	if cfg.RedisURL == "" || !isValidURL(cfg.RedisURL) {
		addIssue("REDIS_URL", "must be a valid URL")
	}
	if len(cfg.BetterAuthSecret) < 32 {
		addIssue("BETTER_AUTH_SECRET", "must be >= 32 chars")
	}
	if cfg.OriginVerifySecret != "" && len(cfg.OriginVerifySecret) < 32 {
		addIssue("ORIGIN_VERIFY_SECRET", "must be >= 32 chars")
	}
	if cfg.SSOStateSecret != "" && len(cfg.SSOStateSecret) < 32 {
		addIssue("SSO_STATE_SECRET", "must be >= 32 chars")
	}
	if cfg.S3Endpoint != "" && !isValidURL(cfg.S3Endpoint) {
		addIssue("S3_ENDPOINT", "must be a valid URL")
	}
	if cfg.KMSEndpoint != "" && !isValidURL(cfg.KMSEndpoint) {
		addIssue("KMS_ENDPOINT", "must be a valid URL")
	}
	if (cfg.S3AccessKeyID != "") != (cfg.S3SecretAccessKey != "") {
		addIssue("S3_ACCESS_KEY_ID", "S3_ACCESS_KEY_ID and S3_SECRET_ACCESS_KEY must be set together")
	}
	if cfg.EmailTransport != "smtp" && cfg.EmailTransport != "ses" {
		addIssue("EMAIL_TRANSPORT", "must be smtp or ses")
	}
	if cfg.EmailSNSTopicARN != "" && !snsTopicARNPattern.MatchString(cfg.EmailSNSTopicARN) {
		addIssue("EMAIL_SNS_TOPIC_ARN", "must be a valid SNS topic ARN")
	}
	if cfg.MicrosoftOAuthTenantID != "" && !oauthTenantIDPattern.MatchString(cfg.MicrosoftOAuthTenantID) {
		addIssue("MICROSOFT_OAUTH_TENANT_ID", "must be a valid Entra tenant identifier")
	}
	if cfg.MicrosoftOAuthRedirectURI != "" && !isValidURL(cfg.MicrosoftOAuthRedirectURI) {
		addIssue("MICROSOFT_OAUTH_REDIRECT_URI", "must be a valid URL")
	}
	if cfg.MicrosoftGraphWebhookURL != "" && !isValidURL(cfg.MicrosoftGraphWebhookURL) {
		addIssue("MICROSOFT_GRAPH_WEBHOOK_URL", "must be a valid URL")
	}
	if cfg.ClamAVPort <= 0 {
		addIssue("CLAMAV_PORT", "must be positive")
	}
	if cfg.SMTPPort <= 0 {
		addIssue("SMTP_PORT", "must be positive")
	}

	if cfg.IsProduction() {
		if cfg.PilotBootstrapToken != "" {
			addIssue("PILOT_BOOTSTRAP_TOKEN", "must be unset in production")
		}
		if cfg.EncryptionLocalKey != "" {
			addIssue("ENCRYPTION_LOCAL_KEY", "ENCRYPTION_LOCAL_KEY is refused in production — configure KMS")
		}
		if cfg.KMSEndpoint != "" {
			addIssue("KMS_ENDPOINT", "KMS_ENDPOINT is refused in production — configure KMS")
		}
		if cfg.CoASigningLocalKeyPEM != "" {
			addIssue("COA_SIGNING_LOCAL_KEY_PEM", "COA_SIGNING_LOCAL_KEY_PEM is refused in production — configure KMS")
		}
	}

	if len(issues) > 0 {
		return nil, fmt.Errorf("invalid environment configuration:\n%s", strings.Join(issues, "\n"))
	}

	return cfg, nil
}

func isValidURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	return u.Scheme != "" && u.Host != ""
}
