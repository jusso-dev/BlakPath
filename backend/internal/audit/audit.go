package audit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jusso-dev/BlakPath/backend/internal/db"
)

// Audit result constants matching the Postgres audit_result enum.
const (
	ResultSuccess = "success"
	ResultFailure = "failure"
	ResultDenied  = "denied"
)

// RedactedPlaceholder replaces any allowlisted metadata key that matches the
// forbidden key denylist so reviewers can see a value existed but was withheld.
const RedactedPlaceholder = "[REDACTED]"

// MaxMetaStringLength is the maximum rune length of any metadata string value.
const MaxMetaStringLength = 2048

// isoMillisLayout matches JavaScript Date.prototype.toISOString() exactly.
const isoMillisLayout = "2006-01-02T15:04:05.000Z"

// ForbiddenKeyFragments is the hard case-insensitive substring denylist layered
// beneath metadata allowlists (matching src/domains/audit/hash.ts).
var ForbiddenKeyFragments = []string{
	"password",
	"secret",
	"token",
	"totp",
	"otp",
	"seed",
	"recovery",
	"backupcode",
	"backup_code",
	"privatekey",
	"private_key",
	"credential",
	"ssn",
	"documentcontent",
	"document_content",
	"filecontent",
	"file_content",
	"rawanswer",
	"raw_answer",
	"answers",
	"apikey",
	"api_key",
	"name",
	"email",
	"phone",
	"note",
	"filename",
	"file_name",
}

var (
	codedAuditReasonPattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*(\.[A-Za-z0-9_]+)*(?::[A-Za-z0-9_-]{1,128})?$`)
	reasonCodeOnlyPattern   = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*(\.[A-Za-z0-9_]+)*$`)
	reasonRecordIDPattern   = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
)

// MetaInput pairs untrusted metadata with its explicit top-level allowlist.
type MetaInput struct {
	Data  map[string]any
	Allow []string
}

// EventInput specifies an audit event to append via RecordAudit.
// Pointer fields allow distinguishing "omitted" (inherit from TenantContext)
// from an explicit value or nil override.
type EventInput struct {
	Action       string
	ResourceType string
	ResourceID   *string
	Result       string
	Reason       *string

	// PlatformEvent forces organisation_id = NULL even if a TenantContext is
	// active in ctx.
	PlatformEvent bool

	// Optional explicit overrides; when nil, values are resolved from
	// db.GetTenantContext(ctx).
	OrganisationID *string
	ActorUserID    *string
	ActingRole     *string
	SessionID      *string
	IPAddress      *string
	UserAgent      *string
	CorrelationID  *string
	RequestID      *string

	Before *MetaInput
	After  *MetaInput
}

// HashableAuditEvent contains the exact 17 event fields (plus prevHash = 18
// canonical keys) committed to the SHA-256 chain digest.
type HashableAuditEvent struct {
	ID             string
	OrganisationID *string
	Timestamp      string
	ActorUserID    *string
	ActingRole     *string
	SessionID      *string
	Action         string
	ResourceType   string
	ResourceID     *string
	Result         string
	Reason         *string
	IPAddress      *string
	UserAgent      *string
	CorrelationID  *string
	RequestID      *string
	BeforeMeta     map[string]any
	AfterMeta      map[string]any
}

// RecordedAuditEvent is returned after appending a hashed event to audit_events.
type RecordedAuditEvent struct {
	ID             string
	OrganisationID *string
	Hash           string
	PrevHash       *string
	Timestamp      time.Time
}

// IsForbiddenAuditKey reports whether key matches any forbidden fragment
// (case-insensitive substring match).
func IsForbiddenAuditKey(key string) bool {
	lower := strings.ToLower(key)
	for _, frag := range ForbiddenKeyFragments {
		if strings.Contains(lower, frag) {
			return true
		}
	}
	return false
}

// IsCodedAuditReason reports whether reason matches the coded reason format
// (`code` or `code:recordId`, no spaces or free text).
func IsCodedAuditReason(reason string) bool {
	return codedAuditReasonPattern.MatchString(reason)
}

