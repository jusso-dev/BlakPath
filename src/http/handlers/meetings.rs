use laravel::http::{HeaderValue, Request, StatusCode};
use laravel::inertia::{self, Page, props};
use laravel::model::{create, update};
use laravel::prelude::*;
use laravel::str::Uuid;
use laravel::time::Timestamp;
use laravel::validation::ValidRequest;
use serde_json::json;

use crate::enums::{ConflictStatus, MeetingStatus};
use crate::http::handlers::applications::load_org_users_map;
use crate::models::{
    Application, CalendarEvent, ConflictDeclaration, Meeting, MeetingAgendaItem, MeetingAttendance, User,
};
use crate::support::crypto::unseal_field;
use crate::support::ics::{IcsEvent, parse_ics, render_ics};
use crate::support::tenancy::{abort_status, resolve_tenant};

pub async fn index(Authenticated(user): Authenticated<User>, request: Request) -> laravel::Result<Page> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };

    let meetings = Meeting::query()
        .filter(Meeting::organisation_id.eq(ctx.organisation.id) & Meeting::deleted_at.is_null())
        .order_by(Meeting::scheduled_start.asc())
        .get()
        .await?;

    let events = CalendarEvent::query()
        .filter(CalendarEvent::organisation_id.eq(ctx.organisation.id) & CalendarEvent::deleted_at.is_null())
        .order_by(CalendarEvent::start_at.asc())
        .get()
        .await?;

    Ok(inertia::render(
        "staff/MeetingsIndex",
        props! {
            meetings => meetings.into_iter().map(|m| json!({
                "id": m.id.to_string(),
                "title": m.title,
                "scheduledStart": m.scheduled_start.to_string(),
                "scheduledEnd": m.scheduled_end.map(|t| t.to_string()),
                "location": m.location,
                "status": format!("{:?}", m.status).to_lowercase(),
                "quorumPresent": m.quorum_present,
            })).collect::<Vec<_>>(),
            calendarEvents => events.into_iter().map(|e| json!({
                "id": e.id.to_string(),
                "title": e.title,
                "description": e.description,
                "location": e.location,
                "resource": e.resource,
                "startAt": e.start_at.to_string(),
                "endAt": e.end_at.map(|t| t.to_string()),
                "status": e.status,
            })).collect::<Vec<_>>(),
            canCreateMeeting => ctx.can("meeting:create"),
            canCreateCalendar => ctx.can("calendar:create"),
        },
    ))
}

#[laravel::input]
#[validate(authenticated)]
pub struct CreateMeetingInput {
    #[validate(required, max_length(200))]
    pub title: String,
    #[validate(required)]
    pub scheduled_start: String,
    pub scheduled_end: Option<String>,
    pub location: Option<String>,
    pub notes: Option<String>,
}

pub async fn store_meeting(
    Authenticated(user): Authenticated<User>,
    input: ValidRequest<CreateMeetingInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("meeting:create") {
        return Err(abort_status(
            StatusCode::FORBIDDEN,
            "Not authorised to schedule meetings.",
        ));
    }

    let start_ts = parse_iso_timestamp(&form.scheduled_start)
        .ok_or_else(|| abort_status(StatusCode::BAD_REQUEST, "Invalid start date/time."))?;
    let end_ts = form
        .scheduled_end
        .as_deref()
        .filter(|s| !s.is_empty())
        .and_then(parse_iso_timestamp);

    let meeting = create!(Meeting {
        organisation_id: ctx.organisation.id,
        title: form.title.clone(),
        scheduled_start: start_ts,
        scheduled_end: end_ts,
        location: form.location.clone(),
        status: MeetingStatus::Scheduled,
        notes: form.notes,
        created_by_user_id: Some(user.id),
    })
    .await?;

    let _ = create!(CalendarEvent {
        organisation_id: ctx.organisation.id,
        title: form.title,
        location: form.location,
        start_at: start_ts,
        end_at: end_ts,
        meeting_id: Some(meeting.id),
        created_by_user_id: Some(user.id),
    })
    .await;

    Ok(Redirect::to(format!("/meetings/{}", meeting.id)).with("status", "Committee meeting scheduled."))
}

