package task_test

import (
	"errors"
	"path/filepath"
	"testing"

	"mygozip/internal/task"
)

var (
	allStates = []task.TaskState{
		task.Queued,
		task.Running,
		task.WaitingForConflict,
		task.WaitingForPassword,
		task.Cancelling,
		task.Completed,
		task.CompletedWithFailures,
		task.Failed,
		task.Cancelled,
	}
	nonTerminalStates = []task.TaskState{
		task.Queued,
		task.Running,
		task.WaitingForConflict,
		task.WaitingForPassword,
		task.Cancelling,
	}
	terminalStates = []task.TaskState{
		task.Completed,
		task.CompletedWithFailures,
		task.Failed,
		task.Cancelled,
	}
	allEvents = []task.Event{
		task.EventStart,
		task.EventProgress,
		task.EventWaitForConflict,
		task.EventWaitForPassword,
		task.EventInputProvided,
		task.EventCompleted,
		task.EventCompletedWithFailures,
		task.EventFailed,
		task.EventCancelRequested,
		task.EventCancelConfirmed,
	}
)

func TestStateClassification(t *testing.T) {
	for _, state := range allStates {
		if !state.Valid() {
			t.Errorf("%q should be valid", state)
		}
	}
	for _, state := range []task.TaskState{"", "done", "waiting"} {
		if state.Valid() {
			t.Errorf("%q should be invalid", state)
		}
		if state.IsTerminal() || state.IsActive() || state.AllowsFollowUps() {
			t.Errorf("unknown state %q must not be terminal, active or follow-up eligible", state)
		}
	}
	for _, state := range terminalStates {
		if !state.IsTerminal() || state.IsActive() {
			t.Errorf("%q must be terminal and not active", state)
		}
	}
	for _, state := range nonTerminalStates {
		if state.IsTerminal() || !state.IsActive() {
			t.Errorf("%q must be active and not terminal", state)
		}
	}
	for _, state := range allStates {
		if want := state == task.Completed; state.AllowsFollowUps() != want {
			t.Errorf("%q AllowsFollowUps() = %v, want %v", state, state.AllowsFollowUps(), want)
		}
	}
}

func TestLifecycleHappyPaths(t *testing.T) {
	cases := []struct {
		name   string
		events []task.Event
		want   task.TaskState
	}{
		{"full completion", []task.Event{task.EventStart, task.EventProgress, task.EventProgress, task.EventCompleted}, task.Completed},
		{"completion with failures", []task.Event{task.EventStart, task.EventProgress, task.EventCompletedWithFailures}, task.CompletedWithFailures},
		{"immediate failure", []task.Event{task.EventStart, task.EventFailed}, task.Failed},
		{
			"conflict and password prompts",
			[]task.Event{
				task.EventStart,
				task.EventWaitForConflict,
				task.EventInputProvided,
				task.EventWaitForPassword,
				task.EventInputProvided,
				task.EventCompleted,
			},
			task.Completed,
		},
		{"failure while waiting for a conflict decision", []task.Event{task.EventStart, task.EventWaitForConflict, task.EventFailed}, task.Failed},
		{"cancel queued", []task.Event{task.EventCancelRequested}, task.Cancelled},
		{"cancel running", []task.Event{task.EventStart, task.EventCancelRequested, task.EventCancelConfirmed}, task.Cancelled},
		{"cancel waiting for password", []task.Event{task.EventStart, task.EventWaitForPassword, task.EventCancelRequested, task.EventCancelConfirmed}, task.Cancelled},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			state := task.Queued
			for _, event := range tc.events {
				next, err := task.Transition(state, event)
				if err != nil {
					t.Fatalf("Transition(%s, %s) = %v", state, event, err)
				}
				state = next
			}
			if state != tc.want {
				t.Fatalf("final state = %s, want %s", state, tc.want)
			}
		})
	}
}

func TestCancelFromEveryNonTerminalStateEndsCancelled(t *testing.T) {
	for _, from := range nonTerminalStates {
		t.Run(string(from), func(t *testing.T) {
			state, err := task.Transition(from, task.EventCancelRequested)
			if err != nil {
				t.Fatalf("CancelRequested on %s: %v", from, err)
			}
			if from != task.Queued {
				if state != task.Cancelling {
					t.Fatalf("after cancel request on %s state = %s, want cancelling", from, state)
				}
				state, err = task.Transition(state, task.EventCancelConfirmed)
				if err != nil {
					t.Fatalf("CancelConfirmed on %s: %v", from, err)
				}
			}
			if state != task.Cancelled {
				t.Fatalf("cancel path from %s ended in %s, want cancelled", from, state)
			}
			if !state.IsTerminal() {
				t.Fatal("cancelled must be terminal")
			}
		})
	}
}

func TestTerminalStatesAbsorbEveryEvent(t *testing.T) {
	for _, from := range terminalStates {
		for _, event := range allEvents {
			next, err := task.Transition(from, event)
			if !errors.Is(err, task.ErrInvalidTransition) {
				t.Errorf("%s + %s: error = %v, want ErrInvalidTransition", from, event, err)
			}
			if next != from {
				t.Errorf("%s + %s: state = %s, want unchanged %s", from, event, next, from)
			}
		}
	}
}

