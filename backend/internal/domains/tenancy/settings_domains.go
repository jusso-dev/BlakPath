package tenancy

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	"github.com/jusso-dev/BlakPath/backend/internal/crypto"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
)

const (
	verificationHostLabel = "_blakpath-verify"
	verificationPrefix    = "blakpath-verify="
	aiFeaturesFlagKey     = "aiFeatures"
)

var (
	domainPattern         = regexp.MustCompile(`^(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)
	terminologyKeyPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
	hexColorPattern       = regexp.MustCompile(`^#[0-9A-Fa-f]{6}$`)
	phonePattern          = regexp.MustCompile(`^[0-9+().\-\s]{3,40}$`)
)

// OrganisationSettingsView mirrors OrganisationSettingsView in src/domains/organisation-settings/schemas.ts.
type OrganisationSettingsView struct {
	Terminology          any `json:"terminology"`
	Branding             any `json:"branding"`
	PublicGuidance       any `json:"publicGuidance"`
	EligibilityGuidance  any `json:"eligibilityGuidance"`
	EvidenceRequirements any `json:"evidenceRequirements"`
	ConsentWording       any `json:"consentWording"`
	RetentionDefaults    any `json:"retentionDefaults"`
	EscalationContacts   any `json:"escalationContacts"`
}

var settingsFieldToColumn = map[string]string{
	"terminology":          "terminology",
	"branding":             "branding",
	"publicGuidance":       "public_guidance",
	"eligibilityGuidance":  "eligibility_guidance",
	"evidenceRequirements": "evidence_requirements",
	"consentWording":       "consent_wording",
	"retentionDefaults":    "retention_defaults",
	"escalationContacts":   "escalation_contacts",
}

func normalizeStoredTerminology(raw any) any {
	m, ok := raw.(map[string]any)
	if !ok {
		return raw
	}
	legacy, hasLegacy := m["deceasedNameWarning"]
	if !hasLegacy {
		return raw
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		if k == "deceasedNameWarning" {
			if _, exists := m["deceased_name_warning"]; !exists {
				if s, ok := legacy.(string); ok && strings.TrimSpace(s) != "" {
					out["deceased_name_warning"] = s
				}
			}
			continue
		}
		out[k] = v
	}
	return out
}

func validateSettingsField(field string, raw json.RawMessage) (any, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil, nil
	}
	switch field {
	case "terminology":
		var m map[string]string
		if err := json.Unmarshal(raw, &m); err != nil || m == nil || len(m) > 40 {
			return nil, db.ErrValidation()
		}
		out := make(map[string]string, len(m))
		for k, v := range m {
			kt := strings.TrimSpace(k)
			vt := strings.TrimSpace(v)
			if !terminologyKeyPattern.MatchString(kt) || vt == "" {
				return nil, db.ErrValidation()
			}
			limit := 200
			if kt == "deceased_name_warning" {
				limit = 500
			}
			if len(vt) > limit {
				return nil, db.ErrValidation()
			}
			out[kt] = vt
		}
		return out, nil

	case "branding":
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil || m == nil {
			return nil, db.ErrValidation()
		}
		out := make(map[string]any)
		for k, v := range m {
			switch k {
			case "primaryColor":
				s, ok := v.(string)
				if !ok || !hexColorPattern.MatchString(strings.TrimSpace(s)) {
					return nil, db.ErrValidation()
				}
				out["primaryColor"] = strings.TrimSpace(s)
			case "logoRef":
				s, ok := v.(string)
				s = strings.TrimSpace(s)
				if !ok || len(s) < 1 || len(s) > 300 {
					return nil, db.ErrValidation()
				}
				out["logoRef"] = s
			default:
				return nil, db.ErrValidation()
			}
		}
		return out, nil

	case "publicGuidance", "eligibilityGuidance":
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil || m == nil {
			return nil, db.ErrValidation()
		}
		out := make(map[string]any)
		for k, v := range m {
			switch k {
			case "title":
				s, ok := v.(string)
				s = strings.TrimSpace(s)
				if !ok || len(s) < 1 || len(s) > 200 {
					return nil, db.ErrValidation()
				}
				out["title"] = s
			case "body":
				s, ok := v.(string)
				s = strings.TrimSpace(s)
				if !ok || len(s) < 1 || len(s) > 8000 {
					return nil, db.ErrValidation()
				}
				out["body"] = s
			default:
				return nil, db.ErrValidation()
			}
		}
		if _, ok := out["body"]; !ok {
			return nil, db.ErrValidation()
		}
		return out, nil

	case "evidenceRequirements":
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil || m == nil {
			return nil, db.ErrValidation()
		}
		out := make(map[string]any)
		for k, v := range m {
			switch k {
			case "intro":
				s, ok := v.(string)
				s = strings.TrimSpace(s)
				if !ok || len(s) < 1 || len(s) > 2000 {
					return nil, db.ErrValidation()
				}
				out["intro"] = s
			case "items":
				arr, ok := v.([]any)
				if !ok || len(arr) > 30 {
					return nil, db.ErrValidation()
				}
				items := make([]map[string]any, 0, len(arr))
				for _, elem := range arr {
					obj, ok := elem.(map[string]any)
					if !ok {
						return nil, db.ErrValidation()
					}
					item := make(map[string]any)
					for ik, iv := range obj {
						switch ik {
						case "label":
							s, ok := iv.(string)
							s = strings.TrimSpace(s)
							if !ok || len(s) < 1 || len(s) > 200 {
								return nil, db.ErrValidation()
							}
							item["label"] = s
						case "detail":
							s, ok := iv.(string)
							s = strings.TrimSpace(s)
							if !ok || len(s) < 1 || len(s) > 1000 {
								return nil, db.ErrValidation()
							}
							item["detail"] = s
						case "required":
							b, ok := iv.(bool)
							if !ok {
								return nil, db.ErrValidation()
							}
							item["required"] = b
						default:
							return nil, db.ErrValidation()
						}
					}
					if _, ok := item["label"]; !ok {
						return nil, db.ErrValidation()
					}
					items = append(items, item)
				}
				out["items"] = items
			default:
				return nil, db.ErrValidation()
			}
		}
		if _, ok := out["items"]; !ok {
			return nil, db.ErrValidation()
		}
		return out, nil

	case "consentWording":
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil || m == nil {
			return nil, db.ErrValidation()
		}
		out := make(map[string]any)
		for k, v := range m {
			switch k {
			case "title":
				s, ok := v.(string)
				s = strings.TrimSpace(s)
				if !ok || len(s) < 1 || len(s) > 200 {
					return nil, db.ErrValidation()
				}
				out["title"] = s
			case "body":
				s, ok := v.(string)
				s = strings.TrimSpace(s)
				if !ok || len(s) < 1 || len(s) > 8000 {
					return nil, db.ErrValidation()
				}
				out["body"] = s
			case "version":
				s, ok := v.(string)
				s = strings.TrimSpace(s)
				if !ok || len(s) < 1 || len(s) > 40 {
					return nil, db.ErrValidation()
				}
				out["version"] = s
			default:
				return nil, db.ErrValidation()
			}
		}
		if _, ok := out["body"]; !ok {
			return nil, db.ErrValidation()
		}
		return out, nil

	case "retentionDefaults":
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil || m == nil {
			return nil, db.ErrValidation()
		}
		out := make(map[string]int)
		for k, v := range m {
			switch k {
			case "applicationDays", "evidenceDays", "decisionDays", "certificateDays":
				f, ok := v.(float64)
				if !ok || f != float64(int(f)) || int(f) < 1 || int(f) > 36500 {
					return nil, db.ErrValidation()
				}
				out[k] = int(f)
			default:
				return nil, db.ErrValidation()
			}
		}
		return out, nil

	case "escalationContacts":
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil || m == nil {
			return nil, db.ErrValidation()
		}
		if len(m) != 1 {
			return nil, db.ErrValidation()
		}
		arr, ok := m["contacts"].([]any)
		if !ok || len(arr) > 10 {
			return nil, db.ErrValidation()
		}
		contacts := make([]map[string]any, 0, len(arr))
		for _, elem := range arr {
			obj, ok := elem.(map[string]any)
			if !ok {
				return nil, db.ErrValidation()
			}
			c := make(map[string]any)
			for ck, cv := range obj {
				switch ck {
				case "role":
					s, ok := cv.(string)
					s = strings.TrimSpace(s)
					if !ok || len(s) < 1 || len(s) > 120 {
						return nil, db.ErrValidation()
					}
					c["role"] = s
				case "name":
					s, ok := cv.(string)
					s = strings.TrimSpace(s)
					if !ok || len(s) < 1 || len(s) > 200 {
						return nil, db.ErrValidation()
					}
					c["name"] = s
				case "email":
					s, ok := cv.(string)
					s = strings.TrimSpace(s)
					if !ok || len(s) < 3 || len(s) > 320 || !strings.Contains(s, "@") {
						return nil, db.ErrValidation()
					}
					c["email"] = s
				case "phone":
					s, ok := cv.(string)
					s = strings.TrimSpace(s)
					if !ok || !phonePattern.MatchString(s) {
						return nil, db.ErrValidation()
					}
					c["phone"] = s
				default:
					return nil, db.ErrValidation()
				}
			}
			if _, hasRole := c["role"]; !hasRole {
				return nil, db.ErrValidation()
			}
			if _, hasN := c["name"]; !hasN {
				if _, hasE := c["email"]; !hasE {
					if _, hasP := c["phone"]; !hasP {
						return nil, db.ErrValidation()
					}
				}
			}
			contacts = append(contacts, c)
		}
		return map[string]any{"contacts": contacts}, nil
	default:
		return nil, db.ErrValidation()
	}
}

