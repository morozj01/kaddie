package llm

import "errors"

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

func IsRetryable(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Retryable
}
