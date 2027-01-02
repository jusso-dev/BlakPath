package outlook

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	"github.com/jusso-dev/BlakPath/backend/internal/config"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/tenantcrypto"
)

// ErrSyncInProgress indicates another sync already holds the per-connection lock.
var ErrSyncInProgress = db.NewAppError(409, "SYNC_IN_PROGRESS", "A sync is already in progress for this Outlook connection.")

// EnqueueConnectionSyncFunc enqueues an IDs-only Asynq outlook-sync:connection job.
type EnqueueConnectionSyncFunc func(ctx context.Context, orgID, connID, syncMode, correlationID string) error

// ServiceOptions configures an Outlook calendar sync Service.
type ServiceOptions struct {
	Pool            *pgxpool.Pool
	Config          *config.Config
	Crypto          *tenantcrypto.Service
	Graph           *GraphClient
	EnqueueConnSync EnqueueConnectionSyncFunc
	Logger          *slog.Logger
	Now             func() time.Time
}

// Service implements OAuth, token lifecycle, bilateral delta/push sync, and
// Graph webhook subscription management.
type Service struct {
	pool            *pgxpool.Pool
	cfg             Config
	crypto          *tenantcrypto.Service
	graph           *GraphClient
	enqueueConnSync EnqueueConnectionSyncFunc
	logger          *slog.Logger
	nowFn           func() time.Time
}

// NewService constructs an Outlook calendar sync Service.
func NewService(opts ServiceOptions) *Service {
	resolved := ResolveConfig(opts.Config)
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	graph := opts.Graph
	if graph == nil {
		graph = NewGraphClient(resolved.DenyCIDRs, nil)
	}
	return &Service{
		pool:            opts.Pool,
		cfg:             resolved,
		crypto:          opts.Crypto,
		graph:           graph,
		enqueueConnSync: opts.EnqueueConnSync,
		logger:          logger,
		nowFn:           nowFn,
	}
}

func (s *Service) now() time.Time {
	if s != nil && s.nowFn != nil {
		return s.nowFn().UTC()
	}
	return time.Now().UTC()
}

func (s *Service) sealField(ctx context.Context, orgID, table, col, rowID, plaintext string) (string, error) {
	if s.crypto == nil {
		return "", db.ErrTenantKeyUnavailable()
	}
	return s.crypto.SealField(ctx, orgID, table, col, rowID, plaintext)
}

func (s *Service) openField(ctx context.Context, orgID, table, col, rowID, stored string) (string, error) {
	if s.crypto == nil {
		return "", db.ErrTenantKeyUnavailable()
	}
	return s.crypto.OpenField(ctx, orgID, table, col, rowID, stored)
}

// ConnectionRow represents one row of `outlook_calendar_connections`.
type ConnectionRow struct {
	ID                          string
	OrganisationID              string
	UserID                      string
	MicrosoftUserID             string
	MicrosoftTenantID           *string
	MicrosoftEmail              *string
	MicrosoftDisplayName        *string
	OutlookCalendarID           string
	OutlookCalendarName         string
	SyncDirection               string
	SyncEvents                  bool
	SyncMeetings                bool
	IncludeOrgWideEvents        bool
	ImportPrivateAsBusy         bool
	Status                      string
	DeltaLinkEnc                *string
	DeltaWindowStart            *time.Time
	DeltaWindowEnd              *time.Time
	SubscriptionID              *string
	SubscriptionClientStateHash *string
	SubscriptionExpiresAt       *time.Time
	LastSyncedAt                *time.Time
	LastInboundAt               *time.Time
	LastOutboundAt              *time.Time
	LastError                   *string
	LastErrorAt                 *time.Time
	SyncLockUntil               *time.Time
	CreatedAt                   time.Time
	UpdatedAt                   time.Time
}

// SyncItemRow represents one row of `outlook_calendar_sync_items`.
type SyncItemRow struct {
	ID                   string
	OrganisationID       string
	ConnectionID         string
	UserID               string
	EntityType           string
	CalendarEventID      *string
	MeetingID            *string
	OutlookCalendarID    string
	OutlookEventID       string
	OutlookIcalUID       *string
	OutlookChangeKey     *string
	Origin               string
	LastSyncedHash       *string
	LastLocalUpdatedAt   *time.Time
	LastRemoteModifiedAt *time.Time
	LastSyncedAt         *time.Time
	SyncState            string
	LastError            *string
}

// SyncRunView is the API representation of an `outlook_calendar_sync_runs` row.
type SyncRunView struct {
	ID            string     `json:"id"`
	Trigger       string     `json:"trigger"`
	Status        string     `json:"status"`
	PushedCreated int        `json:"pushedCreated"`
	PushedUpdated int        `json:"pushedUpdated"`
	PushedDeleted int        `json:"pushedDeleted"`
	PulledCreated int        `json:"pulledCreated"`
	PulledUpdated int        `json:"pulledUpdated"`
	PulledDeleted int        `json:"pulledDeleted"`
	SkippedCount  int        `json:"skippedCount"`
	ConflictCount int        `json:"conflictCount"`
	ErrorMessage  *string    `json:"errorMessage"`
	StartedAt     time.Time  `json:"startedAt"`
	CompletedAt   *time.Time `json:"completedAt"`
}

// ConnectionView is the client-safe API representation of an Outlook connection
// (never exposing tokens, hashes, or delta links).
type ConnectionView struct {
	ID                    string     `json:"id"`
	MicrosoftEmail        *string    `json:"microsoftEmail"`
	MicrosoftDisplayName  *string    `json:"microsoftDisplayName"`
	OutlookCalendarID     string     `json:"outlookCalendarId"`
	OutlookCalendarName   string     `json:"outlookCalendarName"`
	SyncDirection         string     `json:"syncDirection"`
	SyncEvents            bool       `json:"syncEvents"`
	SyncMeetings          bool       `json:"syncMeetings"`
	IncludeOrgWideEvents  bool       `json:"includeOrgWideEvents"`
	ImportPrivateAsBusy   bool       `json:"importPrivateAsBusy"`
	Status                string     `json:"status"`
	WebhookActive         bool       `json:"webhookActive"`
	SubscriptionExpiresAt *time.Time `json:"subscriptionExpiresAt"`
	LastSyncedAt          *time.Time `json:"lastSyncedAt"`
	LastInboundAt         *time.Time `json:"lastInboundAt"`
	LastOutboundAt        *time.Time `json:"lastOutboundAt"`
	LastError             *string    `json:"lastError"`
	LastErrorAt           *time.Time `json:"lastErrorAt"`
	SyncedEventCount      int        `json:"syncedEventCount"`
	SyncedMeetingCount    int        `json:"syncedMeetingCount"`
}

// SyncOptions controls how a SyncConnection run executes.
type SyncOptions struct {
	Trigger    string
	FullResync bool
}

const connSelectCols = `
	id, organisation_id, user_id, microsoft_user_id, microsoft_tenant_id,
	microsoft_email, microsoft_display_name, outlook_calendar_id, outlook_calendar_name,
	sync_direction, sync_events, sync_meetings, include_org_wide_events, import_private_as_busy,
	status, delta_link_enc, delta_window_start, delta_window_end,
	subscription_id, subscription_client_state_hash, subscription_expires_at,
	last_synced_at, last_inbound_at, last_outbound_at, last_error, last_error_at,
	sync_lock_until, created_at, updated_at`

