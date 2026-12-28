package enginehost

import (
	"bufio"
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mygozip/internal/archive"
)

// pagedScenario drives inspectPaged responses from the fake worker process.
type pagedScenario struct {
	Pages   int    `json:"pages"`
	Prompt  bool   `json:"prompt"`
	Variant string `json:"variant"`
}

func pagedChunks(items []archiveItemWire, per int) [][]archiveItemWire {
	if len(items) == 0 {
		return [][]archiveItemWire{{}}
	}
	if per <= 0 {
		per = len(items)
	}
	var chunks [][]archiveItemWire
	for start := 0; start < len(items); start += per {
		end := start + per
		if end > len(items) {
			end = len(items)
		}
		chunks = append(chunks, items[start:end])
	}
	return chunks
}

func pagedPageJSON(id, seq uint64, count int, terminal bool, items []archiveItemWire) []byte {
	if items == nil {
		items = []archiveItemWire{}
	}
	return mustJSON(map[string]any{
		"type": "inspectPage", "id": id, "seq": seq, "count": count, "terminal": terminal, "items": items,
	})
}

// fakePagedServe is the fake worker mode for additive paged inspection. Every
// malformed page stream variant is emitted here so host tests exercise real
// framed bytes through the resident reader.
func fakePagedServe(br *bufio.Reader, sc *fakeScenario) int {
	for {
		req, ok := fakeReadReq(br)
		if !ok {
			return 0
		}
		if req.Type == "capabilities" {
			reply := sc.Capabilities
			if sc.CapsReply != nil {
				reply = sc.CapsReply
			}
			if !fakeWrite(map[string]any{"type": "done", "id": req.ID, "status": "ok", "capabilities": reply}) {
				return 2
			}
			continue
		}
		if req.Type == "inspect" {
			if sc.Paged != nil && sc.Paged.Variant == "legacy" && sc.Archive != nil {
				if !fakeWrite(map[string]any{"type": "done", "id": req.ID, "status": "ok", "archive": sc.Archive}) {
					return 2
				}
			} else if !fakeWrite(map[string]any{"type": "error", "id": req.ID, "code": "invalidRequest", "message": "unsupported request"}) {
				return 2
			}
			continue
		}
		if req.Type != "inspectPaged" {
			if !fakeWrite(map[string]any{"type": "error", "id": req.ID, "code": "invalidRequest", "message": "unsupported request"}) {
				return 2
			}
			continue
		}
		archive := sc.Archive
		if archive == nil {
			archive = &archiveWire{Format: "7z"}
		}
		paged := sc.Paged
		if paged == nil {
			paged = &pagedScenario{}
		}
		variant := paged.Variant
		if variant == "legacy" {
			if !fakeWrite(map[string]any{"type": "done", "id": req.ID, "status": "ok", "archive": archive}) {
				return 2
			}
			continue
		}
		if paged.Prompt || variant == "prompt-fail" || variant == "prompt-ok" {
			if !fakeWrite(map[string]any{"type": "prompt", "id": req.ID, "promptId": 1, "kind": "password", "message": "password required"}) {
				return 2
			}
			ans, ok := fakeReadReq(br)
			if !ok || ans.Type != "answer" {
				fakeWrite(map[string]any{"type": "done", "id": req.ID, "status": "cancelled"})
				continue
			}
			if variant == "prompt-fail" {
				message := "rejected credential"
				if ans.Value != nil {
					message += " " + *ans.Value
				}
				if !fakeWrite(map[string]any{"type": "done", "id": req.ID, "status": "failed", "message": message}) {
					return 2
				}
				continue
			}
		}
		items := archive.Items
		chunks := pagedChunks(items, paged.Pages)
		meta := *archive
		meta.Items = nil
		send := func(id, seq uint64, chunk []archiveItemWire, terminal bool, count int) bool {
			return fakeWriteRawOK(rawFrame(pagedPageJSON(id, seq, count, terminal, chunk)))
		}
		if variant == "empty-without-page" {
			if !fakeWrite(map[string]any{"type": "done", "id": req.ID, "status": "ok", "archive": meta}) {
				return 2
			}
			continue
		}
		if variant == "bad-index" {
			bad := make([]archiveItemWire, len(chunks[0]))
			copy(bad, chunks[0])
			for i := range bad {
				bad[i].Index = bad[i].Index + 10
			}
			chunks[0] = bad
		}
		if variant == "cancel-ack" || variant == "cancel-hang" || variant == "failed-after-page" || variant == "crash-after-page" || variant == "truncated-after-page" {
			if !send(req.ID, 0, chunks[0], false, len(chunks[0])) {
				return 2
			}
			switch variant {
			case "cancel-ack":
				next, ok := fakeReadReq(br)
				if !ok || next.Type == "cancel" {
					fakeWrite(map[string]any{"type": "done", "id": req.ID, "status": "cancelled"})
				}
				continue
			case "cancel-hang":
				time.Sleep(2 * time.Second)
				return 3
			case "failed-after-page":
				if !fakeWrite(map[string]any{"type": "done", "id": req.ID, "status": "io", "message": "disk failed"}) {
					return 2
				}
				continue
			case "crash-after-page":
				return 3
			case "truncated-after-page":
				hdr := make([]byte, 4)
				binary.BigEndian.PutUint32(hdr, 100)
				fakeWriteRaw(append(hdr, []byte("short")...))
				time.Sleep(150 * time.Millisecond)
				return 3
			}
		}
		for i, chunk := range chunks {
			seq := uint64(i)
			count := len(chunk)
			terminal := i == len(chunks)-1
			id := req.ID
			switch variant {
			case "bad-seq":
				if terminal {
					seq = seq + 1
				}
			case "bad-count":
				count = len(chunk) + 1
			case "bad-id":
				id = req.ID + 1
			case "missing-terminal":
				terminal = false
			case "duplicate":
				if i == 0 {
					if !send(id, seq, chunk, terminal, count) {
						return 2
					}
				}
			}
			if variant == "unknown-field" && i == 0 {
				body := map[string]any{"type": "inspectPage", "id": id, "seq": seq, "count": count, "terminal": terminal, "items": chunk, "extra": fakeMarker}
				if !fakeWriteRawOK(rawFrame(mustJSON(body))) {
					return 2
				}
				continue
			}
			if !send(id, seq, chunk, terminal, count) {
				return 2
			}
			if variant == "progress" && i == 0 {
				if !fakeWrite(map[string]any{"type": "progress", "id": req.ID, "completed": 1, "total": 2, "path": "p"}) {
					return 2
				}
			}
		}
		switch variant {
		case "after-terminal":
			if !send(req.ID, uint64(len(chunks)), []archiveItemWire{}, true, 0) {
				return 2
			}
		case "unknown-type":
			if !fakeWriteRawOK(rawFrame(mustJSON(map[string]any{"type": "inspectChunk", "id": req.ID, "seq": 0, "count": 0, "items": []archiveItemWire{}}))) {
				return 2
			}
		case "inline-items":
			meta.Items = items
		case "item-count":
			meta.ItemCount = uint32(len(items) + 1)
		}
		if sc.TouchSource && req.Path != "" {
			if f, err := os.OpenFile(req.Path, os.O_APPEND|os.O_WRONLY, 0); err == nil {
				_, _ = f.Write([]byte("changed"))
				_ = f.Close()
			}
		}
		if !fakeWrite(map[string]any{"type": "done", "id": req.ID, "status": "ok", "archive": meta}) {
			return 2
		}
	}
}

