package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jusso-dev/BlakPath/backend/internal/db"
)

const (
	// TenantKeyPauseDelay is how long a paused tenant job waits before re-checking key custody.
	TenantKeyPauseDelay = 30 * time.Second
)

var (
	// ErrPayloadInvalid indicates a job payload violated the IDs-only schema.
	ErrPayloadInvalid = errors.New("worker: invalid job payload")
	// ErrOrgUnavailable indicates the job's organisation is missing or not operational.
	ErrOrgUnavailable = errors.New("worker: organisation unavailable")
	// ErrTenantKeyPaused indicates the tenant's CMK is non-active and the job must wait.
	ErrTenantKeyPaused = errors.New("worker: tenant encryption key paused")

	idFieldPattern = regexp.MustCompile(`^(organisationId|correlationId|cursor)$|^[A-Za-z]+Id$`)

	operationalOrgStatuses = map[string]struct{}{
		"draft":      {},
		"onboarding": {},
		"active":     {},
	}
)

// IsOrganisationOperational reports whether status permits tenant background work.
func IsOrganisationOperational(status string) bool {
	_, ok := operationalOrgStatuses[status]
	return ok
}

// IsPlatformAuditPayload reports whether a job on queue targets the platform
// (null organisation) audit chain using the `platform` sentinel + `platformChain: true`.
func IsPlatformAuditPayload(queue string, raw []byte) bool {
	if queue != QueueAuditVerify {
		return false
	}
	var p AuditVerifyPayload
	if err := json.Unmarshal(raw, &p); err != nil {
		return false
	}
	return p.PlatformChain && p.OrganisationID == PlatformChainID && strings.TrimSpace(p.CorrelationID) != ""
}

// IsExemptFromKeyGate reports whether queue + payload must bypass the tenant
// key custody gate. Crucially, `key-health` and platform `audit-verify` are
// exempt so `key-health` can never deadlock while probing a paused/restored key.
func IsExemptFromKeyGate(queue string, raw []byte) bool {
	switch queue {
	case QueueKeyHealth, QueueAuthEmail, QueueMalwareScanDLQ:
		return true
	case QueueAuditVerify:
		return IsPlatformAuditPayload(queue, raw)
	default:
		return false
	}
}

// ValidateTenantPayload enforces the IDs-only Redis payload invariant:
//   - Valid JSON object
//   - Non-empty string `organisationId` (UUID, or "platform" only for platform audit-verify)
//   - Non-empty string `correlationId`
//   - No PII fields (every key must be an ID, cursor, or tightly allowlisted enum)
func ValidateTenantPayload(queue string, raw []byte) error {
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return fmt.Errorf("%w: must be a JSON object", ErrPayloadInvalid)
	}

	isPlatformAudit := IsPlatformAuditPayload(queue, raw)

	orgRaw, ok := fields["organisationId"].(string)
	if !ok || strings.TrimSpace(orgRaw) == "" {
		return fmt.Errorf("%w: missing organisationId", ErrPayloadInvalid)
	}
	if !isPlatformAudit && !db.IsUUID(orgRaw) {
		return fmt.Errorf("%w: organisationId must be a UUID", ErrPayloadInvalid)
	}

	corrRaw, ok := fields["correlationId"].(string)
	if !ok || strings.TrimSpace(corrRaw) == "" {
		return fmt.Errorf("%w: missing correlationId", ErrPayloadInvalid)
	}

	for key, val := range fields {
		switch {
		case key == "platformChain" && queue == QueueAuditVerify:
			if _, ok := val.(bool); !ok {
				return fmt.Errorf("%w: platformChain must be boolean", ErrPayloadInvalid)
			}
			continue
		case key == "kind" && queue == QueueEmail:
			s, ok := val.(string)
			if !ok || (s != "membership" && s != "form") {
				return fmt.Errorf("%w: email invitation kind must be membership or form", ErrPayloadInvalid)
			}
			continue
		case key == "syncMode" && queue == QueueOutlookSync:
			s, ok := val.(string)
			if !ok {
				return fmt.Errorf("%w: outlook syncMode must be a string", ErrPayloadInvalid)
			}
			switch s {
			case "delta", "full", "webhook", "upsert", "delete":
			default:
				return fmt.Errorf("%w: outlook syncMode must be delta, full, webhook, upsert, or delete", ErrPayloadInvalid)
			}
			continue
		case key == "entityType" && queue == QueueOutlookSync:
			s, ok := val.(string)
			if !ok || (s != "calendar_event" && s != "meeting") {
				return fmt.Errorf("%w: outlook entityType must be calendar_event or meeting", ErrPayloadInvalid)
			}
			continue
		case idFieldPattern.MatchString(key):
			s, ok := val.(string)
			if !ok || strings.TrimSpace(s) == "" {
				return fmt.Errorf("%w: field %s must be a non-empty string", ErrPayloadInvalid, key)
			}
		default:
			return fmt.Errorf("%w: field %s is not an allowed id field", ErrPayloadInvalid, key)
		}
	}
	return nil
}

// ValidateAuthEmailPayload validates a password-reset job payload.
func ValidateAuthEmailPayload(p AuthEmailPayload) error {
	if p.Kind != "password-reset" ||
		strings.TrimSpace(p.To) == "" ||
		strings.TrimSpace(p.URL) == "" {
		return fmt.Errorf("%w: malformed auth-email payload", ErrPayloadInvalid)
	}
	return nil
}

