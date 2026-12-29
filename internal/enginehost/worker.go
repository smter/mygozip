package enginehost

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"mygozip/internal/archive"
	"mygozip/internal/benchmark"
	"mygozip/internal/resourcebudget"
	"mygozip/internal/safefs"
)

const (
	maxInt64 = int64(^uint64(0) >> 1)
	maxInt   = int(^uint(0) >> 1)
)

// FileSource is a host file validated before it is handed to the worker as an
// absolute path. It records the initial stat identity so a request reports
// SourceChanged if the path is replaced while the worker reads it.
type FileSource struct {
	path string
	info os.FileInfo
}

// NewFileSource validates path as an absolute, clean, existing regular file.
func NewFileSource(path string) (FileSource, error) {
	if path == "" || strings.ContainsRune(path, 0) || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return FileSource{}, fmtError(CodeInvalidRequest, "source", path, "source path must be absolute and clean")
	}
	info, err := os.Stat(path)
	if err != nil {
		return FileSource{}, fmtError(CodeSourceUnavailable, "source", path, "source file is unavailable")
	}
	if !info.Mode().IsRegular() {
		return FileSource{}, fmtError(CodeInvalidRequest, "source", path, "source is not a regular file")
	}
	return FileSource{path: path, info: info}, nil
}

// Path returns the validated absolute path.
func (s FileSource) Path() string { return s.path }

func (s FileSource) verify() error {
	if s.path == "" || s.info == nil {
		return fmtError(CodeInvalidRequest, "source", s.path, "source was not created by NewFileSource")
	}
	info, err := os.Stat(s.path)
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(s.info, info) || info.Size() != s.info.Size() || !info.ModTime().Equal(s.info.ModTime()) {
		return fmtError(CodeSourceChanged, "source", s.path, "source file changed while it was being read")
	}
	return nil
}

type promptEvent struct {
	promptID uint64
	prompt   Prompt
}

type terminalKind int

const (
	termHelloAck terminalKind = iota + 1
	termDone
	termWorkerError
	termProtocol
	termExit
)

type terminal struct {
	kind      terminalKind
	hello     *helloAckWire
	done      *doneWire
	workerErr *errorWire
	err       *Error
}

// exchange holds everything the resident reader may observe for one request.
// The reader never calls a consumer callback: it appends prompts and failures,
// coalesces progress to the latest value and records the terminal result, so a
// slow Prompter, progress consumer or UI cannot stall the pipe reader.
type exchange struct {
	kind         string
	id           uint64
	path         string
	allowPrompts bool
	notify       chan struct{}

	mu        sync.Mutex
	prompts   []promptEvent
	failures  []ItemFailure
	progress  *Progress
	term      *terminal
	pages     *inspectPages
	metaPages *updateMetadataPages
	// quota is set by the resident reader when an incremental inspect listing
	// meter refuses an entry. The request keeps consuming frames until its
	// terminal result (or the cancel grace kills the worker), but roundTrip
	// returns this structured quota error and never a partial listing.
	quota *Error

	answered atomic.Bool
}

func newExchange(kind string, id uint64, allowPrompts bool, path string) *exchange {
	return &exchange{kind: kind, id: id, path: path, allowPrompts: allowPrompts, notify: make(chan struct{}, 1)}
}

func (e *exchange) signal() {
	select {
	case e.notify <- struct{}{}:
	default:
	}
}

func (e *exchange) addPrompt(pe promptEvent) {
	e.mu.Lock()
	e.prompts = append(e.prompts, pe)
	e.mu.Unlock()
	e.signal()
}

func (e *exchange) popPrompt() (promptEvent, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.prompts) == 0 {
		return promptEvent{}, false
	}
	pe := e.prompts[0]
	e.prompts = e.prompts[1:]
	return pe, true
}

func (e *exchange) addFailure(f ItemFailure) {
	e.mu.Lock()
	e.failures = append(e.failures, f)
	e.mu.Unlock()
	e.signal()
}

func (e *exchange) setProgress(p Progress) {
	e.mu.Lock()
	e.progress = &p
	e.mu.Unlock()
	e.signal()
}

func (e *exchange) takeProgress() (Progress, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.progress == nil {
		return Progress{}, false
	}
	p := *e.progress
	e.progress = nil
	return p, true
}

func (e *exchange) finish(t *terminal) bool {
	e.mu.Lock()
	if e.term != nil {
		e.mu.Unlock()
		return false
	}
	e.term = t
	e.mu.Unlock()
	e.signal()
	return true
}

func (e *exchange) terminal() *terminal {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.term
}

func (e *exchange) failureSnapshot() []ItemFailure {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.failures) == 0 {
		return nil
	}
	return append([]ItemFailure(nil), e.failures...)
}

func (e *exchange) setQuota(err *Error) {
	e.mu.Lock()
	if e.quota == nil {
		e.quota = err
	}
	e.mu.Unlock()
	e.signal()
}

func (e *exchange) quotaError() *Error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.quota
}

type roundResult struct {
	term      *terminal
	failures  []ItemFailure
	answered  bool
	pages     *inspectPages
	metaPages *updateMetadataPages
}

// boundedBuffer keeps a bounded, consumer-safe tail of worker stderr. The
// worker writes only startup diagnostics, but a compromised or buggy worker
// could echo anything; errors omit this text once a secret has been sent.
type boundedBuffer struct {
	mu        sync.Mutex
	limit     int
	buf       []byte
	truncated bool
	redacted  bool
}

func newBoundedBuffer(limit int) *boundedBuffer {
	return &boundedBuffer{limit: limit}
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(p)
	if b.redacted {
		return n, nil
	}
	room := b.limit - len(b.buf)
	if room > 0 {
		if len(p) > room {
			p = p[:room]
			b.truncated = true
		}
		b.buf = append(b.buf, p...)
	} else if len(p) > 0 {
		b.truncated = true
	}
	return n, nil
}

// Redact discards everything captured so far and stops storing further
// worker stderr. Once a password has been sent, the worker could echo it to
// stderr, so the host does not retain or surface that text at all.
func (b *boundedBuffer) Redact() {
	b.mu.Lock()
	for i := range b.buf {
		b.buf[i] = 0
	}
	b.buf = nil
	b.truncated = false
	b.redacted = true
	b.mu.Unlock()
}

func (b *boundedBuffer) Text() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.redacted {
		return ""
	}
	s := strings.TrimSpace(string(b.buf))
	if b.truncated {
		s += "..."
	}
	return safeWorkerText(s)
}

