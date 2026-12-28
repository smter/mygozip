package main

import (
	"bufio"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
)

var (
	errNoPendingPrompt = errors.New("no password prompt is pending")
	errPromptMismatch  = errors.New("answer promptId does not match the pending prompt")
	errDuplicateAnswer = errors.New("another answer is already queued for the pending prompt")
)

type server struct {
	in           *bufio.Reader
	out          *frameWriter
	reqs         chan request
	active       atomic.Pointer[session]
	shutdown     chan struct{}
	shutdownOnce sync.Once
	fatalMu      sync.Mutex
	fatal        *protoError
	fatalCh      chan struct{}
	fatalOnce    sync.Once
	writeFailed  atomic.Bool
	caps         Capabilities
}

func newServer(out *frameWriter, in *bufio.Reader, caps Capabilities) *server {
	return &server{
		in:       in,
		out:      out,
		reqs:     make(chan request, 8),
		shutdown: make(chan struct{}),
		fatalCh:  make(chan struct{}),
		caps:     caps,
	}
}

func (s *server) write(v any) bool {
	if s.writeFailed.Load() {
		return false
	}
	if err := s.out.writeJSON(v); err != nil {
		s.writeFailed.Store(true)
		return false
	}
	return true
}

func (s *server) getFatal() *protoError {
	s.fatalMu.Lock()
	defer s.fatalMu.Unlock()
	return s.fatal
}

func (s *server) failProtocol(code, message string) {
	s.fatalMu.Lock()
	if s.fatal == nil {
		s.fatal = &protoError{Code: code, Message: message}
	}
	s.fatalMu.Unlock()
	s.fatalOnce.Do(func() { close(s.fatalCh) })
	if cur := s.active.Load(); cur != nil {
		cur.cancel()
	}
}

func (s *server) isShutdown() bool {
	select {
	case <-s.shutdown:
		return true
	default:
		return false
	}
}

func (s *server) finishFatal(id uint64) int {
	f := s.getFatal()
	if f == nil {
		return 2
	}
	s.write(errorMsg{Type: "error", ID: id, Code: f.Code, Message: f.Message})
	return 2
}

func (s *server) serve() int {
	go s.readLoop()
	for {
		select {
		case <-s.fatalCh:
			return s.finishFatal(0)
		case <-s.shutdown:
			return 0
		case req := <-s.reqs:
			if f := s.getFatal(); f != nil {
				return s.finishFatal(requestID(req.msg))
			}
			s.handle(req)
			if f := s.getFatal(); f != nil {
				return s.finishFatal(requestID(req.msg))
			}
			if s.writeFailed.Load() {
				return 2
			}
			if s.isShutdown() {
				return 0
			}
		}
	}
}

func (s *server) readLoop() {
	for {
		payload, err := ReadFrame(s.in, maxFrameBytes)
		if err != nil {
			if err == io.EOF {
				// Host closed stdin: cancel in-flight work and let serve exit
				// after it settles.
				if cur := s.active.Load(); cur != nil {
					cur.cancel()
				}
				s.shutdownOnce.Do(func() { close(s.shutdown) })
				return
			}
			s.failProtocol(frameErrorCode(err), err.Error())
			return
		}
		msg, perr := decodeInbound(payload)
		if perr != nil {
			s.failProtocol(perr.Code, perr.Message)
			return
		}
		switch m := msg.(type) {
		case *answerMsg:
			cur := s.active.Load()
			if cur == nil {
				s.failProtocol("unexpectedAnswer", "no active request for answer")
				return
			}
			if err := cur.deliverAnswer(m); err != nil {
				s.failProtocol("unexpectedAnswer", err.Error())
				return
			}
		case *cancelMsg:
			if cur := s.active.Load(); cur != nil {
				cur.cancel()
			}
		case *helloMsg:
			s.failProtocol("badHandshake", "duplicate hello")
			return
		default:
			select {
			case s.reqs <- request{msg: m}:
			case <-s.shutdown:
				return
			default:
				s.failProtocol("requestQueueFull", "too many queued requests")
				return
			}
		}
	}
}

func (s *server) handle(req request) {
	id := requestID(req.msg)
	se := newSession(s, id)
	s.active.Store(se)
	defer s.active.Store(nil)
	if s.getFatal() != nil {
		return
	}
	switch m := req.msg.(type) {
	case *inspectMsg:
		s.handleInspect(se, m)
	case *testMsg:
		s.handleTest(se, m)
	case *extractMsg:
		s.handleExtract(se, m)
	case *createMsg:
		s.handleCreate(se, m)
	case *capabilitiesMsg:
		s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "ok", Capabilities: &s.caps})
	default:
		s.reject(id, "unknownMessage", "unsupported request")
	}
}

func (s *server) respond(se *session, m doneMsg) {
	if s.getFatal() != nil {
		return
	}
	s.write(m)
}

func (s *server) reject(id uint64, code, message string) {
	if s.getFatal() != nil {
		return
	}
	s.write(errorMsg{Type: "error", ID: id, Code: code, Message: message})
}

