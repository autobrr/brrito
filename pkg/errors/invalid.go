package errors

import (
	stderrors "errors"

	"github.com/pkg/errors"
)

// invalid marks an error as bad input: what brrito was asked for has to change,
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

// failed marks an error as a failure, whatever marks it holds.
type failed struct {
	err error
}

func (e *failed) Error() string {
	return e.err.Error()
}

func (e *failed) Unwrap() error {
	return e.err
}

// Invalid acts as New does, and marks the error as bad input.
func Invalid(msg string, args ...any) error {
	return &invalid{err: PopStack(errors.Errorf(msg, args...))}
}

// MarkInvalid marks err as bad input, and all it holds with it. A nil err
// stays nil.
func MarkInvalid(err error) error {
	if err == nil {
		return nil
	}

	return &invalid{err: err}
}

// MarkFailed marks err as a failure, though it may hold bad input: input that
// brrito made itself, such as a request from state, is none the user can fix.
// A nil err stays nil.
func MarkFailed(err error) error {
	if err == nil {
		return nil
	}

	return &failed{err: err}
}

// IsInvalid reports whether err is bad input through and through. The first
// mark down the chain decides, and covers all beneath it. A join is bad input
// only when every error it holds is, so that one failure among them makes the
// whole of it a failure. Use it in place of errors.Is, which knows none of
// this.
func IsInvalid(err error) bool {
	switch e := err.(type) { //nolint:errorlint // The chain is walked here, one link at a time.
	case nil:
		return false
	case *invalid:
		return true
	case *failed:
		return false
	case interface{ Unwrap() []error }:
		errs := e.Unwrap()
		for _, joined := range errs {
			if !IsInvalid(joined) {
				return false
			}
		}

		return len(errs) > 0
	default:
		return IsInvalid(stderrors.Unwrap(err))
	}
}
