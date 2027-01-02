package integrations

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
)

const (
	// MCPProtocolVersion is the supported Model Context Protocol version.
	MCPProtocolVersion = "2024-11-05"
	// AIFeaturesFlagKey is the feature_flags key governing tenant AI/MCP opt-in.
	AIFeaturesFlagKey = "aiFeatures"
)

// MCPServerInfo identifies BlakPath in MCP initialize responses.
var MCPServerInfo = map[string]string{
	"name":    "BlakPath",
	"version": "0.1.0",
}

// MCPToolDef describes one read-only MCP tool in JSON Schema form.
type MCPToolDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	Scopes      []string       `json:"-"`
}

// MCPTools is the closed catalog of read-only MCP tools.
// PRODUCT INVARIANT: No tool may ever score, rank, predict, infer, approve,
// reject, determine, or mutate Aboriginality or case outcomes.
var MCPTools = []MCPToolDef{
	{
		Name:        "list_applications",
		Description: "List applications the key may read. Optional text search (reference or name), status, assignee, and cursor paging.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"status":         map[string]any{"type": "string", "description": "Filter by application status."},
				"assigneeUserId": map[string]any{"type": "string", "description": "Filter by the current assignee user id."},
				"q":              map[string]any{"type": "string", "description": "Exact reference, full applicant name, or one whole name word (blind index)."},
				"cursor":         map[string]any{"type": "string", "description": "Opaque cursor returned by the previous page."},
				"limit":          map[string]any{"type": "number", "description": "Max rows (1-100)."},
				"offset":         map[string]any{"type": "number", "description": "Rows to skip when no cursor is given."},
			},
		},
		Scopes: []string{string(permissions.PermMCPRead), string(permissions.PermMCPReadPII)},
	},
	{
		Name:        "get_application",
		Description: "Fetch a single application by id (subject to the read policy).",
		InputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{"id": map[string]any{"type": "string", "description": "Application id."}},
			"required":   []string{"id"},
		},
		Scopes: []string{string(permissions.PermMCPRead), string(permissions.PermMCPReadPII)},
	},
	{
		Name:        "list_family_links",
		Description: "List family connections recorded on an application. This is a human record, not a determination. The key also needs a family-link permission and a staff case read. Names and notes need mcp:read-pii. When relativeDeceased is true, show a warning before displaying the relative name.",
		InputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{"applicationId": map[string]any{"type": "string"}},
			"required":   []string{"applicationId"},
		},
		Scopes: []string{string(permissions.PermMCPRead), string(permissions.PermMCPReadPII)},
	},
	{
		Name:        "list_decisions",
		Description: "List committee decisions recorded on an application.",
		InputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{"applicationId": map[string]any{"type": "string"}},
			"required":   []string{"applicationId"},
		},
		Scopes: []string{string(permissions.PermMCPRead), string(permissions.PermMCPReadPII)},
	},
	{
		Name:        "list_meetings",
		Description: "List the committee meetings in the organisation.",
		InputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{},
		},
		Scopes: []string{string(permissions.PermMCPRead), string(permissions.PermMCPReadPII)},
	},
	{
		Name:        "organisation_stats",
		Description: "Return pipeline counts and what needs attention for the organisation.",
		InputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{},
		},
		Scopes: []string{string(permissions.PermMCPRead), string(permissions.PermMCPReadPII)},
	},
}

var (
	forbiddenMCPToolRe = regexp.MustCompile(`(?i)score|rank|predict|approve|reject|determine|finalise|decide|create|update|delete|sign|revoke|vote|classif`)

	mcpWithheldFields = map[string]struct{}{
		"applicantName":         {},
		"applicantUserId":       {},
		"clientId":              {},
		"createdByUserId":       {},
		"currentAssigneeUserId": {},
		"intake":                {},
		"withdrawnReason":       {},
		"email":                 {},
		"phone":                 {},
		"phoneNumber":           {},
		"address":               {},
		"dateOfBirth":           {},
		"proposedOutcome":       {},
		"finalOutcome":          {},
		"title":                 {},
		"relativeName":          {},
		"community":             {},
		"notes":                 {},
		"decisionNote":          {},
	}
)

