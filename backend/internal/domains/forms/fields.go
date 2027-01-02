package forms

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/mail"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jusso-dev/BlakPath/backend/internal/db"
)

// PRODUCT INVARIANT: a form collects information a human provides. It never
// scores, ranks, predicts, or determines a person's Aboriginality.

var (
	fieldKeyPattern   = regexp.MustCompile(`^[a-z][a-z0-9_]{0,40}$`)
	sha256HexPattern  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	appRefPattern     = regexp.MustCompile(`^APP-\d{4}-[A-F0-9]{6}$`)
	dateOnlyPattern   = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	allowedFieldTypes = map[string]bool{
		"text":        true,
		"longText":    true,
		"number":      true,
		"integer":     true,
		"date":        true,
		"boolean":     true,
		"email":       true,
		"phone":       true,
		"select":      true,
		"multiselect": true,
		"file":        true,
	}
)

// FormField represents one author-defined question on a custom form,
// matching src/lib/forms/fields.ts.
type FormField struct {
	ID        string   `json:"id"`
	Key       string   `json:"key"`
	Label     string   `json:"label"`
	Type      string   `json:"type"`
	Required  bool     `json:"required"`
	HelpText  *string  `json:"helpText,omitempty"`
	MaxLength *int     `json:"maxLength,omitempty"`
	Min       *float64 `json:"min,omitempty"`
	Max       *float64 `json:"max,omitempty"`
	Options   []string `json:"options,omitempty"`
}

// ValidateFormFields validates and normalises an array of form field definitions.
func ValidateFormFields(fields []FormField) ([]FormField, error) {
	if len(fields) > 100 {
		return nil, errors.New("at most 100 fields are allowed")
	}
	seenIDs := make(map[string]struct{}, len(fields))
	seenKeys := make(map[string]struct{}, len(fields))
	out := make([]FormField, 0, len(fields))

	for _, f := range fields {
		if !db.IsUUID(f.ID) {
			return nil, errors.New("field id must be a UUID")
		}
		if _, dup := seenIDs[f.ID]; dup {
			return nil, errors.New("field ids must be unique")
		}
		seenIDs[f.ID] = struct{}{}

		if !fieldKeyPattern.MatchString(f.Key) {
			return nil, errors.New("invalid field key")
		}
		if _, dup := seenKeys[f.Key]; dup {
			return nil, errors.New("field keys must be unique")
		}
		seenKeys[f.Key] = struct{}{}

		label := strings.TrimSpace(f.Label)
		if label == "" || utf8.RuneCountInString(label) > 200 {
			return nil, errors.New("invalid field label")
		}
		f.Label = label

		if !allowedFieldTypes[f.Type] {
			return nil, fmt.Errorf("unsupported field type: %s", f.Type)
		}
		if f.HelpText != nil && utf8.RuneCountInString(*f.HelpText) > 500 {
			return nil, errors.New("helpText too long")
		}

		clean := FormField{
			ID:       f.ID,
			Key:      f.Key,
			Label:    f.Label,
			Type:     f.Type,
			Required: f.Required,
			HelpText: f.HelpText,
		}

		switch f.Type {
		case "text":
			if f.MaxLength != nil {
				if *f.MaxLength <= 0 || *f.MaxLength > 1000 {
					return nil, errors.New("text maxLength out of range")
				}
				v := *f.MaxLength
				clean.MaxLength = &v
			}
		case "longText":
			if f.MaxLength != nil {
				if *f.MaxLength <= 0 || *f.MaxLength > 10000 {
					return nil, errors.New("longText maxLength out of range")
				}
				v := *f.MaxLength
				clean.MaxLength = &v
			}
		case "number":
			if f.Min != nil {
				if math.IsNaN(*f.Min) || math.IsInf(*f.Min, 0) {
					return nil, errors.New("invalid number min")
				}
				v := *f.Min
				clean.Min = &v
			}
			if f.Max != nil {
				if math.IsNaN(*f.Max) || math.IsInf(*f.Max, 0) {
					return nil, errors.New("invalid number max")
				}
				v := *f.Max
				clean.Max = &v
			}
		case "integer":
			if f.Min != nil {
				if math.IsNaN(*f.Min) || math.IsInf(*f.Min, 0) || math.Trunc(*f.Min) != *f.Min {
					return nil, errors.New("integer min must be an integer")
				}
				v := *f.Min
				clean.Min = &v
			}
			if f.Max != nil {
				if math.IsNaN(*f.Max) || math.IsInf(*f.Max, 0) || math.Trunc(*f.Max) != *f.Max {
					return nil, errors.New("integer max must be an integer")
				}
				v := *f.Max
				clean.Max = &v
			}
		case "select", "multiselect":
			if len(f.Options) < 1 || len(f.Options) > 50 {
				return nil, errors.New("select options must have 1-50 entries")
			}
			opts := make([]string, len(f.Options))
			for i, o := range f.Options {
				trimmed := strings.TrimSpace(o)
				if trimmed == "" || utf8.RuneCountInString(trimmed) > 120 {
					return nil, errors.New("invalid option value")
				}
				opts[i] = trimmed
			}
			clean.Options = opts
		}
		out = append(out, clean)
	}
	return out, nil
}