// AuditReason constructs a validated coded reason string.
func AuditReason(code, recordID string) (string, error) {
	if !reasonCodeOnlyPattern.MatchString(code) {
		return "", errors.New("audit reason code must be a dotted identifier")
	}
	if recordID == "" {
		return code, nil
	}
	if !reasonRecordIDPattern.MatchString(recordID) {
		return "", errors.New("audit reason reference must be an id")
	}
	return code + ":" + recordID, nil
}

// AssertCodedAuditReason accepts nil/empty (returning nil) or a valid coded
// reason. It never echoes rejected input in its error message.
func AssertCodedAuditReason(reason *string) (*string, error) {
	if reason == nil || *reason == "" {
		return nil, nil
	}
	if !IsCodedAuditReason(*reason) {
		return nil, errors.New("audit reason must be a coded value, not free text")
	}
	v := *reason
	return &v, nil
}

// RedactMeta filters source to keys in allowlist, replacing any forbidden key
// (top-level or nested) with "[REDACTED]" and truncating oversized strings.
func RedactMeta(source map[string]any, allowlist []string) map[string]any {
	if source == nil {
		return nil
	}
	allowed := make(map[string]struct{}, len(allowlist))
	for _, k := range allowlist {
		allowed[k] = struct{}{}
	}
	keys := make([]string, 0, len(source))
	for k := range source {
		if _, ok := allowed[k]; ok {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)

	out := make(map[string]any, len(keys))
	for _, k := range keys {
		if IsForbiddenAuditKey(k) {
			out[k] = RedactedPlaceholder
			continue
		}
		out[k] = sanitiseValue(source[k])
	}
	return out
}

func sanitiseValue(v any) any {
	if v == nil {
		return nil
	}
	switch val := v.(type) {
	case string:
		if utf8.RuneCountInString(val) > MaxMetaStringLength {
			runes := []rune(val)
			return string(runes[:MaxMetaStringLength]) + "…"
		}
		return val
	case bool:
		return val
	case int:
		return val
	case int8:
		return int(val)
	case int16:
		return int(val)
	case int32:
		return int(val)
	case int64:
		return val
	case uint:
		return val
	case uint8:
		return uint(val)
	case uint16:
		return uint(val)
	case uint32:
		return uint(val)
	case uint64:
		return val
	case float32:
		f := float64(val)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return nil
		}
		return f
	case float64:
		if math.IsNaN(val) || math.IsInf(val, 0) {
			return nil
		}
		return val
	case json.Number:
		return val
	case time.Time:
		return ToISOTimestamp(val)
	case *time.Time:
		if val == nil {
			return nil
		}
		return ToISOTimestamp(*val)
	case *string:
		if val == nil {
			return nil
		}
		return sanitiseValue(*val)
	case []any:
		res := make([]any, len(val))
		for i, item := range val {
			res[i] = sanitiseValue(item)
		}
		return res
	case []string:
		res := make([]any, len(val))
		for i, item := range val {
			res[i] = sanitiseValue(item)
		}
		return res
	case map[string]any:
		res := make(map[string]any, len(val))
		for k, item := range val {
			if IsForbiddenAuditKey(k) {
				res[k] = RedactedPlaceholder
			} else {
				res[k] = sanitiseValue(item)
			}
		}
		return res
	default:
		rv := reflect.ValueOf(v)
		switch rv.Kind() {
		case reflect.Ptr:
			if rv.IsNil() {
				return nil
			}
			return sanitiseValue(rv.Elem().Interface())
		case reflect.Slice, reflect.Array:
			n := rv.Len()
			res := make([]any, n)
			for i := 0; i < n; i++ {
				res[i] = sanitiseValue(rv.Index(i).Interface())
			}
			return res
		case reflect.Map:
			if rv.Type().Key().Kind() == reflect.String {
				res := make(map[string]any, rv.Len())
				iter := rv.MapRange()
				for iter.Next() {
					k := iter.Key().String()
					if IsForbiddenAuditKey(k) {
						res[k] = RedactedPlaceholder
					} else {
						res[k] = sanitiseValue(iter.Value().Interface())
					}
				}
				return res
			}
		}
		return nil
	}
}

