package db

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// tenantScopedTables is the authoritative set of Postgres tables carrying an
// `organisation_id` column. Any SQL query in `backend/internal/domains/` that
// touches one of these tables must enforce tenant scoping (`organisation_id` in
// WHERE/ON/INSERT and verified tenant context/scope) unless explicitly listed
// in the vetted allowlist below.
var tenantScopedTables = map[string]bool{
	"ai_governance_approvals":       true,
	"api_keys":                      true,
	"application_assignments":       true,
	"application_notes":             true,
	"application_status_history":    true,
	"applications":                  true,
	"audit_events":                  true,
	"audit_integrity_checkpoints":   true,
	"break_glass_requests":          true,
	"calendar_event_attendees":      true,
	"calendar_event_reminders":      true,
	"calendar_events":               true,
	"certificate_templates":         true,
	"certificates":                  true,
	"clients":                       true,
	"conflict_declarations":         true,
	"consent_records":               true,
	"correspondence_items":          true,
	"correspondence_messages":       true,
	"correspondence_templates":      true,
	"decision_votes":                true,
	"decisions":                     true,
	"destruction_certificates":      true,
	"destruction_register":          true,
	"disposal_authority_signoffs":   true,
	"encryption_backfill_runs":      true,
	"evidence":                      true,
	"evidence_requests":             true,
	"export_requests":               true,
	"family_links":                  true,
	"feature_flags":                 true,
	"form_invitations":              true,
	"form_responses":                true,
	"forms":                         true,
	"group_memberships":             true,
	"groups":                        true,
	"import_jobs":                   true,
	"legal_holds":                   true,
	"meeting_agenda_items":          true,
	"meeting_attendance":            true,
	"meetings":                      true,
	"membership_invitations":        true,
	"memberships":                   true,
	"notifications":                 true,
	"organisation_domains":          true,
	"organisation_key_rewraps":      true,
	"organisation_keys":             true,
	"organisation_settings":         true,
	"organisation_sso_providers":    true,
	"outlook_calendar_connections":  true,
	"outlook_calendar_oauth_states": true,
	"outlook_calendar_sync_items":   true,
	"outlook_calendar_sync_runs":    true,
	"representative_authorisations": true,
	"retention_policies":            true,
	"review_comments":               true,
	"reviews":                       true,
	"rights_requests":               true,
	"roles":                         true,
	"scim_credentials":              true,
	"tasks":                         true,
	"team_memberships":              true,
	"teams":                         true,
	"tenant_encrypted_fields":       true,
	"user_dashboard_layouts":        true,
	"webhook_deliveries":            true,
	"webhook_endpoints":             true,
}

type allowlistKey struct {
	file string // slash-separated path relative to backend/internal/domains
	fn   string // Go function/method name
}

