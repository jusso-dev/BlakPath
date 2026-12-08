use laravel::config::database::{ConnectionConfig, Database};
use laravel::config::{self, Env};

#[config::section]
fn database(env: &Env) -> Database {
    let mut database = Database::from_env(env);

    database
        .add_connection(
            "postgres",
            ConnectionConfig::new("postgres://blakpath:blakpath@127.0.0.1:5432/blakpath"),
        )
        .apply_env(env);

    database
        .add_connection(
            "sqlite",
            ConnectionConfig::new("sqlite://database/blakpath.sqlite?mode=rwc"),
        )
        .apply_env(env);

    database
}
