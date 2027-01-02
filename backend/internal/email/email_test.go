package email

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"log/slog"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sesv2"
	"github.com/aws/smithy-go"
)

type mockSES struct {
	inputs []*sesv2.SendEmailInput
	err    error
}

func (m *mockSES) SendEmail(_ context.Context, in *sesv2.SendEmailInput, _ ...func(*sesv2.Options)) (*sesv2.SendEmailOutput, error) {
	m.inputs = append(m.inputs, in)
	if m.err != nil {
		return nil, m.err
	}
	return &sesv2.SendEmailOutput{MessageId: aws.String("ses-msg-1")}, nil
}

func TestRedactEmail(t *testing.T) {
	if got := RedactEmail("ada@example.com"); got != "a***@example.com" {
		t.Fatalf("got %q", got)
	}
	if got := RedactEmail("a@example.com"); got != "***" {
		t.Fatalf("short local part got %q", got)
	}
	if got := RedactEmail("not-an-email"); got != "***" {
		t.Fatalf("invalid email got %q", got)
	}
}

func TestSenderSESAndRedactedLogging(t *testing.T) {
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, nil))
	sesMock := &mockSES{}
	sender := &Sender{
		cfg: Config{
			Transport:           TransportSES,
			From:                "BlakPath <no-reply@blakpath.local>",
			SESConfigurationSet: "blakpath-events",
		},
		isSuppressed: func(context.Context, string) (bool, error) { return false, nil },
		logger:       logger,
		ses:          sesMock,
	}

	bearerURL := "https://app.example/verify?token=secret-bearer-token"
	tpl := VerificationEmail("Ada", bearerURL)
	if tpl.Subject != "Confirm your BlakPath email address" {
		t.Fatalf("unexpected verification subject: %q", tpl.Subject)
	}

	if err := sender.Send(context.Background(), SendInput{
		To:      "ada@example.com",
		Subject: tpl.Subject,
		Text:    tpl.Text,
	}); err != nil {
		t.Fatalf("Send SES: %v", err)
	}

	if len(sesMock.inputs) != 1 {
		t.Fatalf("expected 1 SES call, got %d", len(sesMock.inputs))
	}
	in := sesMock.inputs[0]
	if aws.ToString(in.ConfigurationSetName) != "blakpath-events" {
		t.Fatalf("expected configuration set, got %q", aws.ToString(in.ConfigurationSetName))
	}
	if aws.ToString(in.Content.Simple.Subject.Data) != "Confirm your BlakPath email address" {
		t.Fatalf("unexpected subject: %q", aws.ToString(in.Content.Simple.Subject.Data))
	}
	if !strings.Contains(aws.ToString(in.Content.Simple.Body.Text.Data), bearerURL) {
		t.Fatalf("body missing bearer URL")
	}

	logs := logBuf.String()
	if !strings.Contains(logs, "a***@example.com") {
		t.Fatalf("expected redacted recipient in logs: %s", logs)
	}
	if strings.Contains(logs, "ada@example.com") || strings.Contains(logs, bearerURL) {
		t.Fatalf("PII or bearer URL leaked into logs: %s", logs)
	}
}

func TestSenderSMTPProductionRefusedAndLocalDelivery(t *testing.T) {
	prodSender := &Sender{
		cfg:    Config{Transport: TransportSMTP, NodeEnv: "production", From: defaultFromAddress},
		logger: slog.Default(),
	}
	if err := prodSender.Send(context.Background(), SendInput{
		To:      "sam@example.com",
		Subject: "Test",
		Text:    "Hello",
	}); !errors.Is(err, ErrSMTPForbiddenInProduction) {
		t.Fatalf("expected ErrSMTPForbiddenInProduction, got %v", err)
	}

	var capturedAddr, capturedFrom, capturedTo string
	var capturedMsg []byte
	var capturedTLS bool
	devSender := &Sender{
		cfg: Config{
			Transport: TransportSMTP,
			NodeEnv:   "development",
			SMTPHost:  "mailpit.internal",
			SMTPPort:  1025,
			From:      "BlakPath <no-reply@blakpath.local>",
		},
		logger: slog.Default(),
		smtpSend: func(_ context.Context, addr, from, to string, msg []byte, useTLS bool) error {
			capturedAddr, capturedFrom, capturedTo, capturedMsg, capturedTLS = addr, from, to, msg, useTLS
			return nil
		},
	}

	if err := devSender.Send(context.Background(), SendInput{
		To:      "sam@example.com",
		Subject: "A form is ready",
		Text:    "Open link",
		HTML:    "<p>Open link</p>",
	}); err != nil {
		t.Fatalf("dev SMTP send: %v", err)
	}
	if capturedAddr != "mailpit.internal:1025" || capturedFrom != "no-reply@blakpath.local" || capturedTo != "sam@example.com" || capturedTLS {
		t.Fatalf("unexpected smtp args: addr=%s from=%s to=%s tls=%v", capturedAddr, capturedFrom, capturedTo, capturedTLS)
	}
	if !bytes.Contains(capturedMsg, []byte("multipart/alternative")) || !bytes.Contains(capturedMsg, []byte("<p>Open link</p>")) {
		t.Fatalf("expected multipart message, got:\n%s", string(capturedMsg))
	}
}

