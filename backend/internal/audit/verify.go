package audit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jusso-dev/BlakPath/backend/internal/db"
)

// DefaultVerifyPageSize is the number of rows fetched per keyset page when
// walking an audit chain.
const DefaultVerifyPageSize = 500

// MaxVerifyPageSize bounds explicit page sizes so a chain cannot be buffered whole.
const MaxVerifyPageSize = 5000

// DivergenceReason classifies a detected break in an audit hash chain.
type DivergenceReason string

const (
	DivergenceHashMismatch DivergenceReason = "hash_mismatch"
	DivergenceBrokenLink   DivergenceReason = "broken_link"
)

// ChainDivergence pinpoints the first broken event in a chain.
type ChainDivergence struct {
	EventID          string
	Index            int
	Reason           DivergenceReason
	ExpectedHash     string
	StoredHash       string
	ExpectedPrevHash *string
	StoredPrevHash   *string
	Timestamp        time.Time
}

// VerifyChainResult summarizes a chain verification walk.
type VerifyChainResult struct {
	OrganisationID *string
	OK             bool
	EventCount     int
	StartHash      *string
	EndHash        *string
	PeriodStart    *time.Time
	PeriodEnd      *time.Time
	Divergence     *ChainDivergence
}

type storedAuditRow struct {
	ID             string
	OrganisationID *string
	Timestamp      time.Time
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
	BeforeMetaRaw  []byte
	AfterMetaRaw   []byte
	PrevHash       *string
	Hash           string
}