// Client is one worker process. It serves one operation at a time; a
// cancelled request may leave the worker usable, while a crash, protocol
// violation, kill or Close makes the Client permanently unusable.
type Client struct {
	workerPath string
	moduleDir  string
	cmd        *exec.Cmd
	stdin      io.WriteCloser
	stdout     io.ReadCloser
	stderr     *boundedBuffer

	cancelGrace time.Duration

	// stageFD and stageIdentity describe the staging directory inherited at
	// spawn by StartWithStage. stageInherited is false for Start clients.
	stageFD        int
	stageIdentity  safefs.FileIdentity
	stageInherited bool
	// mode is fixed when the client is started. The zero value is the normal
	// product client; engineModeSFX is only set by the SFX engine's stage
	// writer and never changes after start.
	mode engineMode

	opMu     sync.Mutex
	manifest *EngineManifest
	// inspectPaged comes from the verified manifest protocolFeatures and is
	// fixed after Hello. It gates whether InspectIndexed may send the additive
	// inspectPaged request instead of the legacy single-frame inspect request.
	inspectPaged bool
	// stageLimits comes from the verified manifest protocolFeatures and is
	// fixed after Hello. It is required before any staged write request may
	// carry a limits field; inspectPaged or updateToStage never imply it.
	stageLimits bool
	// updateToStage and itemMetadata come from the verified protocolFeatures.
	// Old workers that do not advertise them are never sent those requests.
	updateToStage bool
	itemMetadata  bool
	// rawEntryDecode and rebuildToStage come from the verified protocolFeatures.
	// Old workers that do not advertise them are never sent those requests.
	rawEntryDecode bool
	rebuildToStage bool
	// itemAttrib comes from the verified protocolFeatures and gates the
	// includeAttrib itemMetadata request and the raw kpidAttrib reply fields.
	itemAttrib bool
	// benchmark comes from the verified protocolFeatures and gates the
	// additive benchmark request. A worker without it is never sent one.
	benchmark bool
	nextSeq   uint64

	closeOnce   sync.Once
	closed      atomic.Bool
	secretsSent atomic.Bool
	killed      atomic.Bool
	handshaken  atomic.Bool

	ex         atomic.Pointer[exchange]
	readerDone chan struct{}
	waitDone   chan struct{}

	exitMu   sync.Mutex
	exited   bool
	exitCode int

	deadMu  sync.Mutex
	deadErr *Error
}

// Start launches the fixed worker executable with private stdin/stdout pipes.
// No shell is involved and no password is placed in argv or the environment.
// The caller must call Hello before any operation and Close when done.
func Start(workerPath, moduleDir string) (*Client, error) {
	return startWorker(workerPath, moduleDir, nil)
}

// startWorker is the single spawn path for Start and StartWithStage. When
// inherit is non-nil its duplicated stage handle is attached before the
// process is spawned and closed afterwards; caller-owned handles stay open.
func startWorker(workerPath, moduleDir string, inherit *stageInherit) (*Client, error) {
	return startWorkerMode(workerPath, moduleDir, inherit, engineModeNormal)
}

func startWorkerMode(workerPath, moduleDir string, inherit *stageInherit, mode engineMode) (*Client, error) {
	if inherit != nil {
		defer func() {
			if inherit.file != nil {
				_ = inherit.close()
			}
		}()
	}
	workerPath = filepath.Clean(workerPath)
	moduleDir = filepath.Clean(moduleDir)
	if !filepath.IsAbs(workerPath) || !filepath.IsAbs(moduleDir) {
		return nil, fmtError(CodeInvalidRequest, "start", "", "worker and module paths must be absolute")
	}
	winfo, err := os.Stat(workerPath)
	if err != nil || !winfo.Mode().IsRegular() {
		return nil, fmtError(CodeEngineUnavailable, "start", workerPath, "worker binary is unavailable")
	}
	minfo, err := os.Stat(moduleDir)
	if err != nil || !minfo.IsDir() {
		return nil, fmtError(CodeEngineUnavailable, "start", moduleDir, "worker module directory is unavailable")
	}
	cmd := exec.Command(workerPath, "--module-dir", moduleDir)
	cmd.Env = workerEnvironment()
	cmd.Dir = moduleDir
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmtError(CodeEngineUnavailable, "start", workerPath, "can't create the worker input pipe")
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmtError(CodeEngineUnavailable, "start", workerPath, "can't create the worker output pipe")
	}
	stderr := newBoundedBuffer(4096)
	cmd.Stderr = stderr
	stageFD := 0
	var stageIdentity safefs.FileIdentity
	if inherit != nil {
		stageIdentity = inherit.identity
		fd, aerr := attachInheritedStage(cmd, inherit.file)
		if aerr != nil {
			_ = stdin.Close()
			_ = stdout.Close()
			_ = inherit.close()
			return nil, aerr
		}
		stageFD = fd
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		if inherit != nil {
			_ = inherit.close()
		}
		return nil, fmtError(CodeEngineUnavailable, "start", workerPath, "worker process did not start")
	}
	if inherit != nil {
		_ = inherit.close()
	}
	c := &Client{
		workerPath:     workerPath,
		moduleDir:      moduleDir,
		cmd:            cmd,
		stdin:          stdin,
		stdout:         stdout,
		stderr:         stderr,
		cancelGrace:    DefaultCancelGrace,
		readerDone:     make(chan struct{}),
		waitDone:       make(chan struct{}),
		exitCode:       -1,
		stageFD:        stageFD,
		stageIdentity:  stageIdentity,
		stageInherited: inherit != nil,
		mode:           mode,
	}
	go c.readLoop()
	go c.waitLoop()
	return c, nil
}

func workerEnvironment() []string {
	path := os.Getenv("PATH")
	if path == "" {
		path = "/usr/bin:/bin:/usr/sbin:/sbin"
	}
	env := []string{"PATH=" + path}
	if runtime.GOOS == "windows" {
		for _, key := range []string{"SystemRoot", "WINDIR", "ComSpec", "PATHEXT"} {
			if v := os.Getenv(key); v != "" {
				env = append(env, key+"="+v)
			}
		}
	}
	return env
}

// Close closes the worker input pipe, waits briefly for a clean exit and
// kills the process if it does not exit within the cancel grace.
func (c *Client) Close() error {
	c.closeOnce.Do(func() {
		c.closed.Store(true)
		_ = c.stdin.Close()
		select {
		case <-c.waitDone:
		case <-time.After(c.cancelGrace):
			c.kill()
			<-c.waitDone
		}
		_ = c.stdout.Close()
	})
	return nil
}

func (c *Client) kill() {
	c.killed.Store(true)
	if c.cmd != nil && c.cmd.Process != nil {
		_ = c.cmd.Process.Kill()
	}
}

func (c *Client) killAndWait() {
	c.kill()
	select {
	case <-c.waitDone:
	case <-time.After(c.cancelGrace + time.Second):
	}
}

func (c *Client) ready(stage string) *Error {
	if c.closed.Load() {
		return fmtError(CodeClosed, stage, "", "client is closed")
	}
	if e := c.getDead(); e != nil {
		return e
	}
	return nil
}

func (c *Client) setDead(e *Error) {
	c.deadMu.Lock()
	if c.deadErr == nil {
		c.deadErr = e
	}
	c.deadMu.Unlock()
}

func (c *Client) getDead() *Error {
	c.deadMu.Lock()
	defer c.deadMu.Unlock()
	return c.deadErr
}

func (c *Client) newID() uint64 {
	c.nextSeq++
	if c.nextSeq == 0 {
		c.nextSeq = 1
	}
	return c.nextSeq
}

