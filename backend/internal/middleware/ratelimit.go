package middleware

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/jusso-dev/BlakPath/backend/internal/config"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
)

// RedisLimitWait bounds how long a request waits on Redis for a rate-limit
// check before failing closed (matching REDIS_LIMIT_WAIT_MS).
const RedisLimitWait = 2 * time.Second

// CounterValue represents a fixed-window count and its remaining TTL in seconds.
type CounterValue struct {
	Count  int64
	TTLSec int
}

// CounterStore backs shared fixed-window rate limits and sign-in lockout state.
type CounterStore interface {
	Increment(ctx context.Context, key string, ttlSec int) (CounterValue, error)
	Get(ctx context.Context, key string) (*CounterValue, error)
	Set(ctx context.Context, key string, count int64, ttlSec int) error
	Delete(ctx context.Context, key string) error
}

var incrementLuaScript = redis.NewScript(`
local current = redis.call('INCR', KEYS[1])
if current == 1 then
  redis.call('EXPIRE', KEYS[1], ARGV[1])
else
  local ttl = redis.call('TTL', KEYS[1])
  if ttl < 0 then
    redis.call('EXPIRE', KEYS[1], ARGV[1])
  end
end
local ttl = redis.call('TTL', KEYS[1])
return {current, ttl}
`)

// RedisCounterStore implements CounterStore over go-redis with atomic Lua
// INCR+EXPIRE and a bounded deadline so Redis stalls fail closed.
type RedisCounterStore struct {
	client *redis.Client
	wait   time.Duration
}

// NewRedisCounterStore wraps a go-redis client with a fail-closed timeout.
func NewRedisCounterStore(client *redis.Client) *RedisCounterStore {
	return &RedisCounterStore{
		client: client,
		wait:   RedisLimitWait,
	}
}

func (s *RedisCounterStore) withDeadline(ctx context.Context) (context.Context, context.CancelFunc) {
	if s.wait <= 0 {
		return context.WithTimeout(ctx, RedisLimitWait)
	}
	return context.WithTimeout(ctx, s.wait)
}

func (s *RedisCounterStore) Increment(ctx context.Context, key string, ttlSec int) (CounterValue, error) {
	if s == nil || s.client == nil {
		return CounterValue{}, errors.New("redis client unavailable")
	}
	cctx, cancel := s.withDeadline(ctx)
	defer cancel()

	raw, err := incrementLuaScript.Run(cctx, s.client, []string{key}, ttlSec).Slice()
	if err != nil {
		return CounterValue{}, err
	}
	if len(raw) < 2 {
		return CounterValue{}, errors.New("unexpected redis counter reply")
	}
	count, err := toInt64(raw[0])
	if err != nil {
		return CounterValue{}, err
	}
	ttl, err := toInt64(raw[1])
	if err != nil {
		return CounterValue{}, err
	}
	if ttl <= 0 {
		ttl = int64(ttlSec)
	}
	return CounterValue{Count: count, TTLSec: int(ttl)}, nil
}

func (s *RedisCounterStore) Get(ctx context.Context, key string) (*CounterValue, error) {
	if s == nil || s.client == nil {
		return nil, errors.New("redis client unavailable")
	}
	cctx, cancel := s.withDeadline(ctx)
	defer cancel()

	pipe := s.client.Pipeline()
	getCmd := pipe.Get(cctx, key)
	ttlCmd := pipe.TTL(cctx, key)
	_, err := pipe.Exec(cctx)
	if err != nil && !errors.Is(err, redis.Nil) {
		return nil, err
	}
	raw, getErr := getCmd.Result()
	if errors.Is(getErr, redis.Nil) {
		return nil, nil
	}
	if getErr != nil {
		return nil, getErr
	}
	count, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return nil, err
	}
	ttlDur, ttlErr := ttlCmd.Result()
	if ttlErr != nil {
		return nil, ttlErr
	}
	ttlSec := int(math.Ceil(ttlDur.Seconds()))
	if ttlSec < 0 {
		ttlSec = 0
	}
	return &CounterValue{Count: count, TTLSec: ttlSec}, nil
}

