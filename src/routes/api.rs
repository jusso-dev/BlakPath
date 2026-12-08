use laravel::prelude::*;

use crate::http::handlers::{api, public};

pub fn routes(route: &mut Router) {
    route.get("/live", api::live);
    route.get("/ready", api::ready);
    route.get("/health", api::health);
    route.post("/public/verify/{code}", public::verify_holder_check);
    route.get("/v1/applications", api::v1_applications);
    route.post("/mcp", api::mcp);
}