func (c *Client) roundTrip(ctx context.Context, kind string, id uint64, allowPrompts bool, path string, onProgress func(Progress), send func() error, opts ...exchangeOption) (*roundResult, *Error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ex := newExchange(kind, id, allowPrompts, path)
	for _, opt := range opts {
		opt(ex)
	}
	c.ex.Store(ex)
	defer c.ex.Store(nil)
	if err := send(); err != nil {
		return nil, c.writeFailure(ctx, kind, path)
	}
	var abort *Error
	var cancelKind error
	var quotaErr *Error
	cancelRequested := false
	var grace <-chan time.Time
	beginCancel := func() {
		cancelRequested = true
		if kind == "hello" {
			c.killAndWait()
		} else {
			_ = c.sendCancel(id)
		}
		grace = time.After(c.cancelGrace)
	}
	for {
		if quotaErr == nil && !cancelRequested {
			if q := ex.quotaError(); q != nil {
				quotaErr = q
				beginCancel()
			}
		}
		for {
			pe, ok := ex.popPrompt()
			if !ok {
				break
			}
			if abort != nil || cancelRequested {
				continue
			}
			p := prompterFromContext(ctx)
			if p == nil {
				abort = fmtError(CodePasswordRequired, kind, path, "the archive requires a password, but no prompter was supplied")
				beginCancel()
				continue
			}
			secret, perr := p.Password(ctx, pe.prompt)
			if perr != nil {
				secret.clear()
				if ce := ctx.Err(); ce != nil {
					cancelKind = ce
				} else {
					abort = fmtError(CodePromptFailed, kind, path, "the password prompter failed")
				}
				beginCancel()
				continue
			}
			if ce := ctx.Err(); ce != nil {
				secret.clear()
				cancelKind = ce
				beginCancel()
				continue
			}
			if err := c.writeAnswer(pe.promptID, &secret); err != nil {
				secret.clear()
				return nil, c.writeFailure(ctx, kind, path)
			}
			ex.answered.Store(true)
		}
		if p, ok := ex.takeProgress(); ok && onProgress != nil {
			onProgress(p)
		}
		if !cancelRequested && ctx.Err() != nil {
			cancelKind = ctx.Err()
			beginCancel()
		}
		if t := ex.terminal(); t != nil {
			if quotaErr != nil {
				return nil, quotaErr
			}
			if abort != nil {
				return nil, abort
			}
			if cancelRequested {
				return nil, c.cancelOutcome(cancelKind, kind, path, t, false)
			}
			return &roundResult{term: t, failures: ex.failureSnapshot(), answered: ex.answered.Load(), pages: ex.pages, metaPages: ex.metaPages}, nil
		}
		if abort != nil || cancelRequested {
			if kind == "hello" {
				return nil, c.cancelOutcome(cancelKind, kind, path, nil, true)
			}
			select {
			case <-ex.notify:
				continue
			case <-grace:
				c.killAndWait()
				if quotaErr != nil {
					quotaErr.Killed = true
					quotaErr.Message += "; the worker did not stop within the cancel grace and was killed"
					return nil, quotaErr
				}
				if abort != nil {
					abort.Killed = true
					return nil, abort
				}
				return nil, c.cancelOutcome(cancelKind, kind, path, nil, true)
			}
		}
		select {
		case <-ex.notify:
		case <-ctx.Done():
			cancelKind = ctx.Err()
			beginCancel()
			if kind == "hello" {
				return nil, c.cancelOutcome(cancelKind, kind, path, nil, true)
			}
		}
	}
}

func (c *Client) sendCancel(id uint64) error {
	return c.writeJSON(struct {
		Type string `json:"type"`
		ID   uint64 `json:"id,omitempty"`
	}{Type: "cancel", ID: id})
}

func (c *Client) writeAnswer(promptID uint64, secret *Secret) error {
	payload := encodeAnswer(promptID, *secret)
	secret.clear()
	c.secretsSent.Store(true)
	c.stderr.Redact()
	defer clearBytes(payload)
	return c.writeFrame(payload)
}

func (c *Client) writeJSON(v any) error {
	payload, err := json.Marshal(v)
	if err != nil {
		return err
	}
	defer clearBytes(payload)
	return c.writeFrame(payload)
}

func (c *Client) writeFrame(payload []byte) error {
	return writeFrame(c.stdin, payload, MaxFrameBytes)
}

func (c *Client) writeFailure(ctx context.Context, kind, path string) *Error {
	if c.closed.Load() {
		return fmtError(CodeClosed, kind, path, "client is closed")
	}
	select {
	case <-c.waitDone:
	case <-ctx.Done():
	case <-time.After(time.Second):
		c.killAndWait()
	}
	if e := c.getDead(); e != nil {
		return e
	}
	if exited, _ := c.exitState(); exited {
		return c.exitFailure(kind, path)
	}
	return fmtError(CodeEngineCrashed, kind, path, "can't write to the worker process")
}

func (c *Client) cancelOutcome(cancelKind error, kind, path string, t *terminal, killed bool) *Error {
	code := CodeCancelled
	msg := "request was canceled before the worker reported a result"
	if errors.Is(cancelKind, context.DeadlineExceeded) {
		code = CodeTimeout
		msg = "request deadline expired before the worker reported a result"
	}
	e := fmtError(code, kind, path, msg)
	if killed {
		e.Killed = true
		e.Message = msg + "; the worker did not stop within the cancel grace and was killed"
	}
	if t != nil && t.done != nil {
		e.RawStatus = RawStatus(*t.done.Status)
	}
	return e
}

// readLoop is the resident reader: it never calls a Prompter or progress
// callback, and never stops consuming the pipe because a consumer is slow.
func (c *Client) readLoop() {
	defer close(c.readerDone)
	br := bufio.NewReaderSize(c.stdout, 64<<10)
	for {
		payload, err := readFrame(br, MaxFrameBytes)
		if err != nil {
			switch {
			case errors.Is(err, errFrameTooLarge):
				c.protocolFailure(c.currentStage(), c.currentPath(), "worker frame length is out of range")
			case errors.Is(err, errTruncatedFrame):
				c.protocolFailure(c.currentStage(), c.currentPath(), "worker sent a truncated frame")
			case err == io.EOF:
			default:
				c.protocolFailure(c.currentStage(), c.currentPath(), "can't read worker output")
			}
			return
		}
		fr, derr := decodeFrame(payload)
		clearBytes(payload)
		if derr != nil {
			ex := c.ex.Load()
			if ex != nil {
				derr.Stage, derr.Path = ex.kind, ex.path
			}
			c.setDead(derr)
			if ex != nil {
				ex.finish(&terminal{kind: termProtocol, err: derr})
			}
			c.kill()
			return
		}
		c.route(fr)
	}
}

func (c *Client) currentStage() string {
	if ex := c.ex.Load(); ex != nil {
		return ex.kind
	}
	return "reader"
}

func (c *Client) currentPath() string {
	if ex := c.ex.Load(); ex != nil {
		return ex.path
	}
	return ""
}

func (c *Client) protocolFailure(stage, path, msg string) *Error {
	e := fmtError(CodeEngineProtocol, stage, path, msg)
	c.setDead(e)
	if ex := c.ex.Load(); ex != nil {
		ex.finish(&terminal{kind: termProtocol, err: e})
	}
	c.kill()
	return e
}

