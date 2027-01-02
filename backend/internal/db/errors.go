package db

import (
	"errors"
	"time"
)

// TenantKeyUnavailableMessage is the fixed client-safe copy shown for 423/503
// tenant encryption key unavailability (matching src/lib/encryption/errors.ts).
const TenantKeyUnavailableMessage = "Your organisation's encryption key is unavailable. Contact your key administrator."

// ResourceConflict describes a conflicting resource returned on HTTP 409
// RESOURCE_CONFLICT (e.g., calendar booking collisions).
type ResourceConflict struct {
	ID      string    `json:"id"`
	Title   string    `json:"title"`
	StartAt time.Time `json:"startAt"`
}

// AppError is a typed domain/HTTP error carrying a fixed, client-safe phrase
// and stable error code matching src/lib/http/error-response.ts.
type AppError struct {
	HTTPStatus int
	Code       string
	Message    string
	Conflicts  []ResourceConflict
	RetryAfter int
	Err        error
}

// Error implements the error interface.
func (e *AppError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Message
	}
	return e.Code
}

// Unwrap returns the wrapped internal error, if any.
func (e *AppError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// Is allows errors.Is comparisons by HTTPStatus + Code when comparing against
// sentinel *AppError values (e.g. ErrBreakGlassReadOnly).
func (e *AppError) Is(target error) bool {
	t, ok := target.(*AppError)
	if !ok || e == nil || t == nil {
		return false
	}
	return e.HTTPStatus == t.HTTPStatus && e.Code == t.Code
}

// WithCause attaches an internal error for server-side logging without altering
// the client-facing Message.
func (e *AppError) WithCause(err error) *AppError {
	cp := *e
	cp.Err = err
	return &cp
}

// NewAppError creates a client-safe domain error.
func NewAppError(status int, code, message string) *AppError {
	return &AppError{
		HTTPStatus: status,
		Code:       code,
		Message:    message,
	}
}

// Sentinel errors for common guards and isolation violations.
var (
	ErrBreakGlassReadOnly   = NewAppError(403, "BREAK_GLASS_READ_ONLY", "Break-glass access is read-only.")
	ErrTenantContextMissing = NewAppError(403, "FORBIDDEN", "Forbidden")
	ErrTenantIsolation      = NewAppError(403, "FORBIDDEN", "Forbidden")
)

func pickMsg(def string, msg []string) string {
	if len(msg) > 0 && msg[0] != "" {
		return msg[0]
	}
	return def
}

// ErrInvalidRequest returns HTTP 400 INVALID_REQUEST.
func ErrInvalidRequest(msg ...string) *AppError {
	return NewAppError(400, "INVALID_REQUEST", pickMsg("Invalid request", msg))
}

// ErrValidation returns HTTP 400 VALIDATION_ERROR.
func ErrValidation(msg ...string) *AppError {
	return NewAppError(400, "VALIDATION_ERROR", pickMsg("Invalid request", msg))
}

// ErrUnauthorized returns HTTP 401 UNAUTHORIZED.
func ErrUnauthorized(msg ...string) *AppError {
	return NewAppError(401, "UNAUTHORIZED", pickMsg("Unauthorized", msg))
}

// ErrStepUpRequired returns HTTP 401 STEP_UP_REQUIRED.
func ErrStepUpRequired() *AppError {
	return NewAppError(401, "STEP_UP_REQUIRED", "Re-authentication required")
}

// ErrForbidden returns HTTP 403 FORBIDDEN.
func ErrForbidden(msg ...string) *AppError {
	return NewAppError(403, "FORBIDDEN", pickMsg("Forbidden", msg))
}

// ErrStaffMFARequired returns HTTP 403 STAFF_MFA_REQUIRED.
func ErrStaffMFARequired() *AppError {
	return NewAppError(403, "STAFF_MFA_REQUIRED", "A verified second factor is required")
}

// ErrNotFound returns HTTP 404 NOT_FOUND.
func ErrNotFound(msg ...string) *AppError {
	return NewAppError(404, "NOT_FOUND", pickMsg("Not found", msg))
}

// ErrConflict returns HTTP 409 CONFLICT.
func ErrConflict(msg ...string) *AppError {
	return NewAppError(409, "CONFLICT", pickMsg("Conflict", msg))
}

// ErrConcurrencyConflict returns HTTP 409 CONCURRENCY_CONFLICT.
func ErrConcurrencyConflict(msg ...string) *AppError {
	return NewAppError(409, "CONCURRENCY_CONFLICT", pickMsg("Record was modified by another request", msg))
}

// ErrResourceConflict returns HTTP 409 RESOURCE_CONFLICT with conflict details.
func ErrResourceConflict(conflicts []ResourceConflict) *AppError {
	return &AppError{
		HTTPStatus: 409,
		Code:       "RESOURCE_CONFLICT",
		Message:    "Resource conflict",
		Conflicts:  conflicts,
	}
}

// ErrNoActiveOrganisation returns HTTP 409 NO_ACTIVE_ORGANISATION.
func ErrNoActiveOrganisation() *AppError {
	return NewAppError(409, "NO_ACTIVE_ORGANISATION", "No active organisation")
}

// ErrTenantKeyLocked returns HTTP 423 TENANT_KEY_LOCKED.
func ErrTenantKeyLocked() *AppError {
	return NewAppError(423, "TENANT_KEY_LOCKED", TenantKeyUnavailableMessage)
}

// ErrRateLimited returns HTTP 429 RATE_LIMITED with RetryAfter >= 1s.
func ErrRateLimited(retryAfter int) *AppError {
	if retryAfter < 1 {
		retryAfter = 1
	}
	return &AppError{
		HTTPStatus: 429,
		Code:       "RATE_LIMITED",
		Message:    "Too many requests",
		RetryAfter: retryAfter,
	}
}

// ErrTenantKeyUnavailable returns HTTP 503 TENANT_KEY_UNAVAILABLE.
func ErrTenantKeyUnavailable() *AppError {
	return NewAppError(503, "TENANT_KEY_UNAVAILABLE", TenantKeyUnavailableMessage)
}

// AsAppError extracts an *AppError from err if present in its error chain.
func AsAppError(err error) (*AppError, bool) {
	var appErr *AppError
	if errors.As(err, &appErr) {
		return appErr, true
	}
	return nil, false
}
