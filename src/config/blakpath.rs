#[derive(Clone, Debug)]
pub struct BlakPathConfig {
    pub ai_features_enabled: bool,
    pub allow_dev_seed: bool,
    pub clamav_host: Option<String>,
    pub clamav_port: u16,
    pub evidence_scan_mode: String,
    pub signing_secret: String,
    pub blind_index_key: String,
}

impl BlakPathConfig {
    pub fn from_env() -> Self {
        let ai_features_enabled = std::env::var("AI_FEATURES_ENABLED")
            .is_ok_and(|v| matches!(v.to_lowercase().as_str(), "1" | "true" | "yes"));
        let allow_dev_seed = std::env::var("BLAKPATH_ALLOW_DEV_SEED")
            .or_else(|_| std::env::var("ALLOW_DEV_SEED"))
            .is_ok_and(|v| matches!(v.to_lowercase().as_str(), "1" | "true" | "yes"));
        let clamav_host = std::env::var("BLAKPATH_CLAMAV_HOST")
            .ok()
            .map(|s| s.trim().to_owned())
            .filter(|s| !s.is_empty());
        let clamav_port = std::env::var("BLAKPATH_CLAMAV_PORT")
            .ok()
            .and_then(|s| s.parse::<u16>().ok())
            .unwrap_or(3310);
        let evidence_scan_mode = std::env::var("BLAKPATH_EVIDENCE_SCAN_MODE").unwrap_or_else(|_| "inline".to_owned());
        let signing_secret = std::env::var("BLAKPATH_SIGNING_SECRET")
            .ok()
            .filter(|s| !s.trim().is_empty())
            .unwrap_or_else(|| "blakpath-dev-signing-secret-do-not-use-in-prod".to_owned());
        let blind_index_key = std::env::var("BLAKPATH_BLIND_INDEX_KEY")
            .ok()
            .filter(|s| !s.trim().is_empty())
            .unwrap_or_else(|| "blakpath-dev-blind-index-key-do-not-use-in-prod".to_owned());

        Self {
            ai_features_enabled,
            allow_dev_seed,
            clamav_host,
            clamav_port,
            evidence_scan_mode,
            signing_secret,
            blind_index_key,
        }
    }
}