// scopeGuardAllowlist documents vetted platform, public, and credential-lookup
// paths that intentionally query a tenant table without an ambient
// TenantContext or without an `organisation_id` WHERE predicate on every
// individual statement. Every entry is verified to still exist and be needed.
var scopeGuardAllowlist = map[allowlistKey]string{
	// Background/synchronous bulk import row helper (caller verifies orgID via requireStaffImporter or ProcessImportJob).
	{"applications/imports.go", "importSingleApplicationRow"}: "row importer scoped to caller-verified actor.orgID",

	// Public certificate /verify flow (unguessable verification_code lookup + offline seal check).
	{"certificates/service.go", "findCertificateByCode"}: "public /verify lookup by unguessable verification_code",
	{"certificates/service.go", "checkSealOffline"}:      "offline seal check for already-loaded certificate decision",

	// Public correspondence portal token lookup (SHA-256 token_hash).
	{"correspondence/service.go", "loadByToken"}:                     "public correspondence portal lookup by token_hash",
	{"correspondence/service.go", "GetPublicCorrespondence"}:         "public correspondence portal read after token_hash verification",
	{"correspondence/service.go", "GetPublicCertificateDownloadURL"}: "public correspondence certificate download after token_hash verification",

	// Public form invitation flow (SHA-256 token_hash binds invitation to a single organisation).
	{"forms/service.go", "resolveUsableInvitation"}:  "public form lookup by token_hash",
	{"forms/service.go", "GetPublicForm"}:            "public form invitation opened transition after token_hash lookup",
	{"forms/service.go", "SavePublicDraft"}:          "public form draft save scoped to invitation.OrganisationID",
	{"forms/service.go", "RequestPublicFileUpload"}:  "public form evidence insert scoped to invitation.OrganisationID",
	{"forms/service.go", "CompletePublicFileUpload"}: "public form evidence completion scoped to invitation.OrganisationID",
	{"forms/service.go", "SubmitPublicResponse"}:     "public form submission scoped to invitation.OrganisationID",

	// Platform-operator administration (cross-tenant feature flags, org status, break-glass workflow).
	{"governance/admin.go", "ListOperatorFeatureFlags"}:        "platform-operator global + per-org feature flag listing",
	{"governance/admin.go", "handleSetFeatureFlag"}:            "platform-operator feature flag update (global or per-org)",
	{"governance/admin.go", "handleDeleteFeatureFlag"}:         "platform-operator feature flag deletion",
	{"governance/admin.go", "handleSetOrganisationStatus"}:     "platform-operator organisation status transition",
	{"governance/break_glass.go", "ListOwnBreakGlassRequests"}: "platform-operator own break-glass request listing",
	{"governance/break_glass.go", "handleRequestBreakGlass"}:   "platform-operator break-glass request creation",
	{"governance/break_glass.go", "handleActivateBreakGlass"}:  "platform-operator break-glass activation by request ID",
	{"governance/break_glass.go", "resolveBreakGlassContext"}:  "break-glass middleware grant resolution & expiry",
	{"governance/audit_log.go", "selectAuditRows"}:             "helper receiving TenantScope and org-scoped whereClause from callers",

	// API key & SCIM bearer token authentication and SCIM provisioning.
	{"integrations/apikeys.go", "ResolveAPIKey"}:      "API key auth lookup by SHA-256 key_hash and last_used_at stamp",
	{"integrations/scim.go", "authenticateSCIM"}:      "SCIM bearer token auth lookup by SHA-256 token_hash and last_used_at stamp",
	{"integrations/scim.go", "handleSCIMPostUsers"}:   "SCIM user provisioning updates membership ID resolved within path org",
	{"integrations/scim.go", "handleSCIMPatchUsers"}:  "SCIM user patch updates membership ID resolved within path org",
	{"integrations/scim.go", "handleSCIMDeleteUsers"}: "SCIM user deprovisioning revokes membership ID resolved within path org",

	// Public join/invitation flows and authenticated user's own organisation selector.
	{"outlook/handler.go", "lookupConnectionBySubscriptionID"}:   "unauthenticated Graph webhook lookup by subscription_id followed by constant-time SHA-256 clientState verification",
	{"pagedata/handler.go", "listMembershipsForUser"}:            "lists authenticated user's own active memberships for org switcher",
	{"pagedata/handler.go", "hasUnavailableMembership"}:          "checks if authenticated user belongs to a suspended/closed organisation",
	{"pagedata/public_auth.go", "handleJoinInvitation"}:          "public join invitation lookup & expiry by token_hash",
	{"tenancy/memberships.go", "loadAssignableRole"}:             "loads role by ID and enforces IsRoleAssignableToOrganisation(orgID)",
	{"tenancy/memberships.go", "handleAddMember"}:                "reactivates membership ID already resolved with organisation_id = $1",
	{"tenancy/memberships.go", "resolvePendingInvitation"}:       "invitation lookup & expiry by SHA-256 token_hash",
	{"tenancy/memberships.go", "handleAcceptInvitation"}:         "invitation acceptance by verified token_hash and membership ID",
	{"tenancy/organisations.go", "handleListOrganisations"}:      "lists authenticated user's own active memberships across orgs",
	{"tenancy/organisations.go", "handleSetActiveOrganisation"}:  "verifies user membership before switching active organisation",
	{"tenancy/organisations.go", "handleStartPublicApplication"}: "public application start for org with public_applications_open=true",
	{"tenancy/keys.go", "markKeyUnavailable"}:                    "KMS health check helper scoped by rec.OrganisationID",
}