func fakeWriteRawOK(b []byte) bool {
	_, err := os.Stdout.Write(b)
	return err == nil
}

func newPagedSetup(t *testing.T, variant string, itemCount, pages int) (*fakeSetup, *archiveWire) {
	t.Helper()
	f := newFakeSetup(t, "paged")
	f.ackManifest["protocolFeatures"] = []string{"inspectPaged"}
	items := make([]archiveItemWire, itemCount)
	for i := range items {
		items[i] = archiveItemWire{
			Index: uint32(i), Path: fmt.Sprintf("目录/文件_%04d_内容.txt", i), Method: "LZMA2",
			Size: uint64(100 + i), PackedSize: uint64(50 + i), CRC: uint32(0x1000 + i),
			HasSize: true, HasPackedSize: true, HasCRC: true, HasModified: true,
		}
		if i%7 == 0 {
			items[i].Path = fmt.Sprintf("目录_%04d", i)
			items[i].IsDirectory = true
		}
	}
	aw := &archiveWire{
		Format: "7z", Method: "LZMA2", PhysicalSize: 12345, HeadersSize: 678, BlockCount: 3,
		ItemCount: uint32(itemCount), IsSolid: false, Items: items,
	}
	f.scenario.Archive = aw
	f.scenario.Paged = &pagedScenario{Pages: pages, Variant: variant}
	return f, aw
}