func TestSenderSuppressionAndThrottling(t *testing.T) {
	sesMock := &mockSES{}
	sender := &Sender{
		cfg:          Config{Transport: TransportSES, From: defaultFromAddress},
		isSuppressed: func(context.Context, string) (bool, error) { return true, nil },
		logger:       slog.Default(),
		ses:          sesMock,
	}

	// Default skips silently.
	if err := sender.Send(context.Background(), SendInput{To: "ada@example.com", Subject: "Hi", Text: "x"}); err != nil {
		t.Fatalf("expected silent skip, got %v", err)
	}
	if len(sesMock.inputs) != 0 {
		t.Fatalf("should not send to suppressed address")
	}

	// FailIfSuppressed returns ErrEmailSuppressed.
	if err := sender.Send(context.Background(), SendInput{
		To:               "ada@example.com",
		Subject:          "Invite",
		Text:             "x",
		FailIfSuppressed: true,
	}); !errors.Is(err, ErrEmailSuppressed) {
		t.Fatalf("expected ErrEmailSuppressed, got %v", err)
	}

	// Throttled SES error maps to ErrEmailThrottled.
	throttledSender := &Sender{
		cfg:    Config{Transport: TransportSES, From: defaultFromAddress},
		logger: slog.Default(),
		ses:    &mockSES{err: &smithy.GenericAPIError{Code: "TooManyRequestsException", Message: "rate exceeded"}},
	}
	err := throttledSender.Send(context.Background(), SendInput{To: "ada@example.com", Subject: "Hi", Text: "x"})
	if !errors.Is(err, ErrEmailThrottled) || !IsThrottled(err) {
		t.Fatalf("expected ErrEmailThrottled, got %v", err)
	}
}

func TestEmailTemplates(t *testing.T) {
	reset := PasswordResetEmail("Ada", "https://app.example/reset/tok")
	if reset.Subject != "Reset your BlakPath password" || !strings.Contains(reset.Text, "https://app.example/reset/tok") {
		t.Fatalf("unexpected password reset template: %+v", reset)
	}

	form := FormInvitationEmail("", "Community Statement", "https://app.example/f/1")
	if !strings.Contains(form.Text, "Hi there,") || !strings.Contains(form.Text, `"Community Statement"`) {
		t.Fatalf("unexpected form invitation template: %+v", form)
	}

	member := MembershipInvitationEmail("Wiradjuri Corp", "Case Officer", "https://app.example/join/1")
	if member.Subject != "Invitation to join Wiradjuri Corp in BlakPath" || !strings.Contains(member.Text, "Case Officer") {
		t.Fatalf("unexpected membership invitation template: %+v", member)
	}

	generic := NotificationEmail("Sam", "application.assigned", "https://app.example/notifications", "")
	if generic.Subject != "You have a new notification in BlakPath" || !strings.Contains(generic.Text, "https://app.example/notifications") {
		t.Fatalf("unexpected generic notification template: %+v", generic)
	}

	reminder := NotificationEmail("Sam", "calendar-reminder", "https://app.example/meetings", "15 Oct 2026 at 9:30 am AEDT")
	if reminder.Subject != "Reminder: you have an upcoming event in BlakPath" || !strings.Contains(reminder.Text, "15 Oct 2026 at 9:30 am AEDT") {
		t.Fatalf("unexpected reminder notification template: %+v", reminder)
	}
}

// ---------------------------------------------------------------------------
// SNS webhook verification tests
// ---------------------------------------------------------------------------

func TestWebhookSecretAndURLChecks(t *testing.T) {
	if !WebhookSecretMatches("super-secret-value", "super-secret-value") {
		t.Fatalf("expected matching secret")
	}
	if WebhookSecretMatches("wrong", "super-secret-value") || WebhookSecretMatches("", "super-secret-value") {
		t.Fatalf("expected secret mismatch")
	}
	if WebhookSecretMatches(strings.Repeat("a", 1025), strings.Repeat("a", 1025)) {
		t.Fatalf("expected oversized secret to fail")
	}

	goodCerts := []string{
		"https://sns.ap-southeast-2.amazonaws.com/SimpleNotificationService-abc123.pem",
		"https://sns.us-east-1.amazonaws.com.cn/SimpleNotificationService-0123456789ABCDEF.pem",
	}
	for _, u := range goodCerts {
		if !IsAllowedSigningCertURL(u) {
			t.Fatalf("expected cert URL allowed: %s", u)
		}
	}
	badCerts := []string{
		"http://sns.ap-southeast-2.amazonaws.com/SimpleNotificationService-abc123.pem",
		"https://evil.example/SimpleNotificationService-abc123.pem",
		"https://sns.ap-southeast-2.amazonaws.com/SimpleNotificationService-abc123.pem?foo=bar",
		"https://sns.ap-southeast-2.amazonaws.com:8443/SimpleNotificationService-abc123.pem",
		"https://sns.ap-southeast-2.amazonaws.com/other.pem",
		"https://user:pass@sns.ap-southeast-2.amazonaws.com/SimpleNotificationService-abc123.pem",
	}
	for _, u := range badCerts {
		if IsAllowedSigningCertURL(u) {
			t.Fatalf("expected cert URL rejected: %s", u)
		}
	}
	if !IsAllowedSubscribeURL("https://sns.ap-southeast-2.amazonaws.com/?Action=ConfirmSubscription&Token=abc") {
		t.Fatalf("expected subscribe URL allowed")
	}
	if IsAllowedSubscribeURL("https://sns.ap-southeast-2.amazonaws.com/evil") {
		t.Fatalf("expected non-root subscribe URL rejected")
	}
}

