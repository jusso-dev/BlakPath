package correspondence

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
)

const (
	// PortalLinkDays is how long a secure applicant correspondence link stays valid.
	PortalLinkDays = 14
	// StoredPortalText replaces the bearer URL in the letter stored on the case.
	StoredPortalText = "the secure link sent with this letter"
	// PreviewPortalText is shown in staff previews before Send.
	PreviewPortalText = "A secure link is added here when you send."
)

var (
	validKinds = map[string]bool{
		"outcome":          true,
		"evidence_request": true,
		"revocation":       true,
		"certificate":      true,
		"general":          true,
	}
	validChannels = map[string]bool{
		"email":  true,
		"letter": true,
	}
	mergeFieldSet = map[string]bool{
		"applicant.name":        true,
		"application.reference": true,
		"organisation.name":     true,
		"decision.outcome":      true,
		"decision.finalised_on": true,
		"evidence.due_date":     true,
		"evidence.summary":      true,
		"certificate.reference": true,
		"portal.url":            true,
	}
	recordedOutcomeLabels = map[string]string{
		"confirmed":     "Confirmed",
		"not_confirmed": "Not confirmed",
		"deferred":      "Deferred",
	}

	tokenPattern     = regexp.MustCompile(`\{\{\s*([^{}]{1,60})\s*\}\}`)
	fieldNamePattern = regexp.MustCompile(`^[a-z][a-z0-9._]{0,40}$`)
	emailPattern     = regexp.MustCompile(`^[^\s@]+@[^\s@]+\.[^\s@]+$`)
	safeDetailRe     = regexp.MustCompile(`^[A-Za-z0-9_.]{1,40}$`)
)

// StarterTemplate defines a built-in starter correspondence template.
type StarterTemplate struct {
	Name            string
	Kind            string
	SubjectTemplate string
	BodyTemplate    string
}

// StarterTemplates are organisation-editable defaults copied on demand.
var StarterTemplates = []StarterTemplate{
	{
		Name:            "Outcome letter",
		Kind:            "outcome",
		SubjectTemplate: "Letter about application {{application.reference}}",
		BodyTemplate: strings.Join([]string{
			"Dear {{applicant.name}},",
			"",
			"{{organisation.name}} has recorded an outcome on application {{application.reference}}.",
			"",
			"The outcome recorded by authorised people in the organisation is: {{decision.outcome}}.",
			"Recorded on: {{decision.finalised_on}}.",
			"",
			"This letter states a decision people in the organisation made and recorded. It is not a determination made by software.",
			"",
			"You can read this letter at {{portal.url}}.",
		}, "\n"),
	},
	{
		Name:            "Evidence request",
		Kind:            "evidence_request",
		SubjectTemplate: "More information for application {{application.reference}}",
		BodyTemplate: strings.Join([]string{
			"Dear {{applicant.name}},",
			"",
			"{{organisation.name}} needs more information for application {{application.reference}}.",
			"",
			"Please provide:",
			"{{evidence.summary}}",
			"",
			"Please provide it by {{evidence.due_date}}.",
			"",
			"You can read this request at {{portal.url}}.",
		}, "\n"),
	},
	{
		Name:            "Certificate letter",
		Kind:            "certificate",
		SubjectTemplate: "Certificate for application {{application.reference}}",
		BodyTemplate: strings.Join([]string{
			"Dear {{applicant.name}},",
			"",
			"{{organisation.name}} has issued a certificate for application {{application.reference}}.",
			"",
			"Certificate reference: {{certificate.reference}}.",
			"",
			"Open {{portal.url}} to download it. The link is time-limited.",
			"",
			"The certificate records a decision authorised people in the organisation made. It is not a determination made by software.",
		}, "\n"),
	},
	{
		Name:            "Revocation letter",
		Kind:            "revocation",
		SubjectTemplate: "Certificate update for application {{application.reference}}",
		BodyTemplate: strings.Join([]string{
			"Dear {{applicant.name}},",
			"",
			"{{organisation.name}} has revoked certificate {{certificate.reference}} for application {{application.reference}}.",
			"",
			"That revocation was recorded by an authorised person. Read the letter at {{portal.url}}.",
		}, "\n"),
	},
	{
		Name:            "General letter",
		Kind:            "general",
		SubjectTemplate: "Message about application {{application.reference}}",
		BodyTemplate: strings.Join([]string{
			"Dear {{applicant.name}},",
			"",
			"{{organisation.name}} has a message about application {{application.reference}}.",
			"",
			"Read it at {{portal.url}}.",
		}, "\n"),
	},
}

