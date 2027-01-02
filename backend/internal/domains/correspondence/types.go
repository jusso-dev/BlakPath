// Package correspondence implements BlakPath's correspondence templates,
// case letters, explicit human Send (with minimised email notices and printed
// letter PDFs), public applicant correspondence links, in-app notifications,
// and operational dashboard statistics.
//
// PRODUCT INVARIANT: letters and stats report human-recorded facts and
// organise human work. Nothing here scores, ranks, predicts, auto-sends an
// outcome, or determines Aboriginality.
package correspondence

import (
	"context"
	"time"

	"github.com/jusso-dev/BlakPath/backend/internal/storage"
)

// ObjectStore is the narrow subset of storage.S3Client used by correspondence.
type ObjectStore interface {
	EvidenceBucket() string
	PutObjectBytes(ctx context.Context, params storage.PutObjectParams) error
	PresignDownload(ctx context.Context, params storage.PresignDownloadParams) (*storage.PresignedDownload, error)
	DeleteObject(ctx context.Context, bucket, key string) error
}

// Template represents one row of `correspondence_templates` with sealed text opened.
type Template struct {
	ID              string    `json:"id"`
	OrganisationID  string    `json:"organisationId"`
	Name            string    `json:"name"`
	Kind            string    `json:"kind"`
	SubjectTemplate string    `json:"subjectTemplate"`
	BodyTemplate    string    `json:"bodyTemplate"`
	Active          bool      `json:"active"`
	CreatedByUserID *string   `json:"createdByUserId"`
	CreatedAt       time.Time `json:"createdAt"`
	UpdatedAt       time.Time `json:"updatedAt"`
}

// CreateTemplateInput is the request payload for POST /api/correspondence/templates.
type CreateTemplateInput struct {
	Name            string `json:"name"`
	Kind            string `json:"kind"`
	SubjectTemplate string `json:"subjectTemplate"`
	BodyTemplate    string `json:"bodyTemplate"`
}

// UpdateTemplateInput is the request payload for PATCH /api/correspondence/templates/{id}.
type UpdateTemplateInput struct {
	Name            *string `json:"name"`
	SubjectTemplate *string `json:"subjectTemplate"`
	BodyTemplate    *string `json:"bodyTemplate"`
	Active          *bool   `json:"active"`
	SeenRevision    *string `json:"seenRevision"`
}

// CorrespondenceItem represents one row of `correspondence_items` with sealed fields opened.
type CorrespondenceItem struct {
	ID                string     `json:"id"`
	OrganisationID    string     `json:"organisationId"`
	ApplicationID     string     `json:"applicationId"`
	TemplateID        *string    `json:"templateId"`
	Kind              string     `json:"kind"`
	Channel           string     `json:"channel"`
	Status            string     `json:"status"`
	SubjectTemplate   string     `json:"subjectTemplate"`
	BodyTemplate      string     `json:"bodyTemplate"`
	RenderedSubject   *string    `json:"renderedSubject"`
	RenderedBody      *string    `json:"renderedBody"`
	RecipientName     *string    `json:"recipientName"`
	RecipientEmail    *string    `json:"recipientEmail"`
	MessageID         *string    `json:"messageId"`
	DecisionID        *string    `json:"decisionId"`
	EvidenceRequestID *string    `json:"evidenceRequestId"`
	CertificateID     *string    `json:"certificateId"`
	DueAt             *time.Time `json:"dueAt"`
	PortalTokenHash   *string    `json:"portalTokenHash"`
	PortalExpiresAt   *time.Time `json:"portalExpiresAt"`
	PDFObjectKey      *string    `json:"pdfObjectKey"`
	SentByUserID      *string    `json:"sentByUserId"`
	SentAt            *time.Time `json:"sentAt"`
	CreatedByUserID   *string    `json:"createdByUserId"`
	CreatedAt         time.Time  `json:"createdAt"`
	UpdatedAt         time.Time  `json:"updatedAt"`
}

