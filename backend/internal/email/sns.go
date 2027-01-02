package email

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	// WebhookSecretHeader is the shared-secret header checked on SNS webhook requests.
	WebhookSecretHeader = "x-email-webhook-secret"

	maxWebhookSecretLen = 1024
	maxCertPEMBytes     = 64 * 1024
	certClockSkew       = 5 * time.Minute
)

var (
	// ErrInvalidWebhookSecret indicates a missing or mismatched webhook secret header.
	ErrInvalidWebhookSecret = errors.New("invalid email webhook secret")
	// ErrInvalidCertURL indicates SigningCertURL is not a valid AWS SNS PEM endpoint.
	ErrInvalidCertURL = errors.New("disallowed SNS signing certificate URL")
	// ErrInvalidSNSSignature indicates the SNS message signature failed verification.
	ErrInvalidSNSSignature = errors.New("invalid SNS message signature")
	// ErrTopicARNMismatch indicates the SNS message TopicArn did not match the pinned topic.
	ErrTopicARNMismatch = errors.New("SNS TopicArn does not match expected topic")

	snsHostRe         = regexp.MustCompile(`^sns\.[a-z0-9-]+\.amazonaws\.com(\.cn)?$`)
	signingCertPathRe = regexp.MustCompile(`^/SimpleNotificationService-[A-Za-z0-9]+\.pem$`)
)

// SNSEnvelope represents the JSON envelope delivered by Amazon SNS over HTTPS.
type SNSEnvelope struct {
	Type             string  `json:"Type"`
	MessageId        *string `json:"MessageId"`
	Token            *string `json:"Token"`
	TopicArn         *string `json:"TopicArn"`
	Message          *string `json:"Message"`
	SubscribeURL     *string `json:"SubscribeURL"`
	Timestamp        *string `json:"Timestamp"`
	SignatureVersion *string `json:"SignatureVersion"`
	Signature        *string `json:"Signature"`
	SigningCertURL   *string `json:"SigningCertURL"`
	Subject          *string `json:"Subject"`
}

// SESEvent represents an SES Bounce or Complaint notification payload decoded
// from SNSEnvelope.Message.
type SESEvent struct {
	EventType        string        `json:"eventType"`
	NotificationType string        `json:"notificationType"`
	Bounce           *SESBounce    `json:"bounce,omitempty"`
	Complaint        *SESComplaint `json:"complaint,omitempty"`
}

// SESBounce describes an SES bounce event.
type SESBounce struct {
	BounceType        string              `json:"bounceType"`
	BounceSubType     string              `json:"bounceSubType"`
	BouncedRecipients []SESEmailRecipient `json:"bouncedRecipients"`
}

// SESComplaint describes an SES complaint event.
type SESComplaint struct {
	ComplaintFeedbackType string              `json:"complaintFeedbackType"`
	ComplainedRecipients  []SESEmailRecipient `json:"complainedRecipients"`
}

// SESEmailRecipient carries one email address from an SES bounce/complaint event.
type SESEmailRecipient struct {
	EmailAddress string `json:"emailAddress"`
}

// WebhookSecretMatches performs a constant-time SHA-256 comparison of provided
// against expected, rejecting empty or oversized (>1024 bytes) values.
func WebhookSecretMatches(provided, expected string) bool {
	if provided == "" || len(provided) > maxWebhookSecretLen || expected == "" {
		return false
	}
	actual := sha256.Sum256([]byte(provided))
	wanted := sha256.Sum256([]byte(expected))
	return subtle.ConstantTimeCompare(actual[:], wanted[:]) == 1
}

func parseSNSHttpsURL(raw string) (*url.URL, bool) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, false
	}
	if u.Scheme != "https" {
		return nil, false
	}
	if u.User != nil {
		return nil, false
	}
	port := u.Port()
	if port != "" && port != "443" {
		return nil, false
	}
	if u.Fragment != "" {
		return nil, false
	}
	if !snsHostRe.MatchString(u.Hostname()) {
		return nil, false
	}
	return u, true
}