var (
	sqlTableRefRE = regexp.MustCompile(`(?i)\b(?:FROM|JOIN|INTO|UPDATE)\s+([a-z_][a-z0-9_]*)\b`)
	sqlMethods    = map[string]bool{
		"Query":    true,
		"QueryRow": true,
		"Exec":     true,
		"Begin":    true,
		"BeginTx":  true,
	}
	tenantScopeSignals = map[string]bool{
		"ScopeFromContext":       true,
		"ScopeFor":               true,
		"RequireTenantContext":   true,
		"GetTenantContext":       true,
		"requireWritableScope":   true,
		"requirePerm":            true,
		"requireAnyPerm":         true,
		"requireStaff":           true,
		"requireStaffImporter":   true,
		"requireAuthenticated":   true,
		"requireOperator":        true,
		"requireTenantContext":   true,
		"requireAuditPermission": true,
		"requireOrgScope":        true,
	}
)

type scopeViolation struct {
	file   string
	line   int
	fn     string
	reason string
}

func (v scopeViolation) String() string {
	return fmt.Sprintf("%s:%d (%s): %s", v.file, v.line, v.fn, v.reason)
}

func analyzeDomainFile(fset *token.FileSet, relFile string, file *ast.File, pkgConsts map[string]string, allowlist map[allowlistKey]string, matchedAllow map[allowlistKey]bool) []scopeViolation {
	var violations []scopeViolation

	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		fnName := fn.Name.Name
		key := allowlistKey{file: relFile, fn: fnName}
		allowed := allowlist[key] != ""

		// Collect function-level tenant scope signals and local SQL string variables.
		hasTenantScope := funcHasTenantScope(fn)
		localSQL := collectLocalStrings(fn.Body, pkgConsts)

		var fnViolations []scopeViolation
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || !sqlMethods[sel.Sel.Name] {
				return true
			}
			// Ignore non-DB calls such as r.URL.Query() or url.Values.
			if sel.Sel.Name == "Query" && len(call.Args) < 2 {
				return true
			}
			if (sel.Sel.Name == "QueryRow" || sel.Sel.Name == "Exec") && len(call.Args) < 2 {
				return true
			}

			method := sel.Sel.Name
			rawPool := isRawPoolExpr(sel.X)
			line := fset.Position(call.Pos()).Line

			if method == "Begin" || method == "BeginTx" {
				if rawPool && !hasTenantScope && funcTouchesTenantTables(fn.Body, localSQL, pkgConsts) {
					fnViolations = append(fnViolations, scopeViolation{
						file:   relFile,
						line:   line,
						fn:     fnName,
						reason: fmt.Sprintf("raw pool.%s in function touching tenant tables without tenant scope/context", method),
					})
				}
				return true
			}

			// Extract SQL string fragments from the SQL argument (call.Args[1]).
			sqlText := extractSQLText(call.Args[1], localSQL, pkgConsts)
			tables := matchedTenantTables(sqlText)
			if len(tables) == 0 {
				return true
			}

			// Rule 1: Every SQL statement touching a tenant-scoped table must enforce
			// organisation_id in its WHERE/ON predicate or INSERT column list.
			if !sqlEnforcesOrgID(sqlText) {
				fnViolations = append(fnViolations, scopeViolation{
					file:   relFile,
					line:   line,
					fn:     fnName,
					reason: fmt.Sprintf("SQL %s on tenant table(s) [%s] lacks organisation_id filter in WHERE/ON/INSERT", method, strings.Join(tables, ", ")),
				})
			}

			// Rule 2: Raw pool access on tenant tables must occur inside a function
			// that has established tenant scope/context (or be explicitly allowlisted).
			if rawPool && !hasTenantScope {
				fnViolations = append(fnViolations, scopeViolation{
					file:   relFile,
					line:   line,
					fn:     fnName,
					reason: fmt.Sprintf("raw pool.%s on tenant table(s) [%s] without ScopeFromContext/ScopeFor/RequireTenantContext", method, strings.Join(tables, ", ")),
				})
			}

			return true
		})

		if len(fnViolations) > 0 {
			if allowed {
				if matchedAllow != nil {
					matchedAllow[key] = true
				}
				continue
			}
			violations = append(violations, fnViolations...)
		}
	}

	return violations
}