// ParseFieldsJSON safely parses a JSONB fields column into a validated slice.
// Returns an empty slice when malformed or empty (matching TS parseFieldsJson).
func ParseFieldsJSON(raw []byte) []FormField {
	if len(raw) == 0 {
		return []FormField{}
	}
	var parsed []FormField
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return []FormField{}
	}
	validated, err := ValidateFormFields(parsed)
	if err != nil {
		return []FormField{}
	}
	return validated
}

// FormRevision computes the content-only SHA-256 revision hash over
// [title, description, fields], matching src/lib/concurrency/revision.ts.
func FormRevision(title string, description *string, fields any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode([]any{title, description, fields})
	b := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// HashConsentWording computes the canonical SHA-256 hex digest for an
// organisation's collection-notice wording (matching TS hashConsentWording).
func HashConsentWording(title, version *string, body string) string {
	type canonicalNotice struct {
		Title   *string `json:"title"`
		Version *string `json:"version"`
		Body    string  `json:"body"`
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(canonicalNotice{
		Title:   title,
		Version: version,
		Body:    body,
	})
	b := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// IsSubmittableFormFileStatus reports whether an evidence upload status may be
// referenced as a submitted file-field answer.
func IsSubmittableFormFileStatus(status string) bool {
	return status == "quarantined" || status == "clean"
}

// DraftIsCurrent reports whether a saved draft expiry is still in the future.
func DraftIsCurrent(expiresAt *time.Time, now time.Time) bool {
	if expiresAt == nil || expiresAt.IsZero() {
		return false
	}
	return expiresAt.After(now)
}

func isValidEmail(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 320 || strings.ContainsAny(trimmed, " \t\r\n") {
		return false
	}
	addr, err := mail.ParseAddress(trimmed)
	if err != nil || addr.Address != trimmed {
		return false
	}
	parts := strings.Split(trimmed, "@")
	return len(parts) == 2 && len(parts[0]) > 0 && strings.Contains(parts[1], ".")
}

func parseDateValue(v any) (string, bool) {
	switch val := v.(type) {
	case string:
		s := strings.TrimSpace(val)
		if s == "" {
			return "", false
		}
		if dateOnlyPattern.MatchString(s) {
			t, err := time.Parse("2006-01-02", s)
			if err != nil {
				return "", false
			}
			return t.UTC().Format("2006-01-02T15:04:05.000Z"), true
		}
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05"} {
			if t, err := time.Parse(layout, s); err == nil {
				return t.UTC().Format("2006-01-02T15:04:05.000Z"), true
			}
		}
		return "", false
	case float64:
		if math.IsNaN(val) || math.IsInf(val, 0) {
			return "", false
		}
		t := time.UnixMilli(int64(val)).UTC()
		return t.Format("2006-01-02T15:04:05.000Z"), true
	default:
		return "", false
	}
}

func validateFieldValue(field FormField, raw any) (any, bool) {
	switch field.Type {
	case "text", "longText":
		s, ok := raw.(string)
		if !ok {
			return nil, false
		}
		trimmed := strings.TrimSpace(s)
		if trimmed == "" {
			return nil, false
		}
		if field.MaxLength != nil && utf8.RuneCountInString(trimmed) > *field.MaxLength {
			return nil, false
		}
		return trimmed, true
	case "number":
		f, ok := toFloat64(raw)
		if !ok || math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, false
		}
		if field.Min != nil && f < *field.Min {
			return nil, false
		}
		if field.Max != nil && f > *field.Max {
			return nil, false
		}
		return f, true
	case "integer":
		f, ok := toFloat64(raw)
		if !ok || math.IsNaN(f) || math.IsInf(f, 0) || math.Trunc(f) != f {
			return nil, false
		}
		if field.Min != nil && f < *field.Min {
			return nil, false
		}
		if field.Max != nil && f > *field.Max {
			return nil, false
		}
		return int64(f), true
	case "date":
		iso, ok := parseDateValue(raw)
		if !ok {
			return nil, false
		}
		return iso, true
	case "boolean":
		b, ok := raw.(bool)
		if !ok {
			return nil, false
		}
		return b, true
	case "email":
		s, ok := raw.(string)
		if !ok || !isValidEmail(s) {
			return nil, false
		}
		return strings.TrimSpace(s), true
	case "phone":
		s, ok := raw.(string)
		if !ok {
			return nil, false
		}
		trimmed := strings.TrimSpace(s)
		n := utf8.RuneCountInString(trimmed)
		if n < 3 || n > 40 {
			return nil, false
		}
		return trimmed, true
	case "select":
		s, ok := raw.(string)
		if !ok {
			return nil, false
		}
		for _, opt := range field.Options {
			if s == opt {
				return s, true
			}
		}
		return nil, false
	case "multiselect":
		arr, ok := raw.([]any)
		if !ok || len(arr) == 0 {
			return nil, false
		}
		allowed := make(map[string]struct{}, len(field.Options))
		for _, opt := range field.Options {
			allowed[opt] = struct{}{}
		}
		out := make([]string, 0, len(arr))
		for _, item := range arr {
			s, ok := item.(string)
			if !ok {
				return nil, false
			}
			if _, exists := allowed[s]; !exists {
				return nil, false
			}
			out = append(out, s)
		}
		return out, true
	case "file":
		s, ok := raw.(string)
		if !ok || !db.IsUUID(s) {
			return nil, false
		}
		return s, true
	default:
		return nil, false
	}
}

func toFloat64(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case int32:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	default:
		return 0, false
	}
}