func (c *Client) route(fr *inboundFrame) {
	ex := c.ex.Load()
	if ex == nil {
		c.protocolFailure("reader", "", "worker sent a frame with no active request")
		return
	}
	if ex.terminal() != nil {
		c.protocolFailure(ex.kind, ex.path, "worker sent a frame after its terminal result")
		return
	}
	if ex.quotaError() != nil && fr.kind == frameInspectPage {
		// After the incremental listing meter refused an entry, late pages are
		// dropped until the worker's cancelled/done terminal frame arrives.
		return
	}
	switch fr.kind {
	case frameHelloAck:
		if ex.kind != "hello" {
			c.protocolFailure(ex.kind, ex.path, "worker sent helloAck outside the handshake")
			return
		}
		ex.finish(&terminal{kind: termHelloAck, hello: fr.helloAck})
	case frameDone:
		if ex.kind == "hello" || fr.done.ID == nil || *fr.done.ID != ex.id {
			c.protocolFailure(ex.kind, ex.path, "worker done frame does not match the active request")
			return
		}
		status := RawStatus(*fr.done.Status)
		if fr.done.UpdateReceipt != nil && ex.kind != "updateToStage" {
			c.protocolFailure(ex.kind, ex.path, "worker sent an update receipt on a non-update request")
			return
		}
		if fr.done.Metadata != nil && ex.kind != "itemMetadata" {
			c.protocolFailure(ex.kind, ex.path, "worker sent item metadata on a non-metadata request")
			return
		}
		if fr.done.RebuildReceipt != nil && ex.kind != "rebuildToStage" {
			c.protocolFailure(ex.kind, ex.path, "worker sent a rebuild receipt on a non-rebuild request")
			return
		}
		if ex.kind == "updateToStage" && ((status == RawOK) != (fr.done.UpdateReceipt != nil)) {
			c.protocolFailure(ex.kind, ex.path, "worker update receipt is inconsistent with the done status")
			return
		}
		if ex.kind == "itemMetadata" && ((status == RawOK) != (fr.done.Metadata != nil)) {
			c.protocolFailure(ex.kind, ex.path, "worker metadata summary is inconsistent with the done status")
			return
		}
		if ex.kind == "rebuildToStage" && ((status == RawOK) != (fr.done.RebuildReceipt != nil)) {
			c.protocolFailure(ex.kind, ex.path, "worker rebuild receipt is inconsistent with the done status")
			return
		}
		if fr.done.Benchmark != nil && ex.kind != "benchmark" {
			c.protocolFailure(ex.kind, ex.path, "worker sent a benchmark result on a non-benchmark request")
			return
		}
		if ex.kind == "benchmark" {
			if fr.done.Benchmark == nil {
				c.protocolFailure(ex.kind, ex.path, "worker benchmark response is missing the result")
				return
			}
			if err := fr.done.Benchmark.Validate(); err != nil {
				c.protocolFailure(ex.kind, ex.path, "worker benchmark result is invalid")
				return
			}
			if status != benchmarkDoneStatus(fr.done.Benchmark.Status) {
				c.protocolFailure(ex.kind, ex.path, "worker benchmark result status is inconsistent with the done status")
				return
			}
		}
		ex.finish(&terminal{kind: termDone, done: fr.done})
	case frameWorkerError:
		if fr.workerErr.ID != nil && *fr.workerErr.ID != 0 && *fr.workerErr.ID != ex.id {
			c.protocolFailure(ex.kind, ex.path, "worker error frame does not match the active request")
			return
		}
		ex.finish(&terminal{kind: termWorkerError, workerErr: fr.workerErr})
	case framePrompt:
		if !ex.allowPrompts || *fr.prompt.ID != ex.id {
			c.protocolFailure(ex.kind, ex.path, "worker sent an unexpected prompt")
			return
		}
		kind := *fr.prompt.Kind
		allowed := false
		if ex.kind == "updateToStage" || ex.kind == "rawEntryDecode" || ex.kind == "rebuildToStage" {
			allowed = kind == updateSourcePasswordPrompt || kind == updateNewPasswordPrompt
		} else {
			allowed = kind == "password"
		}
		if !allowed {
			c.protocolFailure(ex.kind, ex.path, "worker requested an unsupported prompt kind")
			return
		}
		ex.addPrompt(promptEvent{promptID: *fr.prompt.PromptID, prompt: Prompt{Kind: kind, Message: fr.prompt.Message}})
	case frameProgress:
		if *fr.progress.ID != ex.id {
			c.protocolFailure(ex.kind, ex.path, "worker progress frame does not match the active request")
			return
		}
		if ex.pages != nil {
			c.protocolFailure(ex.kind, ex.path, "worker sent progress during a paged inspect request")
			return
		}
		ex.setProgress(Progress{Completed: *fr.progress.Completed, Total: *fr.progress.Total, Path: fr.progress.Path})
	case frameBenchmarkProgress:
		if ex.kind != "benchmark" {
			c.protocolFailure(ex.kind, ex.path, "worker sent benchmark progress outside a benchmark request")
			return
		}
		if *fr.benchProg.ID != ex.id {
			c.protocolFailure(ex.kind, ex.path, "worker benchmark progress does not match the active request")
			return
		}
		ex.setProgress(Progress{
			Completed: *fr.benchProg.Completed,
			Total:     *fr.benchProg.Total,
			Phase:     benchmark.Phase(*fr.benchProg.Phase),
			Sample:    *fr.benchProg.Sample,
		})
	case frameItemFailure:
		if *fr.failure.ID != ex.id {
			c.protocolFailure(ex.kind, ex.path, "worker item failure does not match the active request")
			return
		}
		ex.addFailure(ItemFailure{Path: fr.failure.Path, Message: fr.failure.Message})
	case frameItemMetadataPage:
		if ex.kind != "itemMetadata" || ex.metaPages == nil {
			c.protocolFailure(ex.kind, ex.path, "worker sent a metadata page outside a metadata request")
			return
		}
		if fr.metaPage.ID == nil || *fr.metaPage.ID != ex.id {
			c.protocolFailure(ex.kind, ex.path, "worker metadata page does not match the active request")
			return
		}
		if err := ex.metaPages.add(fr.metaPage); err != nil {
			if errors.Is(err, errUpdateMetadataQuota) {
				ex.setQuota(quotaErrorFromBudget(ex.kind, ex.path, ex.metaPages.quota))
				return
			}
			c.protocolFailure(ex.kind, ex.path, err.Error())
			return
		}
	case frameInspectPage:
		if ex.kind != "inspect" || ex.pages == nil {
			c.protocolFailure(ex.kind, ex.path, "worker sent an inspect page outside a paged inspect request")
			return
		}
		if fr.page.ID == nil || *fr.page.ID != ex.id {
			c.protocolFailure(ex.kind, ex.path, "worker inspect page does not match the active request")
			return
		}
		if err := ex.pages.add(fr.page); err != nil {
			if errors.Is(err, errInspectListingQuota) {
				ex.setQuota(quotaErrorFromBudget(ex.kind, ex.path, ex.pages.quota))
				return
			}
			c.protocolFailure(ex.kind, ex.path, err.Error())
			return
		}
	default:
		c.protocolFailure(ex.kind, ex.path, "worker sent an unsupported frame")
	}
}

// waitLoop waits for the stdout reader to finish before reaping the process,
// so a terminal frame written just before exit cannot be lost when cmd.Wait
// closes the pipe. Worker stderr goes through os/exec's copy goroutine (a
// bounded writer), so it is complete when Wait returns.
func (c *Client) waitLoop() {
	<-c.readerDone
	err := c.cmd.Wait()
	code := -1
	if err == nil {
		code = 0
	} else {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		}
	}
	c.exitMu.Lock()
	c.exited = true
	c.exitCode = code
	c.exitMu.Unlock()
	ex := c.ex.Load()
	if ex != nil {
		e := c.exitFailure(ex.kind, ex.path)
		if !c.closed.Load() {
			c.setDead(e)
		}
		ex.finish(&terminal{kind: termExit, err: e})
	} else if !c.closed.Load() {
		c.setDead(c.exitFailure("idle", ""))
	}
	close(c.waitDone)
}

