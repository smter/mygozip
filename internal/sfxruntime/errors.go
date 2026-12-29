package sfxruntime

import (
	"context"
	"errors"
	"fmt"
)

// Stable error codes. Messages are safe, localized text and never contain a
// password, archive content or credential value.
const (
	CodeInvalidRequest        = "InvalidRequest"
	CodeSelfInvalid           = "SelfInvalid"
	CodeSelfArchMismatch      = "SelfArchMismatch"
	CodeResourceMismatch      = "ResourceMismatch"
	CodeRuntimeMismatch       = "RuntimeMismatch"
	CodeUnsafeStem            = "UnsafeStem"
	CodeUnsafeName            = "UnsafeName"
	CodeTempUnavailable       = "TempUnavailable"
	CodeTempInsecure          = "TempInsecure"
	CodePayloadMismatch       = "PayloadMismatch"
	CodeEngineUnavailable     = "EngineUnavailable"
	CodeExtractionUnavailable = "ExtractionUnavailable"
	CodeUnsupportedPayload    = "UnsupportedPayload"
	CodeUnsafeTarget          = "UnsafeTarget"
	CodeAlreadyRunning        = "AlreadyRunning"
	CodeCancelled             = "Cancelled"
	CodeConflict              = "Conflict"
	CodeCleanupIncomplete     = "CleanupIncomplete"
	CodeIO                    = "IO"
)

// Error is a stable SFX runtime failure. Code is machine-readable; Message is
// already localized safe text; Err is an optional underlying cause that is
// never rendered to the user verbatim (it may contain host paths).
type Error struct {
	Code    string
	Message string
	Err     error
}

func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}
	if e.Message != "" {
		return e.Code + ": " + e.Message
	}
	return e.Code
}

func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// ErrCancelled is returned by a UI implementation when the user cancels.
var ErrCancelled = errors.New("sfxruntime: cancelled")

// IsCancelled reports whether err represents a user cancellation.
func IsCancelled(err error) bool {
	return errors.Is(err, ErrCancelled) || errors.Is(err, context.Canceled)
}

// IsCode reports whether err is an *Error with code.
func IsCode(err error, code string) bool {
	var e *Error
	if errors.As(err, &e) {
		return e.Code == code
	}
	return false
}

func newError(code, message string, cause error) *Error {
	return &Error{Code: code, Message: message, Err: cause}
}

func errorf(code, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}
