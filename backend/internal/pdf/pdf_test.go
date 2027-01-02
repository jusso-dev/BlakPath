package pdf

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"regexp"
	"strings"
	"testing"
)

var pdfPageRe = regexp.MustCompile(`/Type\s*/Page\b`)

func countPDFPages(t *testing.T, data []byte) int {
	t.Helper()
	if !bytes.HasPrefix(data, []byte("%PDF-")) {
		t.Fatalf("missing %%PDF- header")
	}
	if !bytes.Contains(data, []byte("%%EOF")) {
		t.Fatalf("missing %%%%EOF trailer")
	}
	return len(pdfPageRe.FindAll(data, -1))
}

func makeSamplePNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: 122, G: 74, B: 43, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func makeSampleJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: 64, G: 96, B: 48, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return buf.Bytes()
}

func TestFormatABN(t *testing.T) {
	cases := [][2]string{
		{"12345678901", "12 345 678 901"},
		{" 12 345 678 901 ", "12 345 678 901"},
		{"1234", "1234"},
		{"   ", ""},
		{"", ""},
	}
	for _, tc := range cases {
		if got := FormatABN(tc[0]); got != tc[1] {
			t.Fatalf("FormatABN(%q) = %q, want %q", tc[0], got, tc[1])
		}
	}
}

func TestSanitizeForFontPreservesIndigenousOrthography(t *testing.T) {
	doc, err := newA4Doc()
	if err != nil {
		t.Fatalf("newA4Doc: %v", err)
	}
	in := "Yolŋu Ŋäpaki — Māri’s\tfile\r\nline2\x00\x07😀"
	got := SanitizeForFont(doc, FontRegular, in)
	if !strings.Contains(got, "Yolŋu Ŋäpaki — Māri’s") {
		t.Fatalf("Indigenous orthography lost: %q", got)
	}
	if !strings.Contains(got, "  file\nline2") {
		t.Fatalf("tab/newline/control normalization unexpected: %q", got)
	}
	if strings.ContainsRune(got, '\x00') || strings.ContainsRune(got, '\x07') || strings.ContainsRune(got, '😀') {
		t.Fatalf("control chars or emoji were not sanitized: %q", got)
	}
	if !strings.HasSuffix(got, "?") {
		t.Fatalf("expected unsupported emoji replaced by '?': %q", got)
	}
}

func TestRenderCertificatePDF(t *testing.T) {
	// Full certificate with PNG logo, ABN, signatory, dates, and Yolŋu Matha orthography.
	pdfBytes, err := RenderCertificatePDF(CertificateRenderInput{
		OrganisationName: "Yolŋu Regional Aboriginal Corporation",
		ApplicantName:    "Djalu Ŋurruwuthun",
		Reference:        "CERT-2027-0042",
		VerificationCode: "ABCD-EFGH-JKLM",
		IssuedOn:         "2027-01-02",
		VerifyURL:        "https://verify.blakpath.org.au/certificates/CERT-2027-0042?code=ABCD-EFGH-JKLM",
		BrandColor:       "#7a4a2b",
		ABN:              "51824753556",
		SignatoryName:    "Elder Mary Djäwa",
		SignatoryRole:    "Chairperson",
		MeetingOn:        "2026-12-18",
		ResolutionOn:     "2026-12-20",
		LogoPNG:          makeSamplePNG(t, 240, 80),
	})
	if err != nil {
		t.Fatalf("RenderCertificatePDF with PNG: %v", err)
	}
	if pages := countPDFPages(t, pdfBytes); pages != 1 {
		t.Fatalf("certificate must be 1 page, got %d", pages)
	}

	// JPEG logo fallback & long wording that steps down font size.
	longWording := strings.Repeat("The committee reviewed community records and recorded a confirmation decision made by its authorised members. ", 10)
	jpegBytes, err := RenderCertificatePDF(CertificateRenderInput{
		OrganisationName: "Koori Land Council",
		ApplicantName:    "Sam Murray",
		Reference:        "CERT-2027-0043",
		VerificationCode: "WXYZ-1234",
		IssuedOn:         "2027-01-02",
		VerifyURL:        "https://verify.blakpath.org.au/c/CERT-2027-0043",
		Wording:          longWording,
		LogoJPEG:         makeSampleJPEG(t, 120, 60),
	})
	if err != nil {
		t.Fatalf("RenderCertificatePDF with JPEG + long wording: %v", err)
	}
	if pages := countPDFPages(t, jpegBytes); pages != 1 {
		t.Fatalf("expected 1 page, got %d", pages)
	}

	// Overflow beyond 1 page even at minimum font size fails cleanly.
	hugeWording := strings.Repeat("This wording is far too long to fit on a single certificate page. ", 80)
	if _, err := RenderCertificatePDF(CertificateRenderInput{
		OrganisationName: "Test Org",
		ApplicantName:    "Test Person",
		Reference:        "CERT-OVERFLOW",
		VerificationCode: "OVER-FLOW",
		IssuedOn:         "2027-01-02",
		VerifyURL:        "https://verify.blakpath.org.au/c/overflow",
		Wording:          hugeWording,
	}); !errors.Is(err, ErrCertificateLayoutOverflow) {
		t.Fatalf("expected ErrCertificateLayoutOverflow, got %v", err)
	}
}

