package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type pagedTestFrame struct {
	Type     string        `json:"type"`
	ID       uint64        `json:"id"`
	Status   string        `json:"status"`
	Message  string        `json:"message"`
	Code     string        `json:"code"`
	Seq      uint64        `json:"seq"`
	Count    int           `json:"count"`
	Terminal bool          `json:"terminal"`
	Items    []ArchiveItem `json:"items"`
	Archive  *ArchiveInfo  `json:"archive"`
}

// pagedFakeBackend implements both nativeBackend and the optional
// inspectStreamer seam. failAfter > 0 returns err after that many emitted items.
type pagedFakeBackend struct {
	meta      ArchiveInfo
	items     []ArchiveItem
	failAfter int
	err       error
	onItem    func(index int)
}

func (pagedFakeBackend) init(string) error          { return nil }
func (pagedFakeBackend) abiVersion() uint32         { return 2 }
func (pagedFakeBackend) capabilities() Capabilities { return Capabilities{} }
func (pagedFakeBackend) inspect(string, Bridge) (*ArchiveInfo, error) {
	return nil, fmt.Errorf("legacy inspect is not used by this fake")
}
func (pagedFakeBackend) test(string, Bridge) (Result, error) {
	return Result{}, fmt.Errorf("test is not used by this fake")
}
func (pagedFakeBackend) extract(string, string, Bridge) (Result, error) {
	return Result{}, fmt.Errorf("extract is not used by this fake")
}
func (pagedFakeBackend) create(CreateOptions, Bridge) Result {
	return Result{Status: StatusUnsupported}
}

func (b pagedFakeBackend) inspectStream(path string, bridge Bridge, meta func(*ArchiveInfo) error, item func(ArchiveItem) error) error {
	m := b.meta
	m.Items = nil
	if err := meta(&m); err != nil {
		return err
	}
	for i, it := range b.items {
		if b.failAfter > 0 && i == b.failAfter {
			return b.err
		}
		if b.onItem != nil {
			b.onItem(i)
		}
		if err := item(it); err != nil {
			return err
		}
	}
	if b.failAfter > 0 && len(b.items) <= b.failAfter {
		return b.err
	}
	return nil
}

// nonStreamBackend implements nativeBackend without the inspectStreamer
// extension so feature gating and the unsupported request path are testable on
// every build tag.
type nonStreamBackend struct{}

func (nonStreamBackend) init(string) error          { return nil }
func (nonStreamBackend) abiVersion() uint32         { return 2 }
func (nonStreamBackend) capabilities() Capabilities { return Capabilities{} }
func (nonStreamBackend) inspect(string, Bridge) (*ArchiveInfo, error) {
	return nil, fmt.Errorf("unused")
}
func (nonStreamBackend) test(string, Bridge) (Result, error) { return Result{}, fmt.Errorf("unused") }
func (nonStreamBackend) extract(string, string, Bridge) (Result, error) {
	return Result{}, fmt.Errorf("unused")
}
func (nonStreamBackend) create(CreateOptions, Bridge) Result {
	return Result{Status: StatusUnsupported}
}

func pagedTestItems(n, nameRepeat int) []ArchiveItem {
	suffix := strings.Repeat("名", nameRepeat)
	items := make([]ArchiveItem, n)
	for i := range items {
		items[i] = ArchiveItem{
			Index: uint32(i), Path: fmt.Sprintf("目录/文件_%05d_%s.txt", i, suffix), Method: "LZMA2",
			Size: uint64(1000 + i), PackedSize: uint64(500 + i), Modified: 1700000000 + float64(i),
			CRC: uint32(i * 7), PosixMode: 0o644, HasSize: true, HasPackedSize: true, HasModified: true, HasCRC: true,
		}
		if i%50 == 0 {
			items[i].Path = fmt.Sprintf("目录_%05d_%s", i, suffix)
			items[i].IsDirectory = true
		}
	}
	return items
}