// IsAllowedSigningCertURL verifies that raw is an HTTPS AWS SNS signing
// certificate URL (`https://sns.<region>.amazonaws.com/SimpleNotificationService-*.pem`)
// with no query string, fragment, credentials, or non-443 port.
func IsAllowedSigningCertURL(raw string) bool {
	u, ok := parseSNSHttpsURL(raw)
	if !ok || u.RawQuery != "" {
		return false
	}
	return signingCertPathRe.MatchString(u.Path)
}

// IsAllowedSubscribeURL verifies that raw is a valid AWS SNS ConfirmSubscription URL.
func IsAllowedSubscribeURL(raw string) bool {
	u, ok := parseSNSHttpsURL(raw)
	if !ok {
		return false
	}
	return u.Path == "/" || u.Path == ""
}

func appendSignedField(b *strings.Builder, key string, val *string) bool {
	if val == nil {
		return false
	}
	b.WriteString(key)
	b.WriteByte('\n')
	b.WriteString(*val)
	b.WriteByte('\n')
	return true
}

// SNSStringToSign constructs the canonical AWS SNS signing string for
// Notification, SubscriptionConfirmation, and UnsubscribeConfirmation messages.
func SNSStringToSign(env SNSEnvelope) (string, bool) {
	var b strings.Builder
	switch env.Type {
	case "Notification":
		if !appendSignedField(&b, "Message", env.Message) {
			return "", false
		}
		if !appendSignedField(&b, "MessageId", env.MessageId) {
			return "", false
		}
		if env.Subject != nil {
			appendSignedField(&b, "Subject", env.Subject)
		}
		if !appendSignedField(&b, "Timestamp", env.Timestamp) {
			return "", false
		}
		if !appendSignedField(&b, "TopicArn", env.TopicArn) {
			return "", false
		}
		t := env.Type
		appendSignedField(&b, "Type", &t)
		return b.String(), true

	case "SubscriptionConfirmation", "UnsubscribeConfirmation":
		if !appendSignedField(&b, "Message", env.Message) {
			return "", false
		}
		if !appendSignedField(&b, "MessageId", env.MessageId) {
			return "", false
		}
		if !appendSignedField(&b, "SubscribeURL", env.SubscribeURL) {
			return "", false
		}
		if !appendSignedField(&b, "Timestamp", env.Timestamp) {
			return "", false
		}
		if !appendSignedField(&b, "Token", env.Token) {
			return "", false
		}
		if !appendSignedField(&b, "TopicArn", env.TopicArn) {
			return "", false
		}
		t := env.Type
		appendSignedField(&b, "Type", &t)
		return b.String(), true

	default:
		return "", false
	}
}

// ParseSNSEnvelope unmarshals an SNS JSON request body.
func ParseSNSEnvelope(body []byte) (SNSEnvelope, error) {
	var env SNSEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		return SNSEnvelope{}, fmt.Errorf("parse SNS envelope: %w", err)
	}
	if env.Type == "" {
		return SNSEnvelope{}, errors.New("SNS envelope missing Type")
	}
	return env, nil
}

// ParseSESEvent parses the inner SES JSON message from an SNS Notification.
func ParseSESEvent(message string) (SESEvent, error) {
	var ev SESEvent
	if err := json.Unmarshal([]byte(message), &ev); err != nil {
		return SESEvent{}, fmt.Errorf("parse SES event: %w", err)
	}
	return ev, nil
}

