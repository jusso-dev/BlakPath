package pdf

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

const (
	// BundleMarginPt is the page inset for APP 12 Subject Access Bundle PDFs.
	BundleMarginPt = 50.0

	bundleFooterReservePt = 26.0
	bundleBodySize        = 10.0
	bundleLineHeightPt    = 14.0
)

// SubjectBundleNotice carries statutory APP 12 and cultural safety notices.
type SubjectBundleNotice struct {
	Authority              string `json:"authority"`
	Statement              string `json:"statement"`
	CorrectionAndComplaint string `json:"correctionAndComplaint"`
	DeceasedNamesIncluded  bool   `json:"deceasedNamesIncluded"`
	DeceasedWarning        string `json:"deceasedWarning"`
}

// SubjectBundleOrganisation identifies the organisation holding the record.
type SubjectBundleOrganisation struct {
	ID          string `json:"id"`
	LegalName   string `json:"legalName"`
	TradingName string `json:"tradingName"`
}

// SubjectBundleOmittedSection explains a category intentionally excluded from the bundle.
type SubjectBundleOmittedSection struct {
	Section     string `json:"section"`
	Explanation string `json:"explanation"`
}

// SubjectBundleApplication summarises the application record and intake answers.
type SubjectBundleApplication struct {
	ID                        string `json:"id"`
	Reference                 string `json:"reference"`
	ExternalReference         string `json:"externalReference"`
	ApplicantName             string `json:"applicantName"`
	Status                    string `json:"status"`
	Priority                  string `json:"priority"`
	Intake                    any    `json:"intake"`
	CreatedAt                 string `json:"createdAt"`
	SubmittedAt               string `json:"submittedAt"`
	DecidedAt                 string `json:"decidedAt"`
	WithdrawnAt               string `json:"withdrawnAt"`
	WithdrawnReason           string `json:"withdrawnReason"`
	ClosedAt                  string `json:"closedAt"`
	CommunicationsPaused      bool   `json:"communicationsPaused"`
	CommunicationsPausedAt    string `json:"communicationsPausedAt"`
	CommunicationsPauseReason string `json:"communicationsPauseReason"`
}

// SubjectBundleStatusEntry records one status transition.
type SubjectBundleStatusEntry struct {
	ID         string `json:"id"`
	FromStatus string `json:"fromStatus"`
	ToStatus   string `json:"toStatus"`
	Action     string `json:"action"`
	CreatedAt  string `json:"createdAt"`
}

// SubjectBundleNote records one applicant-visible (shared) note.
type SubjectBundleNote struct {
	ID        string `json:"id"`
	Body      string `json:"body"`
	CreatedAt string `json:"createdAt"`
}

// SubjectBundleEvidence records metadata for a supporting document.
type SubjectBundleEvidence struct {
	ID                     string `json:"id"`
	FileName               string `json:"fileName"`
	Status                 string `json:"status"`
	Classification         string `json:"classification"`
	ContainsDeceasedPerson bool   `json:"containsDeceasedPerson"`
	SizeBytes              int64  `json:"sizeBytes"`
	ReceiptChannel         string `json:"receiptChannel"`
	ReceivedOn             string `json:"receivedOn"`
	CreatedAt              string `json:"createdAt"`
}

// SubjectBundleEvidenceRequest records a request for supporting documents.
type SubjectBundleEvidenceRequest struct {
	ID          string `json:"id"`
	Description string `json:"description"`
	Status      string `json:"status"`
	DueAt       string `json:"dueAt"`
	FulfilledAt string `json:"fulfilledAt"`
	CancelledAt string `json:"cancelledAt"`
	CreatedAt   string `json:"createdAt"`
}

// SubjectBundleFormResponse records a linked form submission.
type SubjectBundleFormResponse struct {
	ID                   string `json:"id"`
	FormTitle            string `json:"formTitle"`
	RespondentName       string `json:"respondentName"`
	RespondentEmail      string `json:"respondentEmail"`
	SubmittedAt          string `json:"submittedAt"`
	Answers              any    `json:"answers"`
	NoticeAcknowledgedAt string `json:"noticeAcknowledgedAt"`
	NoticeVersion        string `json:"noticeVersion"`
}

