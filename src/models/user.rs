use laravel::auth::{Authenticatable, RememberToken};
use laravel::hash::PasswordHash;
use laravel::mail::Address;
use laravel::model::{BelongsTo, Faker, HasMany, IntoCreate, create, factory, model};
use laravel::notification::ReceivesMail;
use laravel::str::Uuid;
use laravel::time::Timestamp;

#[model]
#[derive(Authenticatable)]
pub struct User {
    pub id: Uuid,
    pub name: String,
    pub email: String,
    pub email_verified_at: Option<Timestamp>,
    #[serde(skip)]
    pub password: PasswordHash,
    #[default]
    pub is_platform_operator: bool,
    #[default]
    pub two_factor_enabled: bool,
    #[serde(skip)]
    pub two_factor_secret: Option<String>,
    #[serde(skip)]
    pub two_factor_recovery_codes: Option<String>,
    pub two_factor_confirmed_at: Option<Timestamp>,
    #[default]
    pub two_factor_failed_count: i32,
    pub two_factor_locked_until: Option<Timestamp>,
    #[serde(skip)]
    pub remember_token: Option<RememberToken>,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,

    #[has_many(foreign_key = "user_id")]
    pub passkeys: HasMany<Passkey>,
}

impl From<&User> for Address {
    fn from(user: &User) -> Self {
        Address::new(&user.email).with_name(&user.name)
    }
}

impl ReceivesMail for User {
    fn mail_address(&self) -> Option<Address> {
        Some(Address::new(&self.email).with_name(&self.name))
    }
}

impl User {
    pub fn has_totp(&self) -> bool {
        self.two_factor_enabled && self.two_factor_secret.is_some() && self.two_factor_confirmed_at.is_some()
    }

    pub async fn has_second_factor(&self) -> laravel::Result<bool> {
        if self.has_totp() {
            return Ok(true);
        }
        let passkey_count = Passkey::query().filter(Passkey::user_id.eq(self.id)).count().await?;
        Ok(passkey_count > 0)
    }
}

#[factory(User)]
pub struct UserFactory;

impl UserFactory {
    fn definition(fake: &mut Faker) -> impl IntoCreate<User> {
        create!(User {
            name: fake.name(),
            email: fake.unique().email(),
            email_verified_at: laravel::now(),
            password: "blakpath-test-password-2026",
        })
    }

    pub fn unverified(self) -> Self {
        self.state(|u, _| u.email_verified_at(None::<Timestamp>))
    }

    pub fn operator(self) -> Self {
        self.state(|u, _| u.is_platform_operator(true))
    }
}

#[model]
pub struct Passkey {
    pub id: Uuid,
    pub user_id: Uuid,
    pub name: String,
    pub credential_id: String,
    #[serde(skip)]
    pub public_key: String,
    #[default]
    pub counter: i32,
    pub device_type: Option<String>,
    #[default]
    pub backed_up: bool,
    pub last_used_at: Option<Timestamp>,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,

    #[belongs_to]
    pub user: BelongsTo<User>,
}
