package domain

import (
	"errors"
	"fmt"
	"time"
)

// ErrorKind categorizes failures so CLI exit codes, HTTP statuses, and router
// failover rules never conflate "not found" with transport or policy errors.
type ErrorKind string

const (
	ErrKindNotFound         ErrorKind = "not_found"
	ErrKindRateLimited      ErrorKind = "rate_limited"
	ErrKindRegionRefused    ErrorKind = "region_refused"
	ErrKindAntiBotBlocked   ErrorKind = "antibot_blocked"
	ErrKindAuthRequired     ErrorKind = "auth_required"
	ErrKindValidationFailed ErrorKind = "validation_failed"
	ErrKindTransport        ErrorKind = "transport"
	ErrKindConflict         ErrorKind = "conflict"
	ErrKindNotImplemented   ErrorKind = "not_implemented"
)

var (
	ErrNotFound         = errors.New("not found")
	ErrRateLimited      = errors.New("rate limited")
	ErrRegionRefused    = errors.New("region refused")
	ErrAntiBotBlocked   = errors.New("anti-bot blocked")
	ErrAuthRequired     = errors.New("auth required")
	ErrValidationFailed = errors.New("validation failed")
	ErrTransport        = errors.New("transport error")
	ErrConflict         = errors.New("conflict")
	ErrNotImplemented   = errors.New("not implemented")
)

func sentinelForKind(kind ErrorKind) error {
	switch kind {
	case ErrKindNotFound:
		return ErrNotFound
	case ErrKindRateLimited:
		return ErrRateLimited
	case ErrKindRegionRefused:
		return ErrRegionRefused
	case ErrKindAntiBotBlocked:
		return ErrAntiBotBlocked
	case ErrKindAuthRequired:
		return ErrAuthRequired
	case ErrKindValidationFailed:
		return ErrValidationFailed
	case ErrKindTransport:
		return ErrTransport
	case ErrKindConflict:
		return ErrConflict
	case ErrKindNotImplemented:
		return ErrNotImplemented
	}
	return ErrTransport
}

// Error carries a typed ErrorKind alongside safe diagnostic context.
type Error struct {
	Kind       ErrorKind
	Op         string
	Msg        string
	Err        error
	RetryAfter time.Duration
}

func (e *Error) WithRetryAfter(d time.Duration) *Error {
	if e != nil {
		e.RetryAfter = d
	}
	return e
}

func RetryAfter(err error) time.Duration {
	var de *Error
	if errors.As(err, &de) {
		return de.RetryAfter
	}
	return 0
}

func NewError(kind ErrorKind, op, msg string, cause error) *Error {
	return &Error{
		Kind: kind,
		Op:   op,
		Msg:  msg,
		Err:  cause,
	}
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	prefix := string(e.Kind)
	if e.Op != "" {
		prefix = fmt.Sprintf("%s: %s", e.Op, e.Kind)
	}
	switch {
	case e.Msg != "" && e.Err != nil:
		return fmt.Sprintf("%s: %s: %v", prefix, e.Msg, e.Err)
	case e.Msg != "":
		return fmt.Sprintf("%s: %s", prefix, e.Msg)
	case e.Err != nil:
		return fmt.Sprintf("%s: %v", prefix, e.Err)
	default:
		return prefix
	}
}

func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// Is matches both sentinel errors (ErrNotFound, etc.) and matching ErrorKinds.
func (e *Error) Is(target error) bool {
	if e == nil {
		return false
	}
	if errors.Is(sentinelForKind(e.Kind), target) {
		return true
	}
	var other *Error
	if errors.As(target, &other) {
		return other.Kind == e.Kind
	}
	return false
}

func IsKind(err error, kind ErrorKind) bool {
	return errors.Is(err, sentinelForKind(kind))
}