func runPagedHandler(t *testing.T, backend nativeBackend, msg *inspectPagedMsg) ([]pagedTestFrame, [][]byte) {
	t.Helper()
	return runPagedHandlerWith(t, backend, msg, nil)
}

func runPagedHandlerWith(t *testing.T, backend nativeBackend, msg *inspectPagedMsg, setup func(*server)) ([]pagedTestFrame, [][]byte) {
	t.Helper()
	base := platformBackend
	platformBackend = backend
	defer func() { platformBackend = base }()
	var buf bytes.Buffer
	srv := newServer(&frameWriter{w: &buf}, bufio.NewReader(strings.NewReader("")), Capabilities{})
	if setup != nil {
		setup(srv)
	}
	srv.handle(request{msg: msg})
	var frames []pagedTestFrame
	var payloads [][]byte
	for {
		payload, err := ReadFrame(&buf, maxFrameBytes)
		if err != nil {
			break
		}
		var f pagedTestFrame
		if err := json.Unmarshal(payload, &f); err != nil {
			t.Fatalf("worker frame is not JSON: %v: %q", err, payload)
		}
		frames = append(frames, f)
		payloads = append(payloads, payload)
	}
	return frames, payloads
}

func TestDecodeInspectPagedStrictness(t *testing.T) {
	msg, perr := decodeInbound([]byte(`{"type":"inspectPaged","id":7,"path":"/tmp/a.7z"}`))
	if perr != nil {
		t.Fatalf("valid inspectPaged rejected: %v", perr)
	}
	im, ok := msg.(*inspectPagedMsg)
	if !ok || im.ID != 7 || im.Path != "/tmp/a.7z" {
		t.Fatalf("decoded inspectPaged = %#v", msg)
	}
	cases := []struct {
		name string
		body string
		code string
	}{
		{"password field", `{"type":"inspectPaged","id":1,"path":"/tmp/a","password":"s3cr3t"}`, "unknownField"},
		{"unknown field", `{"type":"inspectPaged","id":1,"path":"/tmp/a","extra":"s3cr3t"}`, "unknownField"},
		{"zero id", `{"type":"inspectPaged","id":0,"path":"/tmp/a"}`, "badField"},
		{"string id", `{"type":"inspectPaged","id":"s3cr3t","path":"/tmp/a"}`, "badField"},
		{"negative id", `{"type":"inspectPaged","id":-1,"path":"/tmp/a"}`, "badField"},
		{"array", `[]`, "badFrame"},
		{"trailing", `{"type":"inspectPaged","id":1,"path":"/tmp/a"} {}`, "badFrame"},
		{"type not string", `{"type":1,"id":1,"path":"/tmp/a"}`, "badFrame"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, perr := decodeInbound([]byte(tc.body))
			if perr == nil {
				t.Fatalf("accepted %s", tc.body)
			}
			if perr.Code != tc.code {
				t.Fatalf("code = %q, want %q (%s)", perr.Code, tc.code, perr.Message)
			}
			if strings.Contains(perr.Message, "s3cr3t") {
				t.Fatalf("decode error echoed a rejected value: %q", perr.Message)
			}
		})
	}
	// Handler path validation: empty and relative paths are rejected without
	// reading any backend.
	for _, path := range []string{"", "relative.7z"} {
		frames, _ := runPagedHandler(t, pagedFakeBackend{failAfter: 0}, &inspectPagedMsg{Type: "inspectPaged", ID: 5, Path: path})
		if len(frames) != 1 || frames[0].Type != "error" || frames[0].Code != "invalidRequest" {
			t.Fatalf("path %q: frames = %+v", path, frames)
		}
	}
}

