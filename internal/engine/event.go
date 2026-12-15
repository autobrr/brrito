package engine

import (
	"time"

	"github.com/autobrr/brrito/internal/state"
)

type EventType string

const (
	// EventStep comes before a step runs, and EventStepDone after it did.
	EventStep     EventType = "step"
	EventStepDone EventType = "step_done"
	// EventRestart comes before the engine restarts an app whose unit is
	// as it should be: what the app runs on changed, or the user asked.
	EventRestart EventType = "restart"
	// EventHealthWait comes when the engine starts to wait for the app to
	// answer, and EventHealthy when it did.
	EventHealthWait EventType = "health_wait"
	EventHealthy    EventType = "healthy"
	// EventRollback comes when an apply failed and the engine starts to put
	// back what it changed. Err holds why.
	EventRollback EventType = "rollback"
)

func (t EventType) String() string {
	return string(t)
}

// Event is something the engine did or is about to do. The engine never
// prints. Whoever drives it listens and decides what a person or a script
// gets to see.
type Event struct {
	Type     EventType
	Instance state.Key

	// Kind and ID name the resource of a step or a restart event, and
	// Action what the step does to it.
	Action Action
	Kind   string
	ID     string

	// URL is what a health event waits on, and Timeout how long the wait
	// lasts at most.
	URL     string
	Timeout time.Duration
	// Err is why a rollback began.
	Err error
}

// OnEvent sets the one listener that gets every event, in order, on the
// goroutine that runs the apply.
func (e *Engine) OnEvent(listener func(Event)) {
	e.listener = listener
}
