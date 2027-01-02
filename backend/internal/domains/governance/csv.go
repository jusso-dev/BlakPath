package governance

import (
	"fmt"
	"strings"
	"time"
)

// CSVBOM is the UTF-8 Byte Order Mark prefixed to downloadable CSV files so
// Excel preserves Unicode characters (e.g. "Yolŋu").
const CSVBOM = "\uFEFF"

// EscapeCSVCell neutralises leading formula characters (=, +, -, @, tab, CR)
// and applies RFC 4180 quoting, matching src/domains/reporting/csv.ts.
func EscapeCSVCell(value any) string {
	if value == nil {
		return ""
	}
	var text string
	switch v := value.(type) {
	case string:
		text = v
	case *string:
		if v == nil {
			return ""
		}
		text = *v
	case time.Time:
		text = v.UTC().Format("2006-01-02T15:04:05.000Z")
	case *time.Time:
		if v == nil {
			return ""
		}
		text = v.UTC().Format("2006-01-02T15:04:05.000Z")
	case bool:
		if v {
			text = "true"
		} else {
			text = "false"
		}
	default:
		text = fmt.Sprint(v)
	}

	if len(text) > 0 {
		switch text[0] {
		case '=', '+', '-', '@', '\t', '\r':
			text = "'" + text
		}
	}
	if strings.ContainsAny(text, "\",\r\n") {
		return `"` + strings.ReplaceAll(text, `"`, `""`) + `"`
	}
	return text
}

// ToCSVLine serialises one row with CRLF line ending.
func ToCSVLine(row []any) string {
	parts := make([]string, len(row))
	for i, cell := range row {
		parts[i] = EscapeCSVCell(cell)
	}
	return strings.Join(parts, ",") + "\r\n"
}

// ToCSV serialises headers and rows into an RFC 4180 CSV document.
func ToCSV(headers []string, rows [][]any) string {
	var b strings.Builder
	hCells := make([]any, len(headers))
	for i, h := range headers {
		hCells[i] = h
	}
	b.WriteString(ToCSVLine(hCells))
	for _, r := range rows {
		b.WriteString(ToCSVLine(r))
	}
	return b.String()
}
