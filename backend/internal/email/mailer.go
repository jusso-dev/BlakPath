// Package email provides outbound email delivery (AWS SES v2 API in
// production, unauthenticated SMTP for local Mailpit/CI) and AWS SNS
// bounce/complaint webhook verification.
//
// Bodies may carry bearer links (verification, password reset, invitations);
// only redacted recipients (a***@domain) and subjects are ever logged.
package email

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sesv2"
	"github.com/aws/aws-sdk-go-v2/service/sesv2/types"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

const (
	// TransportSMTP sends mail via plain SMTP (local Mailpit / CI only).
	TransportSMTP = "smtp"
	// TransportSES sends mail via AWS SES v2 API (production).
	TransportSES = "ses"

	defaultFromAddress = "BlakPath <no-reply@blakpath.local>"
	defaultSMTPHost    = "127.0.0.1"
	defaultSMTPPort    = 1025
	defaultRegion      = "ap-southeast-2"
	smtpDialTimeout    = 5 * time.Second
)

var (
	// ErrEmailSuppressed is returned when a send targets a suppressed recipient
	// and FailIfSuppressed is true.
	ErrEmailSuppressed = errors.New("email recipient is suppressed")
	// ErrEmailThrottled wraps provider rate-limit / throttling errors so workers
	// can back off without consuming retry budget.
	ErrEmailThrottled = errors.New("email sender throttled")
	// ErrSMTPForbiddenInProduction is returned if SMTP is used when NODE_ENV=production.
	ErrSMTPForbiddenInProduction = errors.New("SMTP email transport is not permitted in production")
)

// Config configures the email Sender.
type Config struct {
	// Transport is "smtp" (default) or "ses".
	Transport string
	// NodeEnv mirrors NODE_ENV; SMTP is refused when NodeEnv == "production".
	NodeEnv string
	// SMTPHost and SMTPPort configure the local SMTP relay (Mailpit).
	SMTPHost string
	SMTPPort int
	// From is the default sender address (e.g. "BlakPath <no-reply@blakpath.local>").
	From string
	// Region is the AWS region for SES v2.
	Region string
	// SESConfigurationSet tags SES sends so bounce/complaint events flow to SNS.
	SESConfigurationSet string
}

// SuppressionFunc checks whether an email address is on the bounce/complaint
// suppression list.
type SuppressionFunc func(ctx context.Context, address string) (bool, error)

// SendInput holds a single outbound email message.
type SendInput struct {
	To               string
	Subject          string
	Text             string
	HTML             string
	FailIfSuppressed bool
}

// Template holds rendered email subject and plain-text body.
type Template struct {
	Subject string
	Text    string
}

type sesAPI interface {
	SendEmail(ctx context.Context, params *sesv2.SendEmailInput, optFns ...func(*sesv2.Options)) (*sesv2.SendEmailOutput, error)
}

type smtpSendFunc func(ctx context.Context, addr, envelopeFrom, rcptTo string, msg []byte, useTLS bool) error

// Sender delivers emails over SES v2 or local SMTP with suppression enforcement
// and redacted recipient logging.
type Sender struct {
	cfg          Config
	isSuppressed SuppressionFunc
	logger       *slog.Logger
	ses          sesAPI
	smtpSend     smtpSendFunc
}

// NewSender creates a configured Sender. When cfg.Transport is "ses", an AWS
// SES v2 client is initialised from the default credential chain.
func NewSender(ctx context.Context, cfg Config, isSuppressed SuppressionFunc, logger *slog.Logger) (*Sender, error) {
	if cfg.Transport == "" {
		cfg.Transport = TransportSMTP
	}
	if cfg.From == "" {
		cfg.From = defaultFromAddress
	}
	if cfg.SMTPHost == "" {
		cfg.SMTPHost = defaultSMTPHost
	}
	if cfg.SMTPPort == 0 {
		cfg.SMTPPort = defaultSMTPPort
	}
	if cfg.Region == "" {
		cfg.Region = defaultRegion
	}
	if logger == nil {
		logger = slog.Default()
	}

	s := &Sender{
		cfg:          cfg,
		isSuppressed: isSuppressed,
		logger:       logger,
		smtpSend:     defaultSMTPSend,
	}

	if strings.EqualFold(cfg.Transport, TransportSES) {
		awsCfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(cfg.Region))
		if err != nil {
			return nil, fmt.Errorf("load aws config for ses: %w", err)
		}
		s.ses = sesv2.NewFromConfig(awsCfg)
	}

	return s, nil
}

