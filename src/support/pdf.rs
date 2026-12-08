use pdf_writer::{Content, Finish, Name, Pdf, Rect, Ref, Str};
use qrcode::{Color, QrCode};

pub const IMMUTABLE_CERTIFICATE_FOOTER: &str =
    "This certificate records a decision made by authorised humans. It is not a machine determination.";

pub struct CertificatePdfData<'a> {
    pub organisation_name: &'a str,
    pub abn: Option<&'a str>,
    pub reference: &'a str,
    pub applicant_name: &'a str,
    pub wording: &'a str,
    pub signatory_name: &'a str,
    pub signatory_role: &'a str,
    pub signed_on: &'a str,
    pub verification_code: &'a str,
    pub verify_url: &'a str,
}

fn sanitize_pdf_text(input: &str) -> String {
    input
        .chars()
        .map(|c| match c {
            '\u{2018}' | '\u{2019}' => '\'',
            '\u{201C}' | '\u{201D}' => '"',
            '\u{2013}' | '\u{2014}' => '-',
            c if c.is_ascii() && !c.is_ascii_control() => c,
            '\n' | '\r' | '\t' => ' ',
            _ => '?',
        })
        .collect()
}

fn wrap_lines(text: &str, max_chars: usize) -> Vec<String> {
    let mut lines = Vec::new();
    for para in text.split('\n') {
        let mut current = String::new();
        for word in para.split_whitespace() {
            if current.len() + word.len() + usize::from(!current.is_empty()) > max_chars && !current.is_empty() {
                lines.push(current);
                current = String::new();
            }
            if !current.is_empty() {
                current.push(' ');
            }
            current.push_str(word);
        }
        if !current.is_empty() {
            lines.push(current);
        }
    }
    lines
}

pub fn render_certificate_pdf(data: &CertificatePdfData<'_>) -> Vec<u8> {
    let mut pdf = Pdf::new();
    let catalog_id = Ref::new(1);
    let page_tree_id = Ref::new(2);
    let page_id = Ref::new(3);
    let font_regular_id = Ref::new(4);
    let font_bold_id = Ref::new(5);
    let content_id = Ref::new(6);

    pdf.catalog(catalog_id).pages(page_tree_id);
    pdf.pages(page_tree_id).kids([page_id]).count(1);

    let mut page = pdf.page(page_id);
    page.media_box(Rect::new(0.0, 0.0, 595.0, 842.0));
    page.parent(page_tree_id);
    page.contents(content_id);
    let mut resources = page.resources();
    let mut fonts = resources.fonts();
    fonts.pair(Name(b"F1"), font_regular_id);
    fonts.pair(Name(b"F2"), font_bold_id);
    fonts.finish();
    resources.finish();
    page.finish();

    pdf.type1_font(font_regular_id).base_font(Name(b"Helvetica"));
    pdf.type1_font(font_bold_id).base_font(Name(b"Helvetica-Bold"));

    let mut content = Content::new();

    // Warm border frame in ochre (#8f4718)
    content.save_state();
    content.set_stroke_rgb(0.56, 0.28, 0.09);
    content.set_line_width(2.0);
    content.rect(36.0, 36.0, 523.0, 770.0);
    content.stroke();
    content.restore_state();

    // Organisation header
    let org_title = sanitize_pdf_text(data.organisation_name);
    draw_text(&mut content, b"F2", 18.0, 64.0, 756.0, &org_title);
    if let Some(abn) = data.abn {
        let abn_line = format!("ABN: {}", sanitize_pdf_text(abn));
        draw_text(&mut content, b"F1", 10.0, 64.0, 738.0, &abn_line);
    }

    draw_text(&mut content, b"F2", 22.0, 64.0, 686.0, "Confirmation of Aboriginality");
    draw_text(
        &mut content,
        b"F1",
        11.0,
        64.0,
        662.0,
        &format!("Certificate reference: {}", sanitize_pdf_text(data.reference)),
    );

    draw_text(&mut content, b"F1", 11.0, 64.0, 624.0, "This confirms that:");
    draw_text(
        &mut content,
        b"F2",
        18.0,
        64.0,
        598.0,
        &sanitize_pdf_text(data.applicant_name),
    );

    let mut y = 556.0f32;
    for line in wrap_lines(&sanitize_pdf_text(data.wording), 78) {
        draw_text(&mut content, b"F1", 11.0, 64.0, y, &line);
        y -= 17.0;
        if y < 280.0 {
            break;
        }
    }

    draw_text(
        &mut content,
        b"F2",
        12.0,
        64.0,
        246.0,
        &sanitize_pdf_text(data.signatory_name),
    );
    draw_text(
        &mut content,
        b"F1",
        10.5,
        64.0,
        230.0,
        &sanitize_pdf_text(data.signatory_role),
    );
    draw_text(
        &mut content,
        b"F1",
        10.5,
        64.0,
        212.0,
        &format!("Signed on: {}", sanitize_pdf_text(data.signed_on)),
    );

    // Verification details + vector QR code
    draw_text(&mut content, b"F2", 10.0, 64.0, 154.0, "Independent verification");
    draw_text(
        &mut content,
        b"F1",
        9.5,
        64.0,
        138.0,
        &format!("Code: {}", sanitize_pdf_text(data.verification_code)),
    );
    draw_text(
        &mut content,
        b"F1",
        9.0,
        64.0,
        122.0,
        &sanitize_pdf_text(data.verify_url),
    );

    if let Ok(qr) = QrCode::new(data.verify_url.as_bytes()) {
        let width = qr.width();
        let qr_size = 96.0f32;
        let module = qr_size / (width as f32);
        let origin_x = 435.0f32;
        let origin_y = 104.0f32;
        content.save_state();
        content.set_fill_rgb(0.14, 0.13, 0.11);
        for row in 0..width {
            for col in 0..width {
                if qr[(col, row)] == Color::Dark {
                    let x = origin_x + (col as f32) * module;
                    let y_pos = origin_y + ((width - 1 - row) as f32) * module;
                    content.rect(x, y_pos, module, module);
                }
            }
        }
        content.fill_nonzero();
        content.restore_state();
    }

    // Immutable platform footer
    draw_text(&mut content, b"F1", 8.5, 64.0, 58.0, IMMUTABLE_CERTIFICATE_FOOTER);

    pdf.stream(content_id, &content.finish());
    pdf.finish()
}