func makeTestCertAndKey(t *testing.T, notBefore, notAfter time.Time) (*rsa.PrivateKey, []byte) {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate rsa key: %v", err)
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "sns.ap-southeast-2.amazonaws.com"},
		NotBefore:    notBefore,
		NotAfter:     notAfter,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatalf("create cert: %v", err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	return priv, pemBytes
}

func signEnvelope(t *testing.T, env *SNSEnvelope, key *rsa.PrivateKey) {
	t.Helper()
	canonical, ok := SNSStringToSign(*env)
	if !ok {
		t.Fatalf("failed to build canonical string-to-sign")
	}
	sum := sha256.Sum256([]byte(canonical))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	b64 := base64.StdEncoding.EncodeToString(sig)
	v := "2"
	env.SignatureVersion = &v
	env.Signature = &b64
}

func strPtr(s string) *string { return &s }

func TestSNSVerifierFullFlow(t *testing.T) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	priv, certPEM := makeTestCertAndKey(t, now.Add(-time.Hour), now.Add(24*time.Hour))

	topicARN := "arn:aws:sns:ap-southeast-2:123456789012:blakpath-ses-events"
	certURL := "https://sns.ap-southeast-2.amazonaws.com/SimpleNotificationService-abc123.pem"
	sesPayload := `{"notificationType":"Bounce","bounce":{"bounceType":"Permanent","bouncedRecipients":[{"emailAddress":"bounced@example.com"}]}}`

	env := SNSEnvelope{
		Type:           "Notification",
		MessageId:      strPtr("msg-1"),
		TopicArn:       strPtr(topicARN),
		Message:        strPtr(sesPayload),
		Timestamp:      strPtr("2027-01-02T12:00:00.000Z"),
		SigningCertURL: strPtr(certURL),
	}
	signEnvelope(t, &env, priv)
	body, _ := json.Marshal(env)

	verifier := &SNSVerifier{
		WebhookSecret:    "webhook-secret-123",
		ExpectedTopicARN: topicARN,
		Now:              func() time.Time { return now },
		certFetcher: func(context.Context, string) ([]byte, error) {
			return certPEM, nil
		},
	}

	// Valid request passes
	verified, err := verifier.VerifyRequest(context.Background(), "webhook-secret-123", body)
	if err != nil {
		t.Fatalf("VerifyRequest valid: %v", err)
	}
	sesEv, err := ParseSESEvent(*verified.Message)
	if err != nil || sesEv.Bounce == nil || sesEv.Bounce.BouncedRecipients[0].EmailAddress != "bounced@example.com" {
		t.Fatalf("ParseSESEvent failed: %+v %v", sesEv, err)
	}

	// Bad secret rejected
	if _, err := verifier.VerifyRequest(context.Background(), "wrong-secret", body); !errors.Is(err, ErrInvalidWebhookSecret) {
		t.Fatalf("expected ErrInvalidWebhookSecret, got %v", err)
	}

	// Tampered message rejected
	tampered := env
	tampered.Message = strPtr(`{"notificationType":"Complaint"}`)
	tamperedBody, _ := json.Marshal(tampered)
	if _, err := verifier.VerifyRequest(context.Background(), "webhook-secret-123", tamperedBody); !errors.Is(err, ErrInvalidSNSSignature) {
		t.Fatalf("expected ErrInvalidSNSSignature on tamper, got %v", err)
	}

	// Wrong TopicArn rejected
	otherTopic := env
	otherTopic.TopicArn = strPtr("arn:aws:sns:ap-southeast-2:123456789012:wrong-topic")
	signEnvelope(t, &otherTopic, priv)
	otherBody, _ := json.Marshal(otherTopic)
	if _, err := verifier.VerifyRequest(context.Background(), "webhook-secret-123", otherBody); !errors.Is(err, ErrTopicARNMismatch) {
		t.Fatalf("expected ErrTopicARNMismatch, got %v", err)
	}
}
