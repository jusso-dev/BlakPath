use laravel::foundation::ApplicationBuilder;
use laravel::{Application, inertia, model};

use crate::http::middleware::{HandleInertiaRequests, security_headers};
use crate::models::User;
use crate::routes;

laravel::db::migrations!(fn migrations = "database/migrations");

pub fn configure() -> ApplicationBuilder {
    Application::configure()
        .with_migrations(migrations())
        .with_schema(laravel::db::schema!("database/schema"))
        .with_auth(|auth, _| {
            auth.session::<model::Users<User>>();
        })
        .with_routing(|routing, _| {
            routing.web(routes::web::routes).api(routes::api::routes).health("/up");
        })
        .with_middleware(|middleware, _| {
            if let Ok(raw) = std::env::var("TRUSTED_PROXIES") {
                let proxies: Vec<String> = raw
                    .split(',')
                    .map(|value| value.trim().to_owned())
                    .filter(|value| !value.is_empty())
                    .collect();
                if !proxies.is_empty() {
                    middleware.trust_proxies(proxies);
                }
            }

            if let Ok(raw) = std::env::var("TRUSTED_HOSTS") {
                let hosts: Vec<String> = raw
                    .split(',')
                    .map(|value| value.trim().to_owned())
                    .filter(|value| !value.is_empty())
                    .collect();
                if !hosts.is_empty() {
                    middleware.trust_hosts(hosts);
                }
            }

            middleware.web(|web| {
                web.append(security_headers)
                    .append(inertia::middleware(HandleInertiaRequests));
            });
        })
}

pub fn create() -> Application {
    configure().create()
}