func (s *RedisCounterStore) Set(ctx context.Context, key string, count int64, ttlSec int) error {
	if s == nil || s.client == nil {
		return errors.New("redis client unavailable")
	}
	cctx, cancel := s.withDeadline(ctx)
	defer cancel()
	return s.client.Set(cctx, key, strconv.FormatInt(count, 10), time.Duration(ttlSec)*time.Second).Err()
}

func (s *RedisCounterStore) Delete(ctx context.Context, key string) error {
	if s == nil || s.client == nil {
		return errors.New("redis client unavailable")
	}
	cctx, cancel := s.withDeadline(ctx)
	defer cancel()
	return s.client.Del(cctx, key).Err()
}

func toInt64(v any) (int64, error) {
	switch n := v.(type) {
	case int64:
		return n, nil
	case int:
		return int64(n), nil
	case string:
		return strconv.ParseInt(n, 10, 64)
	default:
		return 0, fmt.Errorf("unexpected integer type %T", v)
	}
}

type memoryEntry struct {
	count     int64
	expiresAt time.Time
}

// MemoryCounterStore is a thread-safe in-memory CounterStore for unit tests.
type MemoryCounterStore struct {
	mu      sync.Mutex
	entries map[string]*memoryEntry
	Now     func() time.Time
}

// NewMemoryCounterStore creates an in-memory CounterStore.
func NewMemoryCounterStore(now func() time.Time) *MemoryCounterStore {
	if now == nil {
		now = time.Now
	}
	return &MemoryCounterStore{
		entries: make(map[string]*memoryEntry),
		Now:     now,
	}
}

func (m *MemoryCounterStore) liveLocked(key string, now time.Time) *memoryEntry {
	entry, ok := m.entries[key]
	if !ok {
		return nil
	}
	if !entry.expiresAt.After(now) {
		delete(m.entries, key)
		return nil
	}
	return entry
}

func (m *MemoryCounterStore) Increment(_ context.Context, key string, ttlSec int) (CounterValue, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.Now()
	entry := m.liveLocked(key, now)
	if entry == nil {
		m.entries[key] = &memoryEntry{
			count:     1,
			expiresAt: now.Add(time.Duration(ttlSec) * time.Second),
		}
		return CounterValue{Count: 1, TTLSec: ttlSec}, nil
	}
	entry.count++
	ttl := int(math.Ceil(entry.expiresAt.Sub(now).Seconds()))
	if ttl < 1 {
		ttl = 1
	}
	return CounterValue{Count: entry.count, TTLSec: ttl}, nil
}

func (m *MemoryCounterStore) Get(_ context.Context, key string) (*CounterValue, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.Now()
	entry := m.liveLocked(key, now)
	if entry == nil {
		return nil, nil
	}
	ttl := int(math.Ceil(entry.expiresAt.Sub(now).Seconds()))
	if ttl < 1 {
		ttl = 1
	}
	return &CounterValue{Count: entry.count, TTLSec: ttl}, nil
}

func (m *MemoryCounterStore) Set(_ context.Context, key string, count int64, ttlSec int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.Now()
	m.entries[key] = &memoryEntry{
		count:     count,
		expiresAt: now.Add(time.Duration(ttlSec) * time.Second),
	}
	return nil
}

func (m *MemoryCounterStore) Delete(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.entries, key)
	return nil
}

// RateLimitPolicy defines a fixed-window rate limit per IP and per subject/key.
type RateLimitPolicy struct {
	Scope      string
	WindowSec  int
	IPMax      int64
	SubjectMax int64
}