// StampBreakGlassMeta stamps breakGlass=true and breakGlassRequestId onto
// afterMeta when breakGlassID is non-empty. Must run after RedactMeta so a
// caller's allowlist cannot drop the marker.
func StampBreakGlassMeta(afterMeta map[string]any, breakGlassID string) map[string]any {
	if breakGlassID == "" {
		return afterMeta
	}
	out := make(map[string]any, len(afterMeta)+2)
	for k, v := range afterMeta {
		out[k] = v
	}
	out["breakGlass"] = true
	out["breakGlassRequestId"] = breakGlassID
	return out
}

// ToISOTimestamp formats t in UTC millisecond ISO-8601 form matching JS
// Date.prototype.toISOString() (`2006-01-02T15:04:05.000Z`).
func ToISOTimestamp(t time.Time) string {
	return t.UTC().Truncate(time.Millisecond).Format(isoMillisLayout)
}

// ChainLockKey derives the signed 64-bit Postgres advisory lock key for an
// audit chain: big-endian int64 of the first 8 bytes of
// sha256("blakpath.audit.chain:" + orgOrPlatform).
func ChainLockKey(organisationID *string) int64 {
	org := "__platform__"
	if organisationID != nil && *organisationID != "" {
		org = *organisationID
	}
	sum := sha256.Sum256([]byte("blakpath.audit.chain:" + org))
	return int64(binary.BigEndian.Uint64(sum[:8]))
}

// Canonicalise deterministically serialises a JSON-compatible value with
// lexicographically sorted object keys and without HTML escaping, matching
// Node.js JSON.stringify byte-for-byte.
func Canonicalise(v any) (string, error) {
	var buf bytes.Buffer
	if err := writeCanonical(&buf, v); err != nil {
		return "", err
	}
	return buf.String(), nil
}

func encodeJSONString(buf *bytes.Buffer, s string) error {
	var tmp bytes.Buffer
	enc := json.NewEncoder(&tmp)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		return err
	}
	b := tmp.Bytes()
	// json.Encoder appends a trailing '\n'.
	if len(b) > 0 && b[len(b)-1] == '\n' {
		b = b[:len(b)-1]
	}
	buf.Write(b)
	return nil
}

func writeCanonical(buf *bytes.Buffer, v any) error {
	if v == nil {
		buf.WriteString("null")
		return nil
	}
	switch val := v.(type) {
	case string:
		return encodeJSONString(buf, val)
	case *string:
		if val == nil {
			buf.WriteString("null")
			return nil
		}
		return encodeJSONString(buf, *val)
	case bool:
		if val {
			buf.WriteString("true")
		} else {
			buf.WriteString("false")
		}
		return nil
	case int:
		buf.WriteString(strconv.Itoa(val))
		return nil
	case int64:
		buf.WriteString(strconv.FormatInt(val, 10))
		return nil
	case int32:
		buf.WriteString(strconv.FormatInt(int64(val), 10))
		return nil
	case uint:
		buf.WriteString(strconv.FormatUint(uint64(val), 10))
		return nil
	case uint64:
		buf.WriteString(strconv.FormatUint(val, 10))
		return nil
	case float64:
		if math.IsNaN(val) || math.IsInf(val, 0) {
			buf.WriteString("null")
			return nil
		}
		// Match JS JSON.stringify(-0) => "0".
		if val == 0 {
			buf.WriteByte('0')
			return nil
		}
		b, err := json.Marshal(val)
		if err != nil {
			return err
		}
		buf.Write(b)
		return nil
	case float32:
		return writeCanonical(buf, float64(val))
	case json.Number:
		s := val.String()
		if s == "" {
			buf.WriteString("null")
			return nil
		}
		// Normalize via float64 when possible to match JSON.stringify formatting
		// while preserving exact integers.
		if i, err := val.Int64(); err == nil {
			buf.WriteString(strconv.FormatInt(i, 10))
			return nil
		}
		if f, err := val.Float64(); err == nil {
			return writeCanonical(buf, f)
		}
		buf.WriteString(s)
		return nil
	case []any:
		buf.WriteByte('[')
		for i, item := range val {
			if i > 0 {
				buf.WriteByte(',')
			}
			if err := writeCanonical(buf, item); err != nil {
				return err
			}
		}
		buf.WriteByte(']')
		return nil
	case map[string]any:
		if val == nil {
			buf.WriteString("null")
			return nil
		}
		keys := make([]string, 0, len(val))
		for k := range val {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		buf.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				buf.WriteByte(',')
			}
			if err := encodeJSONString(buf, k); err != nil {
				return err
			}
			buf.WriteByte(':')
			if err := writeCanonical(buf, val[k]); err != nil {
				return err
			}
		}
		buf.WriteByte('}')
		return nil
	default:
		rv := reflect.ValueOf(v)
		if rv.Kind() == reflect.Ptr && rv.IsNil() {
			buf.WriteString("null")
			return nil
		}
		return fmt.Errorf("unsupported canonical JSON type %T", v)
	}
}

