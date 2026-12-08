use base64::{Engine as _, engine::general_purpose::STANDARD as BASE64};
use data_encoding::BASE32_NOPAD;
use hmac::{Hmac, Mac};
use laravel::time::Timestamp;
use rand::Rng;
use sha1::Sha1;
use sha2::{Digest, Sha256};

use crate::config::blakpath::BlakPathConfig;

pub fn now_ts() -> Timestamp {
    Timestamp::from(laravel::now())
}

type HmacSha256 = Hmac<Sha256>;
type HmacSha1 = Hmac<Sha1>;

pub fn sha256_hex(data: &[u8]) -> String {
    let mut hasher = Sha256::new();
    hasher.update(data);
    hex::encode(hasher.finalize())
}

pub fn random_token_hex(byte_len: usize) -> String {
    let mut bytes = vec![0u8; byte_len];
    rand::rng().fill(&mut bytes[..]);
    hex::encode(bytes)
}

pub fn random_verification_code() -> String {
    const ALPHABET: &[u8] = b"ABCDEFGHJKLMNPQRSTUVWXYZ23456789";
    let mut rng = rand::rng();
    let mut out = String::with_capacity(24);
    for idx in 0..24 {
        if idx > 0 && idx % 6 == 0 {
            out.push('-');
        }
        let i = rng.random_range(0..ALPHABET.len());
        out.push(ALPHABET[i] as char);
    }
    out
}

pub fn constant_time_eq(a: &[u8], b: &[u8]) -> bool {
    if a.len() != b.len() {
        return false;
    }
    let mut diff = 0u8;
    for (x, y) in a.iter().zip(b.iter()) {
        diff |= x ^ y;
    }
    diff == 0
}

pub fn blind_index(org_id: &str, scope: &str, value: &str) -> String {
    let cfg = BlakPathConfig::from_env();
    let normalized = value.trim().to_lowercase();
    let mut mac = HmacSha256::new_from_slice(cfg.blind_index_key.as_bytes()).expect("HMAC accepts any key length");
    mac.update(org_id.as_bytes());
    mac.update(b"|");
    mac.update(scope.as_bytes());
    mac.update(b"|");
    mac.update(normalized.as_bytes());
    hex::encode(mac.finalize().into_bytes())
}

pub fn blind_index_tokens(org_id: &str, scope: &str, value: &str) -> String {
    let tokens: Vec<String> = value
        .split(|c: char| !c.is_alphanumeric())
        .map(|part| part.trim().to_lowercase())
        .filter(|part| part.len() >= 2)
        .map(|part| blind_index(org_id, scope, &part))
        .collect();
    tokens.join(" ")
}

pub fn seal_field(plaintext: &str) -> laravel::Result<String> {
    laravel::crypt::encrypt_string(plaintext)
}

pub fn unseal_field(ciphertext: &str) -> String {
    laravel::crypt::decrypt_string(ciphertext).unwrap_or_else(|_| ciphertext.to_owned())
}

pub fn sign_certificate_payload(canonical_json: &str) -> (String, String, String) {
    let cfg = BlakPathConfig::from_env();
    let payload_hash = sha256_hex(canonical_json.as_bytes());
    let mut mac = HmacSha256::new_from_slice(cfg.signing_secret.as_bytes()).expect("HMAC accepts any key length");
    mac.update(b"blakpath-coa-v2|");
    mac.update(canonical_json.as_bytes());
    let sig_b64 = BASE64.encode(mac.finalize().into_bytes());
    let key_id = format!("blakpath-seal-{}", &sha256_hex(cfg.signing_secret.as_bytes())[..12]);
    (payload_hash, sig_b64, key_id)
}

pub fn verify_certificate_payload(canonical_json: &str, expected_sig_b64: &str) -> bool {
    let (_, computed_sig, _) = sign_certificate_payload(canonical_json);
    constant_time_eq(computed_sig.as_bytes(), expected_sig_b64.as_bytes())
}

pub fn sign_webhook_payload(secret: &str, timestamp: i64, body: &str) -> String {
    let mut mac = HmacSha256::new_from_slice(secret.as_bytes()).expect("HMAC accepts any key length");
    mac.update(timestamp.to_string().as_bytes());
    mac.update(b".");
    mac.update(body.as_bytes());
    hex::encode(mac.finalize().into_bytes())
}

pub fn holder_binding_hash(salt: &str, value: &str) -> String {
    let normalized = value.split_whitespace().collect::<Vec<_>>().join(" ").to_lowercase();
    sha256_hex(format!("holder-v2|{salt}|{normalized}").as_bytes())
}

pub fn generate_totp_secret() -> String {
    let mut bytes = [0u8; 20];
    rand::rng().fill(&mut bytes);
    BASE32_NOPAD.encode(&bytes)
}

pub fn generate_recovery_codes() -> Vec<String> {
    (0..8)
        .map(|_| {
            let raw = random_token_hex(5).to_uppercase();
            format!("{}-{}", &raw[..5], &raw[5..10])
        })
        .collect()
}

pub fn totp_code_at(secret_b32: &str, unix_secs: u64) -> Option<String> {
    let key = BASE32_NOPAD.decode(secret_b32.trim().to_uppercase().as_bytes()).ok()?;
    let counter = (unix_secs / 30).to_be_bytes();
    let mut mac = HmacSha1::new_from_slice(&key).ok()?;
    mac.update(&counter);
    let digest = mac.finalize().into_bytes();
    let offset = (digest[19] & 0x0f) as usize;
    let bin_code = (((digest[offset] & 0x7f) as u32) << 24)
        | ((digest[offset + 1] as u32) << 16)
        | ((digest[offset + 2] as u32) << 8)
        | (digest[offset + 3] as u32);
    Some(format!("{:06}", bin_code % 1_000_000))
}

pub fn verify_totp_code(secret_b32: &str, code: &str) -> bool {
    let cleaned = code.trim().replace(' ', "");
    if cleaned.len() != 6 || !cleaned.chars().all(|c| c.is_ascii_digit()) {
        return false;
    }
    let now_secs = now_ts().as_second().max(0) as u64;
    for drift in [-30i64, 0, 30] {
        let ts = (now_secs as i64 + drift).max(0) as u64;
        if let Some(expected) = totp_code_at(secret_b32, ts)
            && constant_time_eq(expected.as_bytes(), cleaned.as_bytes())
        {
            return true;
        }
    }
    false
}
