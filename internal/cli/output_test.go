package cli

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestShortDuration(t *testing.T) {
	tests := []struct {
		in   time.Duration
		want string
	}{
		{in: time.Minute, want: "1m"},
		{in: 10 * time.Minute, want: "10m"},
		{in: time.Hour, want: "1h"},
		{in: 2*time.Hour + 30*time.Minute, want: "2h30m"},
		{in: 90 * time.Second, want: "1m30s"},
		{in: 10 * time.Second, want: "10s"},
		{in: 500 * time.Millisecond, want: "500ms"},
	}
	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			assert.Equal(t, tt.want, shortDuration(tt.in))
		})
	}
}