// SubjectBundleFamilyLink records one genealogy entry when permitted.
type SubjectBundleFamilyLink struct {
	ID                   string `json:"id"`
	Relationship         string `json:"relationship"`
	RelativeName         string `json:"relativeName"`
	RelativeNameRedacted bool   `json:"relativeNameRedacted"`
	Community            string `json:"community"`
	RelativeDeceased     bool   `json:"relativeDeceased"`
	Status               string `json:"status"`
	CreatedAt            string `json:"createdAt"`
}

// SubjectBundleDecision records a finalised committee decision.
type SubjectBundleDecision struct {
	ID           string `json:"id"`
	Status       string `json:"status"`
	FinalOutcome string `json:"finalOutcome"`
	Rationale    string `json:"rationale"`
	FinalisedAt  string `json:"finalisedAt"`
}

// SubjectBundleCertificate records an issued or revoked certificate.
type SubjectBundleCertificate struct {
	ID            string `json:"id"`
	Reference     string `json:"reference"`
	Status        string `json:"status"`
	SignedAt      string `json:"signedAt"`
	RevokedAt     string `json:"revokedAt"`
	RevokedReason string `json:"revokedReason"`
	CreatedAt     string `json:"createdAt"`
}

// SubjectBundleCorrespondence records a sent correspondence item.
type SubjectBundleCorrespondence struct {
	ID             string `json:"id"`
	Kind           string `json:"kind"`
	Channel        string `json:"channel"`
	Subject        string `json:"subject"`
	Body           string `json:"body"`
	RecipientName  string `json:"recipientName"`
	RecipientEmail string `json:"recipientEmail"`
	SentAt         string `json:"sentAt"`
}

// SubjectBundleConsent records an electronic consent entry.
type SubjectBundleConsent struct {
	ID                   string `json:"id"`
	Purpose              string `json:"purpose"`
	Method               string `json:"method"`
	GuardianRelationship string `json:"guardianRelationship"`
	Status               string `json:"status"`
	GrantedAt            string `json:"grantedAt"`
	ExpiresAt            string `json:"expiresAt"`
	RevokedAt            string `json:"revokedAt"`
	Notes                string `json:"notes"`
	WordingVersion       string `json:"wordingVersion"`
	WordingSnapshot      string `json:"wordingSnapshot"`
}

// SubjectBundleRenderInput contains all 12 sections of an APP 12 Subject Access Bundle.
type SubjectBundleRenderInput struct {
	SchemaVersion    string                         `json:"schemaVersion"`
	GeneratedAt      string                         `json:"generatedAt"`
	Notice           SubjectBundleNotice            `json:"notice"`
	Organisation     SubjectBundleOrganisation      `json:"organisation"`
	TablesCovered    []string                       `json:"tablesCovered"`
	OmittedSections  []SubjectBundleOmittedSection  `json:"omittedSections"`
	Application      SubjectBundleApplication       `json:"application"`
	StatusHistory    []SubjectBundleStatusEntry     `json:"statusHistory"`
	SharedNotes      []SubjectBundleNote            `json:"sharedNotes"`
	Evidence         []SubjectBundleEvidence        `json:"evidence"`
	EvidenceRequests []SubjectBundleEvidenceRequest `json:"evidenceRequests"`
	FormResponses    []SubjectBundleFormResponse    `json:"formResponses"`
	// FamilyLinks is nil when excluded due to genealogy separation of duties;
	// a non-nil empty slice indicates permission was granted with zero links recorded.
	FamilyLinks        *[]SubjectBundleFamilyLink    `json:"familyLinks"`
	Decisions          []SubjectBundleDecision       `json:"decisions"`
	Certificates       []SubjectBundleCertificate    `json:"certificates"`
	SentCorrespondence []SubjectBundleCorrespondence `json:"sentCorrespondence"`
	ConsentRecords     []SubjectBundleConsent        `json:"consentRecords"`
}

func formatBundleDate(iso string) string {
	trimmed := strings.TrimSpace(iso)
	if trimmed == "" {
		return "Not recorded"
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02"} {
		if t, err := time.Parse(layout, trimmed); err == nil {
			return t.UTC().Format("2 Jan 2006, 3:04 pm") + " UTC"
		}
	}
	return trimmed
}

func communicationPauseLabel(reason string) string {
	switch reason {
	case "sorry_business":
		return "Sorry Business"
	case "family_request":
		return "Family or community request"
	case "administrative_hold":
		return "Administrative hold"
	default:
		return "Sorry Business or cultural pause"
	}
}