// RequestLimits mirrors REQUEST_LIMITS in src/lib/http/request-limits.ts.
var RequestLimits = struct {
	CreateAccount      RateLimitPolicy
	PublicFormPost     RateLimitPolicy
	PublicFormDraft    RateLimitPolicy
	PublicFormFile     RateLimitPolicy
	FormPage           RateLimitPolicy
	VerifyPage         RateLimitPolicy
	CorrespondencePage RateLimitPolicy
	InvitationAccept   RateLimitPolicy
	API                RateLimitPolicy
	MCP                RateLimitPolicy
	SCIM               RateLimitPolicy
	EmailEvents        RateLimitPolicy
}{
	CreateAccount:      RateLimitPolicy{Scope: "create-account", WindowSec: 60, IPMax: 5, SubjectMax: 5},
	PublicFormPost:     RateLimitPolicy{Scope: "public-form", WindowSec: 60, IPMax: 20, SubjectMax: 10},
	PublicFormDraft:    RateLimitPolicy{Scope: "public-form-draft", WindowSec: 60, IPMax: 120, SubjectMax: 60},
	PublicFormFile:     RateLimitPolicy{Scope: "public-form-file", WindowSec: 60, IPMax: 30, SubjectMax: 20},
	FormPage:           RateLimitPolicy{Scope: "form-page", WindowSec: 60, IPMax: 60, SubjectMax: 30},
	VerifyPage:         RateLimitPolicy{Scope: "verify-page", WindowSec: 60, IPMax: 30, SubjectMax: 15},
	CorrespondencePage: RateLimitPolicy{Scope: "correspondence-page", WindowSec: 60, IPMax: 30, SubjectMax: 15},
	InvitationAccept:   RateLimitPolicy{Scope: "invitation-accept", WindowSec: 60, IPMax: 10, SubjectMax: 5},
	API:                RateLimitPolicy{Scope: "v1", WindowSec: 60, IPMax: 60, SubjectMax: 120},
	MCP:                RateLimitPolicy{Scope: "mcp", WindowSec: 60, IPMax: 30, SubjectMax: 60},
	SCIM:               RateLimitPolicy{Scope: "scim", WindowSec: 60, IPMax: 20, SubjectMax: 60},
	EmailEvents:        RateLimitPolicy{Scope: "email-events", WindowSec: 60, IPMax: 30, SubjectMax: 60},
}

// CounterKey builds the canonical rate-limit Redis key:
// platform:rl:<scope>:<kind>:<identity>.
func CounterKey(scope, kind, identity string) string {
	return fmt.Sprintf("platform:rl:%s:%s:%s", scope, kind, identity)
}