func sampleInspectSource(t *testing.T) FileSource {
	t.Helper()
	p := filepath.Join(t.TempDir(), "sample.7z")
	if err := os.WriteFile(p, []byte("fixture"), 0o644); err != nil {
		t.Fatal(err)
	}
	src, err := NewFileSource(p)
	if err != nil {
		t.Fatal(err)
	}
	return src
}

func TestInspectPagedAssemblesCompleteListing(t *testing.T) {
	for _, tc := range []struct {
		name  string
		items int
		pages int
	}{
		{"multi-page", 7, 2},
		{"single-page-terminal", 3, 10},
		{"empty", 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, aw := newPagedSetup(t, "", tc.items, tc.pages)
			c := f.start(t)
			ctx := shortCtx(t)
			if _, err := c.Hello(ctx); err != nil {
				t.Fatalf("Hello: %v", err)
			}
			if !c.inspectPaged {
				t.Fatalf("paged capability was not detected from the verified manifest")
			}
			listing, err := c.InspectIndexed(ctx, sampleInspectSource(t), "")
			if err != nil {
				t.Fatalf("InspectIndexed: %v", err)
			}
			if listing.Format != archive.Format7z || listing.Meta.RawFormat != "7z" || listing.Meta.Method != "LZMA2" {
				t.Fatalf("format/meta = %+v", listing)
			}
			if listing.Meta.PhysicalSize != aw.PhysicalSize || listing.Meta.HeadersSize != aw.HeadersSize || listing.Meta.BlockCount != aw.BlockCount || listing.Meta.ItemCount != aw.ItemCount {
				t.Fatalf("meta = %+v, want %+v", listing.Meta, aw)
			}
			if len(listing.Items) != len(aw.Items) {
				t.Fatalf("items = %d, want %d", len(listing.Items), len(aw.Items))
			}
			for i, it := range listing.Items {
				if it.Index != uint32(i) || it.Entry.Path != aw.Items[i].Path {
					t.Fatalf("item %d = %+v, want path %q", i, it, aw.Items[i].Path)
				}
				if it.Entry.Size != int64(aw.Items[i].Size) || it.Entry.PackedSize != int64(aw.Items[i].PackedSize) || it.Entry.Directory != aw.Items[i].IsDirectory {
					t.Fatalf("item %d entry = %+v", i, it.Entry)
				}
				if it.Entry.Method != archive.Codec("LZMA2") && !aw.Items[i].IsDirectory {
					t.Fatalf("item %d method = %q", i, it.Entry.Method)
				}
			}
			if got := c.manifest.Capabilities.Formats[0].Name; got != "7z" {
				t.Fatalf("manifest format = %q", got)
			}
		})
	}
}

func TestEngineInspectUsesPagedListing(t *testing.T) {
	f, aw := newPagedSetup(t, "", 7, 2)
	e := canonicalOpenFakeEngine(t, f)
	src := canonicalInspectSource(t)
	out, err := e.Inspect(shortCtx(t), archive.ArchiveRef{Path: src.Path()}, archive.InspectOptions{})
	if err != nil {
		t.Fatalf("Engine.Inspect: %v", err)
	}
	if out.Format != archive.Format7z || len(out.Entries) != len(aw.Items) {
		t.Fatalf("format=%q entries=%d", out.Format, len(out.Entries))
	}
	for i, entry := range out.Entries {
		if entry.Path != aw.Items[i].Path {
			t.Fatalf("entry %d path=%q want %q", i, entry.Path, aw.Items[i].Path)
		}
	}
}

func TestInspectPagedRawKeepsIntegrityFields(t *testing.T) {
	f, aw := newPagedSetup(t, "", 5, 2)
	c := f.start(t)
	ctx := shortCtx(t)
	if _, err := c.Hello(ctx); err != nil {
		t.Fatalf("Hello: %v", err)
	}
	raw, err := c.inspectRaw(ctx, sampleInspectSource(t))
	if err != nil {
		t.Fatalf("inspectRaw: %v", err)
	}
	if len(raw.Items) != len(aw.Items) || len(raw.Listing.Items) != len(aw.Items) {
		t.Fatalf("raw items = %d, listing items = %d", len(raw.Items), len(raw.Listing.Items))
	}
	for i, it := range raw.Items {
		if it.CRC != aw.Items[i].CRC || !it.HasCRC || it.Index != uint32(i) || it.Path != aw.Items[i].Path {
			t.Fatalf("raw item %d = %+v", i, it)
		}
	}
}