// CanonicalEventPayload builds the exact 18-key sorted canonical JSON payload
// hashed for each audit event (matching src/domains/audit/hash.ts).
func CanonicalEventPayload(prevHash *string, ev HashableAuditEvent) (string, error) {
	var beforeVal any
	if ev.BeforeMeta != nil {
		beforeVal = ev.BeforeMeta
	}
	var afterVal any
	if ev.AfterMeta != nil {
		afterVal = ev.AfterMeta
	}
	payload := map[string]any{
		"actingRole":     strPtrOrNil(ev.ActingRole),
		"action":         ev.Action,
		"actorUserId":    strPtrOrNil(ev.ActorUserID),
		"afterMeta":      afterVal,
		"beforeMeta":     beforeVal,
		"correlationId":  strPtrOrNil(ev.CorrelationID),
		"id":             ev.ID,
		"ipAddress":      strPtrOrNil(ev.IPAddress),
		"organisationId": strPtrOrNil(ev.OrganisationID),
		"prevHash":       strPtrOrNil(prevHash),
		"reason":         strPtrOrNil(ev.Reason),
		"requestId":      strPtrOrNil(ev.RequestID),
		"resourceId":     strPtrOrNil(ev.ResourceID),
		"resourceType":   ev.ResourceType,
		"result":         ev.Result,
		"sessionId":      strPtrOrNil(ev.SessionID),
		"timestamp":      ev.Timestamp,
		"userAgent":      strPtrOrNil(ev.UserAgent),
	}
	return Canonicalise(payload)
}

// ComputeEventHash computes the lowercase hex SHA-256 digest over
// CanonicalEventPayload(prevHash, ev).
func ComputeEventHash(prevHash *string, ev HashableAuditEvent) (string, error) {
	canonical, err := CanonicalEventPayload(prevHash, ev)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(canonical))
	return hex.EncodeToString(sum[:]), nil
}