pub fn render_letter_pdf(organisation_name: &str, subject: &str, body: &str, sent_on: &str) -> Vec<u8> {
    let mut pdf = Pdf::new();
    let catalog_id = Ref::new(1);
    let page_tree_id = Ref::new(2);
    let page_id = Ref::new(3);
    let font_regular_id = Ref::new(4);
    let font_bold_id = Ref::new(5);
    let content_id = Ref::new(6);

    pdf.catalog(catalog_id).pages(page_tree_id);
    pdf.pages(page_tree_id).kids([page_id]).count(1);

    let mut page = pdf.page(page_id);
    page.media_box(Rect::new(0.0, 0.0, 595.0, 842.0));
    page.parent(page_tree_id);
    page.contents(content_id);
    let mut resources = page.resources();
    let mut fonts = resources.fonts();
    fonts.pair(Name(b"F1"), font_regular_id);
    fonts.pair(Name(b"F2"), font_bold_id);
    fonts.finish();
    resources.finish();
    page.finish();

    pdf.type1_font(font_regular_id).base_font(Name(b"Helvetica"));
    pdf.type1_font(font_bold_id).base_font(Name(b"Helvetica-Bold"));

    let mut content = Content::new();
    draw_text(
        &mut content,
        b"F2",
        16.0,
        64.0,
        760.0,
        &sanitize_pdf_text(organisation_name),
    );
    draw_text(
        &mut content,
        b"F1",
        10.0,
        64.0,
        740.0,
        &format!("Date: {}", sanitize_pdf_text(sent_on)),
    );
    draw_text(&mut content, b"F2", 13.0, 64.0, 704.0, &sanitize_pdf_text(subject));

    let mut y = 674.0f32;
    for line in wrap_lines(&sanitize_pdf_text(body), 80) {
        draw_text(&mut content, b"F1", 11.0, 64.0, y, &line);
        y -= 16.0;
        if y < 80.0 {
            break;
        }
    }

    pdf.stream(content_id, &content.finish());
    pdf.finish()
}

fn draw_text(content: &mut Content, font: &[u8], size: f32, x: f32, y: f32, text: &str) {
    content.begin_text();
    content.set_font(Name(font), size);
    content.next_line(x, y);
    content.show(Str(text.as_bytes()));
    content.end_text();
}

/// Neutralises spreadsheet formula injection (=, +, -, @, tab, CR) before CSV writing.
pub fn escape_csv_cell(value: &str) -> String {
    let trimmed = value.trim_start();
    if trimmed.starts_with('=')
        || trimmed.starts_with('+')
        || trimmed.starts_with('-')
        || trimmed.starts_with('@')
        || value.starts_with('\t')
        || value.starts_with('\r')
    {
        format!("'{value}")
    } else {
        value.to_owned()
    }
}
