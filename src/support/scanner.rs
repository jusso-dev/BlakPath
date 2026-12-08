use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio::net::TcpStream;

use crate::config::blakpath::BlakPathConfig;

pub const EICAR_SIGNATURE: &[u8] = b"X5O!P%@AP[4\\PZX54(P^)7CC)7}$EICAR-STANDARD-ANTIVIRUS-TEST-FILE!$H+H*";
pub const SAFE_TEST_MALWARE_MARKER: &[u8] = b"BLAKPATH-QUARANTINE-TEST-INFECTED-PAYLOAD";

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum ScanVerdict {
    Clean { detected_content_type: String },
    Infected { signature: String },
    Rejected { reason: String },
    ScannerUnavailable { reason: String },
}

pub fn detect_content_type(bytes: &[u8], file_name: &str) -> String {
    if bytes.starts_with(b"%PDF-") {
        return "application/pdf".to_owned();
    }
    if bytes.starts_with(&[0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A]) {
        return "image/png".to_owned();
    }
    if bytes.starts_with(&[0xFF, 0xD8, 0xFF]) {
        return "image/jpeg".to_owned();
    }
    if bytes.len() >= 12 && &bytes[0..4] == b"RIFF" && &bytes[8..12] == b"WEBP" {
        return "image/webp".to_owned();
    }
    if bytes.starts_with(b"PK\x03\x04") && file_name.to_lowercase().ends_with(".docx") {
        return "application/vnd.openxmlformats-officedocument.wordprocessingml.document".to_owned();
    }
    if std::str::from_utf8(bytes).is_ok() {
        return "text/plain".to_owned();
    }
    "application/octet-stream".to_owned()
}

pub fn is_allowed_evidence_type(content_type: &str) -> bool {
    matches!(
        content_type,
        "application/pdf"
            | "image/png"
            | "image/jpeg"
            | "image/webp"
            | "text/plain"
            | "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
    )
}

pub async fn scan_evidence_bytes(bytes: &[u8], file_name: &str) -> ScanVerdict {
    if bytes.is_empty() || bytes.len() > 25 * 1024 * 1024 {
        return ScanVerdict::Rejected {
            reason: "invalid_file_size".to_owned(),
        };
    }

    let detected = detect_content_type(bytes, file_name);
    if !is_allowed_evidence_type(&detected) {
        return ScanVerdict::Rejected {
            reason: "unsupported_content_type".to_owned(),
        };
    }

    if bytes.windows(EICAR_SIGNATURE.len()).any(|w| w == EICAR_SIGNATURE) {
        return ScanVerdict::Infected {
            signature: "Eicar-Test-Signature".to_owned(),
        };
    }

    if bytes
        .windows(SAFE_TEST_MALWARE_MARKER.len())
        .any(|w| w == SAFE_TEST_MALWARE_MARKER)
    {
        return ScanVerdict::Infected {
            signature: "BlakPath-Test-Malware-Signature".to_owned(),
        };
    }

    let cfg = BlakPathConfig::from_env();
    if let Some(host) = cfg.clamav_host.as_deref() {
        match scan_with_clamd(host, cfg.clamav_port, bytes).await {
            Ok(None) => {
                return ScanVerdict::Clean {
                    detected_content_type: detected,
                };
            }
            Ok(Some(sig)) => return ScanVerdict::Infected { signature: sig },
            Err(err) => {
                return ScanVerdict::ScannerUnavailable {
                    reason: format!("clamd_error:{err}"),
                };
            }
        }
    }

    if cfg.evidence_scan_mode == "quarantine_only" {
        return ScanVerdict::ScannerUnavailable {
            reason: "scanner_not_configured".to_owned(),
        };
    }

    ScanVerdict::Clean {
        detected_content_type: detected,
    }
}

async fn scan_with_clamd(host: &str, port: u16, bytes: &[u8]) -> Result<Option<String>, String> {
    let mut stream = TcpStream::connect((host, port)).await.map_err(|e| e.to_string())?;
    stream.write_all(b"zINSTREAM\0").await.map_err(|e| e.to_string())?;
    for chunk in bytes.chunks(8192) {
        let len = (chunk.len() as u32).to_be_bytes();
        stream.write_all(&len).await.map_err(|e| e.to_string())?;
        stream.write_all(chunk).await.map_err(|e| e.to_string())?;
    }
    stream.write_all(&0u32.to_be_bytes()).await.map_err(|e| e.to_string())?;

    let mut resp = Vec::new();
    stream.read_to_end(&mut resp).await.map_err(|e| e.to_string())?;
    let text = String::from_utf8_lossy(&resp).trim_matches('\0').trim().to_owned();
    if text.ends_with("OK") {
        Ok(None)
    } else if let Some(sig) = text.strip_suffix("FOUND") {
        Ok(Some(sig.trim().trim_start_matches("stream:").trim().to_owned()))
    } else {
        Err(format!("unexpected clamd response: {text}"))
    }
}