func (c *Client) exitState() (bool, int) {
	c.exitMu.Lock()
	defer c.exitMu.Unlock()
	return c.exited, c.exitCode
}

func (c *Client) exitFailure(stage, path string) *Error {
	exited, code := c.exitState()
	msg := "worker process is not running"
	if exited {
		switch {
		case code == 0:
			msg = "worker process exited before completing the request"
		default:
			msg = fmt.Sprintf("worker process exited unexpectedly with status %d", code)
		}
	}
	if c.secretsSent.Load() {
		msg += "; worker stderr omitted because credentials were sent"
	} else if text := c.stderr.Text(); text != "" {
		msg += ": " + text
	}
	ec := CodeEngineCrashed
	if !c.handshaken.Load() {
		ec = CodeEngineUnavailable
	}
	return &Error{Code: ec, Stage: stage, Path: path, Message: msg, ExitCode: code, Killed: c.killed.Load()}
}

func safeWorkerText(s string) string {
	s = strings.TrimSpace(s)
	s = strings.Map(func(r rune) rune {
		switch {
		case r == 0:
			return -1
		case r == '\n' || r == '\r' || r == '\t':
			return ' '
		}
		return r
	}, s)
	if r := []rune(s); len(r) > 400 {
		s = string(r[:400]) + "..."
	}
	return s
}

func (c *Client) statusError(status RawStatus, workerMsg, stage, path string, answered bool) *Error {
	if status == RawOK {
		return nil
	}
	code := CodeCorrupt
	msg := "the worker could not read the archive"
	switch status {
	case RawCancelled:
		code, msg = CodeCancelled, "the worker cancelled the operation"
	case RawWrongPassword:
		code, msg = CodeWrongPassword, "the worker rejected the password"
	case RawNotAnArchive:
		code, msg = CodeNotAnArchive, "the source is not an archive"
	case RawUnsupported:
		code, msg = CodeUnsupported, "the worker reported the input as unsupported"
	case RawOutOfMemory:
		code, msg = CodeOutOfMemory, "the worker ran out of memory"
	case RawIO:
		code, msg = CodeIO, "the worker reported an I/O error"
	case RawFailed:
		code = CodeCorrupt
		if answered {
			code = CodeWrongPasswordUnknown
			msg = "the worker failed after a password was supplied; a wrong password cannot be distinguished from a corrupt archive"
		}
	default:
		code, msg = CodeEngineProtocol, "the worker reported an unknown status"
	}
	// Worker messages are omitted once any credential has been sent: the
	// worker could have echoed it, and the host no longer holds it for
	// redaction.
	if !c.secretsSent.Load() && workerMsg != "" {
		if clean := safeWorkerText(workerMsg); clean != "" {
			msg += ": " + clean
		}
	}
	return &Error{Code: code, Stage: stage, Path: path, RawStatus: status, Message: msg, ExitCode: -1}
}

func (c *Client) workerFrameError(w *errorWire, stage, path string) *Error {
	e := &Error{Stage: stage, Path: path, ExitCode: -1}
	code := ""
	if w != nil && w.Code != nil {
		code = *w.Code
	}
	switch code {
	case "invalidRequest":
		e.Code = CodeInvalidRequest
	case "sourceChanged":
		e.Code = CodeSourceChanged
	case "inputChanged":
		e.Code = CodePlanStale
	case "unsupported":
		e.Code = CodeUnsupported
	case "invalidApprovedMap":
		e.Code = CodeInvalidApprovedMap
	case "stageUnavailable":
		e.Code = CodeStageUnavailable
	case "engineUnavailable":
		e.Code = CodeEngineUnavailable
	case "quotaExceeded":
		e.Code = CodeQuotaExceeded
	case "io":
		e.Code = CodeIO
	case "frameTooLarge", "truncatedFrame", "badFrame", "badField", "unknownField", "unknownMessage", "protocolMismatch", "badHandshake", "unexpectedAnswer", "requestQueueFull":
		e.Code = CodeEngineProtocol
	case "destinationExists", "archiveExists", "destinationCheckFailed", "archiveCheckFailed":
		e.Code = CodeInvalidRequest
	default:
		e.Code = CodeEngineProtocol
		code = ""
	}
	if code == "" {
		e.Message = "the worker reported an unrecognized error"
		return e
	}
	e.WorkerCode = code
	e.Message = "the worker reported " + code
	if !c.secretsSent.Load() && w.Message != "" {
		if clean := safeWorkerText(w.Message); clean != "" {
			e.Message += ": " + clean
		}
	}
	return e
}

func (c *Client) terminalError(t *terminal, stage, path string, answered bool) *Error {
	switch t.kind {
	case termDone:
		return c.statusError(RawStatus(*t.done.Status), t.done.Message, stage, path, answered)
	case termWorkerError:
		return c.workerFrameError(t.workerErr, stage, path)
	case termProtocol, termExit:
		if t.err != nil {
			return t.err
		}
	}
	return fmtError(CodeEngineProtocol, stage, path, "worker returned an unexpected terminal frame")
}

// Hello performs the one handshake of this Client. It verifies protocol, ABI,
// frame limit, build manifest integrity and live capabilities before any
// operation is allowed. A second call returns the verified manifest.
func (c *Client) Hello(ctx context.Context) (EngineManifest, error) {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	if err := c.ready("hello"); err != nil {
		return EngineManifest{}, err
	}
	if c.manifest != nil {
		return *c.manifest, nil
	}
	res, rerr := c.roundTrip(ctx, "hello", 0, false, "", nil, func() error {
		return c.writeJSON(struct {
			Type       string `json:"type"`
			Protocol   int    `json:"protocol"`
			Client     string `json:"client,omitempty"`
			AppVersion string `json:"appVersion,omitempty"`
		}{Type: "hello", Protocol: ProtocolVersion, Client: "mygozip"})
	})
	if rerr != nil {
		c.failHello(rerr)
		return EngineManifest{}, rerr
	}
	t := res.term
	switch t.kind {
	case termHelloAck:
		manifest, verr := c.validateHandshake(t.hello)
		if verr != nil {
			c.failHello(verr)
			return EngineManifest{}, verr
		}
		c.manifest = &manifest
		c.handshaken.Store(true)
		return manifest, nil
	case termWorkerError:
		e := c.workerFrameError(t.workerErr, "hello", "")
		c.failHello(e)
		return EngineManifest{}, e
	case termProtocol, termExit:
		e := t.err
		if e == nil {
			e = fmtError(CodeEngineProtocol, "hello", "", "handshake failed")
		}
		c.failHello(e)
		return EngineManifest{}, e
	default:
		return EngineManifest{}, c.protocolFailure("hello", "", "worker did not complete the handshake")
	}
}

func (c *Client) failHello(e *Error) {
	c.setDead(e)
	select {
	case <-c.waitDone:
	default:
		c.killAndWait()
	}
}