pub async fn show_meeting(
    Authenticated(user): Authenticated<User>,
    Params(id): Params<Uuid>,
    request: Request,
) -> laravel::Result<Page> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    let Some(meeting) = Meeting::query()
        .filter(Meeting::id.eq(id) & Meeting::organisation_id.eq(ctx.organisation.id) & Meeting::deleted_at.is_null())
        .first()
        .await?
    else {
        return Err(abort_status(StatusCode::NOT_FOUND, "Meeting not found."));
    };

    let users_map = load_org_users_map(ctx.organisation.id).await?;
    let agenda = MeetingAgendaItem::query()
        .filter(
            MeetingAgendaItem::organisation_id.eq(ctx.organisation.id) & MeetingAgendaItem::meeting_id.eq(meeting.id),
        )
        .order_by(MeetingAgendaItem::position.asc())
        .get()
        .await?;

    let apps = Application::query()
        .filter(Application::organisation_id.eq(ctx.organisation.id) & Application::deleted_at.is_null())
        .get()
        .await?;

    let attendance = MeetingAttendance::query()
        .filter(
            MeetingAttendance::organisation_id.eq(ctx.organisation.id) & MeetingAttendance::meeting_id.eq(meeting.id),
        )
        .get()
        .await?;

    let conflicts = ConflictDeclaration::query()
        .filter(
            ConflictDeclaration::organisation_id.eq(ctx.organisation.id)
                & ConflictDeclaration::meeting_id.eq(Some(meeting.id)),
        )
        .get()
        .await?;

    Ok(inertia::render(
        "staff/MeetingShow",
        props! {
            meeting => json!({
                "id": meeting.id.to_string(),
                "title": meeting.title,
                "scheduledStart": meeting.scheduled_start.to_string(),
                "scheduledEnd": meeting.scheduled_end.map(|t| t.to_string()),
                "location": meeting.location,
                "status": format!("{:?}", meeting.status).to_lowercase(),
                "minutes": meeting.minutes,
                "quorumPresent": meeting.quorum_present,
                "quorumNote": meeting.quorum_note,
            }),
            agenda => agenda.into_iter().map(|item| {
                let app = apps.iter().find(|a| a.id == item.application_id);
                json!({
                    "id": item.id.to_string(),
                    "applicationId": item.application_id.to_string(),
                    "reference": app.map(|a| a.reference.clone()).unwrap_or_default(),
                    "applicantName": app.map(|a| unseal_field(&a.applicant_name)).unwrap_or_default(),
                    "notes": item.notes,
                })
            }).collect::<Vec<_>>(),
            availableApplications => apps.into_iter().map(|a| json!({
                "id": a.id.to_string(),
                "reference": a.reference,
                "applicantName": unseal_field(&a.applicant_name),
            })).collect::<Vec<_>>(),
            attendance => attendance.into_iter().map(|att| json!({
                "id": att.id.to_string(),
                "userId": att.user_id.to_string(),
                "userName": users_map.get(&att.user_id).cloned().unwrap_or_default(),
                "present": att.present,
                "note": att.note,
            })).collect::<Vec<_>>(),
            conflicts => conflicts.into_iter().map(|c| json!({
                "id": c.id.to_string(),
                "applicationId": c.application_id.to_string(),
                "userName": users_map.get(&c.declared_by_user_id).cloned().unwrap_or_default(),
                "status": format!("{:?}", c.status).to_lowercase(),
                "reason": c.reason,
            })).collect::<Vec<_>>(),
            staffMembers => users_map.into_iter().map(|(uid, name)| json!({
                "id": uid.to_string(),
                "name": name,
            })).collect::<Vec<_>>(),
        },
    ))
}

#[laravel::input]
#[validate(authenticated)]
pub struct AgendaAddInput {
    #[validate(required)]
    pub application_id: String,
    pub notes: Option<String>,
}

pub async fn add_agenda_item(
    Authenticated(user): Authenticated<User>,
    Params(id): Params<Uuid>,
    input: ValidRequest<AgendaAddInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("meeting:agenda-manage") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }
    let app_id = form
        .application_id
        .parse::<Uuid>()
        .map_err(|_| abort_status(StatusCode::BAD_REQUEST, "Invalid application ID."))?;
    let count = MeetingAgendaItem::query()
        .filter(MeetingAgendaItem::meeting_id.eq(id))
        .count()
        .await?;
    let _ = create!(MeetingAgendaItem {
        organisation_id: ctx.organisation.id,
        meeting_id: id,
        application_id: app_id,
        position: count as i32,
        notes: form.notes,
    })
    .await;
    Ok(Redirect::to(format!("/meetings/{id}")).with("status", "Application added to agenda."))
}

#[laravel::input]
#[validate(authenticated)]
pub struct QuorumInput {
    pub quorum_present: bool,
    pub quorum_note: Option<String>,
}

pub async fn record_quorum(
    Authenticated(user): Authenticated<User>,
    Params(id): Params<Uuid>,
    input: ValidRequest<QuorumInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    let Some(mut meeting) = Meeting::query()
        .filter(Meeting::id.eq(id) & Meeting::organisation_id.eq(ctx.organisation.id))
        .first()
        .await?
    else {
        return Err(abort_status(StatusCode::NOT_FOUND, "Meeting not found."));
    };

    update!(meeting {
        quorum_present: Some(form.quorum_present),
        quorum_note: form.quorum_note,
        quorum_attested_by_user_id: Some(user.id),
        quorum_attested_at: Some(laravel::now()),
    })
    .await?;
    Ok(Redirect::to(format!("/meetings/{id}")).with("status", "Quorum attestation recorded."))
}

#[laravel::input]
#[validate(authenticated)]
pub struct MinutesInput {
    #[validate(required)]
    pub minutes: String,
}

