package errors

import (
	stderrors "errors"

	"github.com/pkg/errors"
)

// ErrInvalid is in the chain of every error that Invalid or MarkInvalid
// returns, so errors.Is finds it.
var ErrInvalid = Sentinel("invalid input")

// invalid marks an error as bad input: what bale was asked for has to change,
// and the machine does not. The CLI exits 2 for it.
type invalid struct {
	err error
}

func (e *invalid) Error() string {
	return e.err.Error()
}

func (e *invalid) Unwrap() error {
	return e.err
}

func (e *invalid) Is(target error) bool {
	return target == ErrInvalid
}

// Invalid acts as New does, and marks the error as bad input.
func Invalid(msg string, args ...any) error {
	return &invalid{err: PopStack(errors.Errorf(msg, args...))}
}

// MarkInvalid marks err as bad input. A nil err stays nil.
func MarkInvalid(err error) error {
	if err == nil {
		return nil
	}

	return &invalid{err: err}
}

// IsInvalid reports whether err is bad input through and through. Unlike
// errors.Is, it needs every error a join holds to be, so that one failure
// among them makes the whole of it a failure.
func IsInvalid(err error) bool {
	if err == nil {
		return false
	}

	if _, ok := err.(*invalid); ok { //nolint:errorlint // The chain is walked here, one link at a time.
		return true
	}

	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		errs := joined.Unwrap()
		for _, e := range errs {
			if !IsInvalid(e) {
				return false
			}
		}

		return len(errs) > 0
	}

	return IsInvalid(stderrors.Unwrap(err))
}
