package cli

import "errors"

// Keep diagnostics distinct from ExitError. A child exiting with 2 or 3
// should propagate its status without printing a CLI error.
type usageError struct{ error }
type lookupError struct{ error }

func (e usageError) Unwrap() error  { return e.error }
func (e lookupError) Unwrap() error { return e.error }

// ExitCode classifies command errors for shell callers.
func ExitCode(err error) int {
	var child ExitError
	var usage usageError
	var lookup lookupError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &child):
		return int(child)
	case errors.As(err, &usage):
		return 2
	case errors.As(err, &lookup):
		return 3
	default:
		return 1
	}
}