func funcHasTenantScope(fn *ast.FuncDecl) bool {
	// Check parameters for *db.TenantScope, *db.TenantContext, or explicit orgID string.
	if fn.Type != nil && fn.Type.Params != nil {
		for _, field := range fn.Type.Params.List {
			typeStr := exprTypeString(field.Type)
			if strings.Contains(typeStr, "TenantScope") || strings.Contains(typeStr, "TenantContext") {
				return true
			}
			for _, name := range field.Names {
				low := strings.ToLower(name.Name)
				if low == "orgid" || low == "organisationid" || low == "scope" || low == "tc" {
					return true
				}
			}
		}
	}

	found := false
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if found {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch fun := call.Fun.(type) {
		case *ast.Ident:
			if tenantScopeSignals[fun.Name] {
				found = true
			}
		case *ast.SelectorExpr:
			if tenantScopeSignals[fun.Sel.Name] {
				found = true
			}
		}
		return !found
	})
	return found
}

func exprTypeString(expr ast.Expr) string {
	switch t := expr.(type) {
	case *ast.Ident:
		return t.Name
	case *ast.StarExpr:
		return "*" + exprTypeString(t.X)
	case *ast.SelectorExpr:
		return exprTypeString(t.X) + "." + t.Sel.Name
	default:
		return ""
	}
}

func isRawPoolExpr(expr ast.Expr) bool {
	switch e := expr.(type) {
	case *ast.Ident:
		low := strings.ToLower(e.Name)
		return low == "pool" || low == "dbpool"
	case *ast.SelectorExpr:
		low := strings.ToLower(e.Sel.Name)
		return low == "pool" || low == "dbpool"
	default:
		return false
	}
}

func collectPackageStrings(files []*ast.File) map[string]string {
	out := make(map[string]string)
	for _, f := range files {
		for _, decl := range f.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || (gen.Tok != token.CONST && gen.Tok != token.VAR) {
				continue
			}
			for _, spec := range gen.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, name := range vs.Names {
					if i < len(vs.Values) {
						if s := extractStringExpr(vs.Values[i], nil, out); s != "" {
							out[name.Name] = s
						}
					}
				}
			}
		}
	}
	return out
}

func collectLocalStrings(body *ast.BlockStmt, pkgConsts map[string]string) map[string]string {
	locals := make(map[string]string)
	appendLocal := func(name, val string) {
		if val == "" {
			return
		}
		if prev := locals[name]; prev != "" {
			locals[name] = prev + " " + val
		} else {
			locals[name] = val
		}
	}

	ast.Inspect(body, func(n ast.Node) bool {
		switch stmt := n.(type) {
		case *ast.AssignStmt:
			for i, lhs := range stmt.Lhs {
				ident, ok := lhs.(*ast.Ident)
				if !ok || i >= len(stmt.Rhs) {
					continue
				}
				val := extractStringExpr(stmt.Rhs[i], locals, pkgConsts)
				appendLocal(ident.Name, val)
			}
		case *ast.ValueSpec:
			for i, name := range stmt.Names {
				if i < len(stmt.Values) {
					val := extractStringExpr(stmt.Values[i], locals, pkgConsts)
					appendLocal(name.Name, val)
				}
			}
		case *ast.CallExpr:
			// Capture strings.Builder WriteString calls (`b.WriteString("...")`).
			sel, ok := stmt.Fun.(*ast.SelectorExpr)
			if ok && sel.Sel.Name == "WriteString" && len(stmt.Args) == 1 {
				if ident, ok := sel.X.(*ast.Ident); ok {
					val := extractStringExpr(stmt.Args[0], locals, pkgConsts)
					appendLocal(ident.Name, val)
				}
			}
		}
		return true
	})
	return locals
}

func extractSQLText(expr ast.Expr, locals, pkgConsts map[string]string) string {
	return extractStringExpr(expr, locals, pkgConsts)
}