// IsForbiddenMCPToolName reports whether name resembles a determinative or mutating tool.
func IsForbiddenMCPToolName(name string) bool {
	return forbiddenMCPToolRe.MatchString(name)
}

// AssertNoForbiddenTools verifies no registered MCP tool violates the read-only,
// non-determinative invariant.
func AssertNoForbiddenTools() error {
	for _, t := range MCPTools {
		if IsForbiddenMCPToolName(t.Name) {
			return fmt.Errorf("forbidden MCP tool registered: %s", t.Name)
		}
	}
	return nil
}

// HasMCPScope reports whether perms includes mcp:read or mcp:read-pii.
func HasMCPScope(perms map[string]bool) bool {
	return perms[string(permissions.PermMCPRead)] || perms[string(permissions.PermMCPReadPII)]
}

// AllowsMCPPII reports whether perms includes mcp:read-pii.
func AllowsMCPPII(perms map[string]bool) bool {
	return perms[string(permissions.PermMCPReadPII)]
}

// MinimiseMCPValue recursively removes PII and outcome fields unless allowPII is true.
func MinimiseMCPValue(v any, allowPII bool) any {
	if allowPII || v == nil {
		return v
	}
	switch val := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, child := range val {
			if _, withheld := mcpWithheldFields[k]; withheld {
				continue
			}
			out[k] = MinimiseMCPValue(child, false)
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = MinimiseMCPValue(item, false)
		}
		return out
	default:
		// Round-trip typed structs via JSON so struct field names are also filtered.
		b, err := json.Marshal(v)
		if err != nil {
			return v
		}
		var generic any
		if err := json.Unmarshal(b, &generic); err != nil {
			return v
		}
		switch generic.(type) {
		case map[string]any, []any:
			return MinimiseMCPValue(generic, false)
		default:
			return v
		}
	}
}

// JSONRPCRequest models a JSON-RPC 2.0 request or notification.
type JSONRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// JSONRPCError models a JSON-RPC 2.0 error object.
type JSONRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// JSONRPCResponse models a JSON-RPC 2.0 response envelope.
type JSONRPCResponse struct {
	JSONRPC string        `json:"jsonrpc"`
	ID      any           `json:"id"`
	Result  any           `json:"result,omitempty"`
	Error   *JSONRPCError `json:"error,omitempty"`
}

func decodeRPCID(raw json.RawMessage) (any, bool) {
	if len(raw) == 0 {
		return nil, false
	}
	var id any
	if err := json.Unmarshal(raw, &id); err != nil {
		return nil, true
	}
	return id, true
}

// GET /api/mcp — always returns 404 { error: "Not found" }.
func (h *Handler) handleMCPGet(w http.ResponseWriter, _ *http.Request) {
	middleware.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "Not found"})
}

// POST /api/mcp — JSON-RPC 2.0 read-only MCP endpoint.
func (h *Handler) handleMCPPost(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	if h.cfg == nil || !h.cfg.AIFeaturesEnabled {
		middleware.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "Not found"})
		return
	}

	rawBody, _ := io.ReadAll(io.LimitReader(r.Body, maxJSONBodyBytes))

	tc, err := h.ResolveAPIKey(ctx, r, middleware.RequestLimits.MCP)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	ctx = db.WithTenantContext(ctx, tc)

	optedIn, err := h.tenantAIOptedIn(ctx, tc.OrganisationID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if !optedIn || !HasMCPScope(tc.Permissions) {
		reason := "mcp.scope_denied"
		_, _ = audit.RecordAudit(ctx, h.pool, audit.EventInput{
			Action:       "search.performed",
			ResourceType: "api_key",
			ResourceID:   &tc.UserID,
			Result:       audit.ResultDenied,
			Reason:       &reason,
			After: &audit.MetaInput{
				Data:  map[string]any{"keyId": tc.UserID, "tool": "endpoint", "piiDisclosed": false},
				Allow: []string{"keyId", "tool", "piiDisclosed"},
			},
		})
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	if err := h.consumeMCPRateLimit(ctx, tc.OrganisationID, tc.UserID); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	var req JSONRPCRequest
	if err := json.Unmarshal(rawBody, &req); err != nil || req.Method == "" {
		middleware.WriteJSON(w, http.StatusOK, JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      nil,
			Error:   &JSONRPCError{Code: -32700, Message: "Parse error"},
		})
		return
	}

	resp := h.HandleMCPMessage(ctx, tc, req)
	if resp == nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, resp)
}

