// Package task defines the task lifecycle state machine shared by the app and
// the task center.
//
// A task tracks one planned operation. Tasks in a batch stay independent: each
// has its own plan, write target and outcome, and they share only grouping and
// the scope of cancel-all. State changes are a pure transition function, so the
// task service and tests drive the same rules without a running engine.
package task

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

var (
	// ErrInvalid marks a value that violates a task invariant.
	ErrInvalid = errors.New("task: invalid value")
	// ErrInvalidTransition reports an event that is not allowed from the
	// current state. The state is left unchanged.
	ErrInvalidTransition = errors.New("task: invalid transition")
)

// TaskState is the observable lifecycle state of one task.
type TaskState string

const (
	// Queued: accepted but not started; it may be waiting for its turn or for
	// a target lock. No progress is implied.
	Queued TaskState = "queued"
	// Running: the engine is executing the task's plan.
	Running TaskState = "running"
	// WaitingForConflict: blocked until the user resolves a destination conflict.
	WaitingForConflict TaskState = "waitingForConflict"
	// WaitingForPassword: blocked until the user supplies a password.
	WaitingForPassword TaskState = "waitingForPassword"
	// Cancelling: cancellation was requested but the engine has not confirmed it.
	Cancelling TaskState = "cancelling"
	// Completed: finished fully successfully. Only this state allows follow-ups.
	Completed TaskState = "completed"
	// CompletedWithFailures: the task finished, but some items failed; the rest
	// of its output exists and is reported.
	CompletedWithFailures TaskState = "completedWithFailures"
	// Failed: the task itself failed and produced no successful outcome.
	Failed TaskState = "failed"
	// Cancelled: cancellation was confirmed. It is the only terminal outcome of
	// the cancel path.
	Cancelled TaskState = "cancelled"
)

// Valid reports whether s is a known state.
func (s TaskState) Valid() bool {
	switch s {
	case Queued, Running, WaitingForConflict, WaitingForPassword, Cancelling,
		Completed, CompletedWithFailures, Failed, Cancelled:
		return true
	}
	return false
}

// IsTerminal reports whether s is final. Terminal states absorb every event: a
// completed, partially completed, failed or cancelled task never transitions
// again, and cancellation never rewrites a terminal outcome.
func (s TaskState) IsTerminal() bool {
	switch s {
	case Completed, CompletedWithFailures, Failed, Cancelled:
		return true
	}
	return false
}

// IsActive reports whether the task still needs attention in the task center:
// every valid state that is not terminal, including a pending cancellation.
func (s TaskState) IsActive() bool { return s.Valid() && !s.IsTerminal() }

// AllowsFollowUps reports whether follow-up actions such as system share may
// run. Only a fully completed task allows them; partial success, failure and
// cancellation never trigger follow-ups.
func (s TaskState) AllowsFollowUps() bool { return s == Completed }

// Event is one input to the task state machine: a lifecycle fact reported by
// the engine or a user action such as requesting cancellation.
type Event string

const (
	EventStart                 Event = "start"
	EventProgress              Event = "progress"
	EventWaitForConflict       Event = "waitForConflict"
	EventWaitForPassword       Event = "waitForPassword"
	EventInputProvided         Event = "inputProvided"
	EventCompleted             Event = "completed"
	EventCompletedWithFailures Event = "completedWithFailures"
	EventFailed                Event = "failed"
	EventCancelRequested       Event = "cancelRequested"
	EventCancelConfirmed       Event = "cancelConfirmed"
)

// Valid reports whether e is a known event.
func (e Event) Valid() bool {
	switch e {
	case EventStart, EventProgress, EventWaitForConflict, EventWaitForPassword,
		EventInputProvided, EventCompleted, EventCompletedWithFailures, EventFailed,
		EventCancelRequested, EventCancelConfirmed:
		return true
	}
	return false
}