// CapabilitiesRaw queries the live capability snapshot over the protocol and
// checks it against the one captured in the verified handshake. It is a raw
// DTO; catalog projection and archive.Engine behaviour stay with later units.
func (c *Client) CapabilitiesRaw(ctx context.Context) (RawCapabilities, error) {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	if err := c.ready("capabilities"); err != nil {
		return RawCapabilities{}, err
	}
	if c.manifest == nil {
		return RawCapabilities{}, fmtError(CodeNotReady, "capabilities", "", "Hello must complete before CapabilitiesRaw")
	}
	id := c.newID()
	res, rerr := c.roundTrip(ctx, "capabilities", id, false, "", nil, func() error {
		return c.writeJSON(struct {
			Type string `json:"type"`
			ID   uint64 `json:"id"`
		}{"capabilities", id})
	})
	if rerr != nil {
		return RawCapabilities{}, rerr
	}
	t := res.term
	if t.kind != termDone {
		if e := c.terminalError(t, "capabilities", "", false); e != nil {
			return RawCapabilities{}, e
		}
		return RawCapabilities{}, c.protocolFailure("capabilities", "", "unexpected capabilities response")
	}
	if e := c.statusError(RawStatus(*t.done.Status), t.done.Message, "capabilities", "", false); e != nil {
		return RawCapabilities{}, e
	}
	if t.done.Capabilities == nil {
		return RawCapabilities{}, c.protocolFailure("capabilities", "", "capabilities response is missing the snapshot")
	}
	if err := validateCapabilities(t.done.Capabilities); err != nil {
		return RawCapabilities{}, c.protocolFailure("capabilities", "", "capabilities response is invalid")
	}
	if !reflect.DeepEqual(*t.done.Capabilities, c.manifest.Capabilities) {
		return RawCapabilities{}, c.protocolFailure("capabilities", "", "capabilities response changed during the session")
	}
	return *t.done.Capabilities, nil
}

// InspectIndexed reads an archive in read-only mode. hint is the ordinary
// format hint used by "Open with type"; protocol 1 has no hint field, so a
// non-empty hint is rejected as Unsupported rather than silently ignored or
// turned into a handler index. A worker that advertises the additive
// inspectPaged protocol feature streams bounded pages that are validated and
// assembled completely; an older worker without the feature keeps the legacy
// single done frame, which still fails honestly above the frame limit.
func (c *Client) InspectIndexed(ctx context.Context, src FileSource, hint archive.Format) (IndexedListing, error) {
	return c.inspectIndexedLimited(ctx, src, hint, nil)
}

// inspectIndexedLimited is the resource-bounded inspect path used by Engine.
// limits is the verified policy's listing entry/estimate limit; nil keeps the
// explicit low-level legacy unlimited behavior for direct Client callers.
// Paged responses are metered item by item as pages arrive and a refusal
// cooperatively cancels the worker without returning a partial listing. A
// legacy single-frame response is fully unmarshaled (bounded by MaxFrameBytes)
// and then metered before any IndexedListing is assembled.
func (c *Client) inspectIndexedLimited(ctx context.Context, src FileSource, hint archive.Format, limits *resourcebudget.ListingLimits) (IndexedListing, error) {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	if err := c.ready("inspect"); err != nil {
		return IndexedListing{}, err
	}
	if c.manifest == nil {
		return IndexedListing{}, fmtError(CodeNotReady, "inspect", "", "Hello must complete before InspectIndexed")
	}
	if hint != "" {
		return IndexedListing{}, &Error{Code: CodeUnsupported, Stage: "inspect", Path: src.path, Message: "worker protocol 1 has no format hint; only content-based format detection is available", ExitCode: -1}
	}
	if err := src.verify(); err != nil {
		return IndexedListing{}, err
	}
	id := c.newID()
	paged := c.inspectPaged
	reqType := "inspect"
	if paged {
		reqType = "inspectPaged"
	}
	res, rerr := c.roundTrip(ctx, "inspect", id, true, src.path, nil, func() error {
		return c.writeJSON(inspectPagedRequest{Type: reqType, ID: id, Path: src.path})
	}, pagedInspectMode(paged, limits))
	if rerr != nil {
		return IndexedListing{}, rerr
	}
	if paged {
		_, _, listing, perr := c.finishPagedInspect(src, "inspect", res)
		if perr != nil {
			return IndexedListing{}, perr
		}
		if err := src.verify(); err != nil {
			return IndexedListing{}, err
		}
		return listing, nil
	}
	t := res.term
	if t.kind != termDone {
		if e := c.terminalError(t, "inspect", src.path, res.answered); e != nil {
			return IndexedListing{}, e
		}
		return IndexedListing{}, c.protocolFailure("inspect", src.path, "unexpected inspect response")
	}
	if e := c.statusError(RawStatus(*t.done.Status), t.done.Message, "inspect", src.path, res.answered); e != nil {
		return IndexedListing{}, e
	}
	if t.done.Archive == nil {
		return IndexedListing{}, c.protocolFailure("inspect", src.path, "inspect response is missing archive metadata")
	}
	if err := meterLegacyListing(limits, t.done.Archive.Items); err != nil {
		return IndexedListing{}, quotaErrorFromBudget("inspect", src.path, err)
	}
	listing, cerr := collectListing(t.done.Archive)
	if cerr != nil {
		return IndexedListing{}, c.protocolFailure("inspect", src.path, "inspect archive metadata is invalid")
	}
	if err := src.verify(); err != nil {
		return IndexedListing{}, err
	}
	return listing, nil
}

// Test verifies an archive without writing files. onProgress is advisory and
// runs on the caller's goroutine; the resident reader coalesces progress to
// the latest value while prompt and terminal events stay queued. Item failure
// events are returned even when the terminal status reports a failure.
func (c *Client) Test(ctx context.Context, src FileSource, onProgress func(Progress)) (TestResult, error) {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	var partial TestResult
	if err := c.ready("test"); err != nil {
		return partial, err
	}
	if c.manifest == nil {
		return partial, fmtError(CodeNotReady, "test", "", "Hello must complete before Test")
	}
	if err := src.verify(); err != nil {
		return partial, err
	}
	id := c.newID()
	res, rerr := c.roundTrip(ctx, "test", id, true, src.path, onProgress, func() error {
		return c.writeJSON(struct {
			Type string `json:"type"`
			ID   uint64 `json:"id"`
			Path string `json:"path"`
		}{"test", id, src.path})
	})
	if rerr != nil {
		return partial, rerr
	}
	t := res.term
	if t.kind == termDone {
		if e := c.statusError(RawStatus(*t.done.Status), t.done.Message, "test", src.path, res.answered); e != nil {
			partial.ItemFailures = res.failures
			return partial, e
		}
		partial.ItemFailures = res.failures
		if t.done.FileCount == nil || t.done.FolderCount == nil || t.done.FailureCount == nil {
			return partial, c.protocolFailure("test", src.path, "test response is missing counts")
		}
		if *t.done.FileCount > uint64(maxInt) || *t.done.FolderCount > uint64(maxInt) || *t.done.FailureCount > uint64(maxInt) {
			return partial, c.protocolFailure("test", src.path, "test response counts are out of range")
		}
		if err := src.verify(); err != nil {
			return partial, err
		}
		return TestResult{
			Files:        int(*t.done.FileCount),
			Folders:      int(*t.done.FolderCount),
			Failures:     int(*t.done.FailureCount),
			ItemFailures: res.failures,
		}, nil
	}
	if e := c.terminalError(t, "test", src.path, res.answered); e != nil {
		return partial, e
	}
	return partial, c.protocolFailure("test", src.path, "unexpected test response")
}