// RedactEmail redacts the local part of an email address (`a***@domain`) so
// logs never expose full identities.
func RedactEmail(address string) string {
	at := strings.IndexByte(address, '@')
	if at <= 1 {
		return "***"
	}
	return address[:1] + "***" + address[at:]
}

// IsThrottled reports whether err represents a provider rate limit (SES
// TooManyRequestsException/ThrottlingException, HTTP 429, SMTP 421/454, or
// ErrEmailThrottled).
func IsThrottled(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrEmailThrottled) {
		return true
	}
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.ErrorCode() {
		case "TooManyRequestsException", "ThrottlingException", "Throttling":
			return true
		}
	}
	var respErr *smithyhttp.ResponseError
	if errors.As(err, &respErr) && respErr.HTTPStatusCode() == http.StatusTooManyRequests {
		return true
	}
	var protoErr *textproto.Error
	if errors.As(err, &protoErr) && (protoErr.Code == 454 || protoErr.Code == 421) {
		return true
	}
	return false
}

// Send delivers a single email through the configured transport after checking
// suppression. Logs only redacted recipient and subject — never the body.
func (s *Sender) Send(ctx context.Context, input SendInput) error {
	if s.isSuppressed != nil {
		suppressed, err := s.isSuppressed(ctx, input.To)
		if err != nil {
			return fmt.Errorf("check email suppression: %w", err)
		}
		if suppressed {
			s.logger.Info("email suppressed (bounce/complaint) — skipping",
				slog.String("to", RedactEmail(input.To)),
			)
			if input.FailIfSuppressed {
				return ErrEmailSuppressed
			}
			return nil
		}
	}

	if strings.EqualFold(s.cfg.Transport, TransportSES) {
		return s.sendSES(ctx, input)
	}

	if strings.EqualFold(s.cfg.NodeEnv, "production") {
		return ErrSMTPForbiddenInProduction
	}
	return s.sendSMTP(ctx, input)
}

func (s *Sender) sendSES(ctx context.Context, input SendInput) error {
	if s.ses == nil {
		return errors.New("SES client is not initialised")
	}
	body := &types.Body{
		Text: &types.Content{
			Data:    aws.String(input.Text),
			Charset: aws.String("UTF-8"),
		},
	}
	if input.HTML != "" {
		body.Html = &types.Content{
			Data:    aws.String(input.HTML),
			Charset: aws.String("UTF-8"),
		}
	}
	cmd := &sesv2.SendEmailInput{
		FromEmailAddress: aws.String(s.cfg.From),
		Destination: &types.Destination{
			ToAddresses: []string{input.To},
		},
		Content: &types.EmailContent{
			Simple: &types.Message{
				Subject: &types.Content{
					Data:    aws.String(input.Subject),
					Charset: aws.String("UTF-8"),
				},
				Body: body,
			},
		},
	}
	if s.cfg.SESConfigurationSet != "" {
		cmd.ConfigurationSetName = aws.String(s.cfg.SESConfigurationSet)
	}

	out, err := s.ses.SendEmail(ctx, cmd)
	if err != nil {
		if IsThrottled(err) {
			return fmt.Errorf("%w: %v", ErrEmailThrottled, err)
		}
		return fmt.Errorf("ses send email: %w", err)
	}
	s.logger.Info("email sent",
		slog.String("to", RedactEmail(input.To)),
		slog.String("subject", input.Subject),
		slog.String("via", "ses-api"),
		slog.String("messageId", aws.ToString(out.MessageId)),
	)
	return nil
}

