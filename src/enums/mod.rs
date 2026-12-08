use laravel::prelude::*;
use serde::{Deserialize, Serialize};

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize, Enum)]
#[serde(rename_all = "snake_case")]
pub enum OrganisationStatus {
    Draft,
    Onboarding,
    Active,
    Suspended,
    Closed,
}

impl OrganisationStatus {
    pub fn is_operational(self) -> bool {
        matches!(self, Self::Draft | Self::Onboarding | Self::Active)
    }

    pub fn label(self) -> &'static str {
        match self {
            Self::Draft => "Draft",
            Self::Onboarding => "Onboarding",
            Self::Active => "Active",
            Self::Suspended => "Suspended",
            Self::Closed => "Closed",
        }
    }
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize, Enum)]
#[serde(rename_all = "snake_case")]
pub enum MembershipStatus {
    Invited,
    Active,
    Suspended,
    Revoked,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize, Enum)]
#[serde(rename_all = "snake_case")]
pub enum ApplicationStatus {
    Draft,
    Submitted,
    IntakeReview,
    AwaitingEvidence,
    InReview,
    ReadyForCommittee,
    InCommittee,
    Decided,
    Withdrawn,
    Closed,
}

impl ApplicationStatus {
    pub fn as_str(self) -> &'static str {
        match self {
            Self::Draft => "draft",
            Self::Submitted => "submitted",
            Self::IntakeReview => "intake_review",
            Self::AwaitingEvidence => "awaiting_evidence",
            Self::InReview => "in_review",
            Self::ReadyForCommittee => "ready_for_committee",
            Self::InCommittee => "in_committee",
            Self::Decided => "decided",
            Self::Withdrawn => "withdrawn",
            Self::Closed => "closed",
        }
    }

    pub fn label(self) -> &'static str {
        match self {
            Self::Draft => "Draft",
            Self::Submitted => "Submitted",
            Self::IntakeReview => "Intake review",
            Self::AwaitingEvidence => "Awaiting evidence",
            Self::InReview => "In review",
            Self::ReadyForCommittee => "Ready for committee",
            Self::InCommittee => "In committee",
            Self::Decided => "Decided",
            Self::Withdrawn => "Withdrawn",
            Self::Closed => "Closed",
        }
    }

    /// Procedural workflow transitions only. BlakPath never auto-approves,
    /// auto-rejects, scores, or determines Aboriginality.
    pub fn next_actions(self) -> &'static [(&'static str, &'static str, ApplicationStatus)] {
        match self {
            Self::Draft => &[
                ("submit", "Submit application", Self::Submitted),
                ("withdraw", "Record withdrawal", Self::Withdrawn),
            ],
            Self::Submitted => &[
                ("begin_intake", "Begin intake review", Self::IntakeReview),
                ("withdraw", "Record withdrawal", Self::Withdrawn),
            ],
            Self::IntakeReview => &[
                (
                    "request_evidence",
                    "Request supporting evidence",
                    Self::AwaitingEvidence,
                ),
                ("start_review", "Start case review", Self::InReview),
                ("withdraw", "Record withdrawal", Self::Withdrawn),
            ],
            Self::AwaitingEvidence => &[
                ("resume_intake", "Return to intake review", Self::IntakeReview),
                ("start_review", "Start case review", Self::InReview),
                ("withdraw", "Record withdrawal", Self::Withdrawn),
            ],
            Self::InReview => &[
                (
                    "request_evidence",
                    "Request supporting evidence",
                    Self::AwaitingEvidence,
                ),
                (
                    "ready_for_committee",
                    "Mark ready for committee",
                    Self::ReadyForCommittee,
                ),
                ("withdraw", "Record withdrawal", Self::Withdrawn),
            ],
            Self::ReadyForCommittee => &[
                ("schedule_committee", "Place in committee sitting", Self::InCommittee),
                ("start_review", "Return to review", Self::InReview),
                ("withdraw", "Record withdrawal", Self::Withdrawn),
            ],
            Self::InCommittee => &[
                ("start_review", "Return to review", Self::InReview),
                ("withdraw", "Record withdrawal", Self::Withdrawn),
            ],
            Self::Decided => &[("close", "Close file", Self::Closed)],
            Self::Withdrawn => &[("close", "Close file", Self::Closed)],
            Self::Closed => &[],
        }
    }

    pub fn transition(self, action: &str) -> Option<Self> {
        self.next_actions()
            .iter()
            .find(|(code, _, _)| *code == action)
            .map(|(_, _, next)| *next)
    }
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize, Enum)]
#[serde(rename_all = "snake_case")]
pub enum ApplicationPriority {
    Low,
    Normal,
    High,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize, Enum)]