func formatStructuredValue(val any, depth int) []string {
	if val == nil {
		return []string{"None"}
	}
	switch v := val.(type) {
	case string:
		if v == "" {
			return []string{"(empty)"}
		}
		return []string{v}
	case bool, int, int64, float64, json.Number:
		return []string{fmt.Sprint(v)}
	case []any:
		if len(v) == 0 {
			return []string{"None"}
		}
		var out []string
		for _, entry := range v {
			lines := formatStructuredValue(entry, depth+1)
			for i, line := range lines {
				if i == 0 {
					out = append(out, "- "+line)
				} else {
					out = append(out, "  "+line)
				}
			}
		}
		return out
	case map[string]any:
		if len(v) == 0 {
			return []string{"None"}
		}
		if depth >= 3 {
			b, err := json.Marshal(v)
			if err != nil {
				return []string{fmt.Sprint(v)}
			}
			return []string{string(b)}
		}
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var out []string
		for _, k := range keys {
			label := strings.ReplaceAll(k, "_", " ")
			nested := formatStructuredValue(v[k], depth+1)
			if len(nested) == 1 {
				out = append(out, label+": "+nested[0])
			} else {
				out = append(out, label+":")
				for _, line := range nested {
					out = append(out, "  "+line)
				}
			}
		}
		return out
	default:
		b, err := json.Marshal(v)
		if err == nil {
			var generic any
			if json.Unmarshal(b, &generic) == nil {
				switch generic.(type) {
				case map[string]any, []any:
					return formatStructuredValue(generic, depth)
				}
			}
		}
		return []string{fmt.Sprint(v)}
	}
}

func joinNonEmpty(sep string, parts ...string) string {
	var out []string
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, sep)
}