func TestInspectPagedStreamsBoundedPages(t *testing.T) {
	items := pagedTestItems(5000, 60)
	backend := pagedFakeBackend{
		meta:  ArchiveInfo{Format: "7z", Method: "LZMA2", PhysicalSize: 99, HeadersSize: 7, BlockCount: 2, ItemCount: uint32(len(items))},
		items: items,
	}
	frames, payloads := runPagedHandler(t, backend, &inspectPagedMsg{Type: "inspectPaged", ID: 9, Path: "/tmp/a.7z"})
	if len(frames) < 3 {
		t.Fatalf("expected multiple pages plus done, got %d frames", len(frames))
	}
	done := frames[len(frames)-1]
	if done.Type != "done" || done.ID != 9 || done.Status != "ok" || done.Archive == nil {
		t.Fatalf("terminal done = %+v", done)
	}
	if len(done.Archive.Items) != 0 || done.Archive.ItemCount != uint32(len(items)) || done.Archive.Format != "7z" {
		t.Fatalf("done archive = %+v", done.Archive)
	}
	total := 0
	for i, f := range frames[:len(frames)-1] {
		if f.Type != "inspectPage" || f.ID != 9 {
			t.Fatalf("frame %d = %+v", i, f)
		}
		if f.Seq != uint64(i) || f.Count != len(f.Items) || f.Terminal != (i == len(frames)-2) {
			t.Fatalf("page %d seq/count/terminal = %d/%d/%v (items %d)", i, f.Seq, f.Count, f.Terminal, len(f.Items))
		}
		if len(payloads[i]) > inspectPageTargetBytes+inspectPageOverheadBytes {
			t.Fatalf("page %d payload %d exceeds the bounded target", i, len(payloads[i]))
		}
		if len(payloads[i]) > maxFrameBytes {
			t.Fatalf("page %d exceeds the frame limit", i)
		}
		for _, it := range f.Items {
			if it.Index != uint32(total) || it.Path != items[total].Path {
				t.Fatalf("item %d = index %d path %q, want %q", total, it.Index, it.Path, items[total].Path)
			}
			total++
		}
	}
	if total != len(items) {
		t.Fatalf("streamed %d items, want %d", total, len(items))
	}

	// Empty archive: one terminal page with an explicit [] array, then done.
	emptyBackend := pagedFakeBackend{meta: ArchiveInfo{Format: "7z", ItemCount: 0}}
	frames, _ = runPagedHandler(t, emptyBackend, &inspectPagedMsg{Type: "inspectPaged", ID: 10, Path: "/tmp/empty.7z"})
	if len(frames) != 2 || frames[0].Type != "inspectPage" || frames[0].Seq != 0 || frames[0].Count != 0 || !frames[0].Terminal || frames[0].Items == nil || len(frames[0].Items) != 0 {
		t.Fatalf("empty archive frames = %+v", frames)
	}
	if frames[1].Type != "done" || frames[1].Status != "ok" || frames[1].Archive == nil || frames[1].Archive.ItemCount != 0 {
		t.Fatalf("empty archive done = %+v", frames[1])
	}
}

func TestInspectPagedLargeSingleEntryStaysWithinFrame(t *testing.T) {
	items := []ArchiveItem{
		{Index: 0, Path: "a.txt"},
		{Index: 1, Path: "big/" + strings.Repeat("x", 1100*1024)},
		{Index: 2, Path: "b.txt"},
	}
	backend := pagedFakeBackend{meta: ArchiveInfo{Format: "7z", ItemCount: 3}, items: items}
	frames, payloads := runPagedHandler(t, backend, &inspectPagedMsg{Type: "inspectPaged", ID: 11, Path: "/tmp/a.7z"})
	if len(frames) != 4 {
		t.Fatalf("expected three pages and done, got %d frames", len(frames))
	}
	for i := 0; i < 3; i++ {
		if frames[i].Type != "inspectPage" || frames[i].Seq != uint64(i) || frames[i].Count != 1 || frames[i].Terminal != (i == 2) {
			t.Fatalf("page %d = seq %d count %d terminal %v", i, frames[i].Seq, frames[i].Count, frames[i].Terminal)
		}
		if len(payloads[i]) > maxFrameBytes {
			t.Fatalf("page %d payload %d exceeds the frame limit", i, len(payloads[i]))
		}
	}
	if frames[1].Items[0].Index != 1 || !strings.HasPrefix(frames[1].Items[0].Path, "big/") {
		t.Fatalf("large entry page = %+v", frames[1].Items)
	}
	if frames[0].Terminal || frames[2].Terminal != true {
		t.Fatalf("terminal flags = %v %v %v", frames[0].Terminal, frames[1].Terminal, frames[2].Terminal)
	}
}