#[serde(rename_all = "snake_case")]
pub enum EvidenceStatus {
    Pending,
    Quarantined,
    Clean,
    Infected,
    Rejected,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize, Enum)]
#[serde(rename_all = "snake_case")]
pub enum ReviewStatus {
    Draft,
    Finalised,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize, Enum)]
#[serde(rename_all = "snake_case")]
pub enum FamilyLinkStatus {
    Requested,
    Approved,
    Disputed,
    Withdrawn,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize, Enum)]
#[serde(rename_all = "snake_case")]
pub enum MeetingStatus {
    Scheduled,
    InProgress,
    Completed,
    Cancelled,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize, Enum)]
#[serde(rename_all = "snake_case")]
pub enum ConflictStatus {
    Declared,
    Cleared,
    Recused,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize, Enum)]
#[serde(rename_all = "snake_case")]
pub enum DecisionStatus {
    Proposed,
    Finalised,
    Withdrawn,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize, Enum)]
#[serde(rename_all = "snake_case")]
pub enum DecisionOutcome {
    Confirmed,
    NotConfirmed,
    Deferred,
}

impl DecisionOutcome {
    pub fn as_str(self) -> &'static str {
        match self {
            Self::Confirmed => "confirmed",
            Self::NotConfirmed => "not_confirmed",
            Self::Deferred => "deferred",
        }
    }

    pub fn label(self) -> &'static str {
        match self {
            Self::Confirmed => "Confirmed",
            Self::NotConfirmed => "Not confirmed",
            Self::Deferred => "Deferred",
        }
    }
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize, Enum)]
#[serde(rename_all = "snake_case")]
pub enum VoteChoice {
    For,
    Against,
    Abstain,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize, Enum)]
#[serde(rename_all = "snake_case")]
pub enum BoardTaskStatus {
    Todo,
    InProgress,
    Blocked,
    Done,
}

impl BoardTaskStatus {
    pub fn as_str(self) -> &'static str {
        match self {
            Self::Todo => "todo",
            Self::InProgress => "in_progress",
            Self::Blocked => "blocked",
            Self::Done => "done",
        }
    }
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize, Enum)]
#[serde(rename_all = "snake_case")]
pub enum BoardTaskPriority {
    Low,
    Normal,
    High,
    Urgent,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize, Enum)]
#[serde(rename_all = "snake_case")]
pub enum CertificateStatus {
    Draft,
    Signed,
    Revoked,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize, Enum)]
#[serde(rename_all = "snake_case")]
pub enum FormStatus {
    Draft,
    Published,
    Closed,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize, Enum)]
#[serde(rename_all = "snake_case")]
pub enum CorrespondenceKind {
    Outcome,
    EvidenceRequest,
    Revocation,
    Certificate,
    General,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize, Enum)]
#[serde(rename_all = "snake_case")]
pub enum CorrespondenceChannel {
    Email,
    Letter,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize, Enum)]
#[serde(rename_all = "snake_case")]
pub enum CorrespondenceStatus {
    Draft,
    Sent,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize, Enum)]
#[serde(rename_all = "snake_case")]
pub enum AuditResult {
    Success,
    Failure,
    Denied,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize, Enum)]
#[serde(rename_all = "snake_case")]
pub enum BreakGlassStatus {
    Requested,
    Approved,
    Denied,
    Active,
    Expired,
    Revoked,
}