func TestRenderLetterPDFSingleAndMultiPage(t *testing.T) {
	// Single-page letter with Indigenous orthography and long unbroken token.
	single, err := RenderLetterPDF(LetterRenderInput{
		OrganisationName:     "Yolŋu Regional Aboriginal Corporation",
		Subject:              "Update regarding your confirmation application",
		ApplicationReference: "APP-2027-001",
		Body:                 "Dear Djalu Ŋurruwuthun,\n\nPlease visit https://portal.blakpath.org.au/applications/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa to review your documents.\n\nKind regards,\nCase Team",
	})
	if err != nil {
		t.Fatalf("RenderLetterPDF single: %v", err)
	}
	if pages := countPDFPages(t, single); pages != 1 {
		t.Fatalf("expected 1 page, got %d", pages)
	}

	// Multi-page letter triggers Page X of Y footers.
	var paragraphs []string
	for i := 0; i < 45; i++ {
		paragraphs = append(paragraphs, "This paragraph records administrative correspondence sent by authorised staff to keep the applicant informed of their case progress without making automated identity determinations.")
	}
	multi, err := RenderLetterPDF(LetterRenderInput{
		OrganisationName:     "Yolŋu Regional Aboriginal Corporation",
		Subject:              "Comprehensive correspondence record",
		ApplicationReference: "APP-2027-002",
		Body:                 strings.Join(paragraphs, "\n\n"),
	})
	if err != nil {
		t.Fatalf("RenderLetterPDF multi: %v", err)
	}
	if pages := countPDFPages(t, multi); pages < 2 {
		t.Fatalf("expected multi-page letter (>=2 pages), got %d", pages)
	}
}