func TestInspectPagedMidStreamFailureIsNotSuccess(t *testing.T) {
	items := pagedTestItems(5000, 60)
	backend := pagedFakeBackend{
		meta:      ArchiveInfo{Format: "7z", ItemCount: uint32(len(items))},
		items:     items,
		failAfter: 3000,
		err:       &OpenError{Status: StatusIO, Message: "disk failed"},
	}
	frames, _ := runPagedHandler(t, backend, &inspectPagedMsg{Type: "inspectPaged", ID: 12, Path: "/tmp/a.7z"})
	if len(frames) < 2 {
		t.Fatalf("expected at least one page and a failure done, got %d frames", len(frames))
	}
	last := frames[len(frames)-1]
	if last.Type != "done" || last.Status != "io" || last.Archive != nil {
		t.Fatalf("failure done = %+v", last)
	}
	sent := 0
	for _, f := range frames[:len(frames)-1] {
		if f.Type != "inspectPage" || f.Terminal {
			t.Fatalf("failure path emitted a terminal/success page: %+v", f)
		}
		sent += len(f.Items)
	}
	if sent >= len(items) {
		t.Fatalf("streamed %d items despite failing at %d", sent, backend.failAfter)
	}
}

func TestInspectPagedCancelStopsWithoutTerminal(t *testing.T) {
	items := pagedTestItems(5000, 60)
	var srv *server
	backend := pagedFakeBackend{
		meta:  ArchiveInfo{Format: "7z", ItemCount: uint32(len(items))},
		items: items,
		onItem: func(i int) {
			if i == 3500 {
				srv.active.Load().cancel()
			}
		},
	}
	frames, _ := runPagedHandlerWith(t, backend, &inspectPagedMsg{Type: "inspectPaged", ID: 13, Path: "/tmp/a.7z"}, func(s *server) { srv = s })
	if len(frames) < 2 {
		t.Fatalf("expected at least one page and cancelled done, got %d frames", len(frames))
	}
	last := frames[len(frames)-1]
	if last.Type != "done" || last.Status != "cancelled" || last.Archive != nil {
		t.Fatalf("cancel done = %+v", last)
	}
	for _, f := range frames[:len(frames)-1] {
		if f.Type != "inspectPage" || f.Terminal {
			t.Fatalf("cancel emitted a terminal/success page: %+v", f)
		}
	}
}

func TestInspectPagedUnsupportedBackendAndFeatureGate(t *testing.T) {
	base := platformBackend
	defer func() { platformBackend = base }()
	platformBackend = nonStreamBackend{}
	if supportsInspectPaging() || protocolFeatures() != nil {
		t.Fatalf("non-streaming backend advertised paging")
	}
	// runPagedHandler swaps platformBackend itself; pass the fail-closed value.
	frames, _ := runPagedHandler(t, nonStreamBackend{}, &inspectPagedMsg{Type: "inspectPaged", ID: 14, Path: "/tmp/a.7z"})
	if len(frames) != 1 || frames[0].Type != "error" || frames[0].Code != "unsupported" {
		t.Fatalf("unsupported backend frames = %+v", frames)
	}
	platformBackend = pagedFakeBackend{}
	if !supportsInspectPaging() {
		t.Fatalf("streaming backend did not advertise paging")
	}
	if got := protocolFeatures(); len(got) != 1 || got[0] != inspectPagedFeature {
		t.Fatalf("protocolFeatures = %v", got)
	}
}