func scanConnection(row pgx.Row) (*ConnectionRow, error) {
	var c ConnectionRow
	err := row.Scan(
		&c.ID, &c.OrganisationID, &c.UserID, &c.MicrosoftUserID, &c.MicrosoftTenantID,
		&c.MicrosoftEmail, &c.MicrosoftDisplayName, &c.OutlookCalendarID, &c.OutlookCalendarName,
		&c.SyncDirection, &c.SyncEvents, &c.SyncMeetings, &c.IncludeOrgWideEvents, &c.ImportPrivateAsBusy,
		&c.Status, &c.DeltaLinkEnc, &c.DeltaWindowStart, &c.DeltaWindowEnd,
		&c.SubscriptionID, &c.SubscriptionClientStateHash, &c.SubscriptionExpiresAt,
		&c.LastSyncedAt, &c.LastInboundAt, &c.LastOutboundAt, &c.LastError, &c.LastErrorAt,
		&c.SyncLockUntil, &c.CreatedAt, &c.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

const syncItemSelectCols = `
	id, organisation_id, connection_id, user_id, entity_type,
	calendar_event_id, meeting_id, outlook_calendar_id, outlook_event_id,
	outlook_ical_uid, outlook_change_key, origin, last_synced_hash,
	last_local_updated_at, last_remote_modified_at, last_synced_at, sync_state, last_error`

func scanSyncItem(row pgx.Row) (*SyncItemRow, error) {
	var it SyncItemRow
	err := row.Scan(
		&it.ID, &it.OrganisationID, &it.ConnectionID, &it.UserID, &it.EntityType,
		&it.CalendarEventID, &it.MeetingID, &it.OutlookCalendarID, &it.OutlookEventID,
		&it.OutlookIcalUID, &it.OutlookChangeKey, &it.Origin, &it.LastSyncedHash,
		&it.LastLocalUpdatedAt, &it.LastRemoteModifiedAt, &it.LastSyncedAt, &it.SyncState, &it.LastError,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &it, nil
}

func (s *Service) loadConnectionByID(ctx context.Context, orgID, connID string) (*ConnectionRow, error) {
	scope := db.ScopeFor(s.pool, orgID)
	return scanConnection(scope.QueryRow(ctx,
		`SELECT `+connSelectCols+`
		 FROM outlook_calendar_connections
		 WHERE organisation_id = $1 AND id = $2
		 LIMIT 1`,
		orgID, connID,
	))
}

func (s *Service) loadConnectionByUser(ctx context.Context, orgID, userID string) (*ConnectionRow, error) {
	scope := db.ScopeFor(s.pool, orgID)
	return scanConnection(scope.QueryRow(ctx,
		`SELECT `+connSelectCols+`
		 FROM outlook_calendar_connections
		 WHERE organisation_id = $1 AND user_id = $2
		 LIMIT 1`,
		orgID, userID,
	))
}

func (s *Service) buildConnectionView(ctx context.Context, orgID string, c *ConnectionRow) (*ConnectionView, error) {
	if c == nil {
		return nil, nil
	}
	scope := db.ScopeFor(s.pool, orgID)
	var eventCount, meetingCount int
	err := scope.QueryRow(ctx,
		`SELECT
			COUNT(*) FILTER (WHERE entity_type = 'calendar_event' AND sync_state <> 'remote_deleted'),
			COUNT(*) FILTER (WHERE entity_type = 'meeting' AND sync_state <> 'remote_deleted')
		 FROM outlook_calendar_sync_items
		 WHERE organisation_id = $1 AND connection_id = $2`,
		orgID, c.ID,
	).Scan(&eventCount, &meetingCount)
	if err != nil {
		return nil, err
	}
	now := s.now()
	webhookActive := c.SubscriptionID != nil && *c.SubscriptionID != "" &&
		c.SubscriptionExpiresAt != nil && c.SubscriptionExpiresAt.After(now)
	return &ConnectionView{
		ID:                    c.ID,
		MicrosoftEmail:        c.MicrosoftEmail,
		MicrosoftDisplayName:  c.MicrosoftDisplayName,
		OutlookCalendarID:     c.OutlookCalendarID,
		OutlookCalendarName:   c.OutlookCalendarName,
		SyncDirection:         c.SyncDirection,
		SyncEvents:            c.SyncEvents,
		SyncMeetings:          c.SyncMeetings,
		IncludeOrgWideEvents:  c.IncludeOrgWideEvents,
		ImportPrivateAsBusy:   c.ImportPrivateAsBusy,
		Status:                c.Status,
		WebhookActive:         webhookActive,
		SubscriptionExpiresAt: c.SubscriptionExpiresAt,
		LastSyncedAt:          c.LastSyncedAt,
		LastInboundAt:         c.LastInboundAt,
		LastOutboundAt:        c.LastOutboundAt,
		LastError:             c.LastError,
		LastErrorAt:           c.LastErrorAt,
		SyncedEventCount:      eventCount,
		SyncedMeetingCount:    meetingCount,
	}, nil
}

func (s *Service) listRecentRuns(ctx context.Context, orgID, connID string, limit int) ([]SyncRunView, error) {
	if limit <= 0 {
		limit = 10
	}
	scope := db.ScopeFor(s.pool, orgID)
	rows, err := scope.Query(ctx,
		`SELECT id, trigger, status, pushed_created, pushed_updated, pushed_deleted,
		        pulled_created, pulled_updated, pulled_deleted, skipped_count, conflict_count,
		        error_message, started_at, completed_at
		 FROM outlook_calendar_sync_runs
		 WHERE organisation_id = $1 AND connection_id = $2
		 ORDER BY started_at DESC
		 LIMIT $3`,
		orgID, connID, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]SyncRunView, 0)
	for rows.Next() {
		var r SyncRunView
		if err := rows.Scan(
			&r.ID, &r.Trigger, &r.Status, &r.PushedCreated, &r.PushedUpdated, &r.PushedDeleted,
			&r.PulledCreated, &r.PulledUpdated, &r.PulledDeleted, &r.SkippedCount, &r.ConflictCount,
			&r.ErrorMessage, &r.StartedAt, &r.CompletedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Service) acquireSyncLock(ctx context.Context, orgID, connID string) (bool, error) {
	now := s.now()
	lockUntil := now.Add(SyncLockTTL)
	scope := db.ScopeFor(s.pool, orgID)
	tag, err := scope.Exec(ctx,
		`UPDATE outlook_calendar_connections
		 SET sync_lock_until = $1, updated_at = $2
		 WHERE organisation_id = $3 AND id = $4
		   AND (sync_lock_until IS NULL OR sync_lock_until < $2)`,
		lockUntil, now, orgID, connID,
	)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

func (s *Service) releaseSyncLock(ctx context.Context, orgID, connID string) {
	releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	scope := db.ScopeFor(s.pool, orgID)
	_, _ = scope.Exec(releaseCtx,
		`UPDATE outlook_calendar_connections
		 SET sync_lock_until = NULL, updated_at = $1
		 WHERE organisation_id = $2 AND id = $3`,
		s.now(), orgID, connID,
	)
}

// SyncConnection executes a locked bilateral (or directional) sync run for one
// Outlook calendar connection and records a `outlook_calendar_sync_runs` row.
func (s *Service) SyncConnection(ctx context.Context, orgID, connID string, opts SyncOptions) (*SyncRunView, error) {
	if opts.Trigger == "" {
		opts.Trigger = TriggerManual
	}
	conn, err := s.loadConnectionByID(ctx, orgID, connID)
	if err != nil {
		return nil, err
	}
	if conn == nil {
		return nil, db.ErrNotFound("Outlook connection not found")
	}
	if conn.Status == StatusPaused {
		return nil, db.NewAppError(409, "CONNECTION_PAUSED", "Outlook sync is paused.")
	}
	if conn.Status == StatusReauthRequired {
		return nil, ErrReauthRequired
	}

	locked, err := s.acquireSyncLock(ctx, orgID, connID)
	if err != nil {
		return nil, err
	}
	if !locked {
		return nil, ErrSyncInProgress
	}
	defer s.releaseSyncLock(ctx, orgID, connID)

	now := s.now()
	runID := db.NewUUIDv7()
	run := &SyncRunView{
		ID:        runID,
		Trigger:   opts.Trigger,
		Status:    RunStatusRunning,
		StartedAt: now,
	}

	scope := db.ScopeFor(s.pool, orgID)
	if _, err := scope.Exec(ctx,
		`INSERT INTO outlook_calendar_sync_runs (
			id, organisation_id, connection_id, trigger, status, started_at
		) VALUES ($1, $2, $3, $4, $5, $6)`,
		runID, orgID, connID, opts.Trigger, RunStatusRunning, now,
	); err != nil {
		return nil, err
	}

	finishRun := func(syncErr error) (*SyncRunView, error) {
		completedAt := s.now()
		run.CompletedAt = &completedAt
		if syncErr != nil {
			run.Status = RunStatusFailed
			msg := sanitizeSyncError(syncErr)
			run.ErrorMessage = &msg
			nextConnStatus := conn.Status
			if errors.Is(syncErr, ErrReauthRequired) {
				nextConnStatus = StatusReauthRequired
			} else {
				nextConnStatus = StatusError
			}
			_, _ = scope.Exec(context.WithoutCancel(ctx),
				`UPDATE outlook_calendar_connections
				 SET status = $1, last_error = $2, last_error_at = $3, updated_at = $3
				 WHERE organisation_id = $4 AND id = $5`,
				nextConnStatus, msg, completedAt, orgID, connID,
			)
		} else {
			run.Status = RunStatusCompleted
			_, _ = scope.Exec(context.WithoutCancel(ctx),
				`UPDATE outlook_calendar_connections
				 SET status = 'active', last_synced_at = $1, last_error = NULL, last_error_at = NULL, updated_at = $1
				 WHERE organisation_id = $2 AND id = $3`,
				completedAt, orgID, connID,
			)
		}

		_, _ = scope.Exec(context.WithoutCancel(ctx),
			`UPDATE outlook_calendar_sync_runs
			 SET status = $1, pushed_created = $2, pushed_updated = $3, pushed_deleted = $4,
			     pulled_created = $5, pulled_updated = $6, pulled_deleted = $7,
			     skipped_count = $8, conflict_count = $9, error_message = $10, completed_at = $11
			 WHERE organisation_id = $12 AND id = $13`,
			run.Status, run.PushedCreated, run.PushedUpdated, run.PushedDeleted,
			run.PulledCreated, run.PulledUpdated, run.PulledDeleted,
			run.SkippedCount, run.ConflictCount, run.ErrorMessage, completedAt,
			orgID, runID,
		)
		return run, syncErr
	}

	accessToken, err := s.EnsureFreshToken(ctx, orgID, connID)
	if err != nil {
		return finishRun(err)
	}

	// Reload connection inside lock to capture latest delta link & settings.
	conn, err = s.loadConnectionByID(ctx, orgID, connID)
	if err != nil || conn == nil {
		return finishRun(err)
	}

	// 1. Inbound delta pull (for two_way and pull_only).
	if conn.SyncDirection == SyncDirectionTwoWay || conn.SyncDirection == SyncDirectionPullOnly {
		if err := s.pullDelta(ctx, conn, accessToken, opts.FullResync, run); err != nil {
			return finishRun(err)
		}
	}

	// 2. Outbound push (for two_way and push_only).
	if conn.SyncDirection == SyncDirectionTwoWay || conn.SyncDirection == SyncDirectionPushOnly {
		if err := s.pushOutbound(ctx, conn, accessToken, run); err != nil {
			return finishRun(err)
		}
	}

	return finishRun(nil)
}

func (s *Service) pullDelta(ctx context.Context, conn *ConnectionRow, accessToken string, fullResync bool, run *SyncRunView) error {
	now := s.now()
	winStart := now.Add(-DeltaWindowPast)
	winEnd := now.Add(DeltaWindowFuture)

	var deltaLink string
	if !fullResync && conn.DeltaLinkEnc != nil && *conn.DeltaLinkEnc != "" {
		windowDrifted := conn.DeltaWindowStart == nil ||
			absDuration(winStart.Sub(*conn.DeltaWindowStart)) > DeltaWindowDriftReset
		if !windowDrifted {
			opened, err := s.openField(ctx, conn.OrganisationID, "outlook_calendar_connections", "delta_link_enc", conn.ID, *conn.DeltaLinkEnc)
			if err == nil && opened != "" {
				deltaLink = opened
			}
		}
	}

	deltaResp, err := s.graph.CalendarViewDelta(ctx, accessToken, conn.OutlookCalendarID, winStart, winEnd, deltaLink)
	if err != nil {
		var gErr *GraphError
		if errors.As(err, &gErr) && gErr.IsSyncStateReset() && deltaLink != "" {
			// Delta state invalidated (410 / syncStateInvalid): reset and re-pull once.
			deltaLink = ""
			deltaResp, err = s.graph.CalendarViewDelta(ctx, accessToken, conn.OutlookCalendarID, winStart, winEnd, "")
		}
		if err != nil {
			var gErr2 *GraphError
			if errors.As(err, &gErr2) && gErr2.IsAuthError() {
				return ErrReauthRequired
			}
			return err
		}
	}

	for _, ev := range deltaResp.Events {
		if err := s.applyInboundEvent(ctx, conn, ev, run); err != nil {
			return err
		}
	}

	// Persist encrypted deltaLink & window bounds.
	scope := db.ScopeFor(s.pool, conn.OrganisationID)
	var sealedDelta *string
	if deltaResp.DeltaLink != "" {
		sealed, err := s.sealField(ctx, conn.OrganisationID, "outlook_calendar_connections", "delta_link_enc", conn.ID, deltaResp.DeltaLink)
		if err != nil {
			return err
		}
		sealedDelta = &sealed
	}
	updateWinStart := winStart
	updateWinEnd := winEnd
	if deltaLink != "" && conn.DeltaWindowStart != nil && conn.DeltaWindowEnd != nil {
		updateWinStart = *conn.DeltaWindowStart
		updateWinEnd = *conn.DeltaWindowEnd
	}
	_, err = scope.Exec(ctx,
		`UPDATE outlook_calendar_connections
		 SET delta_link_enc = COALESCE($1, delta_link_enc),
		     delta_window_start = $2,
		     delta_window_end = $3,
		     last_inbound_at = $4,
		     updated_at = $4
		 WHERE organisation_id = $5 AND id = $6`,
		sealedDelta, updateWinStart, updateWinEnd, s.now(), conn.OrganisationID, conn.ID,
	)
	return err
}

func (s *Service) applyInboundEvent(ctx context.Context, conn *ConnectionRow, ev GraphEvent, run *SyncRunView) error {
	if strings.TrimSpace(ev.ID) == "" {
		run.SkippedCount++
		return nil
	}
	// Skip seriesMaster rows — calendarView/delta expands concrete occurrences.
	if strings.EqualFold(ev.Type, "seriesMaster") {
		run.SkippedCount++
		return nil
	}

	scope := db.ScopeFor(s.pool, conn.OrganisationID)
	item, err := scanSyncItem(scope.QueryRow(ctx,
		`SELECT `+syncItemSelectCols+`
		 FROM outlook_calendar_sync_items
		 WHERE organisation_id = $1 AND connection_id = $2 AND outlook_event_id = $3
		 LIMIT 1`,
		conn.OrganisationID, conn.ID, ev.ID,
	))
	if err != nil {
		return err
	}

	// Handle remote deletion (`@removed`).
	if ev.Removed != nil {
		if item == nil {
			run.SkippedCount++
			return nil
		}
		now := s.now()
		if item.EntityType == EntityTypeMeeting {
			// GOVERNANCE INVARIANT: NEVER hard-delete or cancel a committee meeting
			// on inbound Outlook delete. Only mark the sync item remote_deleted.
			if _, err := scope.Exec(ctx,
				`UPDATE outlook_calendar_sync_items
				 SET sync_state = $1, last_synced_at = $2, updated_at = $2
				 WHERE organisation_id = $3 AND id = $4`,
				SyncStateRemoteDeleted, now, conn.OrganisationID, item.ID,
			); err != nil {
				return err
			}
			run.PulledDeleted++
			return nil
		}
		if item.CalendarEventID != nil && *item.CalendarEventID != "" {
			if _, err := scope.Exec(ctx,
				`UPDATE calendar_events
				 SET deleted_at = $1, updated_at = $1
				 WHERE organisation_id = $2 AND id = $3 AND deleted_at IS NULL`,
				now, conn.OrganisationID, *item.CalendarEventID,
			); err != nil {
				return err
			}
		}
		if _, err := scope.Exec(ctx,
			`UPDATE outlook_calendar_sync_items
			 SET sync_state = $1, last_synced_at = $2, updated_at = $2
			 WHERE organisation_id = $3 AND id = $4`,
			SyncStateRemoteDeleted, now, conn.OrganisationID, item.ID,
		); err != nil {
			return err
		}
		run.PulledDeleted++
		return nil
	}

	// If no sync item by outlook_event_id, check MAPI extended properties to adopt an existing BlakPath entity.
	if item == nil {
		extType, extID, extOrg := ParseExtendedProperties(ev.SingleValueExtendedProperties)
		if extOrg == conn.OrganisationID && db.IsUUID(extID) {
			if extType == EntityTypeCalendarEvent {
				item, err = scanSyncItem(scope.QueryRow(ctx,
					`SELECT `+syncItemSelectCols+`
					 FROM outlook_calendar_sync_items
					 WHERE organisation_id = $1 AND connection_id = $2 AND calendar_event_id = $3
					 LIMIT 1`,
					conn.OrganisationID, conn.ID, extID,
				))
				if err != nil {
					return err
				}
			} else if extType == EntityTypeMeeting {
				item, err = scanSyncItem(scope.QueryRow(ctx,
					`SELECT `+syncItemSelectCols+`
					 FROM outlook_calendar_sync_items
					 WHERE organisation_id = $1 AND connection_id = $2 AND meeting_id = $3
					 LIMIT 1`,
					conn.OrganisationID, conn.ID, extID,
				))
				if err != nil {
					return err
				}
			}
		}
	}

	// Loop prevention #1: unchanged Graph changeKey.
	if item != nil && ev.ChangeKey != "" && item.OutlookChangeKey != nil && *item.OutlookChangeKey == ev.ChangeKey {
		run.SkippedCount++
		return nil
	}

	localFields, _, err := MapGraphEventToLocal(ev, conn.ImportPrivateAsBusy)
	if err != nil {
		run.SkippedCount++
		return nil
	}
	remoteHash := CanonicalEventHash(
		localFields.Title,
		derefStr(localFields.Description),
		derefStr(localFields.Location),
		localFields.StartAt,
		localFields.EndAt,
		localFields.AllDay,
		localFields.Status,
	)
	remoteMod := ParseGraphTimestamp(ev.LastModifiedDateTime)
	now := s.now()

	// Loop prevention #2: identical canonical content hash (e.g. HTML-wrapped echo of our own push).
	if item != nil && item.LastSyncedHash != nil && *item.LastSyncedHash == remoteHash {
		_, err := scope.Exec(ctx,
			`UPDATE outlook_calendar_sync_items
			 SET outlook_change_key = $1, last_remote_modified_at = COALESCE($2, last_remote_modified_at),
			     last_synced_at = $3, updated_at = $3
			 WHERE organisation_id = $4 AND id = $5`,
			optNonEmpty(ev.ChangeKey), remoteMod, now, conn.OrganisationID, item.ID,
		)
		run.SkippedCount++
		return err
	}

	// Case 1: Linked committee meeting.
	if item != nil && item.EntityType == EntityTypeMeeting {
		return s.applyInboundMeetingUpdate(ctx, conn, item, ev, localFields, remoteMod, run)
	}

	// Case 2: Linked calendar_event.
	if item != nil && item.EntityType == EntityTypeCalendarEvent {
		return s.applyInboundCalendarEventUpdate(ctx, conn, item, ev, localFields, remoteHash, remoteMod, run)
	}

	// Case 3: Brand new Outlook event -> create BlakPath calendar_event.
	if !conn.SyncEvents || ev.IsCancelled {
		run.SkippedCount++
		return nil
	}

	newEventID := db.NewUUIDv7()
	var createdUpdatedAt time.Time
	tx, err := scope.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := tx.QueryRow(ctx,
		`INSERT INTO calendar_events (
			id, organisation_id, title, description, location,
			start_at, end_at, all_day, timezone, status,
			created_by_user_id, created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $12)
		RETURNING updated_at`,
		newEventID, conn.OrganisationID, localFields.Title, localFields.Description, localFields.Location,
		localFields.StartAt, localFields.EndAt, localFields.AllDay, DefaultEventTimezone, localFields.Status,
		conn.UserID, now,
	).Scan(&createdUpdatedAt); err != nil {
		return err
	}

	syncItemID := db.NewUUIDv7()
	if _, err := tx.Exec(ctx,
		`INSERT INTO outlook_calendar_sync_items (
			id, organisation_id, connection_id, user_id, entity_type,
			calendar_event_id, outlook_calendar_id, outlook_event_id,
			outlook_ical_uid, outlook_change_key, origin,
			last_synced_hash, last_local_updated_at, last_remote_modified_at,
			last_synced_at, sync_state, created_at, updated_at
		) VALUES (
			$1, $2, $3, $4, 'calendar_event',
			$5, $6, $7,
			$8, $9, 'outlook',
			$10, $11, $12,
			$13, 'synced', $13, $13
		)`,
		syncItemID, conn.OrganisationID, conn.ID, conn.UserID,
		newEventID, conn.OutlookCalendarID, ev.ID,
		optNonEmpty(ev.ICalUId), optNonEmpty(ev.ChangeKey),
		remoteHash, createdUpdatedAt, remoteMod, now,
	); err != nil {
		return err
	}

	if err := tx.Commit(ctx); err != nil {
		return err
	}
	run.PulledCreated++
	return nil
}

func (s *Service) applyInboundMeetingUpdate(ctx context.Context, conn *ConnectionRow, item *SyncItemRow, ev GraphEvent, fields LocalEventFields, remoteMod *time.Time, run *SyncRunView) error {
	if item.MeetingID == nil || *item.MeetingID == "" {
		run.SkippedCount++
		return nil
	}
	scope := db.ScopeFor(s.pool, conn.OrganisationID)
	var (
		mStatus      string
		mUpdatedAt   time.Time
		mDeletedAt   *time.Time
		minutesAt    *time.Time
		finalisedCnt int
	)
	err := scope.QueryRow(ctx,
		`SELECT m.status, m.updated_at, m.deleted_at, m.minutes_recorded_at,
		        (SELECT COUNT(*) FROM decisions d
		         WHERE d.organisation_id = m.organisation_id AND d.meeting_id = m.id
		           AND d.status = 'finalised' AND d.deleted_at IS NULL)
		 FROM meetings m
		 WHERE m.organisation_id = $1 AND m.id = $2
		 LIMIT 1`,
		conn.OrganisationID, *item.MeetingID,
	).Scan(&mStatus, &mUpdatedAt, &mDeletedAt, &minutesAt, &finalisedCnt)
	if errors.Is(err, pgx.ErrNoRows) || mDeletedAt != nil || mStatus == "cancelled" {
		run.SkippedCount++
		return nil
	}
	if err != nil {
		return err
	}
	// Never overwrite a held meeting that has minutes or finalised outcomes.
	if minutesAt != nil || finalisedCnt > 0 {
		run.SkippedCount++
		return nil
	}

	// Last-Write-Wins (ties favour BlakPath).
	localChanged := item.LastLocalUpdatedAt != nil && mUpdatedAt.After(*item.LastLocalUpdatedAt)
	if localChanged {
		run.ConflictCount++
		if remoteMod == nil || !remoteMod.After(mUpdatedAt) {
			// BlakPath wins — mark pending_push so outbound push restores BlakPath's values.
			_, err := scope.Exec(ctx,
				`UPDATE outlook_calendar_sync_items
				 SET sync_state = $1, outlook_change_key = $2, updated_at = $3
				 WHERE organisation_id = $4 AND id = $5`,
				SyncStatePendingPush, optNonEmpty(ev.ChangeKey), s.now(), conn.OrganisationID, item.ID,
			)
			return err
		}
	}

	now := s.now()
	var nextUpdatedAt time.Time
	tx, err := scope.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Update ONLY non-confidential schedule fields; never touch minutes, notes, quorum_note, or status.
	if err := tx.QueryRow(ctx,
		`UPDATE meetings
		 SET title = $1, scheduled_start = $2, scheduled_end = $3, location = $4, updated_at = $5
		 WHERE organisation_id = $6 AND id = $7
		 RETURNING updated_at`,
		fields.Title, fields.StartAt, fields.EndAt, fields.Location, now, conn.OrganisationID, *item.MeetingID,
	).Scan(&nextUpdatedAt); err != nil {
		return err
	}

	nextHash := CanonicalMeetingHash(MeetingRecord{
		ID:             *item.MeetingID,
		OrganisationID: conn.OrganisationID,
		Title:          fields.Title,
		ScheduledStart: fields.StartAt,
		ScheduledEnd:   fields.EndAt,
		Location:       fields.Location,
		Status:         mStatus,
	})
	if _, err := tx.Exec(ctx,
		`UPDATE outlook_calendar_sync_items
		 SET outlook_change_key = $1, last_synced_hash = $2, last_local_updated_at = $3,
		     last_remote_modified_at = $4, last_synced_at = $5, sync_state = 'synced',
		     last_error = NULL, updated_at = $5
		 WHERE organisation_id = $6 AND id = $7`,
		optNonEmpty(ev.ChangeKey), nextHash, nextUpdatedAt, remoteMod, now, conn.OrganisationID, item.ID,
	); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	run.PulledUpdated++
	return nil
}

func (s *Service) applyInboundCalendarEventUpdate(ctx context.Context, conn *ConnectionRow, item *SyncItemRow, ev GraphEvent, fields LocalEventFields, remoteHash string, remoteMod *time.Time, run *SyncRunView) error {
	if item.CalendarEventID == nil || *item.CalendarEventID == "" {
		run.SkippedCount++
		return nil
	}
	scope := db.ScopeFor(s.pool, conn.OrganisationID)
	var (
		localUpdatedAt time.Time
		localDeletedAt *time.Time
	)
	err := scope.QueryRow(ctx,
		`SELECT updated_at, deleted_at
		 FROM calendar_events
		 WHERE organisation_id = $1 AND id = $2
		 LIMIT 1`,
		conn.OrganisationID, *item.CalendarEventID,
	).Scan(&localUpdatedAt, &localDeletedAt)
	if errors.Is(err, pgx.ErrNoRows) || localDeletedAt != nil {
		run.SkippedCount++
		return nil
	}
	if err != nil {
		return err
	}

	// Last-Write-Wins (ties favour BlakPath).
	localChanged := item.LastLocalUpdatedAt != nil && localUpdatedAt.After(*item.LastLocalUpdatedAt)
	if localChanged {
		run.ConflictCount++
		if remoteMod == nil || !remoteMod.After(localUpdatedAt) {
			// BlakPath wins — mark pending_push so outbound push overwrites Outlook.
			_, err := scope.Exec(ctx,
				`UPDATE outlook_calendar_sync_items
				 SET sync_state = $1, outlook_change_key = $2, updated_at = $3
				 WHERE organisation_id = $4 AND id = $5`,
				SyncStatePendingPush, optNonEmpty(ev.ChangeKey), s.now(), conn.OrganisationID, item.ID,
			)
			return err
		}
	}

	now := s.now()
	var nextUpdatedAt time.Time
	tx, err := scope.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := tx.QueryRow(ctx,
		`UPDATE calendar_events
		 SET title = $1, description = $2, location = $3, start_at = $4, end_at = $5,
		     all_day = $6, status = $7, updated_at = $8
		 WHERE organisation_id = $9 AND id = $10
		 RETURNING updated_at`,
		fields.Title, fields.Description, fields.Location, fields.StartAt, fields.EndAt,
		fields.AllDay, fields.Status, now, conn.OrganisationID, *item.CalendarEventID,
	).Scan(&nextUpdatedAt); err != nil {
		return err
	}

	if _, err := tx.Exec(ctx,
		`UPDATE outlook_calendar_sync_items
		 SET outlook_change_key = $1, last_synced_hash = $2, last_local_updated_at = $3,
		     last_remote_modified_at = $4, last_synced_at = $5, sync_state = 'synced',
		     last_error = NULL, updated_at = $5
		 WHERE organisation_id = $6 AND id = $7`,
		optNonEmpty(ev.ChangeKey), remoteHash, nextUpdatedAt, remoteMod, now, conn.OrganisationID, item.ID,
	); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	run.PulledUpdated++
	return nil
}

func (s *Service) pushOutbound(ctx context.Context, conn *ConnectionRow, accessToken string, run *SyncRunView) error {
	now := s.now()
	winStart := now.Add(-DeltaWindowPast)
	winEnd := now.Add(DeltaWindowFuture)
	anyPushed := false

	if conn.SyncEvents {
		pushed, err := s.pushCalendarEvents(ctx, conn, accessToken, winStart, winEnd, run)
		if err != nil {
			return err
		}
		anyPushed = anyPushed || pushed
	}

	if conn.SyncMeetings {
		pushed, err := s.pushMeetings(ctx, conn, accessToken, winStart, winEnd, run)
		if err != nil {
			return err
		}
		anyPushed = anyPushed || pushed
	}

	if anyPushed {
		scope := db.ScopeFor(s.pool, conn.OrganisationID)
		_, _ = scope.Exec(ctx,
			`UPDATE outlook_calendar_connections
			 SET last_outbound_at = $1, updated_at = $1
			 WHERE organisation_id = $2 AND id = $3`,
			s.now(), conn.OrganisationID, conn.ID,
		)
	}
	return nil
}

func (s *Service) pushCalendarEvents(ctx context.Context, conn *ConnectionRow, accessToken string, winStart, winEnd time.Time, run *SyncRunView) (bool, error) {
	scope := db.ScopeFor(s.pool, conn.OrganisationID)
	var (
		rows pgx.Rows
		err  error
	)
	if conn.IncludeOrgWideEvents {
		rows, err = scope.Query(ctx,
			`SELECT id, organisation_id, title, description, location, start_at, end_at,
			        all_day, timezone, status, created_by_user_id, updated_at, deleted_at
			 FROM calendar_events
			 WHERE organisation_id = $1 AND deleted_at IS NULL
			   AND start_at >= $2 AND start_at <= $3
			 ORDER BY start_at ASC`,
			conn.OrganisationID, winStart, winEnd,
		)
	} else {
		rows, err = scope.Query(ctx,
			`SELECT DISTINCT e.id, e.organisation_id, e.title, e.description, e.location,
			        e.start_at, e.end_at, e.all_day, e.timezone, e.status,
			        e.created_by_user_id, e.updated_at, e.deleted_at
			 FROM calendar_events e
			 LEFT JOIN calendar_event_attendees a
			   ON a.organisation_id = e.organisation_id AND a.event_id = e.id AND a.user_id = $4
			 LEFT JOIN outlook_calendar_sync_items si
			   ON si.organisation_id = e.organisation_id AND si.connection_id = $5 AND si.calendar_event_id = e.id
			 WHERE e.organisation_id = $1 AND e.deleted_at IS NULL
			   AND e.start_at >= $2 AND e.start_at <= $3
			   AND (e.created_by_user_id = $4 OR a.id IS NOT NULL OR si.id IS NOT NULL)
			 ORDER BY e.start_at ASC`,
			conn.OrganisationID, winStart, winEnd, conn.UserID, conn.ID,
		)
	}
	if err != nil {
		return false, err
	}
	var events []CalendarEventRecord
	for rows.Next() {
		var ev CalendarEventRecord
		if err := rows.Scan(
			&ev.ID, &ev.OrganisationID, &ev.Title, &ev.Description, &ev.Location,
			&ev.StartAt, &ev.EndAt, &ev.AllDay, &ev.Timezone, &ev.Status,
			&ev.CreatedByUserID, &ev.UpdatedAt, &ev.DeletedAt,
		); err != nil {
			rows.Close()
			return false, err
		}
		events = append(events, ev)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return false, err
	}

	anyPushed := false
	for _, ev := range events {
		pushed, err := s.pushSingleCalendarEvent(ctx, conn, accessToken, ev, run)
		if err != nil {
			return anyPushed, err
		}
		anyPushed = anyPushed || pushed
	}

	// Propagate local deletions of previously synced calendar events to Outlook.
	delRows, err := scope.Query(ctx,
		`SELECT si.id, si.outlook_calendar_id, si.outlook_event_id
		 FROM outlook_calendar_sync_items si
		 LEFT JOIN calendar_events e
		   ON e.organisation_id = si.organisation_id AND e.id = si.calendar_event_id
		 WHERE si.organisation_id = $1
		   AND si.connection_id = $2
		   AND si.entity_type = 'calendar_event'
		   AND si.sync_state <> 'remote_deleted'
		   AND (si.calendar_event_id IS NULL OR e.id IS NULL OR e.deleted_at IS NOT NULL)`,
		conn.OrganisationID, conn.ID,
	)
	if err != nil {
		return anyPushed, err
	}
	type delCandidate struct {
		itemID, calID, outlookEventID string
	}
	var toDelete []delCandidate
	for delRows.Next() {
		var d delCandidate
		if err := delRows.Scan(&d.itemID, &d.calID, &d.outlookEventID); err != nil {
			delRows.Close()
			return anyPushed, err
		}
		toDelete = append(toDelete, d)
	}
	delRows.Close()

	for _, d := range toDelete {
		if err := s.graph.DeleteEvent(ctx, accessToken, d.calID, d.outlookEventID); err != nil {
			var gErr *GraphError
			if errors.As(err, &gErr) && gErr.IsAuthError() {
				return anyPushed, ErrReauthRequired
			}
			if !errors.As(err, &gErr) || !gErr.IsNotFound() {
				return anyPushed, err
			}
		}
		if _, err := scope.Exec(ctx,
			`DELETE FROM outlook_calendar_sync_items WHERE organisation_id = $1 AND id = $2`,
			conn.OrganisationID, d.itemID,
		); err != nil {
			return anyPushed, err
		}
		run.PushedDeleted++
		anyPushed = true
	}
	return anyPushed, nil
}

func (s *Service) pushSingleCalendarEvent(ctx context.Context, conn *ConnectionRow, accessToken string, ev CalendarEventRecord, run *SyncRunView) (bool, error) {
	scope := db.ScopeFor(s.pool, conn.OrganisationID)
	item, err := scanSyncItem(scope.QueryRow(ctx,
		`SELECT `+syncItemSelectCols+`
		 FROM outlook_calendar_sync_items
		 WHERE organisation_id = $1 AND connection_id = $2 AND calendar_event_id = $3
		 LIMIT 1`,
		conn.OrganisationID, conn.ID, ev.ID,
	))
	if err != nil {
		return false, err
	}

	// PRIVACY INVARIANT: Never push a redacted private Outlook placeholder back
	// over Outlook's real private event title.
	if item != nil && item.Origin == OriginOutlook && ev.Title == RedactedPrivateTitle && ev.Description == nil && ev.Location == nil {
		run.SkippedCount++
		return false, nil
	}

	localHash := CanonicalCalendarEventHash(ev)
	if item != nil {
		if item.SyncState == SyncStateRemoteDeleted {
			run.SkippedCount++
			return false, nil
		}
		if item.SyncState == SyncStateSynced && item.LastSyncedHash != nil && *item.LastSyncedHash == localHash {
			run.SkippedCount++
			return false, nil
		}
	} else if ev.Status == "cancelled" {
		// Don't create brand-new Outlook events for already-cancelled local items.
		run.SkippedCount++
		return false, nil
	}

	attendees, err := s.loadEventAttendees(ctx, conn.OrganisationID, ev.ID)
	if err != nil {
		return false, err
	}
	payload := MapCalendarEventToGraphPayload(conn.OrganisationID, ev, attendees)
	now := s.now()

	if item != nil {
		updated, err := s.graph.UpdateEvent(ctx, accessToken, conn.OutlookCalendarID, item.OutlookEventID, payload)
		if err != nil {
			var gErr *GraphError
			if errors.As(err, &gErr) && gErr.IsAuthError() {
				return false, ErrReauthRequired
			}
			if errors.As(err, &gErr) && gErr.IsNotFound() {
				// Remote disappeared outside delta; recreate in Outlook.
				created, cErr := s.graph.CreateEvent(ctx, accessToken, conn.OutlookCalendarID, payload)
				if cErr != nil {
					return false, cErr
				}
				_, err = scope.Exec(ctx,
					`UPDATE outlook_calendar_sync_items
					 SET outlook_calendar_id = $1, outlook_event_id = $2, outlook_ical_uid = $3,
					     outlook_change_key = $4, last_synced_hash = $5, last_local_updated_at = $6,
					     last_remote_modified_at = $7, last_synced_at = $8, sync_state = 'synced',
					     last_error = NULL, updated_at = $8
					 WHERE organisation_id = $9 AND id = $10`,
					conn.OutlookCalendarID, created.ID, optNonEmpty(created.ICalUId),
					optNonEmpty(created.ChangeKey), localHash, ev.UpdatedAt,
					ParseGraphTimestamp(created.LastModifiedDateTime), now, conn.OrganisationID, item.ID,
				)
				if err != nil {
					return false, err
				}
				run.PushedCreated++
				return true, nil
			}
			return false, err
		}
		_, err = scope.Exec(ctx,
			`UPDATE outlook_calendar_sync_items
			 SET outlook_change_key = $1, last_synced_hash = $2, last_local_updated_at = $3,
			     last_remote_modified_at = $4, last_synced_at = $5, sync_state = 'synced',
			     last_error = NULL, updated_at = $5
			 WHERE organisation_id = $6 AND id = $7`,
			optNonEmpty(updated.ChangeKey), localHash, ev.UpdatedAt,
			ParseGraphTimestamp(updated.LastModifiedDateTime), now, conn.OrganisationID, item.ID,
		)
		if err != nil {
			return false, err
		}
		run.PushedUpdated++
		return true, nil
	}

	created, err := s.graph.CreateEvent(ctx, accessToken, conn.OutlookCalendarID, payload)
	if err != nil {
		var gErr *GraphError
		if errors.As(err, &gErr) && gErr.IsAuthError() {
			return false, ErrReauthRequired
		}
		return false, err
	}
	syncItemID := db.NewUUIDv7()
	if _, err := scope.Exec(ctx,
		`INSERT INTO outlook_calendar_sync_items (
			id, organisation_id, connection_id, user_id, entity_type,
			calendar_event_id, outlook_calendar_id, outlook_event_id,
			outlook_ical_uid, outlook_change_key, origin,
			last_synced_hash, last_local_updated_at, last_remote_modified_at,
			last_synced_at, sync_state, created_at, updated_at
		) VALUES (
			$1, $2, $3, $4, 'calendar_event',
			$5, $6, $7,
			$8, $9, 'blakpath',
			$10, $11, $12,
			$13, 'synced', $13, $13
		)`,
		syncItemID, conn.OrganisationID, conn.ID, conn.UserID,
		ev.ID, conn.OutlookCalendarID, created.ID,
		optNonEmpty(created.ICalUId), optNonEmpty(created.ChangeKey),
		localHash, ev.UpdatedAt, ParseGraphTimestamp(created.LastModifiedDateTime), now,
	); err != nil {
		return false, err
	}
	run.PushedCreated++
	return true, nil
}

func (s *Service) pushMeetings(ctx context.Context, conn *ConnectionRow, accessToken string, winStart, winEnd time.Time, run *SyncRunView) (bool, error) {
	scope := db.ScopeFor(s.pool, conn.OrganisationID)
	// CONFIDENTIALITY INVARIANT: Select ONLY non-confidential schedule fields.
	// NEVER query minutes, notes, quorum_note, agenda items, or packs.
	rows, err := scope.Query(ctx,
		`SELECT id, organisation_id, title, scheduled_start, scheduled_end,
		        location, status, updated_at, deleted_at
		 FROM meetings
		 WHERE organisation_id = $1 AND deleted_at IS NULL
		   AND scheduled_start >= $2 AND scheduled_start <= $3
		 ORDER BY scheduled_start ASC`,
		conn.OrganisationID, winStart, winEnd,
	)
	if err != nil {
		return false, err
	}
	var list []MeetingRecord
	for rows.Next() {
		var m MeetingRecord
		if err := rows.Scan(
			&m.ID, &m.OrganisationID, &m.Title, &m.ScheduledStart, &m.ScheduledEnd,
			&m.Location, &m.Status, &m.UpdatedAt, &m.DeletedAt,
		); err != nil {
			rows.Close()
			return false, err
		}
		list = append(list, m)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return false, err
	}

	anyPushed := false
	for _, m := range list {
		pushed, err := s.pushSingleMeeting(ctx, conn, accessToken, m, run)
		if err != nil {
			return anyPushed, err
		}
		anyPushed = anyPushed || pushed
	}
	return anyPushed, nil
}

func (s *Service) pushSingleMeeting(ctx context.Context, conn *ConnectionRow, accessToken string, m MeetingRecord, run *SyncRunView) (bool, error) {
	scope := db.ScopeFor(s.pool, conn.OrganisationID)
	item, err := scanSyncItem(scope.QueryRow(ctx,
		`SELECT `+syncItemSelectCols+`
		 FROM outlook_calendar_sync_items
		 WHERE organisation_id = $1 AND connection_id = $2 AND meeting_id = $3
		 LIMIT 1`,
		conn.OrganisationID, conn.ID, m.ID,
	))
	if err != nil {
		return false, err
	}

	// Cancelled or deleted committee meeting -> remove from Outlook if synced.
	if m.Status == "cancelled" || m.DeletedAt != nil {
		if item == nil || item.SyncState == SyncStateRemoteDeleted {
			run.SkippedCount++
			return false, nil
		}
		if err := s.graph.DeleteEvent(ctx, accessToken, item.OutlookCalendarID, item.OutlookEventID); err != nil {
			var gErr *GraphError
			if errors.As(err, &gErr) && gErr.IsAuthError() {
				return false, ErrReauthRequired
			}
			if !errors.As(err, &gErr) || !gErr.IsNotFound() {
				return false, err
			}
		}
		if _, err := scope.Exec(ctx,
			`DELETE FROM outlook_calendar_sync_items WHERE organisation_id = $1 AND id = $2`,
			conn.OrganisationID, item.ID,
		); err != nil {
			return false, err
		}
		run.PushedDeleted++
		return true, nil
	}

	localHash := CanonicalMeetingHash(m)
	if item != nil {
		if item.SyncState == SyncStateRemoteDeleted {
			run.SkippedCount++
			return false, nil
		}
		if item.SyncState == SyncStateSynced && item.LastSyncedHash != nil && *item.LastSyncedHash == localHash {
			run.SkippedCount++
			return false, nil
		}
	}

	payload := MapMeetingToGraphPayload(conn.OrganisationID, m)
	now := s.now()

	if item != nil {
		updated, err := s.graph.UpdateEvent(ctx, accessToken, conn.OutlookCalendarID, item.OutlookEventID, payload)
		if err != nil {
			var gErr *GraphError
			if errors.As(err, &gErr) && gErr.IsAuthError() {
				return false, ErrReauthRequired
			}
			if errors.As(err, &gErr) && gErr.IsNotFound() {
				created, cErr := s.graph.CreateEvent(ctx, accessToken, conn.OutlookCalendarID, payload)
				if cErr != nil {
					return false, cErr
				}
				_, err = scope.Exec(ctx,
					`UPDATE outlook_calendar_sync_items
					 SET outlook_calendar_id = $1, outlook_event_id = $2, outlook_ical_uid = $3,
					     outlook_change_key = $4, last_synced_hash = $5, last_local_updated_at = $6,
					     last_remote_modified_at = $7, last_synced_at = $8, sync_state = 'synced',
					     last_error = NULL, updated_at = $8
					 WHERE organisation_id = $9 AND id = $10`,
					conn.OutlookCalendarID, created.ID, optNonEmpty(created.ICalUId),
					optNonEmpty(created.ChangeKey), localHash, m.UpdatedAt,
					ParseGraphTimestamp(created.LastModifiedDateTime), now, conn.OrganisationID, item.ID,
				)
				if err != nil {
					return false, err
				}
				run.PushedCreated++
				return true, nil
			}
			return false, err
		}
		_, err = scope.Exec(ctx,
			`UPDATE outlook_calendar_sync_items
			 SET outlook_change_key = $1, last_synced_hash = $2, last_local_updated_at = $3,
			     last_remote_modified_at = $4, last_synced_at = $5, sync_state = 'synced',
			     last_error = NULL, updated_at = $5
			 WHERE organisation_id = $6 AND id = $7`,
			optNonEmpty(updated.ChangeKey), localHash, m.UpdatedAt,
			ParseGraphTimestamp(updated.LastModifiedDateTime), now, conn.OrganisationID, item.ID,
		)
		if err != nil {
			return false, err
		}
		run.PushedUpdated++
		return true, nil
	}

	created, err := s.graph.CreateEvent(ctx, accessToken, conn.OutlookCalendarID, payload)
	if err != nil {
		var gErr *GraphError
		if errors.As(err, &gErr) && gErr.IsAuthError() {
			return false, ErrReauthRequired
		}
		return false, err
	}
	syncItemID := db.NewUUIDv7()
	if _, err := scope.Exec(ctx,
		`INSERT INTO outlook_calendar_sync_items (
			id, organisation_id, connection_id, user_id, entity_type,
			meeting_id, outlook_calendar_id, outlook_event_id,
			outlook_ical_uid, outlook_change_key, origin,
			last_synced_hash, last_local_updated_at, last_remote_modified_at,
			last_synced_at, sync_state, created_at, updated_at
		) VALUES (
			$1, $2, $3, $4, 'meeting',
			$5, $6, $7,
			$8, $9, 'blakpath',
			$10, $11, $12,
			$13, 'synced', $13, $13
		)`,
		syncItemID, conn.OrganisationID, conn.ID, conn.UserID,
		m.ID, conn.OutlookCalendarID, created.ID,
		optNonEmpty(created.ICalUId), optNonEmpty(created.ChangeKey),
		localHash, m.UpdatedAt, ParseGraphTimestamp(created.LastModifiedDateTime), now,
	); err != nil {
		return false, err
	}
	run.PushedCreated++
	return true, nil
}

func (s *Service) loadEventAttendees(ctx context.Context, orgID, eventID string) ([]AttendeeRecord, error) {
	scope := db.ScopeFor(s.pool, orgID)
	rows, err := scope.Query(ctx,
		`SELECT COALESCE(a.email, u.email), COALESCE(a.display_name, u.name, '')
		 FROM calendar_event_attendees a
		 LEFT JOIN users u ON u.id = a.user_id
		 WHERE a.organisation_id = $1 AND a.event_id = $2
		 ORDER BY a.created_at ASC
		 LIMIT 100`,
		orgID, eventID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []AttendeeRecord
	for rows.Next() {
		var email *string
		var name string
		if err := rows.Scan(&email, &name); err != nil {
			return nil, err
		}
		if email != nil && strings.TrimSpace(*email) != "" {
			out = append(out, AttendeeRecord{Email: strings.TrimSpace(*email), DisplayName: strings.TrimSpace(name)})
		}
	}
	return out, rows.Err()
}

// PushLocalEntity performs a targeted outbound push for one modified or deleted
// BlakPath calendar_event or meeting across all eligible active connections in orgID.
func (s *Service) PushLocalEntity(ctx context.Context, orgID, entityType, entityID string, deleted bool) error {
	if !db.IsUUID(orgID) || !db.IsUUID(entityID) {
		return nil
	}
	scope := db.ScopeFor(s.pool, orgID)
	rows, err := scope.Query(ctx,
		`SELECT `+connSelectCols+`
		 FROM outlook_calendar_connections
		 WHERE organisation_id = $1
		   AND status = 'active'
		   AND sync_direction IN ('two_way', 'push_only')`,
		orgID,
	)
	if err != nil {
		return err
	}
	var conns []*ConnectionRow
	for rows.Next() {
		c, err := scanConnection(rows)
		if err != nil {
			rows.Close()
			return err
		}
		if c != nil {
			conns = append(conns, c)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	for _, conn := range conns {
		if entityType == EntityTypeCalendarEvent && !conn.SyncEvents {
			continue
		}
		if entityType == EntityTypeMeeting && !conn.SyncMeetings {
			continue
		}
		locked, err := s.acquireSyncLock(ctx, orgID, conn.ID)
		if err != nil || !locked {
			continue
		}
		s.pushLocalEntityForConnection(ctx, conn, entityType, entityID, deleted)
		s.releaseSyncLock(ctx, orgID, conn.ID)
	}
	return nil
}

func (s *Service) pushLocalEntityForConnection(ctx context.Context, conn *ConnectionRow, entityType, entityID string, deleted bool) {
	accessToken, err := s.EnsureFreshToken(ctx, conn.OrganisationID, conn.ID)
	if err != nil {
		return
	}
	scope := db.ScopeFor(s.pool, conn.OrganisationID)
	run := &SyncRunView{}

	switch entityType {
	case EntityTypeCalendarEvent:
		if deleted {
			item, err := scanSyncItem(scope.QueryRow(ctx,
				`SELECT `+syncItemSelectCols+`
				 FROM outlook_calendar_sync_items
				 WHERE organisation_id = $1 AND connection_id = $2 AND calendar_event_id = $3
				 LIMIT 1`,
				conn.OrganisationID, conn.ID, entityID,
			))
			if err != nil || item == nil || item.SyncState == SyncStateRemoteDeleted {
				return
			}
			if err := s.graph.DeleteEvent(ctx, accessToken, item.OutlookCalendarID, item.OutlookEventID); err == nil {
				_, _ = scope.Exec(ctx,
					`DELETE FROM outlook_calendar_sync_items WHERE organisation_id = $1 AND id = $2`,
					conn.OrganisationID, item.ID,
				)
			}
			return
		}
		var ev CalendarEventRecord
		err := scope.QueryRow(ctx,
			`SELECT id, organisation_id, title, description, location, start_at, end_at,
			        all_day, timezone, status, created_by_user_id, updated_at, deleted_at
			 FROM calendar_events
			 WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL
			 LIMIT 1`,
			conn.OrganisationID, entityID,
		).Scan(
			&ev.ID, &ev.OrganisationID, &ev.Title, &ev.Description, &ev.Location,
			&ev.StartAt, &ev.EndAt, &ev.AllDay, &ev.Timezone, &ev.Status,
			&ev.CreatedByUserID, &ev.UpdatedAt, &ev.DeletedAt,
		)
		if err != nil {
			return
		}
		if !conn.IncludeOrgWideEvents {
			isOwn := ev.CreatedByUserID != nil && *ev.CreatedByUserID == conn.UserID
			if !isOwn {
				var eligible bool
				_ = scope.QueryRow(ctx,
					`SELECT EXISTS(
						SELECT 1 FROM calendar_event_attendees
						WHERE organisation_id = $1 AND event_id = $2 AND user_id = $3
					) OR EXISTS(
						SELECT 1 FROM outlook_calendar_sync_items
						WHERE organisation_id = $1 AND connection_id = $4 AND calendar_event_id = $2
					)`,
					conn.OrganisationID, entityID, conn.UserID, conn.ID,
				).Scan(&eligible)
				if !eligible {
					return
				}
			}
		}
		if pushed, err := s.pushSingleCalendarEvent(ctx, conn, accessToken, ev, run); err == nil && pushed {
			_, _ = scope.Exec(ctx,
				`UPDATE outlook_calendar_connections SET last_outbound_at = $1, updated_at = $1
				 WHERE organisation_id = $2 AND id = $3`,
				s.now(), conn.OrganisationID, conn.ID,
			)
		}

	case EntityTypeMeeting:
		var m MeetingRecord
		err := scope.QueryRow(ctx,
			`SELECT id, organisation_id, title, scheduled_start, scheduled_end,
			        location, status, updated_at, deleted_at
			 FROM meetings
			 WHERE organisation_id = $1 AND id = $2
			 LIMIT 1`,
			conn.OrganisationID, entityID,
		).Scan(
			&m.ID, &m.OrganisationID, &m.Title, &m.ScheduledStart, &m.ScheduledEnd,
			&m.Location, &m.Status, &m.UpdatedAt, &m.DeletedAt,
		)
		if err != nil {
			return
		}
		if deleted {
			m.Status = "cancelled"
		}
		if pushed, err := s.pushSingleMeeting(ctx, conn, accessToken, m, run); err == nil && pushed {
			_, _ = scope.Exec(ctx,
				`UPDATE outlook_calendar_connections SET last_outbound_at = $1, updated_at = $1
				 WHERE organisation_id = $2 AND id = $3`,
				s.now(), conn.OrganisationID, conn.ID,
			)
		}
	}
}

// SweepOrganisation renews expiring Graph webhook subscriptions and enqueues
// (or runs directly if no enqueuer is wired) delta syncs for all active
// connections in orgID.
func (s *Service) SweepOrganisation(ctx context.Context, orgID, correlationID string) error {
	if !db.IsUUID(orgID) {
		return nil
	}
	scope := db.ScopeFor(s.pool, orgID)
	rows, err := scope.Query(ctx,
		`SELECT `+connSelectCols+`
		 FROM outlook_calendar_connections
		 WHERE organisation_id = $1 AND status = 'active'`,
		orgID,
	)
	if err != nil {
		return err
	}
	var conns []*ConnectionRow
	for rows.Next() {
		c, err := scanConnection(rows)
		if err != nil {
			rows.Close()
			return err
		}
		if c != nil {
			conns = append(conns, c)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	now := s.now()
	for _, conn := range conns {
		if s.cfg.WebhookEnabled() {
			needsRenew := conn.SubscriptionID == nil || *conn.SubscriptionID == "" ||
				conn.SubscriptionExpiresAt == nil || conn.SubscriptionExpiresAt.Before(now.Add(SubscriptionRenewBefore))
			if needsRenew {
				if tok, err := s.EnsureFreshToken(ctx, orgID, conn.ID); err == nil {
					_ = s.renewOrCreateWebhookSubscription(ctx, conn, tok)
				}
			}
		}
		if s.enqueueConnSync != nil {
			_ = s.enqueueConnSync(ctx, orgID, conn.ID, "delta", correlationID)
		} else {
			_, _ = s.SyncConnection(ctx, orgID, conn.ID, SyncOptions{Trigger: TriggerScheduled})
		}
	}
	return nil
}

func (s *Service) ensureWebhookSubscription(ctx context.Context, orgID, connID, accessToken, calendarID string) error {
	if !s.cfg.WebhookEnabled() {
		return nil
	}
	rawState, stateHash, err := GenerateOpaqueNonce()
	if err != nil {
		return err
	}
	expiresAt := s.now().Add(SubscriptionDuration)
	sub, err := s.graph.CreateSubscription(ctx, accessToken, calendarID, s.cfg.WebhookURL, rawState, expiresAt)
	if err != nil {
		return err
	}
	actualExpiry := expiresAt
	if parsed := ParseGraphTimestamp(sub.ExpirationDateTime); parsed != nil {
		actualExpiry = *parsed
	}
	scope := db.ScopeFor(s.pool, orgID)
	_, err = scope.Exec(ctx,
		`UPDATE outlook_calendar_connections
		 SET subscription_id = $1, subscription_client_state_hash = $2,
		     subscription_expires_at = $3, updated_at = $4
		 WHERE organisation_id = $5 AND id = $6`,
		sub.ID, stateHash, actualExpiry, s.now(), orgID, connID,
	)
	return err
}

func (s *Service) renewOrCreateWebhookSubscription(ctx context.Context, conn *ConnectionRow, accessToken string) error {
	if !s.cfg.WebhookEnabled() {
		return nil
	}
	expiresAt := s.now().Add(SubscriptionDuration)
	if conn.SubscriptionID != nil && *conn.SubscriptionID != "" {
		sub, err := s.graph.RenewSubscription(ctx, accessToken, *conn.SubscriptionID, expiresAt)
		if err == nil {
			actualExpiry := expiresAt
			if parsed := ParseGraphTimestamp(sub.ExpirationDateTime); parsed != nil {
				actualExpiry = *parsed
			}
			scope := db.ScopeFor(s.pool, conn.OrganisationID)
			_, err = scope.Exec(ctx,
				`UPDATE outlook_calendar_connections
				 SET subscription_expires_at = $1, updated_at = $2
				 WHERE organisation_id = $3 AND id = $4`,
				actualExpiry, s.now(), conn.OrganisationID, conn.ID,
			)
			return err
		}
	}
	return s.ensureWebhookSubscription(ctx, conn.OrganisationID, conn.ID, accessToken, conn.OutlookCalendarID)
}

func (s *Service) deleteWebhookSubscriptionBestEffort(ctx context.Context, orgID, connID string, subID *string) {
	if subID == nil || *subID == "" {
		return
	}
	tok, err := s.EnsureFreshToken(ctx, orgID, connID)
	if err != nil {
		return
	}
	_ = s.graph.DeleteSubscription(ctx, tok, *subID)
}

// RecordSyncAudit appends a zero-PII audit event for a manual Outlook sync run.
func (s *Service) RecordSyncAudit(ctx context.Context, connID string, run *SyncRunView) {
	if s.pool == nil || run == nil {
		return
	}
	reason := "outlook.sync_completed"
	result := audit.ResultSuccess
	if run.Status == RunStatusFailed {
		reason = "outlook.sync_failed"
		result = audit.ResultFailure
	}
	_, _ = audit.RecordAudit(ctx, s.pool, audit.EventInput{
		Action:       "calendar.outlook_synced",
		ResourceType: "outlook_calendar",
		ResourceID:   &connID,
		Result:       result,
		Reason:       &reason,
		After: &audit.MetaInput{
			Data: map[string]any{
				"trigger":       run.Trigger,
				"status":        run.Status,
				"pushedCreated": run.PushedCreated,
				"pushedUpdated": run.PushedUpdated,
				"pushedDeleted": run.PushedDeleted,
				"pulledCreated": run.PulledCreated,
				"pulledUpdated": run.PulledUpdated,
				"pulledDeleted": run.PulledDeleted,
				"conflictCount": run.ConflictCount,
			},
			Allow: []string{
				"trigger", "status", "pushedCreated", "pushedUpdated", "pushedDeleted",
				"pulledCreated", "pulledUpdated", "pulledDeleted", "conflictCount",
			},
		},
	})
}

func sanitizeSyncError(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, ErrReauthRequired) {
		return "Microsoft authorization expired; reconnect Outlook Calendar."
	}
	if errors.Is(err, ErrHostNotAllowed) {
		return "Microsoft Graph returned a disallowed host URL."
	}
	var gErr *GraphError
	if errors.As(err, &gErr) {
		return truncateString(fmt.Sprintf("Microsoft Graph error (%d %s)", gErr.StatusCode, gErr.Code), MaxErrorMessageLength)
	}
	return "Outlook calendar sync encountered an unexpected error."
}

func optNonEmpty(s string) *string {
	t := strings.TrimSpace(s)
	if t == "" {
		return nil
	}
	return &t
}

func absDuration(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}