func TestInspectPagedRejectsMalformedStreams(t *testing.T) {
	cases := []struct {
		variant string
		code    ErrorCode
		dead    bool
	}{
		{"bad-seq", CodeEngineProtocol, true},
		{"bad-id", CodeEngineProtocol, true},
		{"bad-count", CodeEngineProtocol, true},
		{"duplicate", CodeEngineProtocol, true},
		{"bad-index", CodeEngineProtocol, true},
		{"unknown-field", CodeEngineProtocol, true},
		{"unknown-type", CodeEngineProtocol, true},
		{"missing-terminal", CodeEngineProtocol, true},
		{"after-terminal", CodeEngineProtocol, true},
		{"inline-items", CodeEngineProtocol, true},
		{"item-count", CodeEngineProtocol, true},
		{"empty-without-page", CodeEngineProtocol, true},
		{"progress", CodeEngineProtocol, true},
		{"truncated-after-page", CodeEngineProtocol, true},
		{"crash-after-page", CodeEngineCrashed, true},
		{"failed-after-page", CodeIO, false},
	}
	for _, tc := range cases {
		t.Run(tc.variant, func(t *testing.T) {
			f, _ := newPagedSetup(t, tc.variant, 4, 1)
			c := f.start(t)
			ctx := shortCtx(t)
			if _, err := c.Hello(ctx); err != nil {
				t.Fatalf("Hello: %v", err)
			}
			listing, err := c.InspectIndexed(ctx, sampleInspectSource(t), "")
			if err == nil {
				t.Fatalf("malformed paged stream %q was accepted: %+v", tc.variant, listing)
			}
			if len(listing.Items) != 0 || listing.Format != "" || listing.Meta.RawFormat != "" {
				t.Fatalf("malformed paged stream returned partial listing: %+v", listing)
			}
			if code, ok := ErrorCodeOf(err); !ok || code != tc.code {
				t.Fatalf("error = %v (%v), want code %s", err, code, tc.code)
			}
			if strings.Contains(err.Error(), fakeMarker) {
				t.Fatalf("protocol error echoed a rejected frame value: %v", err)
			}
			_, aliveErr := c.CapabilitiesRaw(ctx)
			if tc.dead {
				if aliveErr == nil {
					t.Fatalf("client remained usable after a dead/protocol error")
				}
			} else if aliveErr != nil {
				t.Fatalf("client died after a status-level failure: %v", aliveErr)
			}
		})
	}
}

func TestInspectPagedCancelCooperative(t *testing.T) {
	f, _ := newPagedSetup(t, "cancel-ack", 4, 2)
	c := f.start(t)
	ctx := shortCtx(t)
	if _, err := c.Hello(ctx); err != nil {
		t.Fatalf("Hello: %v", err)
	}
	cctx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		_, err := c.InspectIndexed(cctx, sampleInspectSource(t), "")
		done <- err
	}()
	time.Sleep(100 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		ee := requireCode(t, err, CodeCancelled)
		if ee.Killed {
			t.Fatalf("cooperative cancel should not require a kill: %+v", ee)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("cancelled paged inspect did not return")
	}
	if _, err := c.CapabilitiesRaw(ctx); err != nil {
		t.Fatalf("worker was not reusable after cooperative paged cancel: %v", err)
	}
}

func TestInspectPagedCancelGraceKillAndTimeout(t *testing.T) {
	for _, tc := range []struct {
		name   string
		code   ErrorCode
		useCtx func(context.Context) (context.Context, context.CancelFunc)
	}{
		{"cancel", CodeCancelled, func(ctx context.Context) (context.Context, context.CancelFunc) {
			return context.WithCancel(ctx)
		}},
		{"timeout", CodeTimeout, func(ctx context.Context) (context.Context, context.CancelFunc) {
			return context.WithTimeout(ctx, 100*time.Millisecond)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := newPagedSetup(t, "cancel-hang", 4, 2)
			c := f.start(t)
			c.cancelGrace = 80 * time.Millisecond
			ctx := shortCtx(t)
			if _, err := c.Hello(ctx); err != nil {
				t.Fatalf("Hello: %v", err)
			}
			cctx, cancel := tc.useCtx(ctx)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := c.InspectIndexed(cctx, sampleInspectSource(t), "")
				done <- err
			}()
			if tc.name == "cancel" {
				time.Sleep(100 * time.Millisecond)
				cancel()
			}
			select {
			case err := <-done:
				ee := requireCode(t, err, tc.code)
				if !ee.Killed {
					t.Fatalf("grace kill was not reported: %+v", ee)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("paged inspect did not stop")
			}
			select {
			case <-c.waitDone:
			default:
				t.Fatalf("worker was not reaped after grace kill")
			}
		})
	}
}