// TenantJobGateAction describes the outcome of evaluating a tenant key row.
type TenantJobGateAction string

const (
	GateActionRun   TenantJobGateAction = "run"
	GateActionPause TenantJobGateAction = "pause"
)

// EvaluateTenantKeyStatus decides whether a job may run or must pause for key
// status. Nil/empty (pre-enrolment) and "active" run; any other status pauses.
func EvaluateTenantKeyStatus(status *string) TenantJobGateAction {
	if status == nil || *status == "" || *status == "active" {
		return GateActionRun
	}
	return GateActionPause
}

// OrgStatusLoader loads an organisation's status (returns "", false if not found).
type OrgStatusLoader func(ctx context.Context, orgID string) (status string, exists bool, err error)

// KeyStatusLoader loads an organisation's key status (returns nil if no row exists).
type KeyStatusLoader func(ctx context.Context, orgID string) (status *string, err error)

// PoolOrgStatusLoader reads organisations.status from Postgres.
func PoolOrgStatusLoader(pool *pgxpool.Pool) OrgStatusLoader {
	return func(ctx context.Context, orgID string) (string, bool, error) {
		if pool == nil {
			return "", false, errors.New("db pool unavailable")
		}
		var status string
		err := pool.QueryRow(ctx, `SELECT status FROM organisations WHERE id = $1 LIMIT 1`, orgID).Scan(&status)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", false, nil
		}
		if err != nil {
			return "", false, err
		}
		return status, true, nil
	}
}

// PoolKeyStatusLoader reads organisation_keys.status from Postgres.
func PoolKeyStatusLoader(pool *pgxpool.Pool) KeyStatusLoader {
	return func(ctx context.Context, orgID string) (*string, error) {
		if pool == nil {
			return nil, errors.New("db pool unavailable")
		}
		var status string
		err := pool.QueryRow(ctx, `SELECT status FROM organisation_keys WHERE organisation_id = $1 LIMIT 1`, orgID).Scan(&status)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		return &status, nil
	}
}

// PreProcessResult describes the outcome of the worker pre-processor gate.
type PreProcessResult struct {
	Allow          bool
	Drop           bool // true when job should be dropped (not retried)
	Pause          bool // true when tenant key is non-active and job should wait
	Reason         string
	OrganisationID string
	CorrelationID  string
	OrgStatus      string
}

// RunPreProcessorGates executes the three mandatory pre-processor gates:
//  1. IDs-only payload validation (never allowing PII in Redis)
//  2. Active organisation check (`draft|onboarding|active`), exempting platform audit-verify and auth-email
//  3. Tenant key custody gate, exempting `key-health`, `auth-email`, `malware-scan-dlq`, and platform `audit-verify`
func RunPreProcessorGates(
	ctx context.Context,
	queue string,
	raw []byte,
	loadOrg OrgStatusLoader,
	loadKey KeyStatusLoader,
) (PreProcessResult, error) {
	if queue == QueueAuthEmail {
		var p AuthEmailPayload
		if err := json.Unmarshal(raw, &p); err != nil || ValidateAuthEmailPayload(p) != nil {
			return PreProcessResult{Drop: true, Reason: "payload_invalid"}, nil
		}
		return PreProcessResult{Allow: true}, nil
	}

	if err := ValidateTenantPayload(queue, raw); err != nil {
		return PreProcessResult{Drop: true, Reason: "payload_invalid"}, nil
	}

	var base TenantPayload
	_ = json.Unmarshal(raw, &base)

	if IsPlatformAuditPayload(queue, raw) {
		return PreProcessResult{
			Allow:          true,
			OrganisationID: base.OrganisationID,
			CorrelationID:  base.CorrelationID,
		}, nil
	}

	if loadOrg == nil {
		return PreProcessResult{}, errors.New("worker: org status loader is nil")
	}
	status, exists, err := loadOrg(ctx, base.OrganisationID)
	if err != nil {
		return PreProcessResult{}, err
	}
	if !exists {
		return PreProcessResult{
			Drop:           true,
			Reason:         "organisation_not_found",
			OrganisationID: base.OrganisationID,
			CorrelationID:  base.CorrelationID,
		}, nil
	}
	if !IsOrganisationOperational(status) {
		return PreProcessResult{
			Drop:           true,
			Reason:         "organisation_not_active",
			OrganisationID: base.OrganisationID,
			CorrelationID:  base.CorrelationID,
			OrgStatus:      status,
		}, nil
	}

	if !IsExemptFromKeyGate(queue, raw) && loadKey != nil {
		keyStatus, err := loadKey(ctx, base.OrganisationID)
		if err != nil {
			return PreProcessResult{}, err
		}
		if EvaluateTenantKeyStatus(keyStatus) == GateActionPause {
			return PreProcessResult{
				Pause:          true,
				Reason:         "tenant_key_paused",
				OrganisationID: base.OrganisationID,
				CorrelationID:  base.CorrelationID,
			}, nil
		}
	}

	return PreProcessResult{
		Allow:          true,
		OrganisationID: base.OrganisationID,
		CorrelationID:  base.CorrelationID,
		OrgStatus:      status,
	}, nil
}