func TestOnlyCancelEventsReachCancelled(t *testing.T) {
	for _, from := range allStates {
		for _, event := range allEvents {
			next, err := task.Transition(from, event)
			if err != nil {
				continue
			}
			if next == task.Cancelled && event != task.EventCancelRequested && event != task.EventCancelConfirmed {
				t.Errorf("%s + %s reached cancelled without a cancel event", from, event)
			}
		}
	}
}

func TestCancelledHasOneEntryPathPerSource(t *testing.T) {
	for _, from := range allStates {
		for _, event := range allEvents {
			next, err := task.Transition(from, event)
			if err != nil || next != task.Cancelled {
				continue
			}
			queuedCancel := from == task.Queued && event == task.EventCancelRequested
			confirmedCancel := from == task.Cancelling && event == task.EventCancelConfirmed
			if !queuedCancel && !confirmedCancel {
				t.Errorf("unexpected path to cancelled: %s + %s", from, event)
			}
		}
	}
}

func TestCancellingIsIdempotentAndAcceptsEngineOutcome(t *testing.T) {
	cancelling, err := task.Transition(task.Running, task.EventCancelRequested)
	if err != nil || cancelling != task.Cancelling {
		t.Fatalf("Running + CancelRequested = %s, %v; want cancelling", cancelling, err)
	}
	for _, event := range []task.Event{task.EventProgress, task.EventCancelRequested} {
		next, err := task.Transition(cancelling, event)
		if err != nil || next != task.Cancelling {
			t.Errorf("Cancelling + %s = %s, %v; want cancelling, nil", event, next, err)
		}
	}

	// Cancellation is a request. If the engine reports a terminal outcome before
	// it takes effect, that outcome is the honest state and cancellation cannot
	// rewrite it afterwards.
	for _, tc := range []struct {
		event task.Event
		want  task.TaskState
	}{
		{task.EventCompleted, task.Completed},
		{task.EventCompletedWithFailures, task.CompletedWithFailures},
		{task.EventFailed, task.Failed},
	} {
		next, err := task.Transition(cancelling, tc.event)
		if err != nil || next != tc.want {
			t.Fatalf("Cancelling + %s = %s, %v; want %s, nil", tc.event, next, err, tc.want)
		}
		for _, event := range allEvents {
			after, err := task.Transition(next, event)
			if !errors.Is(err, task.ErrInvalidTransition) || after != next {
				t.Errorf("%s after %s: %s + %s = %s, %v; want unchanged with ErrInvalidTransition", tc.want, tc.event, next, event, after, err)
			}
		}
	}
}

func TestInvalidTransitionsLeaveStateUnchanged(t *testing.T) {
	cases := []struct {
		from  task.TaskState
		event task.Event
	}{
		{task.Queued, task.EventProgress},
		{task.Queued, task.EventCompleted},
		{task.Queued, task.EventFailed},
		{task.Queued, task.EventWaitForConflict},
		{task.Queued, task.EventInputProvided},
		{task.Queued, task.EventCancelConfirmed},
		{task.Running, task.EventStart},
		{task.Running, task.EventInputProvided},
		{task.Running, task.EventCancelConfirmed},
		{task.WaitingForConflict, task.EventProgress},
		{task.WaitingForConflict, task.EventCompleted},
		{task.WaitingForConflict, task.EventWaitForPassword},
		{task.WaitingForPassword, task.EventCompleted},
		{task.WaitingForPassword, task.EventStart},
		{task.WaitingForPassword, task.EventWaitForConflict},
		{task.Cancelling, task.EventStart},
		{task.Cancelling, task.EventWaitForConflict},
		{task.Cancelling, task.EventInputProvided},
	}
	for _, tc := range cases {
		next, err := task.Transition(tc.from, tc.event)
		if !errors.Is(err, task.ErrInvalidTransition) {
			t.Errorf("%s + %s: error = %v, want ErrInvalidTransition", tc.from, tc.event, err)
		}
		if next != tc.from {
			t.Errorf("%s + %s: state = %s, want unchanged", tc.from, tc.event, next)
		}
	}
	if next, err := task.Transition("bogus", task.EventStart); !errors.Is(err, task.ErrInvalidTransition) || next != "bogus" {
		t.Errorf("unknown state: next=%q err=%v", next, err)
	}
	if next, err := task.Transition(task.Queued, "bogus"); !errors.Is(err, task.ErrInvalidTransition) || next != task.Queued {
		t.Errorf("unknown event: next=%q err=%v", next, err)
	}
}

