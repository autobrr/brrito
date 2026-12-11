package errors

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestInvalid(t *testing.T) {
	t.Parallel()

	err := Invalid("recipe %s has no version %s", "autobrr", "9.9.9")

	assert.EqualError(t, err, "recipe autobrr has no version 9.9.9")
	assert.ErrorIs(t, err, ErrInvalid)
	assert.ErrorIs(t, Wrap(err, "could not plan"), ErrInvalid)

	var tracer StackTracer
	if assert.True(t, As(err, &tracer)) {
		assert.NotEmpty(t, tracer.StackTrace())
	}
}

func TestMarkInvalid(t *testing.T) {
	t.Parallel()

	assert.NoError(t, MarkInvalid(nil))

	err := MarkInvalid(&testError{msg: "boom"})
	assert.EqualError(t, err, "boom")

	// The error it marks stays in the chain.
	_, ok := AsType[*testError](Wrap(err, "could not run"))
	assert.True(t, ok)
}

func TestIsInvalid(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil", err: nil, want: false},
		{name: "plain", err: New("boom"), want: false},
		{name: "invalid", err: Invalid("no such recipe"), want: true},
		{name: "wrapped", err: Wrap(Invalid("no such recipe"), "could not plan"), want: true},
		{name: "marked", err: MarkInvalid(New("boom")), want: true},
		{name: "wraps_invalid", err: Wrap(New("boom"), "could not plan"), want: false},
		{name: "join_of_invalid", err: Join(Invalid("a"), Invalid("b")), want: true},
		{name: "join_with_a_failure", err: Join(Invalid("a"), New("b")), want: false},
		{name: "wrapped_join", err: Wrap(Join(Invalid("a"), Wrap(Invalid("b"), "c")), "d"), want: true},
		{name: "nested_failure", err: Join(Invalid("a"), Join(Invalid("b"), New("c"))), want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, IsInvalid(tt.err))
		})
	}
}