func sanitizeHeaderValue(v string) string {
	return strings.NewReplacer("\r", "", "\n", "").Replace(v)
}

func extractEnvelopeAddr(raw string) (string, error) {
	parsed, err := mail.ParseAddress(raw)
	if err != nil {
		return "", fmt.Errorf("invalid email address: %w", err)
	}
	return parsed.Address, nil
}

func buildRFC5322Message(from, to, subject, textBody, htmlBody string) []byte {
	var b bytes.Buffer
	b.WriteString("From: " + sanitizeHeaderValue(from) + "\r\n")
	b.WriteString("To: " + sanitizeHeaderValue(to) + "\r\n")
	b.WriteString("Subject: " + sanitizeHeaderValue(subject) + "\r\n")
	b.WriteString("MIME-Version: 1.0\r\n")

	if htmlBody == "" {
		b.WriteString("Content-Type: text/plain; charset=\"UTF-8\"\r\n")
		b.WriteString("\r\n")
		b.WriteString(strings.ReplaceAll(strings.ReplaceAll(textBody, "\r\n", "\n"), "\n", "\r\n"))
		return b.Bytes()
	}

	var rnd [12]byte
	_, _ = rand.Read(rnd[:])
	boundary := "blakpath-" + hex.EncodeToString(rnd[:])
	b.WriteString("Content-Type: multipart/alternative; boundary=\"" + boundary + "\"\r\n")
	b.WriteString("\r\n")
	b.WriteString("--" + boundary + "\r\n")
	b.WriteString("Content-Type: text/plain; charset=\"UTF-8\"\r\n\r\n")
	b.WriteString(strings.ReplaceAll(strings.ReplaceAll(textBody, "\r\n", "\n"), "\n", "\r\n"))
	b.WriteString("\r\n--" + boundary + "\r\n")
	b.WriteString("Content-Type: text/html; charset=\"UTF-8\"\r\n\r\n")
	b.WriteString(strings.ReplaceAll(strings.ReplaceAll(htmlBody, "\r\n", "\n"), "\n", "\r\n"))
	b.WriteString("\r\n--" + boundary + "--\r\n")
	return b.Bytes()
}

func (s *Sender) sendSMTP(ctx context.Context, input SendInput) error {
	envFrom, err := extractEnvelopeAddr(s.cfg.From)
	if err != nil {
		return fmt.Errorf("smtp from address: %w", err)
	}
	rcptTo, err := extractEnvelopeAddr(input.To)
	if err != nil {
		return fmt.Errorf("smtp recipient address: %w", err)
	}
	msg := buildRFC5322Message(s.cfg.From, input.To, input.Subject, input.Text, input.HTML)
	addr := net.JoinHostPort(s.cfg.SMTPHost, strconv.Itoa(s.cfg.SMTPPort))
	useTLS := s.cfg.SMTPPort == 465

	if err := s.smtpSend(ctx, addr, envFrom, rcptTo, msg, useTLS); err != nil {
		if IsThrottled(err) {
			return fmt.Errorf("%w: %v", ErrEmailThrottled, err)
		}
		return fmt.Errorf("smtp send email: %w", err)
	}
	s.logger.Info("email sent",
		slog.String("to", RedactEmail(input.To)),
		slog.String("subject", input.Subject),
		slog.String("via", "smtp"),
	)
	return nil
}

