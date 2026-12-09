package errors

import (
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestNew(t *testing.T) {
	t.Parallel()

	type args struct {
		msg  string
		args []any
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{
			name: "plain",
			args: args{msg: "could not find recipe"},
			want: "could not find recipe",
		},
		{
			name: "with_args",
			args: args{msg: "could not find recipe: %s version: %d", args: []any{"autobrr", 2}},
			want: "could not find recipe: autobrr version: 2",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := New(tt.args.msg, tt.args.args...)

			assert.EqualError(t, err, tt.want)
		})
	}
}

func TestNew_StackTrace(t *testing.T) {
	t.Parallel()

	err := New("could not find recipe")

	var tracer StackTracer
	if assert.True(t, As(err, &tracer)) {
		assert.NotEmpty(t, tracer.StackTrace())
	}
}

func TestAsType(t *testing.T) {
	t.Parallel()

	err := Wrap(&testError{msg: "boom"}, "could not run hook")

	target, ok := AsType[*testError](err)
	if assert.True(t, ok) {
		assert.Equal(t, "boom", target.msg)
	}

	_, ok = AsType[*testError](io.ErrUnexpectedEOF)
	assert.False(t, ok)
}

type testError struct {
	msg string
}

func (e *testError) Error() string {
	return e.msg
}

func TestJoin(t *testing.T) {
	t.Parallel()

	first := New("first")
	second := Sentinel("second")

	err := Join(first, nil, second)
	assert.ErrorIs(t, err, first)
	assert.ErrorIs(t, err, second)
	assert.EqualError(t, err, "first\nsecond")

	assert.NoError(t, Join(nil, nil))
}

func TestWrap(t *testing.T) {
	t.Parallel()

	type args struct {
		cause error
		msg   string
		args  []any
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{
			name: "stdlib_cause",
			args: args{cause: io.ErrUnexpectedEOF, msg: "could not read recipe: %s", args: []any{"autobrr"}},
			want: "could not read recipe: autobrr: unexpected EOF",
		},
		{
			name: "stack_traced_cause",
			args: args{cause: New("could not open file"), msg: "could not read recipe"},
			want: "could not read recipe: could not open file",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := Wrap(tt.args.cause, tt.args.msg, tt.args.args...)

			assert.EqualError(t, err, tt.want)
			assert.ErrorIs(t, err, tt.args.cause)
		})
	}
}

func TestRecoverPanic(t *testing.T) {
	t.Parallel()

	do := func(value any) (err error) {
		defer func() {
			RecoverPanic(recover(), &err)
		}()

		if value != nil {
			panic(value)
		}

		return nil
	}

	assert.NoError(t, do(nil))
	assert.EqualError(t, do("boom"), "caught panic: boom")
	assert.ErrorIs(t, do(io.ErrUnexpectedEOF), io.ErrUnexpectedEOF)
}