// transitions is the complete set of legal state changes. Terminal states have
// no entry, so they cannot leave their outcome.
var transitions = map[TaskState]map[Event]TaskState{
	Queued: {
		EventStart: Running,
		// Nothing ran yet, so cancellation needs no engine confirmation.
		EventCancelRequested: Cancelled,
	},
	Running: {
		EventProgress:              Running,
		EventWaitForConflict:       WaitingForConflict,
		EventWaitForPassword:       WaitingForPassword,
		EventCompleted:             Completed,
		EventCompletedWithFailures: CompletedWithFailures,
		EventFailed:                Failed,
		EventCancelRequested:       Cancelling,
	},
	WaitingForConflict: {
		EventInputProvided:   Running,
		EventFailed:          Failed,
		EventCancelRequested: Cancelling,
	},
	WaitingForPassword: {
		EventInputProvided:   Running,
		EventFailed:          Failed,
		EventCancelRequested: Cancelling,
	},
	Cancelling: {
		// A late progress observation does not change the displayed state, and
		// asking to cancel again is idempotent.
		EventProgress:        Cancelling,
		EventCancelRequested: Cancelling,
		EventCancelConfirmed: Cancelled,
		// Cancellation is a request: if the engine reports a terminal outcome
		// before it takes effect, that outcome is the honest state. A task that
		// actually finished is Completed, not Cancelled.
		EventCompleted:             Completed,
		EventCompletedWithFailures: CompletedWithFailures,
		EventFailed:                Failed,
	},
}

// Transition applies event to state. On an illegal event it returns the
// unchanged state and an error wrapping ErrInvalidTransition. A terminal state
// never changes, and a task reaches exactly one terminal state.
func Transition(from TaskState, event Event) (TaskState, error) {
	if !from.Valid() {
		return from, fmt.Errorf("%w: unknown task state %q", ErrInvalidTransition, from)
	}
	if !event.Valid() {
		return from, fmt.Errorf("%w: unknown task event %q", ErrInvalidTransition, event)
	}
	if next, ok := transitions[from][event]; ok {
		return next, nil
	}
	if from.IsTerminal() {
		return from, fmt.Errorf("%w: task is already %s", ErrInvalidTransition, from)
	}
	return from, fmt.Errorf("%w: %s on %s", ErrInvalidTransition, event, from)
}

// TargetKey is the write-target coordination key: tasks that write the same
// archive or target root share a TargetKey and are serialized so they never run
// concurrently. It coordinates only this app's tasks and is not a security
// control: external replacement of paths is handled by SafeFS and plan
// fingerprints, not by this key.
type TargetKey string

// NewTargetKey builds the key for an absolute target path.
func NewTargetKey(path string) (TargetKey, error) {
	if path == "" {
		return "", fmt.Errorf("%w: empty target path", ErrInvalid)
	}
	if strings.ContainsRune(path, 0) {
		return "", fmt.Errorf("%w: target path contains NUL", ErrInvalid)
	}
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("%w: target path must be absolute: %q", ErrInvalid, path)
	}
	return TargetKey(filepath.Clean(path)), nil
}

// BatchID identifies the tasks created by one user action. A batch shares only
// grouping and cancel-all scope; tasks inside stay independently planned, run
// and reported, and one task's outcome never changes another's state.
type BatchID string

// NewBatchID validates a non-empty batch identifier.
func NewBatchID(raw string) (BatchID, error) {
	if strings.TrimSpace(raw) == "" {
		return "", fmt.Errorf("%w: empty batch id", ErrInvalid)
	}
	return BatchID(raw), nil
}

// Task is the minimal task record the state machine applies to: identity, batch
// membership, write-target key and lifecycle state. Plan payloads, passwords
// and follow-up callbacks belong to the task service, never to this record.
type Task struct {
	ID     string
	Batch  BatchID
	Target TargetKey
	State  TaskState
}

// NewTask creates a queued task. A task never starts running until the task
// service applies EventStart.
func NewTask(id string, batch BatchID, target TargetKey) (Task, error) {
	if strings.TrimSpace(id) == "" {
		return Task{}, fmt.Errorf("%w: empty task id", ErrInvalid)
	}
	if strings.TrimSpace(string(batch)) == "" {
		return Task{}, fmt.Errorf("%w: empty batch id", ErrInvalid)
	}
	if target == "" || !filepath.IsAbs(string(target)) || filepath.Clean(string(target)) != string(target) {
		return Task{}, fmt.Errorf("%w: target key %q is not a clean absolute path", ErrInvalid, target)
	}
	return Task{ID: id, Batch: batch, Target: target, State: Queued}, nil
}

// Apply moves the task by one event. On an illegal event the task is returned
// unchanged and the error wraps ErrInvalidTransition.
func (t Task) Apply(event Event) (Task, error) {
	next, err := Transition(t.State, event)
	if err != nil {
		return t, err
	}
	t.State = next
	return t, nil
}