func defaultSMTPSend(ctx context.Context, addr, envelopeFrom, rcptTo string, msg []byte, useTLS bool) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	dialer := &net.Dialer{Timeout: smtpDialTimeout}
	var conn net.Conn
	if useTLS {
		tlsDialer := &tls.Dialer{
			NetDialer: dialer,
			Config:    &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12},
		}
		conn, err = tlsDialer.DialContext(ctx, "tcp", addr)
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return err
	}

	c, err := smtp.NewClient(conn, host)
	if err != nil {
		_ = conn.Close()
		return err
	}
	defer func() { _ = c.Close() }()

	if err := c.Mail(envelopeFrom); err != nil {
		return err
	}
	if err := c.Rcpt(rcptTo); err != nil {
		return err
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(msg); err != nil {
		_ = w.Close()
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

// ---------------------------------------------------------------------------
// Email templates (calm, plain Australian English; zero case PII in alerts)
// ---------------------------------------------------------------------------

// VerificationEmail renders the email address verification message.
func VerificationEmail(name, verifyURL string) Template {
	return Template{
		Subject: "Confirm your BlakPath email address",
		Text: strings.Join([]string{
			fmt.Sprintf("Hi %s,", name),
			"",
			"Please confirm your email address to finish setting up your BlakPath account.",
			"Open the link below to confirm. It will expire soon, so it is best to do this now.",
			"",
			verifyURL,
			"",
			"If you did not create a BlakPath account, you can safely ignore this email.",
			"",
			"BlakPath",
		}, "\n"),
	}
}

// PasswordResetEmail renders the password reset message.
func PasswordResetEmail(name, resetURL string) Template {
	return Template{
		Subject: "Reset your BlakPath password",
		Text: strings.Join([]string{
			fmt.Sprintf("Hi %s,", name),
			"",
			"We received a request to reset the password on your BlakPath account.",
			"Open the link below to choose a new password. It will expire soon.",
			"",
			resetURL,
			"",
			"If you did not request this, no change has been made and you can ignore this email.",
			"",
			"BlakPath",
		}, "\n"),
	}
}

// FormInvitationEmail renders an external form invitation email.
func FormInvitationEmail(recipientName, formTitle, completionURL string) Template {
	name := recipientName
	if strings.TrimSpace(name) == "" {
		name = "there"
	}
	return Template{
		Subject: "You have been invited to complete a form in BlakPath",
		Text: strings.Join([]string{
			fmt.Sprintf("Hi %s,", name),
			"",
			fmt.Sprintf(`You have been invited to complete the form "%s".`, formTitle),
			"Open the link below to begin. It will expire after a while.",
			"",
			completionURL,
			"",
			"BlakPath",
		}, "\n"),
	}
}

// MembershipInvitationEmail renders an organisation membership invitation email.
func MembershipInvitationEmail(organisationName, roleName, joinURL string) Template {
	return Template{
		Subject: fmt.Sprintf("Invitation to join %s in BlakPath", organisationName),
		Text: strings.Join([]string{
			fmt.Sprintf("You have been invited to join %s as %s.", organisationName, roleName),
			"",
			"Sign in with this email address and review the invitation:",
			joinURL,
			"",
			"The link expires in 14 days. If you were not expecting this invitation, you can ignore it.",
			"",
			"BlakPath",
		}, "\n"),
	}
}

// NotificationEmail renders a generic notification alert containing NO case
// PII (titles, applicant names, or free-text bodies remain in-app only).
func NotificationEmail(name, notificationType, appURL, startsAt string) Template {
	if notificationType == "calendar-reminder" {
		line := "You have a calendar event coming up."
		if strings.TrimSpace(startsAt) != "" {
			line = fmt.Sprintf("You have a calendar event starting %s.", startsAt)
		}
		return Template{
			Subject: "Reminder: you have an upcoming event in BlakPath",
			Text: strings.Join([]string{
				fmt.Sprintf("Hi %s,", name),
				"",
				line,
				"",
				"Sign in to see the details:",
				appURL,
				"",
				"BlakPath",
			}, "\n"),
		}
	}
	return Template{
		Subject: "You have a new notification in BlakPath",
		Text: strings.Join([]string{
			fmt.Sprintf("Hi %s,", name),
			"",
			"You have a new notification in BlakPath.",
			"",
			"Sign in to view it:",
			appURL,
			"",
			"BlakPath",
		}, "\n"),
	}
}