func (h *Handler) tenantAIOptedIn(ctx context.Context, orgID string) (bool, error) {
	if h.pool == nil {
		return false, nil
	}
	scope := db.ScopeFor(h.pool, orgID)
	rows, err := scope.Query(ctx,
		`SELECT organisation_id, enabled
		 FROM feature_flags
		 WHERE key = $1 AND (organisation_id IS NULL OR organisation_id = $2)`,
		AIFeaturesFlagKey, orgID,
	)
	if err != nil {
		return false, err
	}
	var (
		platformDisabled bool
		tenantEnabled    bool
	)
	for rows.Next() {
		var (
			rowOrgID *string
			enabled  bool
		)
		if err := rows.Scan(&rowOrgID, &enabled); err != nil {
			rows.Close()
			return false, err
		}
		if rowOrgID == nil && !enabled {
			platformDisabled = true
		}
		if rowOrgID != nil && *rowOrgID == orgID && enabled {
			tenantEnabled = true
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return false, err
	}
	if platformDisabled || !tenantEnabled {
		return false, nil
	}

	var hasApproval bool
	if err := scope.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM ai_governance_approvals WHERE organisation_id = $1)`,
		orgID,
	).Scan(&hasApproval); err != nil {
		return false, err
	}
	return hasApproval, nil
}

func (h *Handler) consumeMCPRateLimit(ctx context.Context, orgID, keyID string) error {
	if h.limiter == nil || h.limiter.Store == nil {
		return nil
	}
	limit := int64(60)
	if h.cfg != nil && h.cfg.MCPRateLimitPerMin > 0 {
		limit = int64(h.cfg.MCPRateLimitPerMin)
	}
	nowMs := h.now().UnixMilli()
	bucket := nowMs / 60_000
	elapsed := nowMs % 60_000
	retrySec := int((60_000 - elapsed + 999) / 1000)
	if retrySec < 1 {
		retrySec = 1
	}
	key := fmt.Sprintf("platform:mcp:rl:%s:%s:%d", orgID, keyID, bucket)
	val, err := h.limiter.Store.Increment(ctx, key, 65)
	if err != nil {
		return db.ErrRateLimited(retrySec)
	}
	if val.Count > limit {
		return db.ErrRateLimited(retrySec)
	}
	return nil
}

// HandleMCPMessage dispatches one JSON-RPC 2.0 MCP message. Exported so unit
// tests can exercise initialize, ping, tools/list, and tools/call directly.
func (h *Handler) HandleMCPMessage(ctx context.Context, tc *db.TenantContext, msg JSONRPCRequest) *JSONRPCResponse {
	id, hasID := decodeRPCID(msg.ID)
	switch msg.Method {
	case "initialize":
		return &JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      id,
			Result: map[string]any{
				"protocolVersion": MCPProtocolVersion,
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      MCPServerInfo,
			},
		}
	case "ping":
		return &JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      id,
			Result:  map[string]any{},
		}
	case "tools/list":
		return &JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      id,
			Result:  map[string]any{"tools": MCPTools},
		}
	case "tools/call":
		var params struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if len(msg.Params) > 0 {
			_ = json.Unmarshal(msg.Params, &params)
		}
		if params.Name == "" {
			return &JSONRPCResponse{
				JSONRPC: "2.0",
				ID:      id,
				Error:   &JSONRPCError{Code: -32602, Message: "Invalid params: tool name is required"},
			}
		}
		if params.Arguments == nil {
			params.Arguments = map[string]any{}
		}
		result := h.callMCPTool(ctx, tc, params.Name, params.Arguments)
		return &JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      id,
			Result:  result,
		}
	default:
		if !hasID {
			return nil
		}
		return &JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      id,
			Error:   &JSONRPCError{Code: -32601, Message: "Method not found: " + msg.Method},
		}
	}
}

func findMCPTool(name string) *MCPToolDef {
	for i := range MCPTools {
		if MCPTools[i].Name == name {
			return &MCPTools[i]
		}
	}
	return nil
}

func mcpToolBlock(value any, allowPII, isError bool) map[string]any {
	var text string
	if s, ok := value.(string); ok {
		text = s
	} else {
		payload := value
		if !isError {
			payload = MinimiseMCPValue(value, allowPII)
		}
		b, _ := json.Marshal(payload)
		text = string(b)
	}
	return map[string]any{
		"content": []map[string]string{
			{"type": "text", "text": text},
		},
		"isError": isError,
	}
}

func argString(args map[string]any, key string) string {
	v, ok := args[key]
	if !ok {
		return ""
	}
	s, _ := v.(string)
	return strings.TrimSpace(s)
}

func argInt(args map[string]any, key string, def int) int {
	v, ok := args[key]
	if !ok || v == nil {
		return def
	}
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case string:
		if parsed, err := strconv.Atoi(n); err == nil {
			return parsed
		}
	}
	return def
}

func (h *Handler) callMCPTool(ctx context.Context, tc *db.TenantContext, name string, args map[string]any) map[string]any {
	tool := findMCPTool(name)
	if tool == nil {
		return mcpToolBlock("Unknown tool: "+name, false, true)
	}
	if tc == nil {
		return mcpToolBlock("Forbidden: the API key lacks the required scope for this tool.", false, true)
	}

	allowPII := AllowsMCPPII(tc.Permissions)
	permitted := false
	for _, s := range tool.Scopes {
		if tc.HasPermission(s) {
			permitted = true
			break
		}
	}
	if !permitted {
		if h.pool != nil {
			reason := "mcp.scope_denied"
			_, _ = audit.RecordAudit(ctx, h.pool, audit.EventInput{
				Action:       "search.performed",
				ResourceType: "api_key",
				ResourceID:   &tc.UserID,
				Result:       audit.ResultDenied,
				Reason:       &reason,
				After: &audit.MetaInput{
					Data:  map[string]any{"keyId": tc.UserID, "tool": name, "piiDisclosed": false},
					Allow: []string{"keyId", "tool", "piiDisclosed"},
				},
			})
		}
		return mcpToolBlock("Forbidden: the API key lacks the required scope for this tool.", false, true)
	}

	if h.pool != nil {
		reason := "mcp.tool"
		_, _ = audit.RecordAudit(ctx, h.pool, audit.EventInput{
			Action:       "search.performed",
			ResourceType: "api_key",
			ResourceID:   &tc.UserID,
			Result:       audit.ResultSuccess,
			Reason:       &reason,
			After: &audit.MetaInput{
				Data:  map[string]any{"keyId": tc.UserID, "tool": name, "piiDisclosed": allowPII},
				Allow: []string{"keyId", "tool", "piiDisclosed"},
			},
		})
	}

	if h.pool == nil {
		return mcpToolBlock("The tool call failed.", allowPII, true)
	}

	switch name {
	case "list_applications":
		limit := argInt(args, "limit", 50)
		if limit < 1 || limit > 100 {
			limit = 50
		}
		offset := argInt(args, "offset", 0)
		if offset < 0 {
			offset = 0
		}
		res, err := h.listApplicationsForTenant(ctx, tc, ListApplicationsQuery{
			Status:         argString(args, "status"),
			AssigneeUserID: argString(args, "assigneeUserId"),
			Q:              argString(args, "q"),
			Cursor:         argString(args, "cursor"),
			Limit:          limit,
			Offset:         offset,
		})
		if err != nil {
			return mcpToolBlock("The tool call failed.", allowPII, true)
		}
		items := make([]map[string]any, 0, len(res.Items))
		for _, a := range res.Items {
			items = append(items, map[string]any{
				"id":        a.ID,
				"reference": a.Reference,
				"status":    a.Status,
				"priority":  a.Priority,
			})
		}
		return mcpToolBlock(map[string]any{
			"items":      items,
			"limit":      res.Limit,
			"offset":     res.Offset,
			"nextCursor": res.NextCursor,
		}, allowPII, false)

	case "get_application":
		id := argString(args, "id")
		if id == "" {
			return mcpToolBlock("Missing required argument: id", allowPII, true)
		}
		app, err := h.getApplicationForTenant(ctx, tc, id)
		if err != nil {
			if appErr, ok := db.AsAppError(err); ok && appErr.HTTPStatus == http.StatusForbidden {
				return mcpToolBlock("Forbidden: the API key lacks the required scope for this tool.", allowPII, true)
			}
			return mcpToolBlock("The tool call failed.", allowPII, true)
		}
		return mcpToolBlock(map[string]any{
			"id":            app.ID,
			"reference":     app.Reference,
			"applicantName": app.ApplicantName,
			"status":        app.Status,
			"priority":      app.Priority,
		}, allowPII, false)

	case "list_family_links":
		appID := argString(args, "applicationId")
		if appID == "" {
			return mcpToolBlock("Missing required argument: applicationId", allowPII, true)
		}
		if !tc.HasPermission(string(permissions.PermFamilyLinkRequest)) &&
			!tc.HasPermission(string(permissions.PermFamilyLinkApprove)) {
			return mcpToolBlock("Forbidden: the API key lacks the required scope for this tool.", allowPII, true)
		}
		if _, err := h.getApplicationForTenant(ctx, tc, appID); err != nil {
			return mcpToolBlock("Forbidden: the API key lacks the required scope for this tool.", allowPII, true)
		}
		rows, err := db.ScopeFor(h.pool, tc.OrganisationID).Query(ctx,
			`SELECT id, relationship, relative_name, community, notes, relative_deceased, status, decision_note
			 FROM family_links
			 WHERE organisation_id = $1 AND application_id = $2 AND deleted_at IS NULL
			 ORDER BY created_at ASC`,
			tc.OrganisationID, appID,
		)
		if err != nil {
			return mcpToolBlock("The tool call failed.", allowPII, true)
		}
		defer rows.Close()
		out := make([]map[string]any, 0)
		for rows.Next() {
			var (
				id, rel, relName, status  string
				community, notes, decNote *string
				deceased                  bool
			)
			if err := rows.Scan(&id, &rel, &relName, &community, &notes, &deceased, &status, &decNote); err != nil {
				return mcpToolBlock("The tool call failed.", allowPII, true)
			}
			if h.crypto != nil {
				if opened, err := h.crypto.OpenField(ctx, tc.OrganisationID, "family_links", "relative_name", id, relName); err == nil {
					relName = opened
				}
				if opened, err := h.crypto.OpenOptionalField(ctx, tc.OrganisationID, "family_links", "community", id, community); err == nil {
					community = opened
				}
				if opened, err := h.crypto.OpenOptionalField(ctx, tc.OrganisationID, "family_links", "notes", id, notes); err == nil {
					notes = opened
				}
				if opened, err := h.crypto.OpenOptionalField(ctx, tc.OrganisationID, "family_links", "decision_note", id, decNote); err == nil {
					decNote = opened
				}
			}
			out = append(out, map[string]any{
				"id":               id,
				"relationship":     rel,
				"relativeName":     relName,
				"community":        community,
				"notes":            notes,
				"relativeDeceased": deceased,
				"status":           status,
				"decisionNote":     decNote,
			})
		}
		return mcpToolBlock(out, allowPII, false)

	case "list_decisions":
		appID := argString(args, "applicationId")
		if appID == "" {
			return mcpToolBlock("Missing required argument: applicationId", allowPII, true)
		}
		if _, err := h.getApplicationForTenant(ctx, tc, appID); err != nil {
			return mcpToolBlock("Forbidden: the API key lacks the required scope for this tool.", allowPII, true)
		}
		rows, err := db.ScopeFor(h.pool, tc.OrganisationID).Query(ctx,
			`SELECT id, proposed_outcome, final_outcome, status
			 FROM decisions
			 WHERE organisation_id = $1 AND application_id = $2 AND deleted_at IS NULL
			 ORDER BY created_at DESC`,
			tc.OrganisationID, appID,
		)
		if err != nil {
			return mcpToolBlock("The tool call failed.", allowPII, true)
		}
		defer rows.Close()
		out := make([]map[string]any, 0)
		for rows.Next() {
			var (
				id, proposed, status string
				finalOutcome         *string
			)
			if err := rows.Scan(&id, &proposed, &finalOutcome, &status); err != nil {
				return mcpToolBlock("The tool call failed.", allowPII, true)
			}
			out = append(out, map[string]any{
				"id":              id,
				"proposedOutcome": proposed,
				"finalOutcome":    finalOutcome,
				"status":          status,
			})
		}
		return mcpToolBlock(out, allowPII, false)

	case "list_meetings":
		if !tc.HasPermission(string(permissions.PermMeetingPackAccess)) &&
			!tc.HasPermission(string(permissions.PermMeetingCreate)) &&
			!tc.HasPermission(string(permissions.PermMeetingAgendaManage)) {
			return mcpToolBlock("Forbidden: the API key lacks the required scope for this tool.", allowPII, true)
		}
		rows, err := db.ScopeFor(h.pool, tc.OrganisationID).Query(ctx,
			`SELECT id, title, scheduled_start, status
			 FROM meetings
			 WHERE organisation_id = $1 AND deleted_at IS NULL
			 ORDER BY scheduled_start DESC
			 LIMIT 100`,
			tc.OrganisationID,
		)
		if err != nil {
			return mcpToolBlock("The tool call failed.", allowPII, true)
		}
		defer rows.Close()
		out := make([]map[string]any, 0)
		for rows.Next() {
			var (
				id, title, status string
				scheduledStart    time.Time
			)
			if err := rows.Scan(&id, &title, &scheduledStart, &status); err != nil {
				return mcpToolBlock("The tool call failed.", allowPII, true)
			}
			out = append(out, map[string]any{
				"id":             id,
				"title":          title,
				"scheduledStart": scheduledStart,
				"status":         status,
			})
		}
		return mcpToolBlock(out, allowPII, false)

	case "organisation_stats":
		if !tc.HasPermission(string(permissions.PermReportView)) &&
			!tc.HasPermission(string(permissions.PermApplicationReadAny)) {
			return mcpToolBlock("Forbidden: the API key lacks the required scope for this tool.", allowPII, true)
		}
		stats, err := h.readOrganisationStats(ctx, tc.OrganisationID)
		if err != nil {
			return mcpToolBlock("The tool call failed.", allowPII, true)
		}
		return mcpToolBlock(stats, allowPII, false)

	default:
		return mcpToolBlock("Unknown tool: "+name, allowPII, true)
	}
}

func (h *Handler) readOrganisationStats(ctx context.Context, orgID string) (map[string]any, error) {
	scope := db.ScopeFor(h.pool, orgID)
	byStatus := make(map[string]int64)
	rows, err := scope.Query(ctx,
		`SELECT status, COUNT(*) FROM applications
		 WHERE organisation_id = $1 AND deleted_at IS NULL
		 GROUP BY status`,
		orgID,
	)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var status string
		var cnt int64
		if err := rows.Scan(&status, &cnt); err != nil {
			rows.Close()
			return nil, err
		}
		byStatus[status] = cnt
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	var evidencePending, evidenceInfected, decisionsPending, meetingsUpcoming int64
	_ = scope.QueryRow(ctx,
		`SELECT COUNT(*) FROM evidence
		 WHERE organisation_id = $1 AND status IN ('pending', 'quarantined') AND deleted_at IS NULL`,
		orgID,
	).Scan(&evidencePending)
	_ = scope.QueryRow(ctx,
		`SELECT COUNT(*) FROM evidence
		 WHERE organisation_id = $1 AND status = 'infected' AND deleted_at IS NULL`,
		orgID,
	).Scan(&evidenceInfected)
	_ = scope.QueryRow(ctx,
		`SELECT COUNT(*) FROM decisions
		 WHERE organisation_id = $1 AND status = 'proposed' AND deleted_at IS NULL`,
		orgID,
	).Scan(&decisionsPending)
	_ = scope.QueryRow(ctx,
		`SELECT COUNT(*) FROM meetings
		 WHERE organisation_id = $1 AND status = 'scheduled' AND scheduled_start >= $2 AND deleted_at IS NULL`,
		orgID, h.now(),
	).Scan(&meetingsUpcoming)

	return map[string]any{
		"counts": map[string]any{
			"applicationsByStatus": byStatus,
			"evidencePendingScan":  evidencePending,
			"evidenceInfected":     evidenceInfected,
			"decisionsPending":     decisionsPending,
			"meetingsUpcoming":     meetingsUpcoming,
		},
	}, nil
}