func decodeJSONBytes(raw []byte) any {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil
	}
	return v
}

func (h *Handler) loadSettingsView(ctx db.DBTX, rctx *http.Request, orgID string) (OrganisationSettingsView, error) {
	var (
		term, brand, pubG, eligG, evid, cons, ret, esc []byte
	)
	err := ctx.QueryRow(rctx.Context(), `
		SELECT terminology, branding, public_guidance, eligibility_guidance,
		       evidence_requirements, consent_wording, retention_defaults, escalation_contacts
		FROM organisation_settings
		WHERE organisation_id = $1
		LIMIT 1
	`, orgID).Scan(&term, &brand, &pubG, &eligG, &evid, &cons, &ret, &esc)
	if errors.Is(err, pgx.ErrNoRows) {
		return OrganisationSettingsView{}, nil
	}
	if err != nil {
		return OrganisationSettingsView{}, err
	}
	return OrganisationSettingsView{
		Terminology:          normalizeStoredTerminology(decodeJSONBytes(term)),
		Branding:             decodeJSONBytes(brand),
		PublicGuidance:       decodeJSONBytes(pubG),
		EligibilityGuidance:  decodeJSONBytes(eligG),
		EvidenceRequirements: decodeJSONBytes(evid),
		ConsentWording:       decodeJSONBytes(cons),
		RetentionDefaults:    decodeJSONBytes(ret),
		EscalationContacts:   decodeJSONBytes(esc),
	}, nil
}