func isBlankDraftValue(v any) bool {
	if v == nil {
		return true
	}
	if s, ok := v.(string); ok && s == "" {
		return true
	}
	if arr, ok := v.([]any); ok && len(arr) == 0 {
		return true
	}
	return false
}

// ValidateResponse validates a submitted answer map against a form's field definitions.
// Required fields must be present and valid; unknown keys are stripped.
func ValidateResponse(fields []FormField, raw any) (map[string]any, bool) {
	answers, ok := raw.(map[string]any)
	if !ok || answers == nil {
		return nil, false
	}
	out := make(map[string]any, len(fields))
	for _, field := range fields {
		val, present := answers[field.Key]
		if !present || val == nil {
			if field.Required {
				return nil, false
			}
			if present && val == nil {
				out[field.Key] = nil
			}
			continue
		}
		parsed, valid := validateFieldValue(field, val)
		if !valid {
			return nil, false
		}
		out[field.Key] = parsed
	}
	return out, true
}

// ValidateDraft validates a partial answer map for a draft. Required fields may
// be omitted; present non-blank values must match their field type; unknown keys are dropped.
func ValidateDraft(fields []FormField, raw any) (map[string]any, bool) {
	answers, ok := raw.(map[string]any)
	if !ok || answers == nil {
		return nil, false
	}
	byKey := make(map[string]FormField, len(fields))
	for _, f := range fields {
		byKey[f.Key] = f
	}
	out := make(map[string]any)
	for k, val := range answers {
		field, exists := byKey[k]
		if !exists {
			continue
		}
		if field.Type != "boolean" && isBlankDraftValue(val) {
			continue
		}
		parsed, valid := validateFieldValue(field, val)
		if !valid {
			return nil, false
		}
		out[k] = parsed
	}
	return out, true
}
