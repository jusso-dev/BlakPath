// Package pdf renders BlakPath's PDF documents (Confirmation of Aboriginality
// certificates, printed correspondence letters, and APP 12 Subject Access
// Bundles) using embedded Noto Sans TrueType fonts so Aboriginal and Torres
// Strait Islander names and orthographies (such as ŋ, Ŋ, macrons, and curly
// apostrophes) render accurately.
//
// BlakPath NEVER determines Aboriginality; every document records human acts
// made by authorised people.
package pdf

import (
	_ "embed"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/signintech/gopdf"
	"golang.org/x/text/unicode/norm"
)

//go:embed fonts/NotoSans-Regular.ttf
var notoSansRegular []byte

//go:embed fonts/NotoSans-Bold.ttf
var notoSansBold []byte

const (
	// PageWidthA4 is the standard A4 width in PostScript points.
	PageWidthA4 = 595.28
	// PageHeightA4 is the standard A4 height in PostScript points.
	PageHeightA4 = 841.89

	// FontRegular is the registered gopdf family name for Noto Sans Regular.
	FontRegular = "NotoSans-Regular"
	// FontBold is the registered gopdf family name for Noto Sans Bold.
	FontBold = "NotoSans-Bold"
)

type rgbColor struct {
	r, g, b uint8
}

var (
	colorInk    = rgbColor{33, 31, 28}
	colorMuted  = rgbColor{102, 97, 92}
	colorAccent = rgbColor{140, 64, 36}
	colorRule   = rgbColor{214, 209, 201}

	hexColorRe    = regexp.MustCompile(`^#?([0-9a-fA-F]{6})$`)
	elevenDigitRe = regexp.MustCompile(`^\d{11}$`)
	whitespaceRe  = regexp.MustCompile(`\s+`)
)

func newA4Doc() (*gopdf.GoPdf, error) {
	doc := &gopdf.GoPdf{}
	doc.Start(gopdf.Config{
		PageSize: gopdf.Rect{W: PageWidthA4, H: PageHeightA4},
		Unit:     gopdf.UnitPT,
	})
	if err := doc.AddTTFFontData(FontRegular, notoSansRegular); err != nil {
		return nil, fmt.Errorf("embed %s: %w", FontRegular, err)
	}
	if err := doc.AddTTFFontData(FontBold, notoSansBold); err != nil {
		return nil, fmt.Errorf("embed %s: %w", FontBold, err)
	}
	if err := doc.SetFont(FontRegular, "", 11); err != nil {
		return nil, fmt.Errorf("set default font: %w", err)
	}
	return doc, nil
}

func setFontAndColor(doc *gopdf.GoPdf, family string, size float64, c rgbColor) error {
	if err := doc.SetFont(family, "", size); err != nil {
		return err
	}
	doc.SetTextColor(c.r, c.g, c.b)
	return nil
}

func parseHexColor(hex string) (rgbColor, bool) {
	m := hexColorRe.FindStringSubmatch(strings.TrimSpace(hex))
	if m == nil {
		return rgbColor{}, false
	}
	n, err := strconv.ParseUint(m[1], 16, 32)
	if err != nil {
		return rgbColor{}, false
	}
	return rgbColor{
		r: uint8((n >> 16) & 0xff),
		g: uint8((n >> 8) & 0xff),
		b: uint8(n & 0xff),
	}, true
}

// FormatABN groups an 11-digit ABN as "XX XXX XXX XXX" for display; non-11-digit
// values are returned trimmed as stored, and empty inputs return "".
func FormatABN(abn string) string {
	trimmed := strings.TrimSpace(abn)
	if trimmed == "" {
		return ""
	}
	digits := whitespaceRe.ReplaceAllString(trimmed, "")
	if elevenDigitRe.MatchString(digits) {
		return digits[0:2] + " " + digits[2:5] + " " + digits[5:8] + " " + digits[8:11]
	}
	return trimmed
}

