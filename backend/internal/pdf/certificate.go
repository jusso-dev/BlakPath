package pdf

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/jpeg"
	_ "image/png"
	"math"
	"strings"

	"github.com/signintech/gopdf"
	qrcode "github.com/skip2/go-qrcode"
)

const (
	// CertificateMarginPt is the inset on every edge of a certificate page.
	CertificateMarginPt = 70.0

	certValueX        = 240.0
	certQRSize        = 120.0
	certLineGap       = 4.0
	certSectionGap    = 18.0
	certLogoMaxWidth  = 180.0
	certLogoMaxHeight = 64.0

	// DefaultCertificateIntro is used when an organisation has not authored
	// custom certificate body wording.
	DefaultCertificateIntro = "This certifies that the organisation named above has recorded a confirmation decision, made by its authorised people, in respect of:"

	// CertificateTitle is platform text an organisation cannot remove.
	CertificateTitle = "Confirmation of Aboriginality"

	// CertificateFooter is platform text an organisation cannot remove.
	CertificateFooter = "This certificate records a decision made by authorised humans. It is not a machine determination."
)

// ErrCertificateLayoutOverflow indicates the certificate content could not fit
// on a single A4 page even after stepping down wording font size.
var ErrCertificateLayoutOverflow = errors.New("Certificate layout does not fit on one page.")

// CertificateRenderInput carries all fields rendered onto a 1-page A4
// Confirmation of Aboriginality certificate PDF.
type CertificateRenderInput struct {
	OrganisationName string
	ApplicantName    string
	Reference        string
	VerificationCode string
	IssuedOn         string
	VerifyURL        string
	// BrandColor is an optional hex colour (e.g. "#7a4a2b") for the org heading.
	BrandColor string
	// ABN is omitted when empty.
	ABN string
	// Wording defaults to DefaultCertificateIntro when empty/whitespace.
	Wording string
	// SignatoryName and SignatoryRole are rendered beside the QR code when SignatoryName is non-empty.
	SignatoryName string
	SignatoryRole string
	// MeetingOn and ResolutionOn are optional ISO/formatted dates.
	MeetingOn    string
	ResolutionOn string
	// LogoPNG takes precedence over LogoJPEG when both are provided.
	LogoPNG  []byte
	LogoJPEG []byte
}

// RenderCertificatePDF renders a 1-page A4 Confirmation of Aboriginality PDF.
// Long organisation wording automatically steps down in size from 12pt to 8pt
// before returning ErrCertificateLayoutOverflow.
func RenderCertificatePDF(input CertificateRenderInput) ([]byte, error) {
	for wordingSize := 12.0; ; wordingSize -= 1.0 {
		out, err := renderCertificateAt(input, wordingSize)
		if err == nil {
			return out, nil
		}
		if !errors.Is(err, ErrCertificateLayoutOverflow) || wordingSize <= 8.0 {
			return nil, err
		}
	}
}

func generateQRCodePNG(verifyURL string) ([]byte, error) {
	qr, err := qrcode.New(verifyURL, qrcode.Medium)
	if err != nil {
		return nil, fmt.Errorf("generate qr code: %w", err)
	}
	qr.ForegroundColor = color.RGBA{R: 0x21, G: 0x1F, B: 0x1C, A: 0xFF}
	qr.BackgroundColor = color.White
	return qr.PNG(360)
}