func TestTaskRecordAndBatchIdentity(t *testing.T) {
	dir := t.TempDir()
	unclean := filepath.Join(dir, "work") + string(filepath.Separator) + ".." + string(filepath.Separator) + "work"
	target, err := task.NewTargetKey(unclean)
	if err != nil {
		t.Fatalf("NewTargetKey(%q) = %v", unclean, err)
	}
	if want := task.TargetKey(filepath.Join(dir, "work")); target != want {
		t.Fatalf("TargetKey = %q, want cleaned %q", target, want)
	}
	batch, err := task.NewBatchID("batch-1")
	if err != nil {
		t.Fatalf("NewBatchID = %v", err)
	}
	record, err := task.NewTask("task-1", batch, target)
	if err != nil {
		t.Fatalf("NewTask = %v", err)
	}
	if record.State != task.Queued || record.ID != "task-1" || record.Batch != batch || record.Target != target {
		t.Fatalf("NewTask = %+v, want queued task with identity and target", record)
	}

	running, err := record.Apply(task.EventStart)
	if err != nil {
		t.Fatalf("Apply(start) = %v", err)
	}
	if running.State != task.Running || record.State != task.Queued {
		t.Fatalf("Apply must return a new running task and leave the original queued: running=%s original=%s", running.State, record.State)
	}
	waiting, err := running.Apply(task.EventWaitForConflict)
	if err != nil || waiting.State != task.WaitingForConflict {
		t.Fatalf("Apply(waitForConflict) = %s, %v", waiting.State, err)
	}
	resumed, err := waiting.Apply(task.EventInputProvided)
	if err != nil || resumed.State != task.Running {
		t.Fatalf("Apply(inputProvided) = %s, %v", resumed.State, err)
	}
	cancelling, err := resumed.Apply(task.EventCancelRequested)
	if err != nil || cancelling.State != task.Cancelling {
		t.Fatalf("Apply(cancelRequested) = %s, %v", cancelling.State, err)
	}
	cancelled, err := cancelling.Apply(task.EventCancelConfirmed)
	if err != nil || cancelled.State != task.Cancelled {
		t.Fatalf("Apply(cancelConfirmed) = %s, %v", cancelled.State, err)
	}
	if cancelled.State.AllowsFollowUps() {
		t.Fatal("cancelled task must not allow follow-ups")
	}
	if unchanged, err := cancelled.Apply(task.EventCompleted); !errors.Is(err, task.ErrInvalidTransition) || unchanged.State != task.Cancelled {
		t.Fatalf("Apply on terminal task = %s, %v; want unchanged cancelled and ErrInvalidTransition", unchanged.State, err)
	}

	completed, err := running.Apply(task.EventCompleted)
	if err != nil || completed.State != task.Completed || !completed.State.AllowsFollowUps() {
		t.Fatalf("completed task = %s, %v (follow-ups=%v)", completed.State, err, completed.State.AllowsFollowUps())
	}
	partial, err := running.Apply(task.EventCompletedWithFailures)
	if err != nil || partial.State != task.CompletedWithFailures || partial.State.AllowsFollowUps() {
		t.Fatalf("partial task = %s, %v (follow-ups=%v)", partial.State, err, partial.State.AllowsFollowUps())
	}
}

func TestInvalidTaskIdentity(t *testing.T) {
	dir := t.TempDir()
	target, err := task.NewTargetKey(dir)
	if err != nil {
		t.Fatalf("NewTargetKey: %v", err)
	}
	batch, err := task.NewBatchID("batch-1")
	if err != nil {
		t.Fatalf("NewBatchID: %v", err)
	}
	for _, bad := range []string{"", "   "} {
		if _, err := task.NewTask(bad, batch, target); !errors.Is(err, task.ErrInvalid) {
			t.Errorf("NewTask(id=%q) error = %v, want ErrInvalid", bad, err)
		}
		if _, err := task.NewBatchID(bad); !errors.Is(err, task.ErrInvalid) {
			t.Errorf("NewBatchID(%q) error = %v, want ErrInvalid", bad, err)
		}
	}
	if _, err := task.NewTask("task-1", "", target); !errors.Is(err, task.ErrInvalid) {
		t.Errorf("NewTask with empty batch error = %v, want ErrInvalid", err)
	}
	if _, err := task.NewTask("task-1", batch, ""); !errors.Is(err, task.ErrInvalid) {
		t.Errorf("NewTask with empty target error = %v, want ErrInvalid", err)
	}
	if _, err := task.NewTask("task-1", batch, "relative/target"); !errors.Is(err, task.ErrInvalid) {
		t.Errorf("NewTask with relative target error = %v, want ErrInvalid", err)
	}
	unclean := task.TargetKey(filepath.Join(dir, "work") + string(filepath.Separator) + ".." + string(filepath.Separator) + "work")
	if _, err := task.NewTask("task-1", batch, unclean); !errors.Is(err, task.ErrInvalid) {
		t.Errorf("NewTask with unclean target error = %v, want ErrInvalid", err)
	}
	for _, bad := range []string{"", "relative/path", dir + "/bad\x00name"} {
		if _, err := task.NewTargetKey(bad); !errors.Is(err, task.ErrInvalid) {
			t.Errorf("NewTargetKey(%q) error = %v, want ErrInvalid", bad, err)
		}
	}
}
