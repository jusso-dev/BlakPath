use laravel::time::Timestamp;

pub struct IcsEvent {
    pub uid: String,
    pub summary: String,
    pub description: Option<String>,
    pub location: Option<String>,
    pub start: Timestamp,
    pub end: Option<Timestamp>,
}

pub fn render_ics(calendar_name: &str, events: &[IcsEvent]) -> String {
    let mut out = String::from(
        "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//BlakPath//Community CoA Workspace//EN\r\nCALSCALE:GREGORIAN\r\n",
    );
    out.push_str(&format!("X-WR-CALNAME:{}\r\n", escape_ics(calendar_name)));
    for ev in events {
        out.push_str("BEGIN:VEVENT\r\n");
        out.push_str(&format!("UID:{}\r\n", escape_ics(&ev.uid)));
        out.push_str(&format!("DTSTART:{}\r\n", format_ics_ts(ev.start)));
        if let Some(end) = ev.end {
            out.push_str(&format!("DTEND:{}\r\n", format_ics_ts(end)));
        }
        out.push_str(&format!("SUMMARY:{}\r\n", escape_ics(&ev.summary)));
        if let Some(desc) = &ev.description
            && !desc.is_empty()
        {
            out.push_str(&format!("DESCRIPTION:{}\r\n", escape_ics(desc)));
        }
        if let Some(loc) = &ev.location
            && !loc.is_empty()
        {
            out.push_str(&format!("LOCATION:{}\r\n", escape_ics(loc)));
        }
        out.push_str("END:VEVENT\r\n");
    }
    out.push_str("END:VCALENDAR\r\n");
    out
}

pub struct ParsedIcsEvent {
    pub title: String,
    pub description: Option<String>,
    pub location: Option<String>,
    pub start_at: Timestamp,
    pub end_at: Option<Timestamp>,
}

pub fn parse_ics(input: &str) -> Vec<ParsedIcsEvent> {
    let mut events = Vec::new();
    let mut in_event = false;
    let mut title = String::new();
    let mut description: Option<String> = None;
    let mut location: Option<String> = None;
    let mut start_at: Option<Timestamp> = None;
    let mut end_at: Option<Timestamp> = None;

    for raw_line in input.lines() {
        let line = raw_line.trim();
        if line == "BEGIN:VEVENT" {
            in_event = true;
            title.clear();
            description = None;
            location = None;
            start_at = None;
            end_at = None;
            continue;
        }
        if line == "END:VEVENT" && in_event {
            if !title.is_empty()
                && let Some(start) = start_at
            {
                events.push(ParsedIcsEvent {
                    title: title.clone(),
                    description: description.clone(),
                    location: location.clone(),
                    start_at: start,
                    end_at,
                });
            }
            in_event = false;
            continue;
        }
        if !in_event {
            continue;
        }
        if let Some((prop, val)) = line.split_once(':') {
            let key = prop.split(';').next().unwrap_or(prop).to_uppercase();
            match key.as_str() {
                "SUMMARY" => title = unescape_ics(val),
                "DESCRIPTION" => description = Some(unescape_ics(val)),
                "LOCATION" => location = Some(unescape_ics(val)),
                "DTSTART" => start_at = parse_ics_ts(val),
                "DTEND" => end_at = parse_ics_ts(val),
                _ => {}
            }
        }
    }

    events
}

fn escape_ics(val: &str) -> String {
    val.replace('\\', "\\\\")
        .replace('\n', "\\n")
        .replace(',', "\\,")
        .replace(';', "\\;")
}

fn unescape_ics(val: &str) -> String {
    val.replace("\\n", "\n")
        .replace("\\,", ",")
        .replace("\\;", ";")
        .replace("\\\\", "\\")
}

fn format_ics_ts(ts: Timestamp) -> String {
    ts.strftime("%Y%m%dT%H%M%SZ").to_string()
}

fn parse_ics_ts(raw: &str) -> Option<Timestamp> {
    let clean = raw.trim().trim_end_matches('Z');
    if clean.len() >= 15 && clean.as_bytes()[8] == b'T' {
        let iso = format!(
            "{}-{}-{}T{}:{}:{}Z",
            &clean[0..4],
            &clean[4..6],
            &clean[6..8],
            &clean[9..11],
            &clean[11..13],
            &clean[13..15]
        );
        return iso.parse::<Timestamp>().ok();
    }
    if clean.len() == 8 {
        let iso = format!("{}-{}-{}T09:00:00Z", &clean[0..4], &clean[4..6], &clean[6..8]);
        return iso.parse::<Timestamp>().ok();
    }
    raw.parse::<Timestamp>().ok()
}