func TestRenderSubjectBundlePDFAll12Sections(t *testing.T) {
	links := []SubjectBundleFamilyLink{
		{
			ID:                   "fl-1",
			Relationship:         "Grandmother",
			RelativeName:         "[Deceased relative name withheld — cultural safety]",
			RelativeNameRedacted: true,
			Community:            "Yirrkala",
			RelativeDeceased:     true,
			Status:               "verified",
			CreatedAt:            "2026-10-01T00:00:00Z",
		},
	}

	bundle := SubjectBundleRenderInput{
		SchemaVersion: "1.0",
		GeneratedAt:   "2027-01-02T08:00:00Z",
		Notice: SubjectBundleNotice{
			Authority:              "APP 12 (Privacy Act 1988 (Cth))",
			Statement:              "This personal information bundle was compiled on request under Australian Privacy Principle 12. BlakPath is administrative software only: it never scores, ranks, predicts, infers, or decides Aboriginality.",
			CorrectionAndComplaint: "Under APP 13 you may ask the organisation to correct inaccurate personal information.",
			DeceasedNamesIncluded:  false,
			DeceasedWarning:        "Aboriginal and Torres Strait Islander readers are advised that this bundle may contain references to people who have passed away.",
		},
		Organisation: SubjectBundleOrganisation{
			ID:          "org-1",
			LegalName:   "Yolŋu Regional Aboriginal Corporation",
			TradingName: "Yolŋu Corp",
		},
		TablesCovered: []string{
			"applications", "application_status_history", "application_notes (shared only)",
			"evidence (metadata only)", "evidence_requests", "form_responses",
			"family_links", "decisions (finalised only)", "certificates (issued/revoked only)",
			"correspondence_items (sent only)", "consent_records",
		},
		OmittedSections: []SubjectBundleOmittedSection{
			{Section: "staffNotes", Explanation: "Internal staff-only case notes are excluded."},
			{Section: "committeeDeliberations", Explanation: "Individual votes are excluded under APP 12.3."},
		},
		Application: SubjectBundleApplication{
			ID:                        "app-1",
			Reference:                 "APP-2027-0099",
			ExternalReference:         "EXT-99",
			ApplicantName:             "Djalu Ŋurruwuthun",
			Status:                    "decided",
			Priority:                  "standard",
			Intake:                    map[string]any{"community_connection": "Arnhem Land", "languages": []any{"Yolŋu Matha", "English"}},
			CreatedAt:                 "2026-09-01T01:00:00Z",
			SubmittedAt:               "2026-09-02T02:00:00Z",
			DecidedAt:                 "2026-12-20T04:00:00Z",
			CommunicationsPaused:      true,
			CommunicationsPausedAt:    "2026-12-21T00:00:00Z",
			CommunicationsPauseReason: "sorry_business",
		},
		StatusHistory: []SubjectBundleStatusEntry{
			{ID: "sh-1", FromStatus: "draft", ToStatus: "submitted", Action: "submit", CreatedAt: "2026-09-02T02:00:00Z"},
			{ID: "sh-2", FromStatus: "submitted", ToStatus: "decided", Action: "finalise", CreatedAt: "2026-12-20T04:00:00Z"},
		},
		SharedNotes: []SubjectBundleNote{
			{ID: "n-1", Body: "Thank you for providing your community reference.", CreatedAt: "2026-09-15T05:00:00Z"},
		},
		Evidence: []SubjectBundleEvidence{
			{
				ID:                     "ev-1",
				FileName:               "community-letter.pdf",
				Status:                 "accepted",
				Classification:         "community_letter",
				ContainsDeceasedPerson: true,
				SizeBytes:              4096,
				ReceiptChannel:         "portal",
				ReceivedOn:             "2026-09-10",
				CreatedAt:              "2026-09-10T03:00:00Z",
			},
		},
		EvidenceRequests: []SubjectBundleEvidenceRequest{
			{
				ID:          "er-1",
				Description: "Supporting letter from community Elder",
				Status:      "fulfilled",
				DueAt:       "2026-09-20T00:00:00Z",
				FulfilledAt: "2026-09-10T03:00:00Z",
				CreatedAt:   "2026-09-03T00:00:00Z",
			},
		},
		FormResponses: []SubjectBundleFormResponse{
			{
				ID:                   "fr-1",
				FormTitle:            "Community Confirmation Form",
				RespondentName:       "Elder Mary",
				RespondentEmail:      "elder@example.org",
				SubmittedAt:          "2026-09-12T01:00:00Z",
				Answers:              map[string]any{"known_years": 25, "notes": "Long-standing family connection"},
				NoticeAcknowledgedAt: "2026-09-12T01:00:00Z",
				NoticeVersion:        "2.1",
			},
		},
		FamilyLinks: &links,
		Decisions: []SubjectBundleDecision{
			{
				ID:           "dec-1",
				Status:       "finalised",
				FinalOutcome: "confirmed",
				Rationale:    "Confirmed by committee resolution on 18 December 2026.",
				FinalisedAt:  "2026-12-20T04:00:00Z",
			},
		},
		Certificates: []SubjectBundleCertificate{
			{
				ID:        "cert-1",
				Reference: "CERT-2027-0042",
				Status:    "issued",
				SignedAt:  "2026-12-21T01:00:00Z",
				CreatedAt: "2026-12-21T00:00:00Z",
			},
		},
		SentCorrespondence: []SubjectBundleCorrespondence{
			{
				ID:      "corr-1",
				Kind:    "outcome_letter",
				Channel: "post",
				Subject: "Outcome of your confirmation application",
				Body:    "We are pleased to advise that the committee recorded a confirmation decision.",
				SentAt:  "2026-12-22T00:00:00Z",
			},
		},
		ConsentRecords: []SubjectBundleConsent{
			{
				ID:             "con-1",
				Purpose:        "application_processing",
				Method:         "electronic",
				Status:         "active",
				GrantedAt:      "2026-09-01T01:00:00Z",
				WordingVersion: "1.0",
			},
		},
	}

	pdfBytes, err := RenderSubjectBundlePDF(bundle)
	if err != nil {
		t.Fatalf("RenderSubjectBundlePDF full: %v", err)
	}
	if pages := countPDFPages(t, pdfBytes); pages < 2 {
		t.Fatalf("expected multi-page subject bundle (>=2 pages), got %d", pages)
	}

	// Also verify nil FamilyLinks (excluded for lack of genealogy permission) renders cleanly.
	bundle.FamilyLinks = nil
	pdfNoFam, err := RenderSubjectBundlePDF(bundle)
	if err != nil {
		t.Fatalf("RenderSubjectBundlePDF nil family links: %v", err)
	}
	if pages := countPDFPages(t, pdfNoFam); pages < 1 {
		t.Fatalf("expected valid PDF for nil family links")
	}
}