var correspondenceErrorMessages = map[string]string{
	"not_draft":                  "This letter has already been sent.",
	"communications_paused":      "Outbound communications are paused on this case (for example, during Sorry Business). Resume communications before sending.",
	"decision_not_finalised":     "An outcome letter cannot be sent until an authorised person has finalised the decision.",
	"certificate_not_issued":     "A certificate letter cannot be sent until the certificate has been signed.",
	"certificate_not_revoked":    "A revocation letter cannot be sent until an authorised person has revoked the certificate.",
	"evidence_due_date_required": "An evidence request notice needs a due date before it can be sent.",
	"recipient_email_required":   "Add an email address for the applicant, or send a printed letter instead.",
	"missing_merge_values":       "This letter is missing information for one or more merge fields.",
	"related_record_required":    "Choose the decision, request or certificate this letter is about.",
	"unknown_merge_field":        "A template uses a merge field that is not allowed.",
	"template_inactive":          "That template is not active.",
	"template_kind_mismatch":     "That template is for a different kind of letter.",
	"email_suppressed":           "That email address cannot receive mail. Send a printed letter instead.",
	"duplicate_template_name":    "A template with that name already exists.",
	"letter_not_ready":           "The printed letter is not ready yet.",
}

func newCorrespondenceError(code string, detail ...string) *db.AppError {
	msg := correspondenceErrorMessages[code]
	if msg == "" {
		msg = "Request refused"
	}
	if len(detail) > 0 {
		extra := strings.TrimSpace(detail[0])
		if safeDetailRe.MatchString(extra) {
			msg = fmt.Sprintf("%s (%s)", msg, extra)
		}
	}
	return db.NewAppError(409, "CORRESPONDENCE_"+strings.ToUpper(code), msg)
}

func starterFor(kind string) (StarterTemplate, bool) {
	for _, s := range StarterTemplates {
		if s.Kind == kind {
			return s, true
		}
	}
	return StarterTemplate{}, false
}