func strPtrOrNil(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

func optStrPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func resolvePtr(override *string, fallback string) *string {
	if override != nil {
		if *override == "" {
			return nil
		}
		v := *override
		return &v
	}
	return optStrPtr(fallback)
}

// TxOrPool accepts either a *pgxpool.Pool (opens a transaction) or an existing
// pgx.Tx (joins the caller's transaction so the audit commits/rolls back
// atomically with the business change).
type TxOrPool interface {
	db.DBTX
}

// RecordAudit appends an immutable, hash-chained audit event.
// txOrPool must be a pgx.Tx or a *pgxpool.Pool (or anything implementing Begin).
func RecordAudit(ctx context.Context, txOrPool TxOrPool, input EventInput) (*RecordedAuditEvent, error) {
	if txOrPool == nil {
		return nil, errors.New("audit: database handle is required")
	}
	if input.Action == "" {
		return nil, errors.New("audit: action is required")
	}
	if input.ResourceType == "" {
		return nil, errors.New("audit: resourceType is required")
	}
	switch input.Result {
	case ResultSuccess, ResultFailure, ResultDenied:
	default:
		return nil, errors.New("audit: result must be success, failure, or denied")
	}

	reason, err := AssertCodedAuditReason(input.Reason)
	if err != nil {
		return nil, err
	}

	tc, _ := db.GetTenantContext(ctx)

	var orgID *string
	if input.PlatformEvent {
		orgID = nil
	} else if input.OrganisationID != nil {
		if *input.OrganisationID != "" {
			v := *input.OrganisationID
			orgID = &v
		}
	} else if tc != nil && tc.OrganisationID != "" {
		v := tc.OrganisationID
		orgID = &v
	}

	var (
		tcUser, tcRole, tcSession, tcIP, tcUA, tcCorr, tcReq, tcBG string
	)
	if tc != nil {
		tcUser = tc.UserID
		tcRole = tc.ActingRole()
		tcSession = tc.SessionID
		tcIP = tc.IPAddress
		tcUA = tc.UserAgent
		tcCorr = tc.CorrelationID
		tcReq = tc.RequestID
		tcBG = tc.BreakGlassID
	}

	actorUserID := resolvePtr(input.ActorUserID, tcUser)
	actingRole := resolvePtr(input.ActingRole, tcRole)
	sessionID := resolvePtr(input.SessionID, tcSession)
	ipAddress := resolvePtr(input.IPAddress, tcIP)
	userAgent := resolvePtr(input.UserAgent, tcUA)
	correlationID := resolvePtr(input.CorrelationID, tcCorr)
	requestID := resolvePtr(input.RequestID, tcReq)
	resourceID := resolvePtr(input.ResourceID, "")

	var beforeMeta map[string]any
	if input.Before != nil {
		beforeMeta = RedactMeta(input.Before.Data, input.Before.Allow)
	}
	var afterMeta map[string]any
	if input.After != nil {
		afterMeta = RedactMeta(input.After.Data, input.After.Allow)
	}
	afterMeta = StampBreakGlassMeta(afterMeta, tcBG)

	var beforeJSON, afterJSON *string
	if beforeMeta != nil {
		s, err := Canonicalise(beforeMeta)
		if err != nil {
			return nil, fmt.Errorf("audit: encode before_meta: %w", err)
		}
		beforeJSON = &s
	}
	if afterMeta != nil {
		s, err := Canonicalise(afterMeta)
		if err != nil {
			return nil, fmt.Errorf("audit: encode after_meta: %w", err)
		}
		afterJSON = &s
	}

	lockKey := ChainLockKey(orgID)

	appendInTx := func(tx pgx.Tx) (*RecordedAuditEvent, error) {
		// Under NOBYPASSRLS / FORCE ROW LEVEL SECURITY, audit_events requires
		// transaction-local `app.org_id` to match organisation_id when non-NULL
		// (platform events with organisation_id IS NULL already satisfy the
		// nullable-org policy). Only bind when not already set in the caller's
		// transaction so a scoped tenant tx cannot be overwritten.
		if orgID != nil && *orgID != "" {
			if _, err := tx.Exec(ctx,
				`SELECT CASE WHEN NULLIF(current_setting('app.org_id', true), '') IS NULL THEN set_config('app.org_id', $1, true) END`,
				*orgID,
			); err != nil {
				return nil, fmt.Errorf("audit: bind tenant scope: %w", err)
			}
		}

		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", lockKey); err != nil {
			return nil, fmt.Errorf("audit: acquire chain lock: %w", err)
		}

		var dbNow time.Time
		if err := tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&dbNow); err != nil {
			return nil, fmt.Errorf("audit: read database clock: %w", err)
		}
		ts := dbNow.UTC().Truncate(time.Millisecond)

		var (
			prevHash *string
			tipTime  time.Time
			hasTip   bool
		)
		var tipRow pgx.Row
		if orgID == nil {
			tipRow = tx.QueryRow(ctx,
				`SELECT hash, timestamp FROM audit_events
				 WHERE organisation_id IS NULL
				 ORDER BY timestamp DESC, id DESC
				 LIMIT 1`,
			)
		} else {
			tipRow = tx.QueryRow(ctx,
				`SELECT hash, timestamp FROM audit_events
				 WHERE organisation_id = $1
				 ORDER BY timestamp DESC, id DESC
				 LIMIT 1`,
				*orgID,
			)
		}
		var tipHash string
		if err := tipRow.Scan(&tipHash, &tipTime); err == nil {
			prevHash = &tipHash
			hasTip = true
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("audit: read chain tip: %w", err)
		}

		if hasTip {
			tipMillis := tipTime.UTC().Truncate(time.Millisecond)
			if !ts.After(tipMillis) {
				ts = tipMillis.Add(time.Millisecond)
			}
		}

		id := db.NewUUIDv7()
		hashable := HashableAuditEvent{
			ID:             id,
			OrganisationID: orgID,
			Timestamp:      ToISOTimestamp(ts),
			ActorUserID:    actorUserID,
			ActingRole:     actingRole,
			SessionID:      sessionID,
			Action:         input.Action,
			ResourceType:   input.ResourceType,
			ResourceID:     resourceID,
			Result:         input.Result,
			Reason:         reason,
			IPAddress:      ipAddress,
			UserAgent:      userAgent,
			CorrelationID:  correlationID,
			RequestID:      requestID,
			BeforeMeta:     beforeMeta,
			AfterMeta:      afterMeta,
		}
		hash, err := ComputeEventHash(prevHash, hashable)
		if err != nil {
			return nil, fmt.Errorf("audit: compute hash: %w", err)
		}

		_, err = tx.Exec(ctx,
			`INSERT INTO audit_events (
				id, organisation_id, timestamp, actor_user_id, acting_role,
				session_id, action, resource_type, resource_id, result,
				reason, ip_address, user_agent, correlation_id, request_id,
				before_meta, after_meta, prev_hash, hash
			) VALUES (
				$1, $2, $3, $4, $5,
				$6, $7, $8, $9, $10,
				$11, $12, $13, $14, $15,
				$16, $17, $18, $19
			)`,
			id, orgID, ts, actorUserID, actingRole,
			sessionID, input.Action, input.ResourceType, resourceID, input.Result,
			reason, ipAddress, userAgent, correlationID, requestID,
			beforeJSON, afterJSON, prevHash, hash,
		)
		if err != nil {
			return nil, fmt.Errorf("audit: insert event: %w", err)
		}

		return &RecordedAuditEvent{
			ID:             id,
			OrganisationID: orgID,
			Hash:           hash,
			PrevHash:       prevHash,
			Timestamp:      ts,
		}, nil
	}

	if tx, ok := txOrPool.(pgx.Tx); ok {
		return appendInTx(tx)
	}

	type txBeginner interface {
		Begin(ctx context.Context) (pgx.Tx, error)
	}
	beginner, ok := txOrPool.(txBeginner)
	if !ok {
		return nil, fmt.Errorf("audit: unsupported database handle %T", txOrPool)
	}
	tx, err := beginner.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("audit: begin transaction: %w", err)
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()

	recorded, err := appendInTx(tx)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("audit: commit transaction: %w", err)
	}
	return recorded, nil
}

// RecordPlatformAudit records a platform-level (organisation_id IS NULL) audit event.
func RecordPlatformAudit(ctx context.Context, txOrPool TxOrPool, input EventInput) (*RecordedAuditEvent, error) {
	input.PlatformEvent = true
	input.OrganisationID = nil
	return RecordAudit(ctx, txOrPool, input)
}

// Ensure *pgxpool.Pool satisfies TxOrPool at compile time.
var _ TxOrPool = (*pgxpool.Pool)(nil)