func extractStringExpr(expr ast.Expr, locals, pkgConsts map[string]string) string {
	if expr == nil {
		return ""
	}
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind == token.STRING {
			if unq, err := strconv.Unquote(e.Value); err == nil {
				return unq
			}
		}
	case *ast.Ident:
		if locals != nil {
			if v, ok := locals[e.Name]; ok {
				return v
			}
		}
		if pkgConsts != nil {
			if v, ok := pkgConsts[e.Name]; ok {
				return v
			}
		}
	case *ast.BinaryExpr:
		if e.Op == token.ADD {
			return extractStringExpr(e.X, locals, pkgConsts) + " " + extractStringExpr(e.Y, locals, pkgConsts)
		}
	case *ast.ParenExpr:
		return extractStringExpr(e.X, locals, pkgConsts)
	case *ast.CompositeLit:
		var parts []string
		for _, elt := range e.Elts {
			if s := extractStringExpr(elt, locals, pkgConsts); s != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, " ")
	case *ast.CallExpr:
		// Handle append(slice, "..."), fmt.Sprintf("...", ...), strings.Join(slice, " AND "), b.String().
		if ident, ok := e.Fun.(*ast.Ident); ok && ident.Name == "append" {
			var parts []string
			for _, arg := range e.Args {
				if s := extractStringExpr(arg, locals, pkgConsts); s != "" {
					parts = append(parts, s)
				}
			}
			return strings.Join(parts, " ")
		}
		if sel, ok := e.Fun.(*ast.SelectorExpr); ok {
			if sel.Sel.Name == "String" && len(e.Args) == 0 {
				return extractStringExpr(sel.X, locals, pkgConsts)
			}
			if sel.Sel.Name == "Sprintf" || sel.Sel.Name == "Join" {
				var parts []string
				for _, arg := range e.Args {
					if s := extractStringExpr(arg, locals, pkgConsts); s != "" {
						parts = append(parts, s)
					}
				}
				return strings.Join(parts, " ")
			}
		}
	}
	return ""
}

func matchedTenantTables(sqlText string) []string {
	matches := sqlTableRefRE.FindAllStringSubmatch(sqlText, -1)
	if len(matches) == 0 {
		return nil
	}
	seen := make(map[string]bool)
	var out []string
	for _, m := range matches {
		tbl := strings.ToLower(m[1])
		if tenantScopedTables[tbl] && !seen[tbl] {
			seen[tbl] = true
			out = append(out, tbl)
		}
	}
	sort.Strings(out)
	return out
}

func funcTouchesTenantTables(body *ast.BlockStmt, locals, pkgConsts map[string]string) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || !sqlMethods[sel.Sel.Name] || len(call.Args) < 2 {
			return true
		}
		if len(matchedTenantTables(extractSQLText(call.Args[1], locals, pkgConsts))) > 0 {
			found = true
		}
		return !found
	})
	return found
}

// sqlEnforcesOrgID checks that an INSERT specifies organisation_id, or that a
// SELECT/UPDATE/DELETE references organisation_id in a WHERE or JOIN ON clause
// (not merely in the projected SELECT column list).
func sqlEnforcesOrgID(sqlText string) bool {
	norm := strings.ToLower(strings.Join(strings.Fields(sqlText), " "))
	if norm == "" {
		return false
	}
	if strings.HasPrefix(norm, "insert ") {
		return strings.Contains(norm, "organisation_id")
	}
	// CTEs may begin with `with ... insert into ...` or `with ... where ...`.
	if idx := strings.Index(norm, " where "); idx >= 0 && strings.Contains(norm[idx:], "organisation_id") {
		return true
	}
	if idx := strings.Index(norm, " on "); idx >= 0 && strings.Contains(norm[idx:], "organisation_id") {
		return true
	}
	if strings.Contains(norm, "insert into ") && strings.Contains(norm, "organisation_id") {
		return true
	}
	return false
}