// indexedCollector is the internal seam for a future streamed items frame.
// Protocol 1 only delivers one terminal item list; this client does not
// register an items frame and does not claim the v2 service is implemented.
type indexedCollector interface {
	addTerminalItems(items []archiveItemWire) error
	finish(meta *archiveWire) (IndexedListing, error)
}

type v1Collector struct {
	items []IndexedItem
}

func (v *v1Collector) addTerminalItems(items []archiveItemWire) error {
	v.items = make([]IndexedItem, 0, len(items))
	for i, it := range items {
		if it.Index != uint32(i) {
			return errors.New("archive items have a non-sequential index")
		}
		if it.Size > uint64(maxInt64) || it.PackedSize > uint64(maxInt64) {
			return errors.New("archive item size is out of range")
		}
		v.items = append(v.items, IndexedItem{
			Index: it.Index,
			Entry: archive.Entry{
				Path:       it.Path,
				Directory:  it.IsDirectory,
				Size:       int64(it.Size),
				PackedSize: int64(it.PackedSize),
				Method:     archive.Codec(it.Method),
				Encrypted:  it.IsEncrypted,
				LinkTarget: it.SymlinkTarget,
			},
		})
	}
	return nil
}

func (v *v1Collector) finish(meta *archiveWire) (IndexedListing, error) {
	if meta.Format == "" {
		return IndexedListing{}, errors.New("archive metadata has no format")
	}
	format, ok := archive.FormatForRuntimeName(meta.Format)
	if !ok {
		return IndexedListing{}, errors.New("archive metadata has an invalid format")
	}
	if uint64(len(v.items)) != uint64(meta.ItemCount) {
		return IndexedListing{}, errors.New("archive item count does not match the item list")
	}
	return IndexedListing{
		Format: format,
		Meta: ArchiveMeta{
			RawFormat:    meta.Format,
			Method:       meta.Method,
			PhysicalSize: meta.PhysicalSize,
			HeadersSize:  meta.HeadersSize,
			BlockCount:   meta.BlockCount,
			ItemCount:    meta.ItemCount,
			IsSolid:      meta.IsSolid,
		},
		Items: v.items,
	}, nil
}

func collectListing(meta *archiveWire) (IndexedListing, error) {
	var col indexedCollector = &v1Collector{}
	if err := col.addTerminalItems(meta.Items); err != nil {
		return IndexedListing{}, err
	}
	return col.finish(meta)
}

type manifestWire struct {
	Name             string          `json:"name"`
	ProtocolVersion  *int            `json:"protocolVersion"`
	ABIVersion       *uint32         `json:"abiVersion"`
	Upstream         upstreamWire    `json:"upstream"`
	Patches          []patchWire     `json:"patches"`
	ProtocolFeatures []string        `json:"protocolFeatures"`
	Build            json.RawMessage `json:"build"`
}

type upstreamWire struct {
	Repository string `json:"repository"`
	Tag        string `json:"tag"`
	TagObject  string `json:"tagObject"`
	Commit     string `json:"commit"`
	Version    string `json:"version"`
}

type patchWire struct {
	File   string `json:"file"`
	SHA256 string `json:"sha256"`
}

type buildWire struct {
	Schema          *int                    `json:"schema"`
	BuiltAt         string                  `json:"builtAt"`
	ProtocolVersion *int                    `json:"protocolVersion"`
	ABIVersion      *uint32                 `json:"abiVersion"`
	Platform        platformWire            `json:"platform"`
	Upstream        upstreamWire            `json:"upstream"`
	Source          sourceWire              `json:"source"`
	Patches         []patchWire             `json:"patches"`
	Artifacts       map[string]artifactWire `json:"artifacts"`
	Capabilities    *RawCapabilities        `json:"capabilities"`
}

type platformWire struct {
	OS   string `json:"os"`
	Arch string `json:"arch"`
}

type sourceWire struct {
	PreparedTreeCommit string `json:"preparedTreeCommit"`
	FileCount          int    `json:"fileCount"`
	PatchOverallSHA256 string `json:"patchOverallSha256"`
	MileMobilityCommit string `json:"mileMobilityCommit"`
}

type artifactWire struct {
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
}

func upstreamInfo(u upstreamWire) UpstreamInfo {
	return UpstreamInfo{Repository: u.Repository, Tag: u.Tag, TagObject: u.TagObject, Commit: u.Commit, Version: u.Version}
}

