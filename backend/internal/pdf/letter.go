package pdf

import (
	"fmt"
	"math"
	"strings"
)

const (
	// LetterMarginPt is the page inset on printed correspondence letters.
	LetterMarginPt = 56.0

	letterLineHeightPt    = 15.0
	letterFooterReservePt = 24.0
)

// LetterRenderInput holds the fields for a printed correspondence letter PDF.
type LetterRenderInput struct {
	OrganisationName     string
	Subject              string
	Body                 string
	ApplicationReference string
}

// RenderLetterPDF renders a single- or multi-page A4 correspondence letter PDF.
// Multi-page letters automatically include a right-aligned "Page X of Y" footer.
func RenderLetterPDF(input LetterRenderInput) ([]byte, error) {
	doc, err := newA4Doc()
	if err != nil {
		return nil, err
	}

	orgName := SanitizeForFont(doc, FontBold, input.OrganisationName)
	subject := SanitizeForFont(doc, FontBold, input.Subject)
	body := SanitizeForFont(doc, FontRegular, input.Body)
	reference := SanitizeForFont(doc, FontRegular, input.ApplicationReference)

	doc.AddPage()
	maxWidth := PageWidthA4 - LetterMarginPt*2
	bottomLimit := PageHeightA4 - LetterMarginPt - letterFooterReservePt
	y := LetterMarginPt

	ensure := func(needed float64) {
		if y+needed <= bottomLimit {
			return
		}
		doc.AddPage()
		y = LetterMarginPt
	}

	draw := func(text string, size float64, family string, c rgbColor) error {
		step := math.Max(letterLineHeightPt, size+4)
		lines, err := wrapLine(doc, family, size, maxWidth, text)
		if err != nil {
			return err
		}
		if err := setFontAndColor(doc, family, size, c); err != nil {
			return err
		}
		for _, line := range lines {
			ensure(step)
			if line != "" {
				if err := setFontAndColor(doc, family, size, c); err != nil {
					return err
				}
				doc.SetXY(LetterMarginPt, y+size)
				if err := doc.Text(line); err != nil {
					return err
				}
			}
			y += step
		}
		return nil
	}

	if err := draw(orgName, 14, FontBold, colorInk); err != nil {
		return nil, err
	}
	y += 6
	if err := draw(subject, 16, FontBold, colorInk); err != nil {
		return nil, err
	}
	y += 4
	if err := draw("Application "+reference, 10, FontRegular, colorMuted); err != nil {
		return nil, err
	}
	y += 12
	for _, paragraph := range strings.Split(body, "\n") {
		if err := draw(paragraph, 11, FontRegular, colorInk); err != nil {
			return nil, err
		}
	}

	numPages := doc.GetNumberOfPages()
	if numPages > 1 {
		for pageNo := 1; pageNo <= numPages; pageNo++ {
			if err := doc.SetPage(pageNo); err != nil {
				return nil, err
			}
			label := fmt.Sprintf("Page %d of %d", pageNo, numPages)
			labelW, err := measureWidth(doc, FontRegular, 9, label)
			if err != nil {
				return nil, err
			}
			if err := setFontAndColor(doc, FontRegular, 9, colorMuted); err != nil {
				return nil, err
			}
			doc.SetXY(PageWidthA4-LetterMarginPt-labelW, PageHeightA4-LetterMarginPt+12)
			if err := doc.Text(label); err != nil {
				return nil, err
			}
		}
	}

	return doc.GetBytesPdfReturnErr()
}