// SanitizeForFont normalises line endings and NFC composition, expands tabs,
// drops ASCII control characters, and replaces only glyphs absent from the
// embedded Noto Sans font with '?'. Characters such as ŋ, Ŋ, macrons, and
// curly apostrophes are preserved verbatim.
func SanitizeForFont(doc *gopdf.GoPdf, fontFamily string, text string) string {
	_ = doc.SetFont(fontFamily, "", 11)
	normalized := strings.ReplaceAll(text, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	normalized = norm.NFC.String(normalized)

	var b strings.Builder
	b.Grow(len(normalized))
	for _, r := range normalized {
		switch {
		case r == '\n':
			b.WriteByte('\n')
		case r == '\t':
			b.WriteString("  ")
		case r < 0x20 || r == 0x7f:
			continue
		default:
			ok, err := doc.IsCurrFontContainGlyph(r)
			if err == nil && ok {
				b.WriteRune(r)
			} else {
				b.WriteByte('?')
			}
		}
	}
	return b.String()
}

// graphemeClusters splits s into base rune + following combining marks so
// broken tokens never detach diacritics from their base character.
func graphemeClusters(s string) []string {
	var clusters []string
	var cur strings.Builder
	for _, r := range s {
		if unicode.Is(unicode.Mn, r) && cur.Len() > 0 {
			cur.WriteRune(r)
			continue
		}
		if cur.Len() > 0 {
			clusters = append(clusters, cur.String())
			cur.Reset()
		}
		cur.WriteRune(r)
	}
	if cur.Len() > 0 {
		clusters = append(clusters, cur.String())
	}
	return clusters
}

func measureWidth(doc *gopdf.GoPdf, fontFamily string, size float64, text string) (float64, error) {
	if text == "" {
		return 0, nil
	}
	if err := doc.SetFont(fontFamily, "", size); err != nil {
		return 0, err
	}
	return doc.MeasureTextWidth(text)
}

func breakToken(doc *gopdf.GoPdf, fontFamily string, size, maxWidth float64, token string) ([]string, error) {
	if err := doc.SetFont(fontFamily, "", size); err != nil {
		return nil, err
	}
	var parts []string
	current := ""
	for _, cluster := range graphemeClusters(token) {
		next := current + cluster
		w, err := doc.MeasureTextWidth(next)
		if err != nil {
			return nil, err
		}
		if current != "" && w > maxWidth {
			parts = append(parts, current)
			current = cluster
		} else {
			current = next
		}
	}
	if current != "" {
		parts = append(parts, current)
	}
	return parts, nil
}

func wrapLine(doc *gopdf.GoPdf, fontFamily string, size, maxWidth float64, text string) ([]string, error) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return []string{""}, nil
	}
	if err := doc.SetFont(fontFamily, "", size); err != nil {
		return nil, err
	}
	words := strings.Fields(trimmed)
	var lines []string
	current := ""
	for _, word := range words {
		candidate := word
		if current != "" {
			candidate = current + " " + word
		}
		w, err := doc.MeasureTextWidth(candidate)
		if err != nil {
			return nil, err
		}
		if w <= maxWidth {
			current = candidate
			continue
		}
		if current != "" {
			lines = append(lines, current)
		}
		ww, err := doc.MeasureTextWidth(word)
		if err != nil {
			return nil, err
		}
		if ww <= maxWidth {
			current = word
			continue
		}
		pieces, err := breakToken(doc, fontFamily, size, maxWidth, word)
		if err != nil {
			return nil, err
		}
		if len(pieces) > 1 {
			lines = append(lines, pieces[:len(pieces)-1]...)
		}
		if len(pieces) > 0 {
			current = pieces[len(pieces)-1]
		} else {
			current = ""
		}
	}
	if current != "" {
		lines = append(lines, current)
	}
	return lines, nil
}

func layoutText(
	doc *gopdf.GoPdf,
	fontFamily string,
	maxWidth, preferred, minSize float64,
	text string,
	shrinkThenWrap bool,
) ([]string, float64, error) {
	normalized := strings.TrimSpace(whitespaceRe.ReplaceAllString(text, " "))
	if normalized == "" {
		return nil, preferred, nil
	}

	size := preferred
	fits := func(sz float64) (bool, error) {
		if shrinkThenWrap {
			w, err := measureWidth(doc, fontFamily, sz, normalized)
			return w <= maxWidth, err
		}
		for _, word := range strings.Fields(normalized) {
			w, err := measureWidth(doc, fontFamily, sz, word)
			if err != nil {
				return false, err
			}
			if w > maxWidth {
				return false, nil
			}
		}
		return true, nil
	}

	for size > minSize {
		ok, err := fits(size)
		if err != nil {
			return nil, 0, err
		}
		if ok {
			break
		}
		size -= 0.5
		if size < minSize {
			size = minSize
		}
	}

	lines, err := wrapLine(doc, fontFamily, size, maxWidth, normalized)
	if err != nil {
		return nil, 0, err
	}
	for _, line := range lines {
		w, err := measureWidth(doc, fontFamily, size, line)
		if err != nil {
			return nil, 0, err
		}
		if w > maxWidth+0.05 {
			return nil, 0, errors.New("certificate text does not fit within the page margins")
		}
	}
	return lines, size, nil
}