type stageExtractOnlyBackend struct{ nonStreamBackend }

func (stageExtractOnlyBackend) extractApproved(string, []uint32, Bridge, OutputBridge) (Result, error) {
	return Result{}, nil
}

type stageCreateOnlyBackend struct{ nonStreamBackend }

func (stageCreateOnlyBackend) createToStage(string, CreateOptions, Bridge, OutputBridge) (Result, error) {
	return Result{}, nil
}

type stageBothBackend struct{ nonStreamBackend }

func (stageBothBackend) extractApproved(string, []uint32, Bridge, OutputBridge) (Result, error) {
	return Result{}, nil
}

func (stageBothBackend) createToStage(string, CreateOptions, Bridge, OutputBridge) (Result, error) {
	return Result{}, nil
}

// TestStageLimitsFeatureFollowsActualStageSeams guards the additive
// stageLimits negotiation: only a backend whose real extract and create paths
// apply the stage ledger may advertise it. A read-only or partial backend does
// not claim the field, and the protocol feature never follows inspectPaged or
// updateToStage alone.
func TestStageLimitsFeatureFollowsActualStageSeams(t *testing.T) {
	base := platformBackend
	defer func() { platformBackend = base }()
	cases := []struct {
		name    string
		backend nativeBackend
		want    bool
	}{
		{"read-only", nonStreamBackend{}, false},
		{"extract-only", stageExtractOnlyBackend{}, false},
		{"create-only", stageCreateOnlyBackend{}, false},
		{"extract-and-create", stageBothBackend{}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			platformBackend = tc.backend
			has := false
			for _, f := range protocolFeatures() {
				if f == stageLimitsFeature {
					has = true
				}
			}
			if has != tc.want {
				t.Fatalf("protocolFeatures = %v, stageLimits present = %v, want %v", protocolFeatures(), has, tc.want)
			}
		})
	}
}

type blockingWriteCloser struct {
	mu      sync.Mutex
	buf     bytes.Buffer
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (w *blockingWriteCloser) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.started) })
	<-w.release
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func TestInspectPagedAppliesWriteBackpressure(t *testing.T) {
	items := pagedTestItems(5000, 60)
	base := platformBackend
	platformBackend = pagedFakeBackend{meta: ArchiveInfo{Format: "7z", ItemCount: uint32(len(items))}, items: items}
	defer func() { platformBackend = base }()
	w := &blockingWriteCloser{started: make(chan struct{}), release: make(chan struct{})}
	srv := newServer(&frameWriter{w: w}, bufio.NewReader(strings.NewReader("")), Capabilities{})
	done := make(chan struct{})
	go func() {
		srv.handle(request{msg: &inspectPagedMsg{Type: "inspectPaged", ID: 15, Path: "/tmp/a.7z"}})
		close(done)
	}()
	select {
	case <-w.started:
	case <-time.After(2 * time.Second):
		t.Fatalf("worker never attempted to write a page")
	}
	select {
	case <-done:
		t.Fatalf("handler completed while the host was not reading; backpressure was not applied")
	case <-time.After(80 * time.Millisecond):
	}
	close(w.release)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("handler did not finish after the writer was released")
	}
	var frames []pagedTestFrame
	for {
		payload, err := ReadFrame(&w.buf, maxFrameBytes)
		if err != nil {
			break
		}
		var f pagedTestFrame
		if err := json.Unmarshal(payload, &f); err != nil {
			t.Fatalf("frame is not JSON: %v", err)
		}
		frames = append(frames, f)
	}
	if len(frames) < 3 {
		t.Fatalf("backpressure run frames = %d", len(frames))
	}
	last := frames[len(frames)-1]
	if last.Type != "done" || last.Status != "ok" || last.Archive == nil || last.Archive.ItemCount != uint32(len(items)) {
		t.Fatalf("backpressure done = %+v", last)
	}
}