func decodeMetaJSON(raw []byte) (map[string]any, error) {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var out map[string]any
	if err := dec.Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

func (r storedAuditRow) toHashable() (HashableAuditEvent, error) {
	beforeMeta, err := decodeMetaJSON(r.BeforeMetaRaw)
	if err != nil {
		return HashableAuditEvent{}, fmt.Errorf("decode before_meta for event %s: %w", r.ID, err)
	}
	afterMeta, err := decodeMetaJSON(r.AfterMetaRaw)
	if err != nil {
		return HashableAuditEvent{}, fmt.Errorf("decode after_meta for event %s: %w", r.ID, err)
	}
	return HashableAuditEvent{
		ID:             r.ID,
		OrganisationID: r.OrganisationID,
		Timestamp:      ToISOTimestamp(r.Timestamp),
		ActorUserID:    r.ActorUserID,
		ActingRole:     r.ActingRole,
		SessionID:      r.SessionID,
		Action:         r.Action,
		ResourceType:   r.ResourceType,
		ResourceID:     r.ResourceID,
		Result:         r.Result,
		Reason:         r.Reason,
		IPAddress:      r.IPAddress,
		UserAgent:      r.UserAgent,
		CorrelationID:  r.CorrelationID,
		RequestID:      r.RequestID,
		BeforeMeta:     beforeMeta,
		AfterMeta:      afterMeta,
	}, nil
}

func equalStrPtr(a, b *string) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

// VerifyChain walks the audit chain for orgID (or the platform chain when orgID
// is nil) in insertion order (timestamp ASC, id ASC) using keyset pagination,
// verifying prev_hash linkage and recomputing every event's SHA-256 hash.
//
// When fromEventID is non-nil and non-empty, verification starts at that event
// (verifying its own hash against its stored prev_hash) and walks all
// subsequent events in the same chain.
func VerifyChain(ctx context.Context, pool *pgxpool.Pool, orgID *string, fromEventID *string) (*VerifyChainResult, error) {
	if pool == nil {
		return nil, errors.New("audit: pool is required")
	}

	res := &VerifyChainResult{
		OrganisationID: orgID,
		OK:             true,
	}

	var (
		expectedPrevHash *string
		cursorTS         *time.Time
		cursorID         string
		index            int
	)

	checkRow := func(row storedAuditRow) (bool, error) {
		hashable, err := row.toHashable()
		if err != nil {
			return false, err
		}
		expectedHash, err := ComputeEventHash(expectedPrevHash, hashable)
		if err != nil {
			return false, err
		}

		h := row.Hash
		ts := row.Timestamp.UTC()
		if res.StartHash == nil {
			res.StartHash = &h
			tsCopy := ts
			res.PeriodStart = &tsCopy
		}
		res.EndHash = &h
		tsEnd := ts
		res.PeriodEnd = &tsEnd
		res.EventCount++

		if !equalStrPtr(row.PrevHash, expectedPrevHash) {
			res.OK = false
			res.Divergence = &ChainDivergence{
				EventID:          row.ID,
				Index:            index,
				Reason:           DivergenceBrokenLink,
				ExpectedHash:     expectedHash,
				StoredHash:       row.Hash,
				ExpectedPrevHash: expectedPrevHash,
				StoredPrevHash:   row.PrevHash,
				Timestamp:        ts,
			}
			return false, nil
		}
		if row.Hash != expectedHash {
			res.OK = false
			res.Divergence = &ChainDivergence{
				EventID:          row.ID,
				Index:            index,
				Reason:           DivergenceHashMismatch,
				ExpectedHash:     expectedHash,
				StoredHash:       row.Hash,
				ExpectedPrevHash: expectedPrevHash,
				StoredPrevHash:   row.PrevHash,
				Timestamp:        ts,
			}
			return false, nil
		}

		nextPrev := row.Hash
		expectedPrevHash = &nextPrev
		index++
		return true, nil
	}

	if fromEventID != nil && *fromEventID != "" {
		anchor, err := loadEventByID(ctx, pool, orgID, *fromEventID)
		if err != nil {
			return nil, err
		}
		expectedPrevHash = anchor.PrevHash
		ok, err := checkRow(anchor)
		if err != nil || !ok {
			return res, err
		}
		ts := anchor.Timestamp
		cursorTS = &ts
		cursorID = anchor.ID
	}

	for {
		page, err := loadAuditPage(ctx, pool, orgID, cursorTS, cursorID, DefaultVerifyPageSize)
		if err != nil {
			return nil, err
		}
		if len(page) == 0 {
			break
		}
		for _, row := range page {
			ok, err := checkRow(row)
			if err != nil || !ok {
				return res, err
			}
		}
		if len(page) < DefaultVerifyPageSize {
			break
		}
		tail := page[len(page)-1]
		ts := tail.Timestamp
		cursorTS = &ts
		cursorID = tail.ID
	}

	return res, nil
}

const auditSelectColumns = `
	id, organisation_id, timestamp, actor_user_id, acting_role,
	session_id, action, resource_type, resource_id, result,
	reason, ip_address, user_agent, correlation_id, request_id,
	before_meta, after_meta, prev_hash, hash`

func scanAuditRow(scanner interface{ Scan(dest ...any) error }) (storedAuditRow, error) {
	var r storedAuditRow
	err := scanner.Scan(
		&r.ID, &r.OrganisationID, &r.Timestamp, &r.ActorUserID, &r.ActingRole,
		&r.SessionID, &r.Action, &r.ResourceType, &r.ResourceID, &r.Result,
		&r.Reason, &r.IPAddress, &r.UserAgent, &r.CorrelationID, &r.RequestID,
		&r.BeforeMetaRaw, &r.AfterMetaRaw, &r.PrevHash, &r.Hash,
	)
	return r, err
}

func loadEventByID(ctx context.Context, pool *pgxpool.Pool, orgID *string, eventID string) (storedAuditRow, error) {
	var row pgx.Row
	if orgID == nil {
		row = pool.QueryRow(ctx,
			`SELECT `+auditSelectColumns+` FROM audit_events
			 WHERE organisation_id IS NULL AND id = $1
			 LIMIT 1`,
			eventID,
		)
	} else {
		row = db.ScopeFor(pool, *orgID).QueryRow(ctx,
			`SELECT `+auditSelectColumns+` FROM audit_events
			 WHERE organisation_id = $1 AND id = $2
			 LIMIT 1`,
			*orgID, eventID,
		)
	}
	r, err := scanAuditRow(row)
	if err != nil {
		return storedAuditRow{}, fmt.Errorf("audit: load starting event %s: %w", eventID, err)
	}
	return r, nil
}

func loadAuditPage(ctx context.Context, pool *pgxpool.Pool, orgID *string, cursorTS *time.Time, cursorID string, limit int) ([]storedAuditRow, error) {
	var (
		rows pgx.Rows
		err  error
	)
	if orgID == nil {
		if cursorTS == nil {
			rows, err = pool.Query(ctx,
				`SELECT `+auditSelectColumns+` FROM audit_events
				 WHERE organisation_id IS NULL
				 ORDER BY timestamp ASC, id ASC
				 LIMIT $1`,
				limit,
			)
		} else {
			rows, err = pool.Query(ctx,
				`SELECT `+auditSelectColumns+` FROM audit_events
				 WHERE organisation_id IS NULL
				   AND (timestamp > $1 OR (timestamp = $1 AND id > $2))
				 ORDER BY timestamp ASC, id ASC
				 LIMIT $3`,
				*cursorTS, cursorID, limit,
			)
		}
	} else {
		scope := db.ScopeFor(pool, *orgID)
		if cursorTS == nil {
			rows, err = scope.Query(ctx,
				`SELECT `+auditSelectColumns+` FROM audit_events
				 WHERE organisation_id = $1
				 ORDER BY timestamp ASC, id ASC
				 LIMIT $2`,
				*orgID, limit,
			)
		} else {
			rows, err = scope.Query(ctx,
				`SELECT `+auditSelectColumns+` FROM audit_events
				 WHERE organisation_id = $1
				   AND (timestamp > $2 OR (timestamp = $2 AND id > $3))
				 ORDER BY timestamp ASC, id ASC
				 LIMIT $4`,
				*orgID, *cursorTS, cursorID, limit,
			)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("audit: load page: %w", err)
	}
	defer rows.Close()

	out := make([]storedAuditRow, 0, limit)
	for rows.Next() {
		r, err := scanAuditRow(rows)
		if err != nil {
			return nil, fmt.Errorf("audit: scan row: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("audit: iterate rows: %w", err)
	}
	return out, nil
}