func renderCertificateAt(input CertificateRenderInput, wordingSize float64) ([]byte, error) {
	doc, err := newA4Doc()
	if err != nil {
		return nil, err
	}
	doc.AddPage()

	contentWidth := PageWidthA4 - CertificateMarginPt*2
	brand := colorInk
	if parsed, ok := parseHexColor(input.BrandColor); ok {
		brand = parsed
	}

	footerLines, footerSize, err := layoutText(doc, FontRegular, contentWidth, 9, 8, CertificateFooter, false)
	if err != nil {
		return nil, err
	}
	footerStep := footerSize + certLineGap
	// In bottom-up coordinates (matching render.ts):
	// footerTopBottomUp = margin + max(0, len-1)*footerStep
	// contentFloorBottomUp = footerTopBottomUp + footerSize + 16
	// Convert to top-down coordinates (y increases downward):
	footerBottomY := PageHeightA4 - CertificateMarginPt
	footerTopY := footerBottomY - float64(max(0, len(footerLines)-1))*footerStep
	contentMaxY := footerTopY - footerSize - 16

	guard := func(y float64) error {
		if y > contentMaxY {
			return ErrCertificateLayoutOverflow
		}
		return nil
	}

	drawLines := func(lines []string, family string, size float64, startY float64, c rgbColor, xFor func(string) (float64, error)) (float64, error) {
		if err := setFontAndColor(doc, family, size, c); err != nil {
			return startY, err
		}
		step := size + certLineGap
		cursor := startY
		for _, line := range lines {
			x, err := xFor(line)
			if err != nil {
				return cursor, err
			}
			doc.SetXY(x, cursor)
			if err := doc.Text(line); err != nil {
				return cursor, err
			}
			cursor += step
		}
		return cursor, nil
	}

	drawCentered := func(raw, family string, preferred, minSize, y float64, c rgbColor) (float64, error) {
		clean := SanitizeForFont(doc, family, raw)
		lines, sz, err := layoutText(doc, family, contentWidth, preferred, minSize, clean, true)
		if err != nil {
			return y, err
		}
		return drawLines(lines, family, sz, y, c, func(line string) (float64, error) {
			w, err := measureWidth(doc, family, sz, line)
			if err != nil {
				return 0, err
			}
			return (PageWidthA4 - w) / 2, nil
		})
	}

	drawLeftAt := func(x, maxW float64, raw, family string, preferred, minSize, y float64, c rgbColor, shrinkFirst bool) (float64, error) {
		clean := SanitizeForFont(doc, family, raw)
		lines, sz, err := layoutText(doc, family, maxW, preferred, minSize, clean, shrinkFirst)
		if err != nil {
			return y, err
		}
		return drawLines(lines, family, sz, y, c, func(string) (float64, error) {
			return x, nil
		})
	}

	drawLeft := func(raw, family string, preferred, minSize, y float64, c rgbColor, shrinkFirst bool) (float64, error) {
		return drawLeftAt(CertificateMarginPt, contentWidth, raw, family, preferred, minSize, y, c, shrinkFirst)
	}

	// Start cursor at top margin + 18pt (baseline of first element).
	y := CertificateMarginPt + 18

	logoBytes := input.LogoPNG
	if len(logoBytes) == 0 {
		logoBytes = input.LogoJPEG
	}
	if len(logoBytes) > 0 {
		cfg, _, err := image.DecodeConfig(bytes.NewReader(logoBytes))
		if err != nil {
			return nil, fmt.Errorf("decode certificate logo: %w", err)
		}
		if cfg.Width <= 0 || cfg.Height <= 0 {
			return nil, errors.New("certificate logo has invalid dimensions")
		}
		scale := math.Min(
			math.Min(certLogoMaxWidth/float64(cfg.Width), certLogoMaxHeight/float64(cfg.Height)),
			1.0,
		)
		w := float64(cfg.Width) * scale
		h := float64(cfg.Height) * scale
		holder, err := gopdf.ImageHolderByBytes(logoBytes)
		if err != nil {
			return nil, fmt.Errorf("load logo image: %w", err)
		}
		imgTop := y - 18
		if err := doc.ImageByHolder(holder, (PageWidthA4-w)/2, imgTop, &gopdf.Rect{W: w, H: h}); err != nil {
			return nil, fmt.Errorf("draw certificate logo: %w", err)
		}
		y += h + 6
	}

	if y, err = drawCentered(input.OrganisationName, FontBold, 18, 12, y, brand); err != nil {
		return nil, err
	}
	if err := guard(y); err != nil {
		return nil, err
	}

	if abn := FormatABN(input.ABN); abn != "" {
		if y, err = drawCentered("ABN "+abn, FontRegular, 10, 8, y, colorMuted); err != nil {
			return nil, err
		}
		if err := guard(y); err != nil {
			return nil, err
		}
	}

	y += certSectionGap
	if y, err = drawCentered(CertificateTitle, FontBold, 24, 16, y, colorInk); err != nil {
		return nil, err
	}
	if err := guard(y); err != nil {
		return nil, err
	}

	y += certSectionGap
	wording := strings.TrimSpace(input.Wording)
	if wording == "" {
		wording = DefaultCertificateIntro
	}
	minWording := math.Min(9, wordingSize)
	for _, paragraph := range strings.Split(strings.ReplaceAll(wording, "\r\n", "\n"), "\n") {
		if strings.TrimSpace(paragraph) == "" {
			y += certLineGap * 2
			continue
		}
		if y, err = drawLeft(paragraph, FontRegular, wordingSize, minWording, y, colorMuted, false); err != nil {
			return nil, err
		}
		if err := guard(y); err != nil {
			return nil, err
		}
	}

	y += certSectionGap
	if y, err = drawCentered(input.ApplicantName, FontBold, 20, 11, y, colorInk); err != nil {
		return nil, err
	}
	if err := guard(y); err != nil {
		return nil, err
	}

	y += certSectionGap
	type metaField struct {
		label string
		value string
	}
	fields := []metaField{
		{"Certificate reference", input.Reference},
		{"Issued on", input.IssuedOn},
	}
	if strings.TrimSpace(input.MeetingOn) != "" {
		fields = append(fields, metaField{"Meeting date", input.MeetingOn})
	}
	if strings.TrimSpace(input.ResolutionOn) != "" {
		fields = append(fields, metaField{"Resolution date", input.ResolutionOn})
	}
	fields = append(fields, metaField{"Verification code", input.VerificationCode})

	labelMax := certValueX - CertificateMarginPt - 12
	valueMax := PageWidthA4 - CertificateMarginPt - certValueX
	for _, f := range fields {
		labelEnd, err := drawLeftAt(CertificateMarginPt, labelMax, f.label, FontRegular, 11, 8, y, colorMuted, true)
		if err != nil {
			return nil, err
		}
		valueEnd, err := drawLeftAt(certValueX, valueMax, f.value, FontBold, 11, 8, y, colorInk, true)
		if err != nil {
			return nil, err
		}
		y = math.Max(labelEnd, valueEnd) + 6
		if err := guard(y); err != nil {
			return nil, err
		}
	}

	y += 4
	if y, err = drawLeft("Verify at", FontRegular, 11, 9, y, colorMuted, false); err != nil {
		return nil, err
	}
	if y, err = drawLeft(input.VerifyURL, FontBold, 11, 8, y, colorInk, true); err != nil {
		return nil, err
	}
	if err := guard(y); err != nil {
		return nil, err
	}

	qrTop := y + 8
	qrBottom := qrTop + certQRSize
	if err := guard(qrBottom); err != nil {
		return nil, err
	}

	qrBytes, err := generateQRCodePNG(input.VerifyURL)
	if err != nil {
		return nil, err
	}
	qrHolder, err := gopdf.ImageHolderByBytes(qrBytes)
	if err != nil {
		return nil, fmt.Errorf("load qr png: %w", err)
	}
	if err := doc.ImageByHolder(qrHolder, CertificateMarginPt, qrTop, &gopdf.Rect{W: certQRSize, H: certQRSize}); err != nil {
		return nil, fmt.Errorf("draw qr code: %w", err)
	}

	// Organisation-authored signatory sits beside the QR code.
	if strings.TrimSpace(input.SignatoryName) != "" {
		sx := CertificateMarginPt + certQRSize + 24
		sMaxW := PageWidthA4 - CertificateMarginPt - sx
		sy := qrTop + 12
		if sy, err = drawLeftAt(sx, sMaxW, "Authorised signatory", FontRegular, 10, 8, sy, colorMuted, false); err != nil {
			return nil, err
		}
		if sy, err = drawLeftAt(sx, sMaxW, input.SignatoryName, FontBold, 12, 8, sy, colorInk, false); err != nil {
			return nil, err
		}
		if strings.TrimSpace(input.SignatoryRole) != "" {
			if sy, err = drawLeftAt(sx, sMaxW, input.SignatoryRole, FontRegular, 11, 8, sy, colorInk, false); err != nil {
				return nil, err
			}
		}
		if err := guard(sy); err != nil {
			return nil, err
		}
	}

	// Platform footer (fixed at bottom of page).
	if err := setFontAndColor(doc, FontRegular, footerSize, colorMuted); err != nil {
		return nil, err
	}
	fy := footerTopY
	for _, line := range footerLines {
		doc.SetXY(CertificateMarginPt, fy)
		if err := doc.Text(line); err != nil {
			return nil, err
		}
		fy += footerStep
	}

	return doc.GetBytesPdfReturnErr()
}
