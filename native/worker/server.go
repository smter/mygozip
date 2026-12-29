package main

import (
	"bufio"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"sync"
	"sync/atomic"

	"mygozip/internal/resourcebudget"
	"mygozip/internal/safefs"
)

var (
	errNoPendingPrompt = errors.New("no password prompt is pending")
	errPromptMismatch  = errors.New("answer promptId does not match the pending prompt")
	errDuplicateAnswer = errors.New("another answer is already queued for the pending prompt")
)

func newStageLedger(limits *resourcebudget.Limits) (*resourcebudget.Ledger, error) {
	if limits == nil {
		return nil, nil
	}
	return resourcebudget.NewLedger(*limits)
}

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
	// allowLegacyPathWrite enables the path-based extract/create requests for
	// probes only. Production workers reject them; product writes use the
	// approved output callbacks and an inherited stage handle.
	allowLegacyPathWrite bool
}

func newServer(out *frameWriter, in *bufio.Reader, caps Capabilities) *server {
	return &server{
		in:                   in,
		out:                  out,
		reqs:                 make(chan request, 8),
		shutdown:             make(chan struct{}),
		fatalCh:              make(chan struct{}),
		caps:                 caps,
		allowLegacyPathWrite: os.Getenv("MYGOZIP_WORKER_ALLOW_LEGACY_PATH_WRITE") == "1",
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
	case *inspectPagedMsg:
		s.handleInspectPaged(se, m)
	case *itemMetadataMsg:
		s.handleItemMetadata(se, m)
	case *benchmarkMsg:
		s.handleBenchmark(se, m)
	case *testMsg:
		s.handleTest(se, m)
	case *extractMsg:
		s.handleExtract(se, m)
	case *extractApprovedMsg:
		s.handleExtractApproved(se, m)
	case *createToStageMsg:
		s.handleCreateToStage(se, m)
	case *updateToStageMsg:
		s.handleUpdateToStage(se, m)
	case *rawEntryDecodeMsg:
		s.handleRawEntryDecode(se, m)
	case *rebuildToStageMsg:
		s.handleRebuildToStage(se, m)
	case *createMsg:
		s.handleCreate(se, m)
	case *hashMsg:
		s.handleHash(se, m)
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
	if !s.allowLegacyPathWrite {
		s.reject(m.ID, "unsupported", "path-based extract is a probe-only request; use extractApproved")
		return
	}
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
	if !s.allowLegacyPathWrite {
		s.reject(m.ID, "unsupported", "path-based create is a probe-only request; use createToStage")
		return
	}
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

func (s *server) handleExtractApproved(se *session, m *extractApprovedMsg) {
	if msg := absolutePathError("path", m.Path); msg != "" {
		s.reject(m.ID, "invalidRequest", msg)
		return
	}
	if !validInheritedStageHandle(m.StageFD) {
		s.reject(m.ID, "invalidRequest", "stageFd must be an inherited descriptor >= 3")
		return
	}
	if m.StageIdentity == "" {
		s.reject(m.ID, "invalidRequest", "stageIdentity is required")
		return
	}
	entries, indices, err := parseApprovedEntries(m.Entries)
	if err != nil {
		s.reject(m.ID, "invalidApprovedMap", err.Error())
		return
	}
	ledger, lerr := newStageLedger(m.Limits)
	if lerr != nil {
		s.reject(m.ID, "invalidRequest", "stage byte limits are invalid")
		return
	}
	if se.cancelled() {
		s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "cancelled"})
		return
	}
	stage, err := openInheritedStage(m.StageFD, m.StageIdentity)
	if err != nil {
		s.reject(m.ID, "stageUnavailable", err.Error())
		return
	}
	defer stage.Close()

	out := newStageOutput(stage, entries, ledger)
	res, oerr := ExtractApproved(m.Path, indices, se, out)
	completedAll, activeAborted := out.Finish()
	if code, msg := outputFailureCode(out.Failure()); code != "" {
		s.reject(m.ID, code, msg)
		return
	}
	if oerr != nil {
		var oe *OpenError
		if errors.As(oerr, &oe) {
			s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: oe.Status.Name(), Message: oe.Message})
		} else {
			s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "failed", Message: oerr.Error()})
		}
		return
	}
	if res.Status == StatusOK && !completedAll {
		res.Status = StatusFailed
		res.FailureCount++
		message := "not every approved entry was extracted to staging"
		if activeAborted {
			message = "an approved item was left incomplete"
		}
		se.Failure("", message)
	}
	s.finishResult(se, m.ID, res, "", "")
}

func (s *server) handleCreateToStage(se *session, m *createToStageMsg) {
	if !validInheritedStageHandle(m.StageFD) {
		s.reject(m.ID, "invalidRequest", "stageFd must be an inherited descriptor >= 3")
		return
	}
	reject := func(code, message string) {
		s.reject(m.ID, code, message)
	}
	if m.StageIdentity == "" {
		reject("invalidRequest", "stageIdentity is required")
		return
	}
	rel, err := safefs.ParseRelativePath(m.Archive)
	if err != nil {
		reject("invalidRequest", "archive: "+err.Error())
		return
	}
	if m.Format == "" {
		reject("invalidRequest", "format is required")
		return
	}
	if len(m.Inputs) == 0 {
		reject("invalidRequest", "at least one input is required")
		return
	}
	for _, in := range m.Inputs {
		if msg := absolutePathError("inputs", in); msg != "" {
			reject("invalidRequest", msg)
			return
		}
	}
	for _, p := range m.Properties {
		if p.Name == "" {
			reject("invalidRequest", "property name is required")
			return
		}
	}
	ledger, lerr := newStageLedger(m.Limits)
	if lerr != nil {
		reject("invalidRequest", "stage byte limits are invalid")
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
	stage, err := openInheritedStage(m.StageFD, m.StageIdentity)
	if err != nil {
		s.reject(m.ID, "stageUnavailable", err.Error())
		return
	}
	defer stage.Close()

	props := make([]Property, len(m.Properties))
	for i, p := range m.Properties {
		props[i] = Property{Name: p.Name, Value: p.Value}
	}
	out := newStageArchiveOutput(stage, rel, ledger)
	opts := CreateOptions{
		Archive:  rel.String(),
		Format:   m.Format,
		Inputs:   m.Inputs,
		Props:    props,
		Password: password,
	}
	res, oerr := CreateToStage(path.Base(rel.String()), opts, se, out)
	if code, msg := outputFailureCode(out.Failure()); code != "" {
		out.Abort()
		s.reject(m.ID, code, msg)
		return
	}
	if oerr != nil {
		out.Abort()
		var oe *OpenError
		if errors.As(oerr, &oe) {
			s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: oe.Status.Name(), Message: oe.Message})
		} else {
			s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "failed", Message: oerr.Error()})
		}
		return
	}
	if res.Status != StatusOK {
		out.Abort()
		s.finishResult(se, m.ID, res, "", "")
		return
	}
	if !out.Finish() {
		out.Abort()
		res.Status = StatusFailed
		res.FailureCount++
		se.Failure(rel.String(), "the staged archive was not closed")
	}
	s.finishResult(se, m.ID, res, "", "")
}
