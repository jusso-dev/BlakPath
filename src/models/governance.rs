use laravel::model::model;
use laravel::str::Uuid;
use laravel::time::Timestamp;

use crate::enums::{ConflictStatus, DecisionOutcome, DecisionStatus, MeetingStatus, VoteChoice};

#[model]
pub struct Meeting {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub title: String,
    pub scheduled_start: Timestamp,
    pub scheduled_end: Option<Timestamp>,
    pub location: Option<String>,
    #[default]
    pub status: MeetingStatus,
    pub notes: Option<String>,
    pub minutes: Option<String>,
    pub minutes_recorded_by_user_id: Option<Uuid>,
    pub minutes_recorded_at: Option<Timestamp>,
    pub quorum_present: Option<bool>,
    pub quorum_note: Option<String>,
    pub quorum_attested_by_user_id: Option<Uuid>,
    pub quorum_attested_at: Option<Timestamp>,
    pub created_by_user_id: Option<Uuid>,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
    pub deleted_at: Option<Timestamp>,
}

#[model]
pub struct MeetingAgendaItem {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub meeting_id: Uuid,
    pub application_id: Uuid,
    #[default]
    pub position: i32,
    pub notes: Option<String>,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
}

#[model(table = "meeting_attendance")]
pub struct MeetingAttendance {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub meeting_id: Uuid,
    pub user_id: Uuid,
    #[default]
    pub present: bool,
    pub note: Option<String>,
    pub attested_by_user_id: Option<Uuid>,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
}

#[model]
pub struct ConflictDeclaration {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub application_id: Uuid,
    pub meeting_id: Option<Uuid>,
    pub declared_by_user_id: Uuid,
    #[default]
    pub status: ConflictStatus,
    pub reason: Option<String>,
    pub cleared_by_user_id: Option<Uuid>,
    pub cleared_at: Option<Timestamp>,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
}

#[model]
pub struct Decision {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub application_id: Uuid,
    pub meeting_id: Option<Uuid>,
    pub proposed_by_user_id: Option<Uuid>,
    pub proposed_outcome: DecisionOutcome,
    pub rationale: Option<String>,
    #[default]
    pub status: DecisionStatus,
    pub final_outcome: Option<DecisionOutcome>,
    pub finalised_by_user_id: Option<Uuid>,
    pub finalised_at: Option<Timestamp>,
    pub reversed_at: Option<Timestamp>,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
    pub deleted_at: Option<Timestamp>,
}

#[model]
pub struct DecisionVote {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub decision_id: Uuid,
    pub voter_user_id: Uuid,
    pub choice: VoteChoice,
    pub note: Option<String>,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
}

#[model]
pub struct CalendarEvent {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub title: String,
    pub description: Option<String>,
    pub location: Option<String>,
    pub resource: Option<String>,
    pub start_at: Timestamp,
    pub end_at: Option<Timestamp>,
    #[default]
    pub all_day: bool,
    pub rrule: Option<String>,
    #[default]
    pub timezone: String,
    #[default]
    pub status: String,
    pub meeting_id: Option<Uuid>,
    pub created_by_user_id: Option<Uuid>,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
    pub deleted_at: Option<Timestamp>,
}

#[model]
pub struct CalendarEventAttendee {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub event_id: Uuid,
    pub user_id: Option<Uuid>,
    pub email: Option<String>,
    pub display_name: Option<String>,
    #[default]
    pub response_status: String,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
}

#[model]
pub struct CalendarEventReminder {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub event_id: Uuid,
    #[default]
    pub minutes_before: i32,
    #[default]
    pub channel: String,
    pub sent_at: Option<Timestamp>,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
}
