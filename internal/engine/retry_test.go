package engine

import (
	"testing"
	"time"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/internal/store"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// retryListener keeps the listener the engine gives the store.
type retryListener struct {
	artifactStore

	retried func(store.Retry)
}

func (s *retryListener) OnRetry(listener func(store.Retry)) {
	s.retried = listener
}

// A download the store tries again reaches whoever listens to the engine,
// including a listener set after the engine was made, as the commands set
// theirs.
func TestEngine_RetryEvent(t *testing.T) {
	f := host.NewFake()
	artifacts := &retryListener{}

	e := NewEngine(f, testCatalog(t), state.NewRepo(f, testStateDir), artifacts)
	require.NotNil(t, artifacts.retried)

	var events []Event

	e.OnEvent(func(event Event) { events = append(events, event) })

	cause := errors.New("could not download: https://example.com/a.tar.gz: connection reset by peer")
	artifacts.retried(store.Retry{URL: "https://example.com/a.tar.gz", Attempt: 2, Delay: 2 * time.Second, Err: cause})

	assert.Equal(t, []Event{{
		Type:    EventRetry,
		URL:     "https://example.com/a.tar.gz",
		Attempt: 2,
		Delay:   2 * time.Second,
		Err:     cause,
	}}, events)
}