func isHex(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func validateCapabilities(c *RawCapabilities) error {
	if c == nil || len(c.Formats) == 0 {
		return errors.New("no formats")
	}
	seen := map[string]bool{}
	for _, f := range c.Formats {
		if f.Name == "" || seen[f.Name] {
			return errors.New("invalid format")
		}
		seen[f.Name] = true
		for _, ext := range f.Extensions {
			if ext == "" {
				return errors.New("invalid extension")
			}
		}
	}
	seen = map[string]bool{}
	for _, codec := range c.Codecs {
		if codec.Name == "" || seen[codec.Name] {
			return errors.New("invalid codec")
		}
		seen[codec.Name] = true
	}
	seen = map[string]bool{}
	for _, h := range c.Hashers {
		if h.Name == "" || seen[h.Name] {
			return errors.New("invalid hasher")
		}
		seen[h.Name] = true
	}
	return nil
}

func canonicalJSON(raw []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if err := requireEOF(dec); err != nil {
		return nil, err
	}
	return json.Marshal(v)
}

func jsonEqual(a, b []byte) bool {
	ca, err := canonicalJSON(a)
	if err != nil {
		return false
	}
	cb, err := canonicalJSON(b)
	if err != nil {
		return false
	}
	return bytes.Equal(ca, cb)
}

func hashFile(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

func verifyArtifact(path string, art artifactWire) *Error {
	sum, size, err := hashFile(path)
	if err != nil {
		return &Error{Code: CodeEngineUnavailable, Stage: "hello", Path: path, Message: "a build artifact is unavailable", ExitCode: -1}
	}
	if size != art.Bytes || sum != art.SHA256 {
		return &Error{Code: CodeEngineUnavailable, Stage: "hello", Path: path, Message: "a build artifact does not match the build manifest", ExitCode: -1}
	}
	return nil
}

// validateHandshake verifies the handshake and build provenance before the
// client trusts any capability or archive result. No worker-supplied text is
// echoed in these errors.
func (c *Client) validateHandshake(ack *helloAckWire) (EngineManifest, *Error) {
	proto := func(msg string) (EngineManifest, *Error) {
		return EngineManifest{}, &Error{Code: CodeEngineProtocol, Stage: "hello", Message: msg, ExitCode: -1}
	}
	unavailable := func(msg string) (EngineManifest, *Error) {
		return EngineManifest{}, &Error{Code: CodeEngineUnavailable, Stage: "hello", Path: c.moduleDir, Message: msg, ExitCode: -1}
	}
	if ack == nil || ack.Protocol == nil || *ack.Protocol != ProtocolVersion {
		return proto("worker protocol version does not match")
	}
	if ack.ABIVersion == nil || *ack.ABIVersion != SupportedABIVersion {
		return proto("worker ABI version does not match")
	}
	if ack.Limits == nil || ack.Limits.MaxFrameBytes == nil || *ack.Limits.MaxFrameBytes != MaxFrameBytes {
		return proto("worker frame limit does not match")
	}
	var m manifestWire
	if err := json.Unmarshal(ack.Manifest, &m); err != nil || m.Name != "mygozip-engine-worker" {
		return proto("worker manifest is not valid")
	}
	if m.ProtocolVersion == nil || *m.ProtocolVersion != ProtocolVersion || m.ABIVersion == nil || *m.ABIVersion != SupportedABIVersion {
		return proto("worker manifest protocol or ABI version does not match")
	}
	if len(m.Build) == 0 {
		return proto("worker manifest has no build section")
	}
	var b buildWire
	if err := json.Unmarshal(m.Build, &b); err != nil {
		return proto("worker build manifest is not valid")
	}
	if b.Schema == nil || *b.Schema != 1 {
		return proto("worker build manifest schema is not supported")
	}
	if b.BuiltAt == "" || b.ProtocolVersion == nil || *b.ProtocolVersion != ProtocolVersion || b.ABIVersion == nil || *b.ABIVersion != SupportedABIVersion {
		return proto("worker build manifest identity is invalid")
	}
	if b.Capabilities == nil || validateCapabilities(b.Capabilities) != nil {
		return proto("worker build manifest capabilities are invalid")
	}
	if ack.Capabilities == nil || validateCapabilities(ack.Capabilities) != nil {
		return proto("worker capabilities are invalid")
	}
	if !reflect.DeepEqual(*ack.Capabilities, *b.Capabilities) {
		return proto("worker capabilities do not match its build manifest")
	}
	diskRaw, err := os.ReadFile(filepath.Join(c.moduleDir, "engine-build.json"))
	if err != nil {
		return unavailable("engine-build.json is unavailable in the worker module directory")
	}
	if !jsonEqual(m.Build, diskRaw) {
		return proto("worker build manifest does not match engine-build.json")
	}
	up := upstreamInfo(m.Upstream)
	if up.Tag == "" || up.Commit == "" || up.Repository == "" || up.Version == "" || !isHex(up.Commit, 40) || !isHex(up.TagObject, 40) {
		return proto("worker manifest upstream provenance is invalid")
	}
	if up != upstreamInfo(b.Upstream) {
		return proto("worker build upstream does not match its source manifest")
	}
	if b.Platform.OS != runtime.GOOS || b.Platform.Arch != runtime.GOARCH {
		return proto("worker build platform does not match the host")
	}
	if b.Source.PreparedTreeCommit != up.Commit || !isHex(b.Source.PatchOverallSHA256, 64) || !isHex(b.Source.MileMobilityCommit, 40) || b.Source.FileCount < 0 {
		return proto("worker build source provenance is invalid")
	}
	if len(b.Patches) == 0 || len(b.Patches) != len(m.Patches) {
		return proto("worker build patch list is invalid")
	}
	sourcePatches := make(map[string]string, len(m.Patches))
	for _, p := range m.Patches {
		if p.File == "" || !isHex(p.SHA256, 64) {
			return proto("worker source patch list is invalid")
		}
		sourcePatches[p.File] = p.SHA256
	}
	for _, p := range b.Patches {
		if p.File == "" || !isHex(p.SHA256, 64) || sourcePatches[p.File] != p.SHA256 {
			return proto("worker build patch list does not match its source manifest")
		}
	}
	if len(b.Artifacts) == 0 {
		return proto("worker build manifest lists no artifacts")
	}
	buildRoot := filepath.Dir(c.moduleDir)
	for rel, art := range b.Artifacts {
		clean := filepath.Clean(filepath.FromSlash(rel))
		if rel == "" || filepath.IsAbs(rel) || clean != filepath.FromSlash(rel) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
			return proto("worker build manifest lists an invalid artifact path")
		}
		if !isHex(art.SHA256, 64) || art.Bytes <= 0 {
			return proto("worker build manifest lists an invalid artifact hash")
		}
	}
	workerRel, err := filepath.Rel(buildRoot, c.workerPath)
	if err != nil || strings.HasPrefix(workerRel, "..") {
		return unavailable("worker binary is outside its build directory")
	}
	workerArt, ok := b.Artifacts[filepath.ToSlash(workerRel)]
	if !ok {
		return unavailable("worker binary is not listed in the build manifest")
	}
	if e := verifyArtifact(c.workerPath, workerArt); e != nil {
		return EngineManifest{}, e
	}
	coreName := "NanaZip.Core.so"
	if runtime.GOOS == "windows" {
		coreName = "NanaZip.Core.dll"
	}
	coreKey := ""
	for rel := range b.Artifacts {
		if filepath.Base(filepath.FromSlash(rel)) == coreName {
			if coreKey != "" {
				return proto("worker build manifest lists duplicate engine core artifacts")
			}
			coreKey = rel
		}
	}
	if coreKey == "" {
		return unavailable("worker build manifest does not list the engine core")
	}
	corePath := filepath.Join(buildRoot, filepath.FromSlash(coreKey))
	if filepath.Clean(filepath.Dir(corePath)) != filepath.Clean(c.moduleDir) {
		return unavailable("engine core is not in the worker module directory")
	}
	if e := verifyArtifact(corePath, b.Artifacts[coreKey]); e != nil {
		return EngineManifest{}, e
	}
	patches := make([]PatchInfo, 0, len(b.Patches))
	for _, p := range b.Patches {
		patches = append(patches, PatchInfo{File: p.File, SHA256: p.SHA256})
	}
	artifacts := make(map[string]ArtifactInfo, len(b.Artifacts))
	for rel, art := range b.Artifacts {
		artifacts[rel] = ArtifactInfo{SHA256: art.SHA256, Bytes: art.Bytes}
	}
	c.inspectPaged = supportsInspectPaged(m.ProtocolFeatures)
	c.stageLimits = supportsStageLimitsFeature(m.ProtocolFeatures)
	c.updateToStage = supportsUpdateToStageFeature(m.ProtocolFeatures)
	c.itemMetadata = supportsItemMetadataFeature(m.ProtocolFeatures)
	c.rawEntryDecode = supportsProtocolFeature(m.ProtocolFeatures, rawEntryDecodeFeature)
	c.rebuildToStage = supportsProtocolFeature(m.ProtocolFeatures, rebuildToStageFeature)
	c.itemAttrib = supportsProtocolFeature(m.ProtocolFeatures, itemAttribFeature)
	c.benchmark = supportsProtocolFeature(m.ProtocolFeatures, benchmarkFeature)
	return EngineManifest{
		Protocol:   *ack.Protocol,
		ABIVersion: *ack.ABIVersion,
		Upstream:   up,
		Patches:    patches,
		Source: SourceInfo{
			PreparedTreeCommit: b.Source.PreparedTreeCommit,
			PatchOverallSHA256: b.Source.PatchOverallSHA256,
			MileMobilityCommit: b.Source.MileMobilityCommit,
			FileCount:          b.Source.FileCount,
		},
		Platform:     PlatformInfo{OS: b.Platform.OS, Arch: b.Platform.Arch},
		BuildSchema:  *b.Schema,
		BuiltAt:      b.BuiltAt,
		Artifacts:    artifacts,
		Capabilities: *ack.Capabilities,
		Limits:       Limits{MaxFrameBytes: *ack.Limits.MaxFrameBytes},
	}, nil
}