func TestInspectPagedPromptPrivacy(t *testing.T) {
	const secret = "P@ss-秘密-42"
	t.Run("prompt success", func(t *testing.T) {
		f, _ := newPagedSetup(t, "", 4, 2)
		f.scenario.Paged.Prompt = true
		c := f.start(t)
		ctx := shortCtx(t)
		if _, err := c.Hello(ctx); err != nil {
			t.Fatalf("Hello: %v", err)
		}
		var prompts atomic.Int32
		pctx := WithPrompter(ctx, promptFunc(func(_ context.Context, p Prompt) (Secret, error) {
			prompts.Add(1)
			if p.Kind != "password" {
				t.Errorf("prompt kind = %q", p.Kind)
			}
			return NewSecret([]byte(secret)), nil
		}))
		listing, err := c.InspectIndexed(pctx, sampleInspectSource(t), "")
		if err != nil {
			t.Fatalf("InspectIndexed: %v", err)
		}
		if prompts.Load() != 1 || len(listing.Items) != 4 {
			t.Fatalf("prompts=%d items=%d", prompts.Load(), len(listing.Items))
		}
		if !c.secretsSent.Load() {
			t.Fatalf("answer was not sent")
		}
		if strings.Contains(c.stderr.Text(), secret) {
			t.Fatalf("stderr retained the secret")
		}
	})
	t.Run("failed text after answer is suppressed", func(t *testing.T) {
		f, _ := newPagedSetup(t, "prompt-fail", 4, 2)
		c := f.start(t)
		ctx := shortCtx(t)
		if _, err := c.Hello(ctx); err != nil {
			t.Fatalf("Hello: %v", err)
		}
		pctx := WithPrompter(ctx, promptFunc(func(context.Context, Prompt) (Secret, error) {
			return NewSecret([]byte(secret)), nil
		}))
		_, err := c.InspectIndexed(pctx, sampleInspectSource(t), "")
		ee := requireCode(t, err, CodeWrongPasswordUnknown)
		if strings.Contains(ee.Error(), secret) || strings.Contains(ee.Error(), "rejected credential") {
			t.Fatalf("error after answer leaked worker text: %v", ee)
		}
	})
	t.Run("no prompter cancels without killing the worker", func(t *testing.T) {
		f, _ := newPagedSetup(t, "", 4, 2)
		f.scenario.Paged.Prompt = true
		c := f.start(t)
		ctx := shortCtx(t)
		if _, err := c.Hello(ctx); err != nil {
			t.Fatalf("Hello: %v", err)
		}
		_, err := c.InspectIndexed(ctx, sampleInspectSource(t), "")
		requireCode(t, err, CodePasswordRequired)
		if _, cerr := c.CapabilitiesRaw(ctx); cerr != nil {
			t.Fatalf("worker was not reusable after missing prompter: %v", cerr)
		}
	})
}

func TestInspectPagedLegacyWorkerGate(t *testing.T) {
	// A worker without the protocolFeatures entry must keep receiving the
	// legacy inspect request and never the additive inspectPaged request.
	f := newFakeSetup(t, "paged")
	f.scenario.Archive = &archiveWire{
		Format: "7z", ItemCount: 2,
		Items: []archiveItemWire{{Index: 0, Path: "a"}, {Index: 1, Path: "b"}},
	}
	f.scenario.Paged = &pagedScenario{Variant: "legacy"}
	c := f.start(t)
	ctx := shortCtx(t)
	if _, err := c.Hello(ctx); err != nil {
		t.Fatalf("Hello: %v", err)
	}
	if c.inspectPaged {
		t.Fatalf("old worker manifest was treated as paging-capable")
	}
	listing, err := c.InspectIndexed(ctx, sampleInspectSource(t), "")
	if err != nil {
		t.Fatalf("legacy inspect failed: %v", err)
	}
	if len(listing.Items) != 2 || listing.Items[1].Entry.Path != "b" {
		t.Fatalf("legacy listing = %+v", listing)
	}
}

func TestInspectPagedSourceChangeRejected(t *testing.T) {
	f, _ := newPagedSetup(t, "", 6, 2)
	f.scenario.TouchSource = true
	c := f.start(t)
	ctx := shortCtx(t)
	if _, err := c.Hello(ctx); err != nil {
		t.Fatalf("Hello: %v", err)
	}
	listing, err := c.InspectIndexed(ctx, sampleInspectSource(t), "")
	requireCode(t, err, CodeSourceChanged)
	if len(listing.Items) != 0 {
		t.Fatalf("source-changed paged inspect returned items: %+v", listing)
	}
}
