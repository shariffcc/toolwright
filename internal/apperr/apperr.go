// Package apperr defines Toolwright's error type and how errors map to the
// documented exit codes and the JSON envelope's error object.
//
// Tools return *apperr.Error when the failure category matters to the user
// (bad usage, a failed check, missing permissions, an aborted confirmation).
// Any other error is treated as a general failure (exit 1).
package apperr

import (
	"context"
	"errors"
	"fmt"
	"os"
)

// Code is a stable, machine-readable error identifier. It appears in the
// JSON envelope as error.code, so values must never be renamed.
type Code string

// Error codes. Each one maps to exactly one exit code (see ExitCode).
const (
	CodeInternal             Code = "internal"              // exit 1
	CodeNotFound             Code = "not_found"             // exit 1: the thing to act on does not exist
	CodeUsage                Code = "usage"                 // exit 2
	CodeCheckFailed          Code = "check_failed"          // exit 3
	CodePermissionDenied     Code = "permission_denied"     // exit 4
	CodeAborted              Code = "aborted"               // exit 5
	CodeConfirmationRequired Code = "confirmation_required" // exit 5
	// CodeNetworkUnavailable (v1.2, exit 1): a network command (net, dns,
	// http, version --check) could not reach the network at all.
	CodeNetworkUnavailable Code = "network_unavailable"
)

// Exit codes documented in PLAN.md §4.
const (
	ExitOK               = 0
	ExitError            = 1
	ExitUsage            = 2
	ExitCheckFailed      = 3
	ExitPermissionDenied = 4
	ExitAborted          = 5
)

// Error is an error with a category (Code) and a human message.
// Err is the underlying cause, if any; it is kept so callers can still use
// errors.Is / errors.As on the original error.
type Error struct {
	Code    Code
	Message string
	Err     error
}

// Error implements the built-in error interface. Any type with an
// `Error() string` method is an error in Go; no "implements" keyword needed.
func (e *Error) Error() string {
	switch {
	case e.Message != "" && e.Err != nil:
		return e.Message + ": " + e.Err.Error()
	case e.Message != "":
		return e.Message
	case e.Err != nil:
		return e.Err.Error()
	default:
		return string(e.Code)
	}
}

// Unwrap lets errors.Is and errors.As look "through" this error to its cause.
func (e *Error) Unwrap() error { return e.Err }

// New returns an *Error with the given code and message.
func New(code Code, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// Wrap attaches a code and message to an existing error.
func Wrap(code Code, err error, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...), Err: err}
}

// Usage is shorthand for New(CodeUsage, ...).
func Usage(format string, args ...any) *Error { return New(CodeUsage, format, args...) }

// CodeOf reports the Code for any error. errors.As walks the chain of wrapped
// errors (created with fmt.Errorf("...: %w", err) or *Error.Err) and stops at
// the first *Error it finds.
func CodeOf(err error) Code {
	if err == nil {
		return ""
	}
	var ae *Error
	if errors.As(err, &ae) {
		return ae.Code
	}
	// Plain OS permission errors (EACCES/EPERM) still deserve exit 4 so the
	// user gets the "try sudo" hint, even if a tool forgot to wrap them.
	if errors.Is(err, os.ErrPermission) {
		return CodePermissionDenied
	}
	// Ctrl-C cancels the root context; treat it as the user aborting.
	if errors.Is(err, context.Canceled) {
		return CodeAborted
	}
	return CodeInternal
}

// ExitCode maps an error to the process exit code.
func ExitCode(err error) int {
	if err == nil {
		return ExitOK
	}
	switch CodeOf(err) {
	case CodeUsage:
		return ExitUsage
	case CodeCheckFailed:
		return ExitCheckFailed
	case CodePermissionDenied:
		return ExitPermissionDenied
	case CodeAborted, CodeConfirmationRequired:
		return ExitAborted
	default:
		return ExitError
	}
}
