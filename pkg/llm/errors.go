package llm

import "errors"

// Error is a failed model call. An adapter returns it so the agent can tell a
// failure worth another attempt from one that is not, without knowing the
// provider.
type Error struct {
	// Retryable is true when the same request may succeed later: rate limits,
	// overload, server errors, a dropped connection or a call that timed out.
	Retryable bool
	// Status is the provider's HTTP status, or 0 when it never answered.
	Status  int
	Message string
	Err     error
}

func (e *Error) Error() string { return e.Message }
func (e *Error) Unwrap() error { return e.Err }

// IsRetryable reports whether err is an Error marked retryable.
func IsRetryable(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Retryable
}
