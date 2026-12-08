use laravel::model::model;
use laravel::str::Uuid;
use laravel::time::Timestamp;

#[model]
pub struct Team {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub slug: String,
    pub name: String,
    pub description: Option<String>,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
}

#[model]
pub struct TeamMembership {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub team_id: Uuid,
    pub user_id: Uuid,
    #[default]
    pub role: String,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
}

#[model]
pub struct Group {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub team_id: Option<Uuid>,
    pub slug: String,
    pub name: String,
    pub description: Option<String>,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
}

#[model]
pub struct GroupMembership {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub group_id: Uuid,
    pub user_id: Uuid,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
}

#[model]
pub struct Client {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub display_name: String,
    pub contact_email: Option<String>,
    pub contact_phone: Option<String>,
    pub linked_user_id: Option<Uuid>,
    pub assigned_team_id: Option<Uuid>,
    pub notes: Option<String>,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
    pub deleted_at: Option<Timestamp>,
}