// RenderSubjectBundlePDF renders a multi-page A4 APP 12 Subject Access Bundle
// PDF containing all 12 numbered sections and page footers on every page.
func RenderSubjectBundlePDF(bundle SubjectBundleRenderInput) ([]byte, error) {
	doc, err := newA4Doc()
	if err != nil {
		return nil, err
	}
	doc.AddPage()

	maxWidth := PageWidthA4 - BundleMarginPt*2
	bottomLimit := PageHeightA4 - BundleMarginPt - bundleFooterReservePt
	y := BundleMarginPt

	ensure := func(needed float64) {
		if y+needed <= bottomLimit {
			return
		}
		doc.AddPage()
		y = BundleMarginPt
	}

	drawText := func(raw string, size float64, family string, c rgbColor, indent float64) error {
		clean := SanitizeForFont(doc, family, raw)
		step := math.Max(bundleLineHeightPt, size+4)
		available := math.Max(80, maxWidth-indent)
		for _, paragraph := range strings.Split(clean, "\n") {
			lines, err := wrapLine(doc, family, size, available, paragraph)
			if err != nil {
				return err
			}
			for _, line := range lines {
				ensure(step)
				if line != "" {
					if err := setFontAndColor(doc, family, size, c); err != nil {
						return err
					}
					doc.SetXY(BundleMarginPt+indent, y+size)
					if err := doc.Text(line); err != nil {
						return err
					}
				}
				y += step
			}
		}
		return nil
	}

	drawSectionHeading := func(title string) error {
		ensure(30)
		y += 6
		doc.SetStrokeColor(colorRule.r, colorRule.g, colorRule.b)
		doc.SetLineWidth(0.6)
		doc.Line(BundleMarginPt, y, PageWidthA4-BundleMarginPt, y)
		y += 6
		if err := drawText(title, 12, FontBold, colorInk, 0); err != nil {
			return err
		}
		y += 2
		return nil
	}

	orgDisplay := bundle.Organisation.LegalName
	if bundle.Organisation.TradingName != "" {
		orgDisplay = fmt.Sprintf("%s (%s)", bundle.Organisation.TradingName, bundle.Organisation.LegalName)
	}
	if orgDisplay == "" {
		orgDisplay = "Organisation"
	}

	if err := drawText(orgDisplay, 13, FontBold, colorInk, 0); err != nil {
		return nil, err
	}
	if err := drawText("Personal Information Access Bundle (APP 12)", 16, FontBold, colorInk, 0); err != nil {
		return nil, err
	}
	if err := drawText(
		fmt.Sprintf("Application %s · Generated %s", bundle.Application.Reference, formatBundleDate(bundle.GeneratedAt)),
		9.5, FontRegular, colorMuted, 0,
	); err != nil {
		return nil, err
	}
	y += 6

	if bundle.Notice.Statement != "" {
		if err := drawText(bundle.Notice.Statement, 9.5, FontRegular, colorInk, 0); err != nil {
			return nil, err
		}
		y += 4
	}
	if bundle.Notice.CorrectionAndComplaint != "" {
		if err := drawText(bundle.Notice.CorrectionAndComplaint, 9, FontRegular, colorMuted, 0); err != nil {
			return nil, err
		}
	}

	hasDeceasedMaterial := bundle.Notice.DeceasedNamesIncluded
	if !hasDeceasedMaterial {
		for _, item := range bundle.Evidence {
			if item.ContainsDeceasedPerson {
				hasDeceasedMaterial = true
				break
			}
		}
	}
	if !hasDeceasedMaterial && bundle.FamilyLinks != nil {
		for _, link := range *bundle.FamilyLinks {
			if link.RelativeDeceased {
				hasDeceasedMaterial = true
				break
			}
		}
	}
	if hasDeceasedMaterial && bundle.Notice.DeceasedWarning != "" {
		y += 4
		if err := drawText("Cultural safety notice: "+bundle.Notice.DeceasedWarning, 9.5, FontBold, colorAccent, 0); err != nil {
			return nil, err
		}
	}

	if bundle.Application.CommunicationsPaused {
		y += 2
		pauseMsg := fmt.Sprintf(
			"Communications pause active: %s (since %s). Check cultural protocols before contacting the applicant or family.",
			communicationPauseLabel(bundle.Application.CommunicationsPauseReason),
			formatBundleDate(bundle.Application.CommunicationsPausedAt),
		)
		if err := drawText(pauseMsg, 9.5, FontBold, colorAccent, 0); err != nil {
			return nil, err
		}
	}

	// 1. Application details
	if err := drawSectionHeading("1. Application details"); err != nil {
		return nil, err
	}
	if err := drawText("Applicant name: "+bundle.Application.ApplicantName, bundleBodySize, FontBold, colorInk, 0); err != nil {
		return nil, err
	}
	if err := drawText("Reference: "+bundle.Application.Reference, bundleBodySize, FontRegular, colorInk, 0); err != nil {
		return nil, err
	}
	if bundle.Application.ExternalReference != "" {
		if err := drawText("External reference: "+bundle.Application.ExternalReference, bundleBodySize, FontRegular, colorInk, 0); err != nil {
			return nil, err
		}
	}
	if err := drawText(
		fmt.Sprintf("Status: %s · Priority: %s", bundle.Application.Status, bundle.Application.Priority),
		bundleBodySize, FontRegular, colorInk, 0,
	); err != nil {
		return nil, err
	}
	if err := drawText("Created: "+formatBundleDate(bundle.Application.CreatedAt), bundleBodySize, FontRegular, colorInk, 0); err != nil {
		return nil, err
	}
	if bundle.Application.SubmittedAt != "" {
		if err := drawText("Submitted: "+formatBundleDate(bundle.Application.SubmittedAt), bundleBodySize, FontRegular, colorInk, 0); err != nil {
			return nil, err
		}
	}
	if bundle.Application.DecidedAt != "" {
		if err := drawText("Decided: "+formatBundleDate(bundle.Application.DecidedAt), bundleBodySize, FontRegular, colorInk, 0); err != nil {
			return nil, err
		}
	}
	if bundle.Application.WithdrawnAt != "" {
		line := "Withdrawn: " + formatBundleDate(bundle.Application.WithdrawnAt)
		if bundle.Application.WithdrawnReason != "" {
			line += " — " + bundle.Application.WithdrawnReason
		}
		if err := drawText(line, bundleBodySize, FontRegular, colorInk, 0); err != nil {
			return nil, err
		}
	}
	if bundle.Application.ClosedAt != "" {
		if err := drawText("Closed: "+formatBundleDate(bundle.Application.ClosedAt), bundleBodySize, FontRegular, colorInk, 0); err != nil {
			return nil, err
		}
	}
	if bundle.Application.Intake != nil {
		y += 2
		if err := drawText("Recorded intake information:", bundleBodySize, FontBold, colorInk, 0); err != nil {
			return nil, err
		}
		for _, line := range formatStructuredValue(bundle.Application.Intake, 0) {
			if err := drawText(line, 9.5, FontRegular, colorInk, 10); err != nil {
				return nil, err
			}
		}
	}

	// 2. Status history
	if err := drawSectionHeading("2. Status history"); err != nil {
		return nil, err
	}
	if len(bundle.StatusHistory) == 0 {
		if err := drawText("No status history recorded.", 9.5, FontRegular, colorMuted, 0); err != nil {
			return nil, err
		}
	} else {
		for _, entry := range bundle.StatusHistory {
			transition := entry.ToStatus
			if entry.FromStatus != "" {
				transition = entry.FromStatus + " -> " + entry.ToStatus
			}
			if err := drawText(
				fmt.Sprintf("%s · %s (%s)", formatBundleDate(entry.CreatedAt), transition, entry.Action),
				9.5, FontRegular, colorInk, 6,
			); err != nil {
				return nil, err
			}
		}
	}

	// 3. Applicant-visible notes
	if err := drawSectionHeading("3. Applicant-visible notes"); err != nil {
		return nil, err
	}
	if len(bundle.SharedNotes) == 0 {
		if err := drawText("No applicant-visible notes recorded.", 9.5, FontRegular, colorMuted, 0); err != nil {
			return nil, err
		}
	} else {
		for _, note := range bundle.SharedNotes {
			if err := drawText(formatBundleDate(note.CreatedAt), 9, FontBold, colorMuted, 0); err != nil {
				return nil, err
			}
			if err := drawText(note.Body, bundleBodySize, FontRegular, colorInk, 8); err != nil {
				return nil, err
			}
			y += 3
		}
	}

	// 4. Supporting documents (metadata)
	if err := drawSectionHeading("4. Supporting documents (metadata)"); err != nil {
		return nil, err
	}
	if len(bundle.Evidence) == 0 {
		if err := drawText("No supporting documents recorded.", 9.5, FontRegular, colorMuted, 0); err != nil {
			return nil, err
		}
	} else {
		for _, item := range bundle.Evidence {
			var classPart, recvPart, decPart string
			if item.Classification != "" {
				classPart = "type: " + item.Classification
			}
			if item.ReceiptChannel != "" && item.ReceivedOn != "" {
				recvPart = fmt.Sprintf("received %s on %s", item.ReceiptChannel, item.ReceivedOn)
			}
			if item.ContainsDeceasedPerson {
				decPart = "WARNING: may contain deceased person"
			}
			meta := joinNonEmpty(" · ", classPart, "status: "+item.Status, recvPart, decPart)
			if err := drawText(item.FileName, bundleBodySize, FontBold, colorInk, 6); err != nil {
				return nil, err
			}
			if err := drawText(fmt.Sprintf("%s · recorded %s", meta, formatBundleDate(item.CreatedAt)), 9, FontRegular, colorMuted, 12); err != nil {
				return nil, err
			}
		}
	}

	// 5. Evidence requests
	if err := drawSectionHeading("5. Evidence requests"); err != nil {
		return nil, err
	}
	if len(bundle.EvidenceRequests) == 0 {
		if err := drawText("No evidence requests recorded.", 9.5, FontRegular, colorMuted, 0); err != nil {
			return nil, err
		}
	} else {
		for _, req := range bundle.EvidenceRequests {
			if err := drawText(fmt.Sprintf("%s [%s]", req.Description, req.Status), bundleBodySize, FontRegular, colorInk, 6); err != nil {
				return nil, err
			}
			var duePart, fulfPart, cancPart string
			if req.DueAt != "" {
				duePart = "Due " + formatBundleDate(req.DueAt)
			}
			if req.FulfilledAt != "" {
				fulfPart = "Fulfilled " + formatBundleDate(req.FulfilledAt)
			}
			if req.CancelledAt != "" {
				cancPart = "Cancelled " + formatBundleDate(req.CancelledAt)
			}
			dates := joinNonEmpty(" · ", "Requested "+formatBundleDate(req.CreatedAt), duePart, fulfPart, cancPart)
			if err := drawText(dates, 9, FontRegular, colorMuted, 12); err != nil {
				return nil, err
			}
		}
	}

	// 6. Linked form submissions
	if err := drawSectionHeading("6. Linked form submissions"); err != nil {
		return nil, err
	}
	if len(bundle.FormResponses) == 0 {
		if err := drawText("No form submissions linked to this application.", 9.5, FontRegular, colorMuted, 0); err != nil {
			return nil, err
		}
	} else {
		for _, resp := range bundle.FormResponses {
			if err := drawText(
				fmt.Sprintf("%s · Submitted %s", resp.FormTitle, formatBundleDate(resp.SubmittedAt)),
				bundleBodySize, FontBold, colorInk, 0,
			); err != nil {
				return nil, err
			}
			if resp.RespondentName != "" || resp.RespondentEmail != "" {
				if err := drawText(
					"Respondent: "+joinNonEmpty(" · ", resp.RespondentName, resp.RespondentEmail),
					9, FontRegular, colorMuted, 8,
				); err != nil {
					return nil, err
				}
			}
			if resp.NoticeAcknowledgedAt != "" {
				ack := "Privacy notice acknowledged: " + formatBundleDate(resp.NoticeAcknowledgedAt)
				if resp.NoticeVersion != "" {
					ack += fmt.Sprintf(" (version %s)", resp.NoticeVersion)
				}
				if err := drawText(ack, 9, FontRegular, colorMuted, 8); err != nil {
					return nil, err
				}
			}
			for _, line := range formatStructuredValue(resp.Answers, 0) {
				if err := drawText(line, 9.5, FontRegular, colorInk, 10); err != nil {
					return nil, err
				}
			}
			y += 3
		}
	}

	// 7. Family links
	if err := drawSectionHeading("7. Family links"); err != nil {
		return nil, err
	}
	if bundle.FamilyLinks == nil {
		if err := drawText(
			"Not included in this export: genealogy records require family-link read permission.",
			9.5, FontRegular, colorMuted, 0,
		); err != nil {
			return nil, err
		}
	} else if len(*bundle.FamilyLinks) == 0 {
		if err := drawText("No family links recorded.", 9.5, FontRegular, colorMuted, 0); err != nil {
			return nil, err
		}
	} else {
		for _, link := range *bundle.FamilyLinks {
			var commPart, decPart string
			if link.Community != "" {
				commPart = "Community: " + link.Community
			}
			if link.RelativeDeceased {
				decPart = "Deceased: yes"
			}
			details := joinNonEmpty(" · ",
				fmt.Sprintf("%s: %s", link.Relationship, link.RelativeName),
				commPart,
				"Status: "+link.Status,
				decPart,
			)
			if err := drawText(details, 9.5, FontRegular, colorInk, 6); err != nil {
				return nil, err
			}
		}
	}

	// 8. Finalised committee decisions
	if err := drawSectionHeading("8. Finalised committee decisions"); err != nil {
		return nil, err
	}
	if len(bundle.Decisions) == 0 {
		if err := drawText("No finalised decisions recorded.", 9.5, FontRegular, colorMuted, 0); err != nil {
			return nil, err
		}
	} else {
		for _, dec := range bundle.Decisions {
			outcome := dec.FinalOutcome
			if outcome == "" {
				outcome = "Not recorded"
			}
			if err := drawText(
				fmt.Sprintf("Outcome: %s · Finalised %s", outcome, formatBundleDate(dec.FinalisedAt)),
				bundleBodySize, FontBold, colorInk, 6,
			); err != nil {
				return nil, err
			}
			if dec.Rationale != "" {
				if err := drawText(dec.Rationale, 9.5, FontRegular, colorInk, 12); err != nil {
					return nil, err
				}
			}
		}
	}

	// 9. Certificates
	if err := drawSectionHeading("9. Certificates"); err != nil {
		return nil, err
	}
	if len(bundle.Certificates) == 0 {
		if err := drawText("No issued certificates recorded.", 9.5, FontRegular, colorMuted, 0); err != nil {
			return nil, err
		}
	} else {
		for _, cert := range bundle.Certificates {
			if err := drawText(
				fmt.Sprintf("%s · Status: %s", cert.Reference, cert.Status),
				bundleBodySize, FontBold, colorInk, 6,
			); err != nil {
				return nil, err
			}
			var signedPart, revPart, reasonPart string
			if cert.SignedAt != "" {
				signedPart = "Signed " + formatBundleDate(cert.SignedAt)
			}
			if cert.RevokedAt != "" {
				revPart = "Revoked " + formatBundleDate(cert.RevokedAt)
			}
			if cert.RevokedReason != "" {
				reasonPart = "Reason: " + cert.RevokedReason
			}
			if dates := joinNonEmpty(" · ", signedPart, revPart, reasonPart); dates != "" {
				if err := drawText(dates, 9, FontRegular, colorMuted, 12); err != nil {
					return nil, err
				}
			}
		}
	}

	// 10. Sent correspondence
	if err := drawSectionHeading("10. Sent correspondence"); err != nil {
		return nil, err
	}
	if len(bundle.SentCorrespondence) == 0 {
		if err := drawText("No sent correspondence recorded.", 9.5, FontRegular, colorMuted, 0); err != nil {
			return nil, err
		}
	} else {
		for _, item := range bundle.SentCorrespondence {
			heading := item.Subject
			if heading == "" {
				heading = item.Kind
			}
			if err := drawText(
				fmt.Sprintf("%s (%s) · Sent %s", heading, item.Channel, formatBundleDate(item.SentAt)),
				bundleBodySize, FontBold, colorInk, 0,
			); err != nil {
				return nil, err
			}
			if item.Body != "" {
				if err := drawText(item.Body, 9.5, FontRegular, colorInk, 8); err != nil {
					return nil, err
				}
			}
			y += 3
		}
	}

	// 11. Consent records
	if err := drawSectionHeading("11. Consent records"); err != nil {
		return nil, err
	}
	if len(bundle.ConsentRecords) == 0 {
		if err := drawText("No electronic consent records linked to this application.", 9.5, FontRegular, colorMuted, 0); err != nil {
			return nil, err
		}
	} else {
		for _, consent := range bundle.ConsentRecords {
			if err := drawText(
				fmt.Sprintf("%s · Status: %s · Method: %s · Granted %s",
					consent.Purpose, consent.Status, consent.Method, formatBundleDate(consent.GrantedAt)),
				bundleBodySize, FontBold, colorInk, 6,
			); err != nil {
				return nil, err
			}
			var verPart, guardPart, expPart, revPart, notesPart string
			if consent.WordingVersion != "" {
				verPart = "Wording v" + consent.WordingVersion
			}
			if consent.GuardianRelationship != "" {
				guardPart = "Guardian/rep: " + consent.GuardianRelationship
			}
			if consent.ExpiresAt != "" {
				expPart = "Expires " + formatBundleDate(consent.ExpiresAt)
			}
			if consent.RevokedAt != "" {
				revPart = "Withdrawn " + formatBundleDate(consent.RevokedAt)
			}
			if consent.Notes != "" {
				notesPart = "Notes: " + consent.Notes
			}
			if extras := joinNonEmpty(" · ", verPart, guardPart, expPart, revPart, notesPart); extras != "" {
				if err := drawText(extras, 9, FontRegular, colorMuted, 12); err != nil {
					return nil, err
				}
			}
		}
	}

	// 12. Scope and excluded records
	if err := drawSectionHeading("12. Scope and excluded records"); err != nil {
		return nil, err
	}
	if err := drawText("Tables covered: "+strings.Join(bundle.TablesCovered, ", "), 9, FontRegular, colorInk, 0); err != nil {
		return nil, err
	}
	for _, omitted := range bundle.OmittedSections {
		if err := drawText(fmt.Sprintf("Excluded (%s): %s", omitted.Section, omitted.Explanation), 9, FontRegular, colorMuted, 6); err != nil {
			return nil, err
		}
	}

	// Footer on every page.
	numPages := doc.GetNumberOfPages()
	safeRef := SanitizeForFont(doc, FontRegular, bundle.Application.Reference)
	leftLabel := "Personal Information Access Bundle — " + safeRef
	for pageNo := 1; pageNo <= numPages; pageNo++ {
		if err := doc.SetPage(pageNo); err != nil {
			return nil, err
		}
		rightLabel := fmt.Sprintf("Page %d of %d", pageNo, numPages)
		rightW, err := measureWidth(doc, FontRegular, 8.5, rightLabel)
		if err != nil {
			return nil, err
		}
		if err := setFontAndColor(doc, FontRegular, 8.5, colorMuted); err != nil {
			return nil, err
		}
		footerY := PageHeightA4 - BundleMarginPt + 14
		doc.SetXY(BundleMarginPt, footerY)
		if err := doc.Text(leftLabel); err != nil {
			return nil, err
		}
		doc.SetXY(PageWidthA4-BundleMarginPt-rightW, footerY)
		if err := doc.Text(rightLabel); err != nil {
			return nil, err
		}
	}

	return doc.GetBytesPdfReturnErr()
}