// VerifySNSSignature verifies that certPEM validly signs env under SignatureVersion
// "1" (SHA1WithRSA) or "2" (SHA256WithRSA) and that the certificate is valid at now.
func VerifySNSSignature(env SNSEnvelope, certPEM []byte, now time.Time) error {
	if env.SignatureVersion == nil || env.Signature == nil {
		return ErrInvalidSNSSignature
	}
	var algo x509.SignatureAlgorithm
	switch *env.SignatureVersion {
	case "1":
		algo = x509.SHA1WithRSA
	case "2":
		algo = x509.SHA256WithRSA
	default:
		return ErrInvalidSNSSignature
	}

	canonical, ok := SNSStringToSign(env)
	if !ok {
		return ErrInvalidSNSSignature
	}

	sigBytes, err := base64.StdEncoding.DecodeString(*env.Signature)
	if err != nil {
		return fmt.Errorf("%w: base64 decode: %v", ErrInvalidSNSSignature, err)
	}

	block, _ := pem.Decode(certPEM)
	if block == nil {
		return fmt.Errorf("%w: invalid PEM", ErrInvalidSNSSignature)
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return fmt.Errorf("%w: parse cert: %v", ErrInvalidSNSSignature, err)
	}
	if now.IsZero() {
		now = time.Now()
	}
	if now.Add(certClockSkew).Before(cert.NotBefore) || now.Add(-certClockSkew).After(cert.NotAfter) {
		return fmt.Errorf("%w: certificate expired or not yet valid", ErrInvalidSNSSignature)
	}
	if err := cert.CheckSignature(algo, []byte(canonical), sigBytes); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidSNSSignature, err)
	}
	return nil
}

// SNSVerifier authenticates incoming AWS SNS webhook calls by checking the
// shared secret header, validating SigningCertURL, fetching and caching the
// X.509 certificate, verifying the cryptographic signature, and pinning TopicArn.
type SNSVerifier struct {
	WebhookSecret    string
	ExpectedTopicARN string
	HTTPClient       *http.Client
	Now              func() time.Time

	// certFetcher is overridable in unit tests; defaults to fetchCert over HTTPClient.
	certFetcher func(ctx context.Context, certURL string) ([]byte, error)

	mu        sync.RWMutex
	certCache map[string][]byte
}

// VerifyRequest authenticates an SNS webhook request body and secret header.
func (v *SNSVerifier) VerifyRequest(ctx context.Context, providedSecret string, body []byte) (SNSEnvelope, error) {
	if v.WebhookSecret != "" && !WebhookSecretMatches(providedSecret, v.WebhookSecret) {
		return SNSEnvelope{}, ErrInvalidWebhookSecret
	}

	env, err := ParseSNSEnvelope(body)
	if err != nil {
		return SNSEnvelope{}, err
	}

	if env.SigningCertURL == nil || !IsAllowedSigningCertURL(*env.SigningCertURL) {
		return SNSEnvelope{}, ErrInvalidCertURL
	}

	certPEM, err := v.getCert(ctx, *env.SigningCertURL)
	if err != nil {
		return SNSEnvelope{}, err
	}

	now := time.Now()
	if v.Now != nil {
		now = v.Now()
	}
	if err := VerifySNSSignature(env, certPEM, now); err != nil {
		return SNSEnvelope{}, err
	}

	if v.ExpectedTopicARN != "" {
		if env.TopicArn == nil || *env.TopicArn != v.ExpectedTopicARN {
			return SNSEnvelope{}, ErrTopicARNMismatch
		}
	}

	return env, nil
}

func (v *SNSVerifier) getCert(ctx context.Context, certURL string) ([]byte, error) {
	v.mu.RLock()
	if cached, ok := v.certCache[certURL]; ok {
		v.mu.RUnlock()
		return cached, nil
	}
	v.mu.RUnlock()

	fetcher := v.certFetcher
	if fetcher == nil {
		fetcher = v.fetchCertHTTP
	}
	pemBytes, err := fetcher(ctx, certURL)
	if err != nil {
		return nil, err
	}

	v.mu.Lock()
	if v.certCache == nil {
		v.certCache = make(map[string][]byte)
	}
	v.certCache[certURL] = pemBytes
	v.mu.Unlock()
	return pemBytes, nil
}

func (v *SNSVerifier) fetchCertHTTP(ctx context.Context, certURL string) ([]byte, error) {
	client := v.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, certURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch SNS signing cert: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch SNS signing cert: HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, maxCertPEMBytes))
}
