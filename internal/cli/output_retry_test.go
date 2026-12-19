package cli

import (
	"bytes"
	"testing"
	"time"

	"github.com/autobrr/brrito/internal/engine"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPrinter_RetryEvent(t *testing.T) {
	event := engine.Event{
		Type:    engine.EventRetry,
		URL:     "https://example.com/a.tar.gz",
		Attempt: 1,
		Delay:   time.Second,
		Err:     errors.New("could not download: https://example.com/a.tar.gz: connection reset by peer"),
	}

	tests := []struct {
		output string
		want   string
	}{
		{
			output: "text",
			want:   "download failed, trying again in 1s: could not download: https://example.com/a.tar.gz: connection reset by peer\n",
		},
		{
			output: "json",
			want:   `{"type":"retry","owner":"","name":"","url":"https://example.com/a.tar.gz","attempt":1,"error":"could not download: https://example.com/a.tar.gz: connection reset by peer"}` + "\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.output, func(t *testing.T) {
			var out bytes.Buffer

			p, err := newPrinter(&out, tt.output)
			require.NoError(t, err)

			p.event(event)
			assert.Equal(t, tt.want, out.String())
		})
	}
}