// CorrespondenceItemView extends CorrespondenceItem with the redacted sent email notice.
type CorrespondenceItemView struct {
	CorrespondenceItem
	EmailText *string `json:"emailText"`
}

// MinimisedEmail is the short notification email that keeps sensitive details behind the secure link.
type MinimisedEmail struct {
	Subject string `json:"subject"`
	Text    string `json:"text"`
}

// CorrespondencePreview is returned alongside a newly drafted case letter.
type CorrespondencePreview struct {
	Subject string          `json:"subject"`
	Body    string          `json:"body"`
	Email   *MinimisedEmail `json:"email"`
}

// DraftCorrespondenceInput is the request payload for POST /api/applications/{id}/correspondence.
type DraftCorrespondenceInput struct {
	Kind              string  `json:"kind"`
	Channel           string  `json:"channel"`
	TemplateID        *string `json:"templateId"`
	SubjectTemplate   *string `json:"subjectTemplate"`
	BodyTemplate      *string `json:"bodyTemplate"`
	DecisionID        *string `json:"decisionId"`
	EvidenceRequestID *string `json:"evidenceRequestId"`
	CertificateID     *string `json:"certificateId"`
	RecipientEmail    *string `json:"recipientEmail"`
}

// DraftCorrespondenceResult is returned by POST /api/applications/{id}/correspondence.
type DraftCorrespondenceResult struct {
	Item    CorrespondenceItem    `json:"item"`
	Preview CorrespondencePreview `json:"preview"`
}

// PublicCorrespondenceView is returned by GetPublicCorrespondence for the applicant link page.
type PublicCorrespondenceView struct {
	OrganisationName     string `json:"organisationName"`
	Subject              string `json:"subject"`
	Body                 string `json:"body"`
	ExpiresAt            string `json:"expiresAt"`
	Kind                 string `json:"kind"`
	CertificateAvailable bool   `json:"certificateAvailable"`
}

// NotificationListItem is one item in the signed-in member's notification inbox.
type NotificationListItem struct {
	ID        string     `json:"id"`
	Type      string     `json:"type"`
	Title     string     `json:"title"`
	Body      *string    `json:"body"`
	ReadAt    *time.Time `json:"readAt"`
	CreatedAt time.Time  `json:"createdAt"`
	Href      *string    `json:"href"`
}

// PipelineCounts holds operational dashboard counts. Never scores or ranks identity.
type PipelineCounts struct {
	ApplicationsByStatus       map[string]int `json:"applicationsByStatus"`
	ApplicationsNobodyAssigned int            `json:"applicationsNobodyAssigned"`
	EvidencePendingScan        int            `json:"evidencePendingScan"`
	EvidenceInfected           int            `json:"evidenceInfected"`
	DecisionsPending           int            `json:"decisionsPending"`
	FamilyLinksPending         int            `json:"familyLinksPending"`
	ReviewsInDraft             int            `json:"reviewsInDraft"`
	MeetingsUpcoming           int            `json:"meetingsUpcoming"`
	TasksByColumn              map[string]int `json:"tasksByColumn"`
	TasksOverdue               int            `json:"tasksOverdue"`
	RightsRequestsOverdue      int            `json:"rightsRequestsOverdue"`
	RightsRequestsDueSoon      int            `json:"rightsRequestsDueSoon"`
}

// AttentionItem is one operational prompt in the dashboard "needs attention" list.
type AttentionItem struct {
	Key      string `json:"key"`
	Severity string `json:"severity"` // "critical" | "warning" | "info"
	Label    string `json:"label"`
	Count    int    `json:"count"`
	Href     string `json:"href,omitempty"`
}

// ApplicationActivityPoint is one weekly bucket on the dashboard activity chart.
type ApplicationActivityPoint struct {
	Label string `json:"label"`
	Count int    `json:"count"`
}

// DashboardStats is returned by GET /api/dashboard/stats and exported GetDashboardStats.
type DashboardStats struct {
	Counts              PipelineCounts             `json:"counts"`
	Attention           []AttentionItem            `json:"attention"`
	ApplicationActivity []ApplicationActivityPoint `json:"applicationActivity"`
}
