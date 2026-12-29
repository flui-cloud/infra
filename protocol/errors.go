package protocol

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Code says what kind of failure this is, in terms Flui can act on.
type Code string

const (
	InvalidCredentials  Code = "invalid_credentials"
	PermissionDenied    Code = "permission_denied"
	AccessBlocked       Code = "access_blocked"
	Quota               Code = "quota"
	Capacity            Code = "capacity"
	NotFound            Code = "not_found"
	Conflict            Code = "conflict"
	RateLimited         Code = "rate_limited"
	InvalidRequest      Code = "invalid_request"
	Unavailable         Code = "unavailable"
	Timeout             Code = "timeout"
	NotSupported        Code = "not_supported"
	NewerBookmark       Code = "newer_bookmark"
	UnsupportedContract Code = "unsupported_contract"
	Internal            Code = "internal"
)

// ProviderError is what the provider itself said.
type ProviderError struct {
	Code    string `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
}

// Error is a failure in the shape the contract gives it.
type Error struct {
	Code         Code           `json:"code"`
	Message      string         `json:"message"`
	Retryable    bool           `json:"retryable,omitempty"`
	RetryAfterMs int64          `json:"retryAfterMs,omitempty"`
	Field        string         `json:"field,omitempty"`
	Limit        string         `json:"limit,omitempty"`
	Permission   string         `json:"permission,omitempty"`
	Provider     *ProviderError `json:"provider,omitempty"`
}

func (e *Error) Error() string { return string(e.Code) + ": " + e.Message }

// Errorf builds an error whose retry hint follows from its code.
func Errorf(code Code, format string, args ...any) *Error {
	e := &Error{Code: code, Message: fmt.Sprintf(format, args...)}
	switch code {
	case Capacity, RateLimited, Unavailable, Timeout:
		e.Retryable = true
	}
	return e
}

// Invalid names the parameter that was refused.
func Invalid(field, format string, args ...any) *Error {
	e := Errorf(InvalidRequest, format, args...)
	e.Field = field
	return e
}

// After sets how long to wait before trying again.
func (e *Error) After(d time.Duration) *Error {
	e.Retryable = true
	e.RetryAfterMs = d.Milliseconds()
	return e
}

// From attaches what the provider said.
func (e *Error) From(code, message string) *Error {
	e.Provider = &ProviderError{Code: code, Message: message}
	return e
}

// Is reports whether err carries this code.
func Is(err error, code Code) bool {
	var e *Error
	return errors.As(err, &e) && e.Code == code
}

func asError(ctx context.Context, err error) *Error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return Errorf(Timeout, "The provider did not answer in time.")
	}
	return Errorf(Internal, "The provider module failed: %v", err)
}