func TestDomainScopeGuardStaticAnalysis(t *testing.T) {
	domainsRoot, err := filepath.Abs(filepath.Join("..", "domains"))
	if err != nil {
		t.Fatalf("resolve domains root: %v", err)
	}

	// Group non-test Go files by directory (package) so package-level SQL constants resolve cleanly.
	pkgFiles := make(map[string][]string)
	err = filepath.WalkDir(domainsRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		dir := filepath.Dir(path)
		pkgFiles[dir] = append(pkgFiles[dir], path)
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", domainsRoot, err)
	}
	if len(pkgFiles) == 0 {
		t.Fatalf("found no domain Go files under %s", domainsRoot)
	}

	fset := token.NewFileSet()
	matchedAllow := make(map[allowlistKey]bool)
	existingFuncs := make(map[allowlistKey]bool)
	var allViolations []scopeViolation

	dirs := make([]string, 0, len(pkgFiles))
	for d := range pkgFiles {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)

	for _, dir := range dirs {
		paths := pkgFiles[dir]
		sort.Strings(paths)

		parsed := make([]*ast.File, 0, len(paths))
		relPaths := make([]string, 0, len(paths))
		for _, p := range paths {
			af, err := parser.ParseFile(fset, p, nil, 0)
			if err != nil {
				t.Fatalf("parse %s: %v", p, err)
			}
			rel, err := filepath.Rel(domainsRoot, p)
			if err != nil {
				t.Fatalf("rel %s: %v", p, err)
			}
			rel = filepath.ToSlash(rel)
			parsed = append(parsed, af)
			relPaths = append(relPaths, rel)

			for _, decl := range af.Decls {
				if fn, ok := decl.(*ast.FuncDecl); ok {
					existingFuncs[allowlistKey{file: rel, fn: fn.Name.Name}] = true
				}
			}
		}

		pkgConsts := collectPackageStrings(parsed)
		for i, af := range parsed {
			vs := analyzeDomainFile(fset, relPaths[i], af, pkgConsts, scopeGuardAllowlist, matchedAllow)
			allViolations = append(allViolations, vs...)
		}
	}

	if len(allViolations) > 0 {
		var b strings.Builder
		b.WriteString("unguarded tenant-table queries detected in backend/internal/domains:\n")
		for _, v := range allViolations {
			b.WriteString("  - ")
			b.WriteString(v.String())
			b.WriteByte('\n')
		}
		t.Fatal(b.String())
	}

	// Ensure every allowlist entry is both live and strictly needed so the allowlist stays minimal.
	for key := range scopeGuardAllowlist {
		if !existingFuncs[key] {
			t.Errorf("stale scopeGuardAllowlist entry: %s:%s no longer exists", key.file, key.fn)
		} else if !matchedAllow[key] {
			t.Errorf("unnecessary scopeGuardAllowlist entry: %s:%s passed without allowlist", key.file, key.fn)
		}
	}
}

// TestScopeGuardDetectsUnguardedQueries verifies the AST guard itself catches
// real tenant isolation regressions rather than silently passing.
func TestScopeGuardDetectsUnguardedQueries(t *testing.T) {
	cases := []struct {
		name           string
		src            string
		wantViolations int
	}{
		{
			name: "raw_pool_without_org_id_or_scope",
			src: `package sample
import "context"
func (h *H) BadRead(ctx context.Context, id string) {
	_ = h.pool.QueryRow(ctx, "SELECT id FROM applications WHERE id = $1", id)
}`,
			wantViolations: 2, // missing organisation_id AND raw pool without tenant scope
		},
		{
			name: "scoped_query_missing_org_id_in_where",
			src: `package sample
import "context"
func (h *H) BadScoped(ctx context.Context, id string) {
	scope, _ := db.ScopeFromContext(ctx, h.pool)
	_ = scope.QueryRow(ctx, "SELECT id, organisation_id FROM certificates WHERE id = $1", id)
}`,
			wantViolations: 1, // organisation_id only in SELECT list, not WHERE
		},
		{
			name: "scoped_delete_missing_org_id",
			src: `package sample
import "context"
func (h *H) BadDelete(ctx context.Context, id string) {
	scope, _ := db.ScopeFromContext(ctx, h.pool)
	_, _ = scope.Exec(ctx, "DELETE FROM evidence WHERE id = $1", id)
}`,
			wantViolations: 1,
		},
		{
			name: "properly_scoped_query_passes",
			src: `package sample
import "context"
func (h *H) GoodRead(ctx context.Context, id string) {
	scope, _ := db.ScopeFromContext(ctx, h.pool)
	_ = scope.QueryRow(ctx, "SELECT id FROM applications WHERE organisation_id = $1 AND id = $2", scope.OrgID, id)
}`,
			wantViolations: 0,
		},
		{
			name: "non_tenant_table_passes",
			src: `package sample
import "context"
func (h *H) HealthCheck(ctx context.Context) {
	_ = h.pool.QueryRow(ctx, "SELECT 1")
}`,
			wantViolations: 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fset := token.NewFileSet()
			af, err := parser.ParseFile(fset, "sample.go", tc.src, 0)
			if err != nil {
				t.Fatalf("parse synthetic source: %v", err)
			}
			vs := analyzeDomainFile(fset, "sample/sample.go", af, nil, nil, nil)
			if len(vs) != tc.wantViolations {
				t.Fatalf("got %d violations %v, want %d", len(vs), vs, tc.wantViolations)
			}
		})
	}
}