// HashIdentity hashes raw tokens or secrets with SHA-256 hex before they touch
// Redis keys.
func HashIdentity(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// RateLimiter enforces fixed-window fail-closed rate limits backed by a
// CounterStore.
type RateLimiter struct {
	Store  CounterStore
	Config *config.Config
}

// NewRateLimiter constructs a fail-closed RateLimiter.
func NewRateLimiter(store CounterStore, cfg *config.Config) *RateLimiter {
	return &RateLimiter{Store: store, Config: cfg}
}

// Check increments the fixed-window counter and reports whether the request is
// allowed. Any store error fails closed with (false, policy.WindowSec).
func (rl *RateLimiter) Check(ctx context.Context, policy RateLimitPolicy, kind, identity string, max int64) (bool, int) {
	if rl == nil || rl.Store == nil {
		return false, maxRetry(policy.WindowSec)
	}
	val, err := rl.Store.Increment(ctx, CounterKey(policy.Scope, kind, identity), policy.WindowSec)
	if err != nil {
		return false, maxRetry(policy.WindowSec)
	}
	if val.Count <= max {
		return true, 0
	}
	return false, maxRetry(val.TTLSec)
}

// LimitIP checks the per-IP limit for policy.
func (rl *RateLimiter) LimitIP(ctx context.Context, policy RateLimitPolicy, ip string) (bool, int) {
	if ip == "" {
		ip = UnknownClientIP
	}
	return rl.Check(ctx, policy, "ip", ip, policy.IPMax)
}

// LimitSubject hashes rawSubject before checking the per-token limit.
// Empty rawSubject is skipped (allowed).
func (rl *RateLimiter) LimitSubject(ctx context.Context, policy RateLimitPolicy, rawSubject string) (bool, int) {
	if rawSubject == "" {
		return true, 0
	}
	return rl.Check(ctx, policy, "token", HashIdentity(rawSubject), policy.SubjectMax)
}

// LimitKey checks the per-key limit for an opaque database key ID.
// An empty keyID fails closed.
func (rl *RateLimiter) LimitKey(ctx context.Context, policy RateLimitPolicy, keyID string) (bool, int) {
	if keyID == "" {
		return false, maxRetry(policy.WindowSec)
	}
	return rl.Check(ctx, policy, "key", keyID, policy.SubjectMax)
}

// EnforcePair checks both IP and optional raw subject limits.
func (rl *RateLimiter) EnforcePair(ctx context.Context, policy RateLimitPolicy, ip, rawSubject string) (bool, int) {
	if ok, retry := rl.LimitIP(ctx, policy, ip); !ok {
		return false, retry
	}
	return rl.LimitSubject(ctx, policy, rawSubject)
}

// Middleware enforces the IP rate limit for policy on incoming HTTP requests.
func (rl *RateLimiter) Middleware(policy RateLimitPolicy) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ip := ClientIPForLimits(r, rl.Config)
			if ok, retry := rl.LimitIP(r.Context(), policy, ip); !ok {
				WriteError(w, r, db.ErrRateLimited(retry))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func maxRetry(sec int) int {
	if sec < 1 {
		return 1
	}
	return sec
}

// Sign-in guard thresholds matching SIGN_IN_GUARD in src/lib/auth/sign-in-guard.ts.
const (
	SignInGuardWindowSec   = 15 * 60
	SignInGuardLockSec     = 15 * 60
	SignInGuardLockAfter   = 10
	SignInGuardMildAfter   = 4
	SignInGuardStrongAfter = 7
	SignInGuardMildDelay   = 400 * time.Millisecond
	SignInGuardStrongDelay = 1200 * time.Millisecond
)

// SignInDecision is the outcome of evaluating prior sign-in failures for an account.
type SignInDecision struct {
	Locked     bool
	RetryAfter int
	Delay      time.Duration
}

// DelayForFailures returns the progressive delay before checking a password.
func DelayForFailures(priorFailures int64) time.Duration {
	if priorFailures >= SignInGuardStrongAfter {
		return SignInGuardStrongDelay
	}
	if priorFailures >= SignInGuardMildAfter {
		return SignInGuardMildDelay
	}
	return 0
}

// SignInGuard provides per-account progressive delay and lockout keyed by an
// HMAC-SHA256 digest of the normalised email under BETTER_AUTH_SECRET.
type SignInGuard struct {
	Store  CounterStore
	Secret string
	Sleep  func(ctx context.Context, d time.Duration) error
}

// NewSignInGuard constructs a per-account sign-in guard.
func NewSignInGuard(store CounterStore, secret string) *SignInGuard {
	return &SignInGuard{
		Store:  store,
		Secret: secret,
		Sleep:  sleepWithContext,
	}
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (g *SignInGuard) accountDigest(email string) string {
	normalised := strings.ToLower(strings.TrimSpace(email))
	mac := hmac.New(sha256.New, []byte(g.Secret))
	mac.Write([]byte(normalised))
	return hex.EncodeToString(mac.Sum(nil))
}

func (g *SignInGuard) failureKey(email string) string {
	return "platform:auth:sign-in:" + g.accountDigest(email)
}

func (g *SignInGuard) lockKey(email string) string {
	return "platform:auth:sign-in-lock:" + g.accountDigest(email)
}

// Decide evaluates whether a sign-in attempt for email is locked or delayed.
// Store errors fail closed (Locked: true, RetryAfter: SignInGuardLockSec).
func (g *SignInGuard) Decide(ctx context.Context, email string) SignInDecision {
	if g == nil || g.Store == nil {
		return SignInDecision{Locked: true, RetryAfter: SignInGuardLockSec}
	}
	lock, err := g.Store.Get(ctx, g.lockKey(email))
	if err != nil {
		return SignInDecision{Locked: true, RetryAfter: SignInGuardLockSec}
	}
	if lock != nil && lock.Count > 0 {
		return SignInDecision{Locked: true, RetryAfter: maxRetry(lock.TTLSec)}
	}
	priorVal, err := g.Store.Get(ctx, g.failureKey(email))
	if err != nil {
		return SignInDecision{Locked: true, RetryAfter: SignInGuardLockSec}
	}
	var prior int64
	if priorVal != nil {
		prior = priorVal.Count
	}
	if prior >= SignInGuardLockAfter {
		return SignInDecision{Locked: true, RetryAfter: SignInGuardLockSec}
	}
	return SignInDecision{
		Locked: false,
		Delay:  DelayForFailures(prior),
	}
}

// Guard runs before password verification: returns 429 db.ErrRateLimited if
// locked, or sleeps for the progressive delay.
func (g *SignInGuard) Guard(ctx context.Context, email string) error {
	dec := g.Decide(ctx, email)
	if dec.Locked {
		return db.ErrRateLimited(dec.RetryAfter)
	}
	if dec.Delay > 0 {
		sleepFn := g.Sleep
		if sleepFn == nil {
			sleepFn = sleepWithContext
		}
		if err := sleepFn(ctx, dec.Delay); err != nil {
			return err
		}
	}
	return nil
}

// NoteResult records a sign-in outcome: failed=true increments the failure
// window (locking at SignInGuardLockAfter); failed=false clears failure & lock
// state. Store write failures are non-fatal (the password check already ran).
func (g *SignInGuard) NoteResult(ctx context.Context, email string, failed bool) {
	if g == nil || g.Store == nil {
		return
	}
	if !failed {
		_ = g.Store.Delete(ctx, g.failureKey(email))
		_ = g.Store.Delete(ctx, g.lockKey(email))
		return
	}
	val, err := g.Store.Increment(ctx, g.failureKey(email), SignInGuardWindowSec)
	if err != nil {
		return
	}
	if val.Count >= SignInGuardLockAfter {
		_ = g.Store.Set(ctx, g.lockKey(email), 1, SignInGuardLockSec)
	}
}

// ErrorEnvelope is the canonical JSON error body returned by all API routes.
type ErrorEnvelope struct {
	Error     string                `json:"error"`
	Code      string                `json:"code"`
	RequestID string                `json:"requestId"`
	Conflicts []db.ResourceConflict `json:"conflicts,omitempty"`
}

// WriteJSON encodes data as JSON with status and Content-Type: application/json.
func WriteJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

// WriteError maps err to BlakPath's canonical {error, code, requestId} JSON
// envelope. Unknown errors never leak internal error messages.
func WriteError(w http.ResponseWriter, r *http.Request, err error) {
	var reqID string
	if r != nil {
		reqID = GetRequestID(r.Context())
	}
	if reqID == "" {
		reqID = db.NewUUIDv7()
	}

	if appErr, ok := db.AsAppError(err); ok {
		status := appErr.HTTPStatus
		if status == 0 {
			status = http.StatusInternalServerError
		}
		if status == http.StatusTooManyRequests {
			sec := strconv.Itoa(maxRetry(appErr.RetryAfter))
			w.Header().Set("Retry-After", sec)
			w.Header().Set("X-Retry-After", sec)
		}
		WriteJSON(w, status, ErrorEnvelope{
			Error:     appErr.Message,
			Code:      appErr.Code,
			RequestID: reqID,
			Conflicts: appErr.Conflicts,
		})
		return
	}

	WriteJSON(w, http.StatusInternalServerError, ErrorEnvelope{
		Error:     "Internal error",
		Code:      "INTERNAL_ERROR",
		RequestID: reqID,
	})
}