func TestInspectPagedWithRealWorkerOracle(t *testing.T) {
	_ = workerBinary(t)
	dir := t.TempDir()
	inDir := filepath.Join(dir, "in")
	const dirs, per = 42, 100
	suffix := strings.Repeat("名", 40)
	for d := 0; d < dirs; d++ {
		sub := filepath.Join(inDir, fmt.Sprintf("目录_%04d", d))
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < per; i++ {
			name := fmt.Sprintf("文件_%04d_%04d_%s.txt", d, i, suffix)
			if err := os.WriteFile(filepath.Join(sub, name), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	archive := filepath.Join(dir, "big-list.7z")
	runOracle(t, dir, "a", "-bso0", "-bsp0", "-t7z", "-mx=0", "-m0=Copy", archive, "in")
	if err := os.RemoveAll(inDir); err != nil {
		t.Fatal(err)
	}
	w := startWorker(t)
	handshake(t, w)
	w.send(t, inspectPagedMsg{Type: "inspectPaged", ID: 21, Path: archive})
	var pagedPaths []string
	var pages, nonTerminal int
	var done pagedTestFrame
	for {
		rm := w.next(t)
		var f pagedTestFrame
		if err := json.Unmarshal(rm.raw, &f); err != nil {
			t.Fatalf("frame is not JSON: %v", err)
		}
		if f.Type == "inspectPage" {
			if f.ID != 21 || f.Seq != uint64(pages) || f.Count != len(f.Items) {
				t.Fatalf("bad page %d: seq=%d count=%d terminal=%v", pages, f.Seq, f.Count, f.Terminal)
			}
			if !f.Terminal {
				nonTerminal++
			}
			pages++
			for _, it := range f.Items {
				if it.Index != uint32(len(pagedPaths)) {
					t.Fatalf("item index %d at %d", it.Index, len(pagedPaths))
				}
				pagedPaths = append(pagedPaths, it.Path)
			}
			continue
		}
		if f.Type == "done" {
			done = f
			break
		}
		t.Fatalf("unexpected frame %q: %s", f.Type, rm.raw)
	}
	if pages < 2 || nonTerminal != pages-1 {
		t.Fatalf("real 42x100 archive produced %d pages (%d non-terminal); expected multiple bounded pages", pages, nonTerminal)
	}
	if done.Status != "ok" || done.Archive == nil || len(done.Archive.Items) != 0 {
		t.Fatalf("paged done = %+v", done)
	}
	if int(done.Archive.ItemCount) != len(pagedPaths) || len(pagedPaths) < dirs*per {
		t.Fatalf("paged items = %d, archive count = %d", len(pagedPaths), done.Archive.ItemCount)
	}
	// Legacy inspect still returns the same complete listing in one frame.
	w.send(t, inspectMsg{Type: "inspect", ID: 22, Path: archive})
	var legacy ArchiveInfo
	for {
		rm := w.next(t)
		var f pagedTestFrame
		if err := json.Unmarshal(rm.raw, &f); err != nil {
			t.Fatalf("legacy frame is not JSON: %v", err)
		}
		if f.Type == "prompt" {
			t.Fatalf("unexpected prompt for unencrypted fixture")
		}
		if f.Type != "done" || f.ID != 22 || f.Status != "ok" || f.Archive == nil {
			t.Fatalf("legacy done = %+v", f)
		}
		legacy = *f.Archive
		break
	}
	if len(legacy.Items) != len(pagedPaths) || legacy.ItemCount != uint32(len(pagedPaths)) {
		t.Fatalf("legacy items = %d, paged = %d", len(legacy.Items), len(pagedPaths))
	}
	for i := range pagedPaths {
		if legacy.Items[i].Path != pagedPaths[i] || legacy.Items[i].Index != uint32(i) {
			t.Fatalf("legacy item %d = %+v, paged path %q", i, legacy.Items[i], pagedPaths[i])
		}
	}
}