pub async fn record_minutes(
    Authenticated(user): Authenticated<User>,
    Params(id): Params<Uuid>,
    input: ValidRequest<MinutesInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    let Some(mut meeting) = Meeting::query()
        .filter(Meeting::id.eq(id) & Meeting::organisation_id.eq(ctx.organisation.id))
        .first()
        .await?
    else {
        return Err(abort_status(StatusCode::NOT_FOUND, "Meeting not found."));
    };
    update!(meeting {
        minutes: Some(form.minutes),
        minutes_recorded_by_user_id: Some(user.id),
        minutes_recorded_at: Some(laravel::now()),
    })
    .await?;
    Ok(Redirect::to(format!("/meetings/{id}")).with("status", "Meeting minutes saved."))
}

#[laravel::input]
#[validate(authenticated)]
pub struct ConflictInput {
    #[validate(required)]
    pub application_id: String,
    pub reason: Option<String>,
}

pub async fn declare_conflict(
    Authenticated(user): Authenticated<User>,
    Params(id): Params<Uuid>,
    input: ValidRequest<ConflictInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    let app_id = form
        .application_id
        .parse::<Uuid>()
        .map_err(|_| abort_status(StatusCode::BAD_REQUEST, "Invalid application ID."))?;
    create!(ConflictDeclaration {
        organisation_id: ctx.organisation.id,
        application_id: app_id,
        meeting_id: Some(id),
        declared_by_user_id: user.id,
        status: ConflictStatus::Declared,
        reason: form.reason,
    })
    .await?;
    Ok(Redirect::to(format!("/meetings/{id}")).with("status", "Conflict of interest declared."))
}

#[laravel::input]
#[validate(authenticated)]
pub struct CreateCalendarEventInput {
    #[validate(required, max_length(200))]
    pub title: String,
    #[validate(required)]
    pub start_at: String,
    pub end_at: Option<String>,
    pub location: Option<String>,
    pub resource: Option<String>,
    pub description: Option<String>,
}

pub async fn store_calendar_event(
    Authenticated(user): Authenticated<User>,
    input: ValidRequest<CreateCalendarEventInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("calendar:create") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }
    let start_at = parse_iso_timestamp(&form.start_at)
        .ok_or_else(|| abort_status(StatusCode::BAD_REQUEST, "Invalid start timestamp."))?;
    let end_at = form
        .end_at
        .as_deref()
        .filter(|s| !s.is_empty())
        .and_then(parse_iso_timestamp);

    create!(CalendarEvent {
        organisation_id: ctx.organisation.id,
        title: form.title,
        description: form.description,
        location: form.location,
        resource: form.resource,
        start_at,
        end_at,
        created_by_user_id: Some(user.id),
    })
    .await?;

    Ok(Redirect::to("/meetings").with("status", "Calendar event created."))
}

#[laravel::input]
#[validate(authenticated)]
pub struct ImportIcsInput {
    #[validate(required)]
    pub ics_content: String,
}

pub async fn import_ics(
    Authenticated(user): Authenticated<User>,
    input: ValidRequest<ImportIcsInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("calendar:create") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }

    let parsed = parse_ics(&form.ics_content);
    let count = parsed.len();
    for ev in parsed {
        create!(CalendarEvent {
            organisation_id: ctx.organisation.id,
            title: ev.title,
            description: ev.description,
            location: ev.location,
            start_at: ev.start_at,
            end_at: ev.end_at,
            created_by_user_id: Some(user.id),
        })
        .await?;
    }

    Ok(Redirect::to("/meetings").with(
        "status",
        format!("Imported {count} calendar event(s) from calendar file."),
    ))
}

pub async fn export_ics(Authenticated(user): Authenticated<User>, request: Request) -> laravel::Result<Response> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };

    let events = CalendarEvent::query()
        .filter(CalendarEvent::organisation_id.eq(ctx.organisation.id) & CalendarEvent::deleted_at.is_null())
        .order_by(CalendarEvent::start_at.asc())
        .get()
        .await?;

    let ics_events: Vec<IcsEvent> = events
        .into_iter()
        .map(|e| IcsEvent {
            uid: format!("{}@blakpath.local", e.id),
            summary: e.title,
            description: e.description,
            location: e.location,
            start: e.start_at,
            end: e.end_at,
        })
        .collect();

    let body = render_ics(&ctx.organisation.legal_name, &ics_events);
    let mut resp = body.into_response();
    resp.headers_mut()
        .insert("Content-Type", HeaderValue::from_static("text/calendar; charset=utf-8"));
    resp.headers_mut().insert(
        "Content-Disposition",
        HeaderValue::from_static("attachment; filename=\"blakpath-meetings.ics\""),
    );
    Ok(resp)
}

fn parse_iso_timestamp(raw: &str) -> Option<Timestamp> {
    let trimmed = raw.trim();
    if let Ok(ts) = trimmed.parse::<Timestamp>() {
        return Some(ts);
    }
    // Support HTML datetime-local inputs like "2026-12-15T10:30"
    if trimmed.len() == 16 && trimmed.contains('T') {
        return format!("{trimmed}:00Z").parse::<Timestamp>().ok();
    }
    if trimmed.len() == 19 && trimmed.contains('T') {
        return format!("{trimmed}Z").parse::<Timestamp>().ok();
    }
    None
}