// TemplateRevision returns the SHA-256 content revision of an opened template
// matching TypeScript `templateRevision`.
func TemplateRevision(name, subjectTemplate, bodyTemplate string, active bool) string {
	b, _ := json.Marshal([]any{name, subjectTemplate, bodyTemplate, active})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// MergeFieldTokens extracts unique `{{field}}` tokens in first-seen order.
func MergeFieldTokens(tmpl string) []string {
	matches := tokenPattern.FindAllStringSubmatch(tmpl, -1)
	seen := make(map[string]bool)
	var out []string
	for _, m := range matches {
		name := strings.TrimSpace(m[1])
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

// UnknownMergeFields returns tokens that are not in the closed merge-field catalogue.
func UnknownMergeFields(tmpl string) []string {
	var out []string
	for _, name := range MergeFieldTokens(tmpl) {
		if !fieldNamePattern.MatchString(name) || !mergeFieldSet[name] {
			out = append(out, name)
		}
	}
	return out
}

// BlankMergeFields returns referenced known merge fields whose value is empty.
func BlankMergeFields(tmpl string, values map[string]string) []string {
	var out []string
	for _, name := range MergeFieldTokens(tmpl) {
		if !mergeFieldSet[name] {
			continue
		}
		if strings.TrimSpace(values[name]) == "" {
			out = append(out, name)
		}
	}
	return out
}

// RenderMerge substitutes known `{{field}}` tokens, leaving unknown tokens untouched.
func RenderMerge(tmpl string, values map[string]string) string {
	return tokenPattern.ReplaceAllStringFunc(tmpl, func(full string) string {
		m := tokenPattern.FindStringSubmatch(full)
		if len(m) < 2 {
			return full
		}
		name := strings.TrimSpace(m[1])
		if !mergeFieldSet[name] {
			return full
		}
		return values[name]
	})
}

// OutcomeLabel returns the display label for a human-recorded decision outcome.
func OutcomeLabel(outcome *string) string {
	if outcome == nil {
		return ""
	}
	return recordedOutcomeLabels[*outcome]
}

// FormatCorrespondenceDate formats a date in Australian long format in Australia/Sydney.
func FormatCorrespondenceDate(t time.Time) string {
	loc, err := time.LoadLocation("Australia/Sydney")
	if err != nil {
		loc = time.UTC
	}
	local := t.In(loc)
	return fmt.Sprintf("%d %s %d", local.Day(), local.Month().String(), local.Year())
}

// EmailFromIntake extracts a valid email address from intake JSON if present.
func EmailFromIntake(intake map[string]any) *string {
	if intake == nil {
		return nil
	}
	for _, key := range []string{"email", "contactEmail", "applicantEmail"} {
		v, ok := intake[key].(string)
		if !ok {
			continue
		}
		trimmed := strings.TrimSpace(v)
		if emailPattern.MatchString(trimmed) && len(trimmed) <= 320 {
			return &trimmed
		}
	}
	return nil
}

// MaySendKind enforces kind-specific send authority on top of correspondence:send.
func MaySendKind(kind string, perms map[string]bool) bool {
	if !perms[string(permissions.PermCorrespondenceSend)] {
		return false
	}
	switch kind {
	case "outcome":
		return perms[string(permissions.PermDecisionFinalise)]
	case "certificate":
		return perms[string(permissions.PermCertificateGenerate)] || perms[string(permissions.PermCertificateSign)]
	case "revocation":
		return perms[string(permissions.PermCertificateRevoke)] || perms[string(permissions.PermCertificateGenerate)]
	case "evidence_request":
		return perms[string(permissions.PermEvidenceRequest)]
	case "general":
		return true
	default:
		return false
	}
}

// SendFacts captures the gate inputs for deciding whether a draft may be sent.
type SendFacts struct {
	Kind                 string
	Status               string
	Channel              string
	CommunicationsPaused bool
	DecisionStatus       *string
	CertificateStatus    *string
	EvidenceDueAt        *time.Time
	RecipientEmail       *string
	MissingMergeFields   []string
	HasRelatedRecord     bool
}

// SendBlock returns the send refusal code, or "" when Send is permitted.
func SendBlock(f SendFacts) string {
	if f.Status != "draft" {
		return "not_draft"
	}
	if f.CommunicationsPaused {
		return "communications_paused"
	}
	switch f.Kind {
	case "outcome":
		if !f.HasRelatedRecord {
			return "related_record_required"
		}
		if f.DecisionStatus == nil || *f.DecisionStatus != "finalised" {
			return "decision_not_finalised"
		}
	case "certificate":
		if !f.HasRelatedRecord {
			return "related_record_required"
		}
		if f.CertificateStatus == nil || *f.CertificateStatus != "signed" {
			return "certificate_not_issued"
		}
	case "revocation":
		if !f.HasRelatedRecord {
			return "related_record_required"
		}
		if f.CertificateStatus == nil || *f.CertificateStatus != "revoked" {
			return "certificate_not_revoked"
		}
	case "evidence_request":
		if !f.HasRelatedRecord {
			return "related_record_required"
		}
		if f.EvidenceDueAt == nil {
			return "evidence_due_date_required"
		}
	}
	if f.Channel == "email" && (f.RecipientEmail == nil || strings.TrimSpace(*f.RecipientEmail) == "") {
		return "recipient_email_required"
	}
	if len(f.MissingMergeFields) > 0 {
		return "missing_merge_values"
	}
	return ""
}

// MinimiseEmail builds the short notification email that keeps sensitive letter details behind the secure link.
func MinimiseEmail(kind, orgName, appRef, portalURL, expiresOn string, dueDate *string) MinimisedEmail {
	subject := "Update on application " + appRef
	lines := []string{
		fmt.Sprintf("%s has an update about application %s.", orgName, appRef),
		"",
	}
	if kind == "evidence_request" && dueDate != nil && *dueDate != "" {
		lines = append(lines, fmt.Sprintf("Please provide the requested information by %s.", *dueDate), "")
	}
	lines = append(lines,
		"Open the secure link below to read the letter. This email does not include the detail.",
		fmt.Sprintf("The link expires on %s.", expiresOn),
		"",
		portalURL,
		"",
		orgName,
	)
	return MinimisedEmail{
		Subject: subject,
		Text:    strings.Join(lines, "\n"),
	}
}
