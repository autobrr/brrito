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
	// EventBuild comes before the engine compiles an app, which can take
	// half an hour, and EventBuilt once the build is in the store. A build
	// the store holds already has neither.
	EventBuild EventType = "build"
	EventBuilt EventType = "built"
	// EventRollback comes when an apply failed and the engine starts to put
	// back what it changed. Err holds why.
	EventRollback EventType = "rollback"
	// EventRetry comes when a download failed in a way that may pass, such
	// as a dropped connection or a 503, and the engine tries it again after
	// Delay. URL is the download, Attempt the try that failed, counted from
	// 1, and Err why it failed. The store downloads below the engine and
	// does not know whose download it is, so Instance is empty.
	EventRetry EventType = "retry"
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
	// Builder is the builder a build event's build runs on, and Log the
	// file its output goes to. ID is then the build's name in the store.
	Builder string
	Log     string
	// Attempt and Delay belong to a retry event.
	Attempt int
	Delay   time.Duration
	// Err is why a rollback began, or why a download is tried again.
	Err error
}

// OnEvent sets the one listener that gets every event, in order, on the
// goroutine that runs the apply.
func (e *Engine) OnEvent(listener func(Event)) {
	e.listener = listener
}
