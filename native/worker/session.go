package main

import (
	"sync"
	"sync/atomic"
)

// session is one in-flight request. It is the engine Bridge and also routes
// password prompts over the same framed stdout channel; the reader goroutine
// delivers answers and cancel signals while the engine call blocks this thread.
type session struct {
	srv               *server
	id                uint64
	cancelFlag        atomic.Bool
	cancelCh          chan struct{}
	cancelOnce        sync.Once
	answers           chan answerMsg
	pendingPromptID   atomic.Uint64
	promptSeq         atomic.Uint64
	overwriteConflict atomic.Bool
	lastFailure       atomic.Pointer[string]
}

func newSession(srv *server, id uint64) *session {
	return &session{
		srv:      srv,
		id:       id,
		cancelCh: make(chan struct{}),
		answers:  make(chan answerMsg, 1),
	}
}

func (se *session) cancel() {
	se.cancelFlag.Store(true)
	se.cancelOnce.Do(func() { close(se.cancelCh) })
}

func (se *session) cancelled() bool { return se.cancelFlag.Load() }

func (se *session) askPassword(message string) (string, bool) {
	if se.cancelled() {
		return "", false
	}
	promptID := se.promptSeq.Add(1)
	se.pendingPromptID.Store(promptID)
	if !se.srv.write(promptMsg{
		Type:     "prompt",
		ID:       se.id,
		PromptID: promptID,
		Kind:     "password",
		Message:  message,
	}) {
		se.pendingPromptID.Store(0)
		se.cancel()
		return "", false
	}
	select {
	case ans := <-se.answers:
		se.pendingPromptID.Store(0)
		if se.cancelled() || ans.Value == nil {
			se.cancel()
			return "", false
		}
		return *ans.Value, true
	case <-se.cancelCh:
		se.pendingPromptID.Store(0)
		return "", false
	}
}

func (se *session) deliverAnswer(m *answerMsg) error {
	pending := se.pendingPromptID.Load()
	if pending == 0 {
		return errNoPendingPrompt
	}
	if pending != m.PromptID {
		return errPromptMismatch
	}
	select {
	case se.answers <- *m:
		return nil
	default:
		return errDuplicateAnswer
	}
}

// Password implements Bridge.
func (se *session) Password() (string, bool) {
	return se.askPassword("This archive is encrypted. Provide the password to continue.")
}

// Progress implements Bridge. Writes are synchronous so a slow host naturally
// applies backpressure to the engine; there is no unbounded progress queue.
func (se *session) Progress(completed, total uint64, path string) bool {
	if se.cancelled() {
		return false
	}
	if !se.srv.write(progressMsg{
		Type:      "progress",
		ID:        se.id,
		Completed: completed,
		Total:     total,
		Path:      path,
	}) {
		se.cancel()
		return false
	}
	return !se.cancelled()
}

// Overwrite implements Bridge. This checkpoint never asks the host to
// overwrite; a would-be overwrite aborts the operation so nothing is replaced.
func (se *session) Overwrite(existingPath string, existing FileStamp, incomingPath string, incoming FileStamp) OverwriteAnswer {
	se.overwriteConflict.Store(true)
	return OverwriteCancel
}

// Failure implements Bridge.
func (se *session) Failure(path, message string) {
	m := message
	se.lastFailure.Store(&m)
	if !se.srv.write(itemFailureMsg{
		Type:    "itemFailure",
		ID:      se.id,
		Path:    path,
		Message: message,
	}) {
		se.cancel()
	}
}