func (h *Handler) handleGetOrganisationSettings(w http.ResponseWriter, r *http.Request) {
	tc, err := requirePerm(r.Context(), permissions.PermTenantConfigure)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	view, err := h.loadSettingsView(h.Pool, r, tc.OrganisationID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"organisationId": tc.OrganisationID,
		"settings":       view,
	})
}

func canonicalSettingsJSON(v any) string {
	if v == nil {
		return "null"
	}
	// Normalize via JSON round-trip so map types become map[string]any.
	b, err := json.Marshal(v)
	if err != nil {
		return "null"
	}
	var generic any
	if err := json.Unmarshal(b, &generic); err != nil {
		return "null"
	}
	s, err := audit.Canonicalise(generic)
	if err != nil {
		return "null"
	}
	return s
}

func settingsAuditMeta(field string, val any) *audit.MetaInput {
	canon := canonicalSettingsJSON(val)
	return &audit.MetaInput{
		Data: map[string]any{
			"field":   field,
			"present": val != nil,
			"digest":  crypto.SHA256Hex(canon),
			"summary": map[string]any{},
		},
		Allow: []string{"field", "present", "digest", "summary"},
	}
}

func (h *Handler) handlePatchOrganisationSettings(w http.ResponseWriter, r *http.Request) {
	tc, err := requirePerm(r.Context(), permissions.PermTenantConfigure)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	_, scope, err := requireWritableScope(r.Context(), h.Pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	var rawMap map[string]json.RawMessage
	if err := decodeJSON(r, &rawMap); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	for k := range rawMap {
		if k != "field" && k != "value" && k != "expected" && k != "organisationId" {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
	}
	var field string
	if rawField, ok := rawMap["field"]; !ok || json.Unmarshal(rawField, &field) != nil {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	col, ok := settingsFieldToColumn[field]
	if !ok {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	rawVal, hasVal := rawMap["value"]
	if !hasVal {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	if rawOrgID, hasOrg := rawMap["organisationId"]; hasOrg {
		var reqOrgID string
		if err := json.Unmarshal(rawOrgID, &reqOrgID); err != nil || !db.IsUUID(reqOrgID) {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		if reqOrgID != tc.OrganisationID {
			middleware.WriteError(w, r, db.NewAppError(http.StatusConflict, "ORGANISATION_CHANGED", "You have switched to another organisation since opening this page, so this was not saved. Switch back to save it."))
			return
		}
	}

	nextVal, err := validateSettingsField(field, rawVal)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	hasExpected := false
	var expectedVal any
	if rawExp, ok := rawMap["expected"]; ok {
		hasExpected = true
		expectedVal = decodeJSONBytes(rawExp)
		if field == "terminology" {
			expectedVal = normalizeStoredTerminology(expectedVal)
		}
	}

	ctx := r.Context()
	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	now := h.now()
	var rowID string
	var beforeBytes []byte
	err = tx.QueryRow(ctx, `
		SELECT id, `+col+` FROM organisation_settings
		WHERE organisation_id = $1
		FOR UPDATE
	`, tc.OrganisationID).Scan(&rowID, &beforeBytes)
	if errors.Is(err, pgx.ErrNoRows) {
		if nextVal == nil {
			view, _ := h.loadSettingsView(tx, r, tc.OrganisationID)
			middleware.WriteJSON(w, http.StatusOK, map[string]any{"settings": view})
			return
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO organisation_settings (id, organisation_id, created_at, updated_at)
			VALUES ($1, $2, $3, $3)
			ON CONFLICT (organisation_id) DO NOTHING
		`, db.NewUUIDv7(), tc.OrganisationID, now)
		if err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		err = tx.QueryRow(ctx, `
			SELECT id, `+col+` FROM organisation_settings
			WHERE organisation_id = $1
			FOR UPDATE
		`, tc.OrganisationID).Scan(&rowID, &beforeBytes)
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	beforeVal := decodeJSONBytes(beforeBytes)
	if field == "terminology" {
		beforeVal = normalizeStoredTerminology(beforeVal)
	}

	if canonicalSettingsJSON(beforeVal) != canonicalSettingsJSON(nextVal) {
		if hasExpected && canonicalSettingsJSON(expectedVal) != canonicalSettingsJSON(beforeVal) {
			middleware.WriteError(w, r, db.ErrConcurrencyConflict("Someone else changed this setting after you opened it."))
			return
		}
		var nextJSON *string
		if nextVal != nil {
			b, err := json.Marshal(nextVal)
			if err != nil {
				middleware.WriteError(w, r, err)
				return
			}
			s := string(b)
			nextJSON = &s
		}
		if _, err := tx.Exec(ctx, `
			UPDATE organisation_settings
			SET `+col+` = $1::jsonb, updated_at = $2
			WHERE organisation_id = $3
		`, nextJSON, now, tc.OrganisationID); err != nil {
			middleware.WriteError(w, r, err)
			return
		}

		action := "admin.settings_updated"
		if field == "terminology" {
			action = "admin.terminology_updated"
		}
		reason := field
		if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
			Action:       action,
			ResourceType: "organisation_settings",
			ResourceID:   &rowID,
			Result:       audit.ResultSuccess,
			Reason:       &reason,
			Before:       settingsAuditMeta(field, beforeVal),
			After:        settingsAuditMeta(field, nextVal),
		}); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
	}

	view, err := h.loadSettingsView(tx, r, tc.OrganisationID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"settings": view})
}

// ---------------------------------------------------------------------------
// Organisation DNS Domains
// ---------------------------------------------------------------------------

type domainDNSInstruction struct {
	Type  string `json:"type"`
	Host  string `json:"host"`
	Value string `json:"value"`
}

type organisationDomainView struct {
	ID       string                `json:"id"`
	Domain   string                `json:"domain"`
	Verified bool                  `json:"verified"`
	DNS      *domainDNSInstruction `json:"dns"`
}

func buildDomainView(id, domain string, verified bool, token *string) organisationDomainView {
	var dns *domainDNSInstruction
	if !verified && token != nil && *token != "" {
		dns = &domainDNSInstruction{
			Type:  "TXT",
			Host:  verificationHostLabel + "." + domain,
			Value: verificationPrefix + *token,
		}
	}
	return organisationDomainView{
		ID:       id,
		Domain:   domain,
		Verified: verified,
		DNS:      dns,
	}
}

func parseDomainInput(raw string) (string, bool) {
	v := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(raw)), ".")
	if len(v) < 1 || len(v) > 253 || !domainPattern.MatchString(v) {
		return "", false
	}
	return v, true
}

func (h *Handler) handleListOrganisationDomains(w http.ResponseWriter, r *http.Request) {
	tc, err := requirePerm(r.Context(), permissions.PermTenantConfigure)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	rows, err := h.Pool.Query(r.Context(), `
		SELECT id, domain, verified, verification_token
		FROM organisation_domains
		WHERE organisation_id = $1
		ORDER BY domain ASC
	`, tc.OrganisationID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer rows.Close()

	domains := make([]organisationDomainView, 0)
	for rows.Next() {
		var id, domain string
		var verified bool
		var tok *string
		if err := rows.Scan(&id, &domain, &verified, &tok); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		domains = append(domains, buildDomainView(id, domain, verified, tok))
	}
	if err := rows.Err(); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"domains": domains})
}

func (h *Handler) handleAddOrganisationDomain(w http.ResponseWriter, r *http.Request) {
	tc, err := requirePerm(r.Context(), permissions.PermTenantConfigure)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	_, scope, err := requireWritableScope(r.Context(), h.Pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	var req struct {
		Domain string `json:"domain"`
	}
	if err := decodeJSON(r, &req); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	domain, ok := parseDomainInput(req.Domain)
	if !ok {
		middleware.WriteError(w, r, db.ErrValidation("Enter a domain like council.example.gov.au"))
		return
	}

	rawTok := make([]byte, 32)
	if _, err := rand.Read(rawTok); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	tok := base64.RawURLEncoding.EncodeToString(rawTok)

	ctx := r.Context()
	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	id := db.NewUUIDv7()
	now := h.now()
	_, err = tx.Exec(ctx, `
		INSERT INTO organisation_domains (id, organisation_id, domain, verified, verification_token, created_at, updated_at)
		VALUES ($1, $2, $3, false, $4, $5, $5)
	`, id, tc.OrganisationID, domain, tok, now)
	if err != nil {
		if isUniqueViolation(err) {
			middleware.WriteError(w, r, db.NewAppError(http.StatusConflict, "DOMAIN_CLAIMED", "That domain is already claimed."))
			return
		}
		middleware.WriteError(w, r, err)
		return
	}

	reason := "domain.added"
	_, err = audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "admin.domain_added",
		ResourceType: "organisation_domain",
		ResourceID:   &id,
		Result:       audit.ResultSuccess,
		Reason:       &reason,
		Before: &audit.MetaInput{
			Data:  map[string]any{"present": false, "domain": domain, "verified": false},
			Allow: []string{"present", "domain", "verified"},
		},
		After: &audit.MetaInput{
			Data:  map[string]any{"present": true, "domain": domain, "verified": false},
			Allow: []string{"present", "domain", "verified"},
		},
	})
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	middleware.WriteJSON(w, http.StatusCreated, map[string]any{
		"domain": buildDomainView(id, domain, false, &tok),
	})
}

func (h *Handler) handleVerifyOrganisationDomain(w http.ResponseWriter, r *http.Request) {
	tc, err := requirePerm(r.Context(), permissions.PermTenantConfigure)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	_, scope, err := requireWritableScope(r.Context(), h.Pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	id := chi.URLParam(r, "id")
	if !db.IsUUID(id) {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}

	ctx := r.Context()
	var domain string
	var verified bool
	var tok *string
	err = h.Pool.QueryRow(ctx, `
		SELECT domain, verified, verification_token
		FROM organisation_domains
		WHERE id = $1 AND organisation_id = $2
		LIMIT 1
	`, id, tc.OrganisationID).Scan(&domain, &verified, &tok)
	if errors.Is(err, pgx.ErrNoRows) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if verified {
		middleware.WriteJSON(w, http.StatusOK, map[string]any{"domain": buildDomainView(id, domain, true, nil)})
		return
	}
	if tok == nil || *tok == "" {
		middleware.WriteError(w, r, db.NewAppError(http.StatusConflict, "DOMAIN_TOKEN_MISSING", "Remove this domain and add it again before checking DNS."))
		return
	}

	lookup := h.TxtLookup(ctx, verificationHostLabel+"."+domain)
	if !lookup.OK {
		if lookup.Reason == "absent" {
			middleware.WriteError(w, r, db.NewAppError(http.StatusConflict, "DNS_ABSENT", "The TXT record was not found. Publish it at your DNS host and try again."))
			return
		}
		middleware.WriteError(w, r, db.NewAppError(http.StatusServiceUnavailable, "DNS_UNAVAILABLE", "DNS could not be checked just now. Try again shortly."))
		return
	}

	expected := verificationPrefix + *tok
	matched := false
	for _, rec := range lookup.Records {
		cleaned := strings.TrimSpace(rec)
		if len(cleaned) >= 2 && cleaned[0] == '"' && cleaned[len(cleaned)-1] == '"' {
			cleaned = cleaned[1 : len(cleaned)-1]
		}
		if cleaned == expected {
			matched = true
			break
		}
	}
	if !matched {
		middleware.WriteError(w, r, db.NewAppError(http.StatusConflict, "DNS_MISMATCH", "The TXT record does not match this domain yet."))
		return
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	tag, err := tx.Exec(ctx, `
		UPDATE organisation_domains
		SET verified = true, verification_token = NULL, updated_at = $1
		WHERE id = $2 AND organisation_id = $3 AND verified = false
	`, h.now(), id, tc.OrganisationID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if tag.RowsAffected() == 1 {
		reason := "domain.verified_dns_txt"
		_, err = audit.RecordAudit(ctx, tx, audit.EventInput{
			Action:       "admin.domain_verified",
			ResourceType: "organisation_domain",
			ResourceID:   &id,
			Result:       audit.ResultSuccess,
			Reason:       &reason,
			Before: &audit.MetaInput{
				Data:  map[string]any{"domain": domain, "verified": false},
				Allow: []string{"domain", "verified"},
			},
			After: &audit.MetaInput{
				Data:  map[string]any{"domain": domain, "verified": true},
				Allow: []string{"domain", "verified"},
			},
		})
		if err != nil {
			middleware.WriteError(w, r, err)
			return
		}
	}
	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"domain": buildDomainView(id, domain, true, nil),
	})
}

func (h *Handler) handleDeleteOrganisationDomain(w http.ResponseWriter, r *http.Request) {
	tc, err := requirePerm(r.Context(), permissions.PermTenantConfigure)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	_, scope, err := requireWritableScope(r.Context(), h.Pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	id := chi.URLParam(r, "id")
	if !db.IsUUID(id) {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}

	ctx := r.Context()
	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var domain string
	var verified bool
	err = tx.QueryRow(ctx, `
		SELECT domain, verified
		FROM organisation_domains
		WHERE id = $1 AND organisation_id = $2
		LIMIT 1
	`, id, tc.OrganisationID).Scan(&domain, &verified)
	if errors.Is(err, pgx.ErrNoRows) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	disabledTag, err := tx.Exec(ctx, `
		UPDATE organisation_sso_providers
		SET enabled = false, updated_at = $1
		WHERE organisation_id = $2 AND domain = $3 AND enabled = true
	`, h.now(), tc.OrganisationID, domain)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if _, err := tx.Exec(ctx, `
		DELETE FROM organisation_domains WHERE id = $1 AND organisation_id = $2
	`, id, tc.OrganisationID); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	reason := "domain.removed"
	_, err = audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "admin.domain_removed",
		ResourceType: "organisation_domain",
		ResourceID:   &id,
		Result:       audit.ResultSuccess,
		Reason:       &reason,
		Before: &audit.MetaInput{
			Data:  map[string]any{"present": true, "domain": domain, "verified": verified},
			Allow: []string{"present", "domain", "verified"},
		},
		After: &audit.MetaInput{
			Data: map[string]any{
				"present":             false,
				"domain":              domain,
				"verified":            false,
				"ssoBindingsDisabled": disabledTag.RowsAffected(),
			},
			Allow: []string{"present", "domain", "verified", "ssoBindingsDisabled"},
		},
	})
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// ---------------------------------------------------------------------------
// AI Features Opt-in (/api/settings/ai-features)
// ---------------------------------------------------------------------------

type aiFeaturesStatus struct {
	Enabled            bool `json:"enabled"`
	GovernanceRecorded bool `json:"governanceRecorded"`
	PlatformDisabled   bool `json:"platformDisabled"`
}

func (h *Handler) readAIFeaturesStatus(ctx *http.Request, orgID string) (aiFeaturesStatus, error) {
	rows, err := h.Pool.Query(ctx.Context(), `
		SELECT organisation_id, enabled
		FROM feature_flags
		WHERE key = $1 AND (organisation_id = $2 OR organisation_id IS NULL)
	`, aiFeaturesFlagKey, orgID)
	if err != nil {
		return aiFeaturesStatus{}, err
	}
	defer rows.Close()

	platformDisabled := false
	tenantEnabled := false
	for rows.Next() {
		var rowOrgID *string
		var enabled bool
		if err := rows.Scan(&rowOrgID, &enabled); err != nil {
			return aiFeaturesStatus{}, err
		}
		if rowOrgID == nil && !enabled {
			platformDisabled = true
		} else if rowOrgID != nil && *rowOrgID == orgID && enabled {
			tenantEnabled = true
		}
	}
	if err := rows.Err(); err != nil {
		return aiFeaturesStatus{}, err
	}

	var hasApproval bool
	if err := h.Pool.QueryRow(ctx.Context(), `
		SELECT EXISTS (SELECT 1 FROM ai_governance_approvals WHERE organisation_id = $1)
	`, orgID).Scan(&hasApproval); err != nil {
		return aiFeaturesStatus{}, err
	}

	return aiFeaturesStatus{
		Enabled:            tenantEnabled && !platformDisabled,
		GovernanceRecorded: hasApproval,
		PlatformDisabled:   platformDisabled,
	}, nil
}

func (h *Handler) handleGetAIFeatures(w http.ResponseWriter, r *http.Request) {
	tc, err := requirePerm(r.Context(), permissions.PermTenantConfigure)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	status, err := h.readAIFeaturesStatus(r, tc.OrganisationID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, status)
}

func (h *Handler) handleSetAIFeatures(w http.ResponseWriter, r *http.Request) {
	tc, err := requirePerm(r.Context(), permissions.PermTenantConfigure)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	_, scope, err := requireWritableScope(r.Context(), h.Pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	var req struct {
		Enabled             *bool   `json:"enabled"`
		GovernanceReference *string `json:"governanceReference"`
		GovernanceStatement *string `json:"governanceStatement"`
	}
	if err := decodeJSON(r, &req); err != nil || req.Enabled == nil {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}

	var govRef, govStmt string
	if req.GovernanceReference != nil {
		govRef = strings.TrimSpace(*req.GovernanceReference)
	}
	if req.GovernanceStatement != nil {
		govStmt = strings.TrimSpace(*req.GovernanceStatement)
	}
	if len(govRef) > 200 || len(govStmt) > 2000 {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	if *req.Enabled && (govRef == "" || govStmt == "") {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}

	ctx := r.Context()
	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	lockName := "feature-flag:org:" + tc.OrganisationID + ":" + aiFeaturesFlagKey
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, lockName); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	now := h.now()
	if *req.Enabled {
		_, err = tx.Exec(ctx, `
			INSERT INTO ai_governance_approvals (
				id, organisation_id, reference, statement, approved_by_user_id,
				step_up_verified, created_at, updated_at
			) VALUES ($1, $2, $3, $4, $5, true, $6, $6)
		`, db.NewUUIDv7(), tc.OrganisationID, govRef, govStmt, tc.UserID, now)
		if err != nil {
			middleware.WriteError(w, r, err)
			return
		}
	}

	_, err = tx.Exec(ctx, `
		INSERT INTO feature_flags (id, organisation_id, key, enabled, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $5)
		ON CONFLICT (organisation_id, key) DO UPDATE
		SET enabled = EXCLUDED.enabled, updated_at = EXCLUDED.updated_at
	`, db.NewUUIDv7(), tc.OrganisationID, aiFeaturesFlagKey, *req.Enabled, now)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	resID := aiFeaturesFlagKey
	reason := "ai_features.disabled"
	if *req.Enabled {
		reason = "ai_features.enabled"
	}
	var govRefVal any
	if govRef != "" {
		govRefVal = govRef
	}
	_, err = audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "admin.feature_flag_changed",
		ResourceType: "feature_flag",
		ResourceID:   &resID,
		Result:       audit.ResultSuccess,
		Reason:       &reason,
		After: &audit.MetaInput{
			Data: map[string]any{
				"key":                 aiFeaturesFlagKey,
				"enabled":             *req.Enabled,
				"governanceReference": govRefVal,
				"stepUpVerified":      true,
			},
			Allow: []string{"key", "enabled", "governanceReference", "stepUpVerified"},
		},
	})
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	status, err := h.readAIFeaturesStatus(r, tc.OrganisationID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, status)
}