func (s *server) finishResult(se *session, id uint64, res Result, overrideStatus string, overrideMessage string) {
	fc, dc, xc := res.FileCount, res.FolderCount, res.FailureCount
	m := doneMsg{
		Type:         "done",
		ID:           id,
		Status:       res.Status.Name(),
		FileCount:    &fc,
		FolderCount:  &dc,
		FailureCount: &xc,
	}
	if m.Status != "ok" {
		if p := se.lastFailure.Load(); p != nil {
			m.Message = *p
		}
	}
	if overrideStatus != "" {
		m.Status = overrideStatus
		m.Message = overrideMessage
	}
	s.respond(se, m)
}

func absolutePathError(field, value string) string {
	if value == "" {
		return field + " is required"
	}
	if !filepath.IsAbs(value) {
		return field + " must be an absolute path"
	}
	return ""
}

func (s *server) handleInspect(se *session, m *inspectMsg) {
	if msg := absolutePathError("path", m.Path); msg != "" {
		s.reject(m.ID, "invalidRequest", msg)
		return
	}
	if se.cancelled() {
		s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "cancelled"})
		return
	}
	info, err := Inspect(m.Path, se)
	if err != nil {
		var oe *OpenError
		if errors.As(err, &oe) {
			s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: oe.Status.Name(), Message: oe.Message})
		} else {
			s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "failed", Message: err.Error()})
		}
		return
	}
	s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "ok", Archive: info})
}

func (s *server) handleTest(se *session, m *testMsg) {
	if msg := absolutePathError("path", m.Path); msg != "" {
		s.reject(m.ID, "invalidRequest", msg)
		return
	}
	if se.cancelled() {
		s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "cancelled"})
		return
	}
	res, err := TestArchive(m.Path, se)
	if err != nil {
		var oe *OpenError
		if errors.As(err, &oe) {
			s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: oe.Status.Name(), Message: oe.Message})
		} else {
			s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "failed", Message: err.Error()})
		}
		return
	}
	s.finishResult(se, m.ID, res, "", "")
}

func (s *server) handleExtract(se *session, m *extractMsg) {
	if msg := absolutePathError("path", m.Path); msg != "" {
		s.reject(m.ID, "invalidRequest", msg)
		return
	}
	if msg := absolutePathError("destination", m.Destination); msg != "" {
		s.reject(m.ID, "invalidRequest", msg)
		return
	}
	if _, err := os.Lstat(m.Destination); err == nil {
		s.reject(m.ID, "destinationExists", "destination already exists; extract requires a fresh temporary destination")
		return
	} else if !os.IsNotExist(err) {
		s.reject(m.ID, "destinationCheckFailed", "can't check destination")
		return
	}
	if se.cancelled() {
		s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "cancelled"})
		return
	}
	res, err := Extract(m.Path, m.Destination, se)
	if err != nil {
		var oe *OpenError
		if errors.As(err, &oe) {
			s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: oe.Status.Name(), Message: oe.Message})
		} else {
			s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "failed", Message: err.Error()})
		}
		return
	}
	if res.Status == StatusCancelled && se.overwriteConflict.Load() && !se.cancelled() {
		s.finishResult(se, m.ID, res, "failed", "extract refused to overwrite an existing path")
		return
	}
	s.finishResult(se, m.ID, res, "", "")
}

func (s *server) handleCreate(se *session, m *createMsg) {
	if msg := absolutePathError("archive", m.Archive); msg != "" {
		s.reject(m.ID, "invalidRequest", msg)
		return
	}
	if m.Format == "" {
		s.reject(m.ID, "invalidRequest", "format is required")
		return
	}
	if len(m.Inputs) == 0 {
		s.reject(m.ID, "invalidRequest", "at least one input is required")
		return
	}
	for _, in := range m.Inputs {
		if msg := absolutePathError("inputs", in); msg != "" {
			s.reject(m.ID, "invalidRequest", msg)
			return
		}
	}
	for _, p := range m.Properties {
		if p.Name == "" {
			s.reject(m.ID, "invalidRequest", "property name is required")
			return
		}
	}
	if _, err := os.Lstat(m.Archive); err == nil {
		s.reject(m.ID, "archiveExists", "archive path already exists")
		return
	} else if !os.IsNotExist(err) {
		s.reject(m.ID, "archiveCheckFailed", "can't check archive path")
		return
	}
	if se.cancelled() {
		s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "cancelled"})
		return
	}
	var password *string
	if m.NeedsPassword {
		pw, ok := se.askPassword("A password is required to create this archive.")
		if !ok {
			s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "cancelled"})
			return
		}
		password = &pw
	}
	props := make([]Property, len(m.Properties))
	for i, p := range m.Properties {
		props[i] = Property{Name: p.Name, Value: p.Value}
	}
	res := Create(CreateOptions{
		Archive:  m.Archive,
		Format:   m.Format,
		Inputs:   m.Inputs,
		Props:    props,
		Password: password,
	}, se)
	if res.Status != StatusOK {
		// Spike cleanup for the fresh temporary output path this worker checked
		// above. Product creation will use an exclusive temp file and host-side
		// atomic publish instead of a path passed by the caller.
		_ = os.Remove(m.Archive)
	}
	s.finishResult(se, m.ID, res, "", "")
}
