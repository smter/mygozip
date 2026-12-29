package main

import (
	"archive/zip"
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// ---- item metadata protocol tests ---------------------------------------

type metadataTestFrame struct {
	Type     string                `json:"type"`
	ID       uint64                `json:"id"`
	Status   string                `json:"status"`
	Message  string                `json:"message"`
	Code     string                `json:"code"`
	PromptID uint64                `json:"promptId"`
	Kind     string                `json:"kind"`
	Seq      uint64                `json:"seq"`
	Count    int                   `json:"count"`
	Total    uint32                `json:"total"`
	Terminal bool                  `json:"terminal"`
	Items    []itemMetadataItemMsg `json:"items"`
	Metadata *metadataSummaryMsg   `json:"metadata"`
	Archive  *ArchiveInfo          `json:"archive"`
}

type metadataBaseBackend struct{}

func (metadataBaseBackend) init(string) error          { return nil }
func (metadataBaseBackend) abiVersion() uint32         { return 2 }
func (metadataBaseBackend) capabilities() Capabilities { return Capabilities{} }
func (metadataBaseBackend) inspect(string, Bridge) (*ArchiveInfo, error) {
	return nil, errors.New("metadata test fake: inspect unused")
}
func (metadataBaseBackend) test(string, Bridge) (Result, error) {
	return Result{}, errors.New("metadata test fake: test unused")
}
func (metadataBaseBackend) extract(string, string, Bridge) (Result, error) {
	return Result{}, errors.New("metadata test fake: extract unused")
}
func (metadataBaseBackend) create(CreateOptions, Bridge) Result {
	return Result{Status: StatusUnsupported}
}

type metadataFakeBackend struct {
	metadataBaseBackend
	archive        ArchiveMetadata
	items          []ItemMetadata
	exactCount     *uint32
	failAfter      int
	err            error
	metaErr        error
	finalErr       error
	nilMeta        bool
	skipMeta       bool
	metaTwice      bool
	itemBeforeMeta bool
	onItem         func(i int)
}

func metadataNewFake(items []ItemMetadata) *metadataFakeBackend {
	return &metadataFakeBackend{
		archive: ArchiveMetadata{
			Format:              "zip",
			ArchiveCommentState: metadataCommentAbsent,
			HasFileTimeType:     true,
			FileTimeType:        "windows",
		},
		items: items,
	}
}

func (b *metadataFakeBackend) itemMetadataStream(path string, bridge Bridge, meta func(*ArchiveMetadata) error, item func(ItemMetadata) error) error {
	if b.metaErr != nil {
		return b.metaErr
	}
	am := b.archive
	if b.exactCount == nil {
		am.ItemCount = uint32(len(b.items))
	} else {
		am.ItemCount = *b.exactCount
	}
	start := 0
	if !b.skipMeta {
		if b.itemBeforeMeta && len(b.items) > 0 {
			if err := item(b.items[0]); err != nil {
				return err
			}
			start = 1
		}
		var ptr *ArchiveMetadata = &am
		if b.nilMeta {
			ptr = nil
		}
		if err := meta(ptr); err != nil {
			return err
		}
		if b.metaTwice {
			if err := meta(&am); err != nil {
				return err
			}
		}
	}
	for i := start; i < len(b.items); i++ {
		if b.failAfter > 0 && i == b.failAfter {
			return b.err
		}
		if b.onItem != nil {
			b.onItem(i)
		}
		if err := item(b.items[i]); err != nil {
			return err
		}
	}
	if b.failAfter > 0 && len(b.items) <= b.failAfter {
		return b.err
	}
	return b.finalErr
}

func metadataTestItems(n, repeat int) []ItemMetadata {
	suffix := "名"
	if repeat > 0 {
		suffix = ""
		for i := 0; i < repeat; i++ {
			suffix += "名"
		}
	}
	items := make([]ItemMetadata, n)
	for i := range items {
		state := metadataCommentAbsent
		comment := ""
		switch {
		case i%7 == 0:
			state = metadataCommentPresent
			comment = fmt.Sprintf("comment-%05d-%s", i, suffix)
		case i%11 == 0:
			state = metadataCommentUnsupported
		case i%13 == 0:
			state = metadataCommentInvalid
		}
		items[i] = ItemMetadata{
			Index:         uint32(i),
			Path:          fmt.Sprintf("目录/文件_%05d_%s.txt", i, suffix),
			HasMTime:      true,
			MTimeFiletime: 133000000000000000 + uint64(i)*1000,
			MTimePrec:     23,
			MTimeNs100:    7,
			HasTimeType:   true,
			TimeType:      "windows",
			PosixMode:     0o100644,
			HasPosixMode:  i%3 == 0,
			CommentState:  state,
			Comment:       comment,
		}
	}
	return items
}

func metadataTestSource(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "source.zip")
	if err := os.WriteFile(p, []byte("metadata test source"), 0o600); err != nil {
		t.Fatalf("write metadata test source: %v", err)
	}
	return p
}

func runMetadataHandler(t *testing.T, backend nativeBackend, msg *itemMetadataMsg, setup func(*server)) ([]metadataTestFrame, [][]byte) {
	t.Helper()
	base := platformBackend
	platformBackend = backend
	defer func() { platformBackend = base }()
	var buf bytes.Buffer
	srv := newServer(&frameWriter{w: &buf}, bufio.NewReader(bytes.NewReader(nil)), Capabilities{})
	if setup != nil {
		setup(srv)
	}
	srv.handle(request{msg: msg})
	var frames []metadataTestFrame
	var payloads [][]byte
	for {
		payload, err := ReadFrame(&buf, maxFrameBytes)
		if err != nil {
			break
		}
		var f metadataTestFrame
		if err := json.Unmarshal(payload, &f); err != nil {
			t.Fatalf("worker frame is not JSON: %v: %q", err, payload)
		}
		frames = append(frames, f)
		payloads = append(payloads, payload)
	}
	return frames, payloads
}

func metadataHasTerminalPage(frames []metadataTestFrame) bool {
	for _, f := range frames {
		if f.Type == "itemMetadataPage" && f.Terminal {
			return true
		}
	}
	return false
}

func TestDecodeItemMetadataStrictness(t *testing.T) {
	msg, perr := decodeInbound([]byte(`{"type":"itemMetadata","id":7,"path":"/tmp/a.zip"}`))
	if perr != nil {
		t.Fatalf("valid itemMetadata rejected: %v", perr)
	}
	im, ok := msg.(*itemMetadataMsg)
	if !ok || im.ID != 7 || im.Path != "/tmp/a.zip" {
		t.Fatalf("decoded itemMetadata = %#v", msg)
	}
	cases := []struct {
		name string
		body string
		code string
	}{
		{"password field", `{"type":"itemMetadata","id":1,"path":"/tmp/a","password":"s3cr3t"}`, "unknownField"},
		{"unknown field", `{"type":"itemMetadata","id":1,"path":"/tmp/a","extra":"s3cr3t"}`, "unknownField"},
		{"zero id", `{"type":"itemMetadata","id":0,"path":"/tmp/a"}`, "badField"},
		{"string id", `{"type":"itemMetadata","id":"s3cr3t","path":"/tmp/a"}`, "badField"},
		{"negative id", `{"type":"itemMetadata","id":-1,"path":"/tmp/a"}`, "badField"},
		{"array", `[]`, "badFrame"},
		{"trailing", `{"type":"itemMetadata","id":1,"path":"/tmp/a"} {}`, "badFrame"},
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
			if bytes.Contains([]byte(perr.Message), []byte("s3cr3t")) {
				t.Fatalf("decode error echoed a rejected value: %q", perr.Message)
			}
		})
	}
	for _, path := range []string{"", "relative.zip"} {
		frames, _ := runMetadataHandler(t, metadataNewFake(nil), &itemMetadataMsg{Type: "itemMetadata", ID: 5, Path: path}, nil)
		if len(frames) != 1 || frames[0].Type != "error" || frames[0].Code != "invalidRequest" {
			t.Fatalf("path %q: frames = %+v", path, frames)
		}
	}
}

func TestItemMetadataRejectsNonRegularSource(t *testing.T) {
	backend := metadataNewFake(nil)
	dir := t.TempDir()
	frames, _ := runMetadataHandler(t, backend, &itemMetadataMsg{Type: "itemMetadata", ID: 1, Path: dir}, nil)
	if len(frames) != 1 || frames[0].Type != "error" || frames[0].Code != "invalidRequest" {
		t.Fatalf("directory source frames = %+v", frames)
	}
	missing := filepath.Join(dir, "missing.zip")
	frames, _ = runMetadataHandler(t, backend, &itemMetadataMsg{Type: "itemMetadata", ID: 2, Path: missing}, nil)
	if len(frames) != 1 || frames[0].Type != "error" || frames[0].Code != "invalidRequest" {
		t.Fatalf("missing source frames = %+v", frames)
	}
	link := filepath.Join(dir, "link.zip")
	if err := os.Symlink(missing, link); err == nil {
		frames, _ = runMetadataHandler(t, backend, &itemMetadataMsg{Type: "itemMetadata", ID: 3, Path: link}, nil)
		if len(frames) != 1 || frames[0].Type != "error" || frames[0].Code != "invalidRequest" {
			t.Fatalf("symlink source frames = %+v", frames)
		}
	}
}

func TestItemMetadataFeatureGateAndUnsupportedBackend(t *testing.T) {
	base := platformBackend
	defer func() { platformBackend = base }()
	src := metadataTestSource(t)
	platformBackend = metadataBaseBackend{}
	if supportsItemMetadata() {
		t.Fatalf("base backend advertised item metadata")
	}
	for _, f := range advertisedProtocolFeatures() {
		if f == itemMetadataFeature {
			t.Fatalf("base backend advertised %s in %v", itemMetadataFeature, advertisedProtocolFeatures())
		}
	}
	frames, _ := runMetadataHandler(t, metadataBaseBackend{}, &itemMetadataMsg{Type: "itemMetadata", ID: 14, Path: src}, nil)
	if len(frames) != 1 || frames[0].Type != "error" || frames[0].Code != "unsupported" {
		t.Fatalf("unsupported backend frames = %+v", frames)
	}
	// A backend that only implements inspect paging must not advertise item metadata.
	platformBackend = pagedFakeBackend{}
	for _, f := range advertisedProtocolFeatures() {
		if f == itemMetadataFeature {
			t.Fatalf("inspect-only backend advertised %s", itemMetadataFeature)
		}
	}
	platformBackend = metadataNewFake(nil)
	if !supportsItemMetadata() {
		t.Fatalf("metadata backend not detected")
	}
	count := 0
	for _, f := range advertisedProtocolFeatures() {
		if f == itemMetadataFeature {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("advertisedProtocolFeatures = %v, itemMetadata count = %d", advertisedProtocolFeatures(), count)
	}
}

func TestItemMetadataManifestFeatureIsAdditive(t *testing.T) {
	base := platformBackend
	defer func() { platformBackend = base }()
	var src sourceManifest
	if err := json.Unmarshal(sourceManifestJSON, &src); err != nil {
		t.Fatalf("source manifest: %v", err)
	}
	dir := t.TempDir()
	build := map[string]any{
		"schema":     1,
		"abiVersion": src.ABIVersion,
		"upstream": map[string]string{
			"tag":       src.Upstream.Tag,
			"tagObject": src.Upstream.TagObject,
			"commit":    src.Upstream.Commit,
		},
	}
	rawBuild, err := json.Marshal(build)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "engine-build.json"), rawBuild, 0o600); err != nil {
		t.Fatal(err)
	}
	manifestFeatures := func() []string {
		raw, err := loadManifest(dir)
		if err != nil {
			t.Fatalf("loadManifest: %v", err)
		}
		var m struct {
			ProtocolFeatures []string `json:"protocolFeatures"`
		}
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatalf("manifest JSON: %v", err)
		}
		return m.ProtocolFeatures
	}
	platformBackend = metadataBaseBackend{}
	if got := manifestFeatures(); slicesContains(got, itemMetadataFeature) {
		t.Fatalf("base backend manifest features = %v", got)
	}
	platformBackend = metadataNewFake(nil)
	if got := manifestFeatures(); !slicesContains(got, itemMetadataFeature) {
		t.Fatalf("metadata backend manifest features = %v", got)
	}
}

func slicesContains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func TestItemMetadataStreamsBoundedPages(t *testing.T) {
	items := metadataTestItems(5000, 60)
	backend := metadataNewFake(items)
	src := metadataTestSource(t)
	frames, payloads := runMetadataHandler(t, backend, &itemMetadataMsg{Type: "itemMetadata", ID: 9, Path: src}, nil)
	if len(frames) < 3 {
		t.Fatalf("expected multiple pages plus done, got %d frames", len(frames))
	}
	done := frames[len(frames)-1]
	if done.Type != "done" || done.ID != 9 || done.Status != "ok" || done.Metadata == nil {
		t.Fatalf("done = %+v", done)
	}
	if done.Metadata.Format != "zip" || done.Metadata.ItemCount != uint32(len(items)) {
		t.Fatalf("done metadata = %+v", done.Metadata)
	}
	if done.Metadata.ArchiveCommentState != metadataCommentAbsent || done.Metadata.ArchiveComment != nil {
		t.Fatalf("default archive comment = %+v", done.Metadata)
	}
	if !done.Metadata.HasFileTimeType || done.Metadata.FileTimeType != "windows" {
		t.Fatalf("archive file time type = %+v", done.Metadata)
	}
	total := 0
	for i, f := range frames[:len(frames)-1] {
		if f.Type != "itemMetadataPage" || f.ID != 9 {
			t.Fatalf("frame %d = %+v", i, f)
		}
		if f.Seq != uint64(i) || f.Count != len(f.Items) || f.Total != uint32(len(items)) || f.Terminal != (i == len(frames)-2) {
			t.Fatalf("page %d seq/count/total/terminal = %d/%d/%d/%v", i, f.Seq, f.Count, f.Total, f.Terminal)
		}
		if len(payloads[i]) > maxFrameBytes {
			t.Fatalf("page %d payload %d exceeds the hard frame limit", i, len(payloads[i]))
		}
		if len(payloads[i]) > itemMetadataPageTargetBytes && f.Count > 1 {
			t.Fatalf("page %d payload %d exceeds the target with %d items", i, len(payloads[i]), f.Count)
		}
		for _, it := range f.Items {
			want := items[total]
			if it.Index != want.Index || it.Path != want.Path {
				t.Fatalf("item %d = index %d path %q, want %q", total, it.Index, it.Path, want.Path)
			}
			if it.HasMTime != want.HasMTime || it.MTimeFiletime != want.MTimeFiletime || it.MTimePrec != want.MTimePrec || it.MTimeNs100 != want.MTimeNs100 || it.HasTimeType != want.HasTimeType || it.TimeType != want.TimeType {
				t.Fatalf("item %d time metadata = %+v, want %+v", total, it, want)
			}
			if it.HasPosixMode != want.HasPosixMode || it.PosixMode != want.PosixMode {
				t.Fatalf("item %d posix metadata = %+v, want %+v", total, it, want)
			}
			total++
		}
	}
	if total != len(items) {
		t.Fatalf("streamed %d items, want %d", total, len(items))
	}
	// Empty archive: one terminal page with an explicit [] array, then done.
	empty := metadataNewFake(nil)
	frames, _ = runMetadataHandler(t, empty, &itemMetadataMsg{Type: "itemMetadata", ID: 10, Path: src}, nil)
	if len(frames) != 2 || frames[0].Type != "itemMetadataPage" || frames[0].Seq != 0 || frames[0].Count != 0 || frames[0].Total != 0 || !frames[0].Terminal || frames[0].Items == nil || len(frames[0].Items) != 0 {
		t.Fatalf("empty archive frames = %+v", frames)
	}
	if frames[1].Type != "done" || frames[1].Status != "ok" || frames[1].Metadata == nil || frames[1].Metadata.ItemCount != 0 {
		t.Fatalf("empty archive done = %+v", frames[1])
	}
}

func TestItemMetadataLargeSingleEntryAndHardLimit(t *testing.T) {
	src := metadataTestSource(t)
	big := strings.Repeat("x", itemMetadataMaxTextBytes-16)
	items := []ItemMetadata{
		{Index: 0, Path: "a.txt", CommentState: metadataCommentAbsent},
		{Index: 1, Path: "big.txt", CommentState: metadataCommentPresent, Comment: big},
		{Index: 2, Path: "b.txt", CommentState: metadataCommentAbsent},
	}
	frames, payloads := runMetadataHandler(t, metadataNewFake(items), &itemMetadataMsg{Type: "itemMetadata", ID: 11, Path: src}, nil)
	if len(frames) != 4 {
		t.Fatalf("expected three pages and done, got %d frames", len(frames))
	}
	for i := 0; i < 3; i++ {
		if frames[i].Type != "itemMetadataPage" || frames[i].Seq != uint64(i) || frames[i].Count != 1 || frames[i].Terminal != (i == 2) {
			t.Fatalf("page %d = seq %d count %d terminal %v", i, frames[i].Seq, frames[i].Count, frames[i].Terminal)
		}
		if len(payloads[i]) > maxFrameBytes {
			t.Fatalf("page %d payload %d exceeds the frame limit", i, len(payloads[i]))
		}
	}
	if len(payloads[1]) <= itemMetadataPageTargetBytes {
		t.Fatalf("big single entry payload %d did not exceed the target", len(payloads[1]))
	}
	if frames[1].Items[0].Index != 1 || frames[1].Items[0].Comment == nil || len(*frames[1].Items[0].Comment) != len(big) {
		t.Fatalf("big entry page = %+v", frames[1].Items)
	}
	// A single item whose JSON exceeds 8 MiB is rejected without truncation.
	huge := strings.Repeat("\x00", itemMetadataMaxTextBytes)
	hugeItems := []ItemMetadata{{Index: 0, Path: huge, CommentState: metadataCommentPresent, Comment: huge}}
	frames, _ = runMetadataHandler(t, metadataNewFake(hugeItems), &itemMetadataMsg{Type: "itemMetadata", ID: 12, Path: src}, nil)
	if len(frames) != 1 || frames[0].Type != "done" || frames[0].Status != "unsupported" || frames[0].Metadata != nil {
		t.Fatalf("hard limit frames = %+v", frames)
	}
	if metadataHasTerminalPage(frames) {
		t.Fatalf("hard limit emitted a terminal page: %+v", frames)
	}
	// A comment over the 1 MiB text bound is unsupported, not truncated.
	over := []ItemMetadata{{Index: 0, Path: "over.txt", CommentState: metadataCommentPresent, Comment: strings.Repeat("c", itemMetadataMaxTextBytes+1)}}
	frames, _ = runMetadataHandler(t, metadataNewFake(over), &itemMetadataMsg{Type: "itemMetadata", ID: 13, Path: src}, nil)
	if len(frames) != 1 || frames[0].Status != "unsupported" || metadataHasTerminalPage(frames) {
		t.Fatalf("comment text bound frames = %+v", frames)
	}
}

func TestItemMetadataCommentEncodingAndStates(t *testing.T) {
	src := metadataTestSource(t)
	items := []ItemMetadata{
		{Index: 0, Path: "a\x00中.txt", HasMTime: true, MTimeFiletime: 0x1122334455667788, MTimePrec: 23, MTimeNs100: 9, HasTimeType: true, TimeType: "windows", HasPosixMode: true, PosixMode: 0o100644, CommentState: metadataCommentPresent, Comment: "x\x00中😀"},
		{Index: 1, Path: "empty-comment.txt", CommentState: metadataCommentPresent, Comment: ""},
		{Index: 2, Path: "none.txt", CommentState: metadataCommentAbsent},
		{Index: 3, Path: "nosupport.txt", CommentState: metadataCommentUnsupported},
		{Index: 4, Path: "invalid.txt", CommentState: metadataCommentInvalid},
	}
	backend := metadataNewFake(items)
	backend.archive = ArchiveMetadata{Format: "zip", ArchiveCommentState: metadataCommentPresent, ArchiveComment: "arc\x00中😀", HasFileTimeType: true, FileTimeType: "unix"}
	frames, payloads := runMetadataHandler(t, backend, &itemMetadataMsg{Type: "itemMetadata", ID: 15, Path: src}, nil)
	if len(frames) != 2 || frames[0].Type != "itemMetadataPage" || !frames[0].Terminal || frames[0].Count != len(items) {
		t.Fatalf("frames = %+v", frames)
	}
	if !bytes.Contains(payloads[0], []byte(`\u0000`)) {
		t.Fatalf("page payload did not encode an embedded NUL as JSON escape: %s", payloads[0])
	}
	var rawPage struct {
		Items []map[string]json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(payloads[0], &rawPage); err != nil {
		t.Fatalf("raw page: %v", err)
	}
	if len(rawPage.Items) != len(items) {
		t.Fatalf("raw items = %d", len(rawPage.Items))
	}
	for i, raw := range rawPage.Items {
		_, hasComment := raw["comment"]
		wantComment := i == 0 || i == 1
		if hasComment != wantComment {
			t.Fatalf("raw item %d comment presence = %v, want %v (%v)", i, hasComment, wantComment, raw["comment"])
		}
	}
	got := frames[0].Items
	if got[0].Path != items[0].Path || got[0].Comment == nil || *got[0].Comment != items[0].Comment {
		t.Fatalf("item 0 text = path %q comment %v, want %q %q", got[0].Path, got[0].Comment, items[0].Path, items[0].Comment)
	}
	if got[0].MTimeFiletime != items[0].MTimeFiletime || got[0].MTimePrec != 23 || got[0].MTimeNs100 != 9 || !got[0].HasTimeType || got[0].TimeType != "windows" {
		t.Fatalf("item 0 time = %+v", got[0])
	}
	if !got[0].HasPosixMode || got[0].PosixMode != 0o100644 {
		t.Fatalf("item 0 posix = %+v", got[0])
	}
	if got[1].Comment == nil || *got[1].Comment != "" {
		t.Fatalf("empty present comment = %v", got[1].Comment)
	}
	for _, i := range []int{2, 3, 4} {
		if got[i].Comment != nil {
			t.Fatalf("item %d non-present comment = %v", i, got[i].Comment)
		}
	}
	done := frames[1]
	if done.Metadata == nil || done.Metadata.ArchiveCommentState != metadataCommentPresent || done.Metadata.ArchiveComment == nil || *done.Metadata.ArchiveComment != "arc\x00中😀" {
		t.Fatalf("archive comment = %+v", done.Metadata)
	}
	if !done.Metadata.HasFileTimeType || done.Metadata.FileTimeType != "unix" {
		t.Fatalf("archive time type = %+v", done.Metadata)
	}
}

func TestItemMetadataMidStreamFailureAndCancel(t *testing.T) {
	items := metadataTestItems(5000, 60)
	src := metadataTestSource(t)
	fail := metadataNewFake(items)
	fail.failAfter = 4000
	fail.err = &OpenError{Status: StatusIO, Message: "disk failed"}
	frames, _ := runMetadataHandler(t, fail, &itemMetadataMsg{Type: "itemMetadata", ID: 12, Path: src}, nil)
	if len(frames) < 2 {
		t.Fatalf("expected at least one page and failure done, got %d frames", len(frames))
	}
	last := frames[len(frames)-1]
	if last.Type != "done" || last.Status != "io" || last.Metadata != nil {
		t.Fatalf("failure done = %+v", last)
	}
	if metadataHasTerminalPage(frames) {
		t.Fatalf("mid-stream failure emitted a terminal page")
	}
	sent := 0
	for _, f := range frames[:len(frames)-1] {
		if f.Type != "itemMetadataPage" || f.Terminal {
			t.Fatalf("failure path emitted a non-page/terminal frame: %+v", f)
		}
		sent += len(f.Items)
	}
	if sent >= len(items) {
		t.Fatalf("streamed %d items despite failing at %d", sent, fail.failAfter)
	}

	var srv *server
	cancel := metadataNewFake(items)
	cancel.onItem = func(i int) {
		if i == 4000 {
			srv.active.Load().cancel()
		}
	}
	frames, _ = runMetadataHandler(t, cancel, &itemMetadataMsg{Type: "itemMetadata", ID: 13, Path: src}, func(s *server) { srv = s })
	if len(frames) < 2 {
		t.Fatalf("cancel before a page was flushed: %+v", frames)
	}
	last = frames[len(frames)-1]
	if last.Type != "done" || last.Status != "cancelled" || last.Metadata != nil || metadataHasTerminalPage(frames) {
		t.Fatalf("cancel frames = %+v", frames)
	}
}

func TestItemMetadataRejectsInvalidBackendResults(t *testing.T) {
	src := metadataTestSource(t)
	baseItems := []ItemMetadata{{Index: 0, Path: "a.txt", CommentState: metadataCommentAbsent}}
	cases := []struct {
		name   string
		mutate func(*metadataFakeBackend)
	}{
		{"index out of order", func(b *metadataFakeBackend) { b.items[0].Index = 1 }},
		{"invalid utf8 path", func(b *metadataFakeBackend) { b.items[0].Path = "\xff\xfe" }},
		{"path over text limit", func(b *metadataFakeBackend) { b.items[0].Path = strings.Repeat("p", itemMetadataMaxTextBytes+1) }},
		{"invalid comment state", func(b *metadataFakeBackend) { b.items[0].CommentState = "bogus" }},
		{"present comment invalid utf8", func(b *metadataFakeBackend) {
			b.items[0].CommentState = metadataCommentPresent
			b.items[0].Comment = "\xff"
		}},
		{"present comment over limit", func(b *metadataFakeBackend) {
			b.items[0].CommentState = metadataCommentPresent
			b.items[0].Comment = strings.Repeat("c", itemMetadataMaxTextBytes+1)
		}},
		{"absent with value", func(b *metadataFakeBackend) { b.items[0].Comment = "hidden" }},
		{"invalid precision", func(b *metadataFakeBackend) { b.items[0].MTimePrec = 26 }},
		{"ns100 out of range", func(b *metadataFakeBackend) { b.items[0].MTimePrec = 23; b.items[0].MTimeNs100 = 100 }},
		{"ns100 without precision", func(b *metadataFakeBackend) { b.items[0].MTimePrec = 0; b.items[0].MTimeNs100 = 3 }},
		{"invalid time type", func(b *metadataFakeBackend) { b.items[0].HasTimeType = true; b.items[0].TimeType = "bogus" }},
		{"time type without flag", func(b *metadataFakeBackend) { b.items[0].HasTimeType = false; b.items[0].TimeType = "unix" }},
		{"invalid archive comment state", func(b *metadataFakeBackend) { b.archive.ArchiveCommentState = "bogus" }},
		{"archive comment invalid utf8", func(b *metadataFakeBackend) {
			b.archive.ArchiveCommentState = metadataCommentPresent
			b.archive.ArchiveComment = "\xff"
		}},
		{"archive comment over limit", func(b *metadataFakeBackend) {
			b.archive.ArchiveCommentState = metadataCommentPresent
			b.archive.ArchiveComment = strings.Repeat("a", itemMetadataMaxTextBytes+1)
		}},
		{"archive absent with value", func(b *metadataFakeBackend) { b.archive.ArchiveComment = "hidden" }},
		{"invalid file time type", func(b *metadataFakeBackend) { b.archive.HasFileTimeType = true; b.archive.FileTimeType = "bogus" }},
		{"file time type without flag", func(b *metadataFakeBackend) { b.archive.HasFileTimeType = false; b.archive.FileTimeType = "unix" }},
		{"nil archive metadata", func(b *metadataFakeBackend) { b.nilMeta = true }},
		{"skipped archive metadata", func(b *metadataFakeBackend) { b.skipMeta = true }},
		{"archive metadata twice", func(b *metadataFakeBackend) { b.metaTwice = true }},
		{"item before archive metadata", func(b *metadataFakeBackend) { b.itemBeforeMeta = true }},
		{"total count mismatch", func(b *metadataFakeBackend) { n := uint32(2); b.exactCount = &n }},
		{"item count mismatch", func(b *metadataFakeBackend) {
			b.items = append(b.items, ItemMetadata{Index: 1, Path: "b.txt", CommentState: metadataCommentAbsent})
			b.exactCount = new(uint32)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			items := append([]ItemMetadata(nil), baseItems...)
			b := metadataNewFake(items)
			tc.mutate(b)
			frames, _ := runMetadataHandler(t, b, &itemMetadataMsg{Type: "itemMetadata", ID: 17, Path: src}, nil)
			if len(frames) == 0 {
				t.Fatalf("no frames")
			}
			last := frames[len(frames)-1]
			if last.Type != "done" || (last.Status != "failed" && last.Status != "unsupported") || last.Metadata != nil {
				t.Fatalf("last frame = %+v", last)
			}
			if metadataHasTerminalPage(frames) {
				t.Fatalf("invalid result emitted a terminal page: %+v", frames)
			}
		})
	}
}

type metadataBlockingWriter struct {
	mu      sync.Mutex
	buf     bytes.Buffer
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (w *metadataBlockingWriter) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.started) })
	<-w.release
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func TestItemMetadataAppliesBackpressure(t *testing.T) {
	items := metadataTestItems(5000, 60)
	src := metadataTestSource(t)
	base := platformBackend
	platformBackend = metadataNewFake(items)
	defer func() { platformBackend = base }()
	w := &metadataBlockingWriter{started: make(chan struct{}), release: make(chan struct{})}
	srv := newServer(&frameWriter{w: w}, bufio.NewReader(bytes.NewReader(nil)), Capabilities{})
	done := make(chan struct{})
	go func() {
		srv.handle(request{msg: &itemMetadataMsg{Type: "itemMetadata", ID: 18, Path: src}})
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
	var frames []metadataTestFrame
	buf := w.buf.Bytes()
	for {
		payload, err := ReadFrame(bytes.NewReader(buf), maxFrameBytes)
		if err != nil {
			break
		}
		buf = buf[len(payload)+4:]
		var f metadataTestFrame
		if err := json.Unmarshal(payload, &f); err != nil {
			t.Fatalf("frame is not JSON: %v", err)
		}
		frames = append(frames, f)
	}
	if len(frames) < 3 {
		t.Fatalf("backpressure frames = %d", len(frames))
	}
	last := frames[len(frames)-1]
	if last.Type != "done" || last.Status != "ok" || last.Metadata == nil || last.Metadata.ItemCount != uint32(len(items)) {
		t.Fatalf("backpressure done = %+v", last)
	}
}

// ---- real worker / oracle tests -----------------------------------------

type metadataZIPSpec struct {
	name     string
	data     []byte
	comment  string
	unixMode uint32
	modified time.Time
	dosDate  uint16
	dosTime  uint16
}

func metadataDosDateTime(year, month, day, hour, min, sec int) (uint16, uint16) {
	date := uint16(((year - 1980) << 9) | (month << 5) | day)
	tm := uint16((hour << 11) | (min << 5) | (sec / 2))
	return date, tm
}

func metadataCreateZIP(t *testing.T, path string, specs []metadataZIPSpec, archiveComment string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create zip: %v", err)
	}
	zw := zip.NewWriter(f)
	for _, sp := range specs {
		h := &zip.FileHeader{Name: sp.name, Method: zip.Deflate}
		if sp.unixMode != 0 {
			h.CreatorVersion = 3<<8 | 20
			h.ExternalAttrs = sp.unixMode << 16
		}
		if !sp.modified.IsZero() {
			h.Modified = sp.modified
		} else if sp.dosDate != 0 {
			h.ModifiedDate = sp.dosDate
			h.ModifiedTime = sp.dosTime
		}
		h.Comment = sp.comment
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatalf("zip header %q: %v", sp.name, err)
		}
		if _, err := w.Write(sp.data); err != nil {
			t.Fatalf("zip write %q: %v", sp.name, err)
		}
	}
	if archiveComment != "" {
		if err := zw.SetComment(archiveComment); err != nil {
			t.Fatalf("zip archive comment: %v", err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("zip file close: %v", err)
	}
}

func metadataFileSHA(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

type metadataWorkerReply struct {
	frames    []metadataTestFrame
	raws      [][]byte
	prompts   []metadataTestFrame
	frameType string
	errCode   string
	errMsg    string
}

func metadataWorkerQuery(t *testing.T, w *workerProc, id uint64, path string, answer *string) metadataWorkerReply {
	t.Helper()
	return metadataWorkerQueryWithAttrib(t, w, id, path, false, answer)
}

func metadataWorkerQueryWithAttrib(t *testing.T, w *workerProc, id uint64, path string, includeAttrib bool, answer *string) metadataWorkerReply {
	t.Helper()
	w.send(t, itemMetadataMsg{Type: "itemMetadata", ID: id, Path: path, IncludeAttrib: includeAttrib})
	var res metadataWorkerReply
	for {
		rm := w.next(t)
		var f metadataTestFrame
		if err := json.Unmarshal(rm.raw, &f); err != nil {
			t.Fatalf("worker frame is not JSON: %v: %s", err, rm.raw)
		}
		switch f.Type {
		case "prompt":
			res.prompts = append(res.prompts, f)
			var value *string
			if answer != nil {
				v := *answer
				value = &v
			}
			w.send(t, answerMsg{Type: "answer", PromptID: f.PromptID, Value: value})
		case "progress":
			continue
		case "itemMetadataPage", "done", "error":
			res.frames = append(res.frames, f)
			res.raws = append(res.raws, rm.raw)
			if f.Type == "done" || f.Type == "error" {
				res.frameType = f.Type
				res.errCode = f.Code
				res.errMsg = f.Message
				return res
			}
		default:
			t.Fatalf("unexpected worker frame %q: %s", f.Type, rm.raw)
		}
	}
}

func (r metadataWorkerReply) last(t *testing.T) metadataTestFrame {
	t.Helper()
	if len(r.frames) == 0 {
		t.Fatalf("worker sent no terminal frame")
	}
	return r.frames[len(r.frames)-1]
}

// metadataCollectPages validates page ordering/size invariants and returns all
// item entries in order plus the terminal done frame.
func metadataCollectPages(t *testing.T, r metadataWorkerReply) ([]itemMetadataItemMsg, metadataTestFrame) {
	t.Helper()
	if len(r.frames) == 0 {
		t.Fatalf("no frames")
	}
	done := r.frames[len(r.frames)-1]
	if done.Type != "done" || done.Status != "ok" || done.Metadata == nil {
		t.Fatalf("terminal done = %+v (reply %+v)", done, r)
	}
	var items []itemMetadataItemMsg
	for i, f := range r.frames[:len(r.frames)-1] {
		if f.Type != "itemMetadataPage" {
			t.Fatalf("frame %d is %q, want itemMetadataPage", i, f.Type)
		}
		if f.Seq != uint64(i) || f.Count != len(f.Items) || f.Total != done.Metadata.ItemCount || f.Terminal != (i == len(r.frames)-2) {
			t.Fatalf("page %d seq/count/total/terminal = %d/%d/%d/%v (want total %d)", i, f.Seq, f.Count, f.Total, f.Terminal, done.Metadata.ItemCount)
		}
		if len(r.raws[i]) > maxFrameBytes {
			t.Fatalf("page %d payload %d exceeds the hard frame limit", i, len(r.raws[i]))
		}
		if len(r.raws[i]) > itemMetadataPageTargetBytes && len(f.Items) > 1 {
			t.Fatalf("page %d payload %d exceeds the target with %d items", i, len(r.raws[i]), len(f.Items))
		}
		items = append(items, f.Items...)
	}
	if len(items) != int(done.Metadata.ItemCount) {
		t.Fatalf("collected %d items, done metadata says %d", len(items), done.Metadata.ItemCount)
	}
	for i, it := range items {
		if it.Index != uint32(i) {
			t.Fatalf("item %d has index %d", i, it.Index)
		}
	}
	return items, done
}

func metadataHandshakeFeatures(t *testing.T, w *workerProc) []string {
	t.Helper()
	ack := handshake(t, w)
	var m struct {
		ProtocolFeatures []string `json:"protocolFeatures"`
	}
	if err := json.Unmarshal(ack.m.Manifest, &m); err != nil {
		t.Fatalf("helloAck manifest: %v", err)
	}
	return m.ProtocolFeatures
}

func metadataUnixFromFiletime(ft uint64) float64 {
	return float64(ft)/1e7 - 11644473600.0
}

func metadataLocalTime(ft uint64) string {
	sec := int64(ft/10_000_000) - 11644473600
	nsec := int64(ft%10_000_000) * 100
	return time.Unix(sec, nsec).In(time.Local).Format("2006-01-02 15:04:05")
}

// metadataZIPFixture builds a small deterministic ZIP used by the real-worker
// and oracle tests. It covers Unix-extra mtime, DOS-only mtime, per-item and
// archive comments, UTF-8 text and Unix permissions.
func metadataZIPFixture(t *testing.T) (string, []metadataZIPSpec, string) {
	t.Helper()
	dir := t.TempDir()
	archive := filepath.Join(dir, "metadata.zip")
	dosDate, dosTime := metadataDosDateTime(2024, 5, 6, 7, 8, 10)
	specs := []metadataZIPSpec{
		{name: "a.txt", data: []byte("alpha\n"), comment: "hello-item-comment", unixMode: 0o100644, modified: time.Unix(1700000000, 0).UTC()},
		{name: "b.txt", data: []byte("bravo\n"), unixMode: 0o100640, modified: time.Unix(1700000123, 0).UTC()},
		{name: "dir/中文😀.txt", data: []byte("unicode\n"), comment: "注释-comment-中文", unixMode: 0o100600, modified: time.Unix(1700000456, 0).UTC()},
		{name: "dos-only.txt", data: []byte("dos\n"), unixMode: 0o100644, dosDate: dosDate, dosTime: dosTime},
	}
	metadataCreateZIP(t, archive, specs, "archive-comment-here")
	return archive, specs, "archive-comment-here"
}

func TestItemMetadataWithRealWorkerZIP(t *testing.T) {
	_ = workerBinary(t)
	archive, specs, _ := metadataZIPFixture(t)
	before := metadataFileSHA(t, archive)
	w := startWorker(t)
	if feats := metadataHandshakeFeatures(t, w); !slicesContains(feats, itemMetadataFeature) {
		t.Fatalf("worker manifest protocolFeatures = %v, missing %s", feats, itemMetadataFeature)
	}
	reply := metadataWorkerQuery(t, w, 31, archive, nil)
	if reply.frameType != "done" {
		t.Fatalf("metadata reply = %+v", reply)
	}
	if len(reply.prompts) != 0 {
		t.Fatalf("unexpected password prompt for plain ZIP: %+v", reply.prompts)
	}
	items, done := metadataCollectPages(t, reply)
	if len(items) != len(specs) {
		t.Fatalf("items = %d, want %d", len(items), len(specs))
	}
	if !done.Metadata.HasFileTimeType || done.Metadata.FileTimeType != "windows" {
		t.Fatalf("archive fileTimeType = %+v", done.Metadata)
	}
	if done.Metadata.ArchiveCommentState != metadataCommentPresent || done.Metadata.ArchiveComment == nil || *done.Metadata.ArchiveComment != "archive-comment-here" {
		t.Fatalf("archive comment = %+v", done.Metadata)
	}
	dosLocal := time.Date(2024, 5, 6, 7, 8, 10, 0, time.Local)
	for i, spec := range specs {
		it := items[i]
		if it.Path != spec.name {
			t.Fatalf("item %d path = %q, want %q", i, it.Path, spec.name)
		}
		if !it.HasMTime || it.MTimePrec == 0 {
			t.Fatalf("item %q mtime metadata = %+v", spec.name, it)
		}
		if !it.HasTimeType {
			t.Fatalf("item %q has no kpidTimeType", spec.name)
		}
		switch it.TimeType {
		case "unix":
			if it.MTimePrec != 1 {
				t.Fatalf("item %q unix precision = %d, want 1", spec.name, it.MTimePrec)
			}
			if got, want := it.MTimeFiletime, uint64((spec.modified.Unix()+11644473600)*10_000_000); got != want {
				t.Fatalf("item %q mtimeFiletime = %d, want %d", spec.name, got, want)
			}
		case "dos":
			if it.MTimePrec != 2 {
				t.Fatalf("item %q dos precision = %d, want 2", spec.name, it.MTimePrec)
			}
			if got, want := metadataLocalTime(it.MTimeFiletime), dosLocal.Format("2006-01-02 15:04:05"); got != want {
				t.Fatalf("item %q dos local time = %q, want %q", spec.name, got, want)
			}
		default:
			t.Fatalf("item %q unexpected timeType %q (precision %d)", spec.name, it.TimeType, it.MTimePrec)
		}
		if spec.comment == "" {
			if it.CommentState != metadataCommentAbsent || it.Comment != nil {
				t.Fatalf("item %q comment = %q/%v, want absent", spec.name, it.CommentState, it.Comment)
			}
		} else {
			if it.CommentState != metadataCommentPresent || it.Comment == nil || *it.Comment != spec.comment {
				t.Fatalf("item %q comment = %q/%v, want present %q", spec.name, it.CommentState, it.Comment, spec.comment)
			}
		}
		if it.PosixMode != spec.unixMode {
			t.Fatalf("item %q posixMode = %o, want %o", spec.name, it.PosixMode, spec.unixMode)
		}
		if !it.HasPosixMode {
			t.Fatalf("item %q hasPosixMode = false", spec.name)
		}
	}

	// Legacy inspect must still expose the same Modified float from the same
	// kpidMTime property (the metadata RPC is additive, not a replacement).
	w.send(t, inspectMsg{Type: "inspect", ID: 32, Path: archive})
	var legacyDone metadataTestFrame
	for {
		rm := w.next(t)
		var f metadataTestFrame
		if err := json.Unmarshal(rm.raw, &f); err != nil {
			t.Fatalf("legacy inspect frame: %v", err)
		}
		if f.Type == "done" {
			legacyDone = f
			break
		}
		if f.Type != "progress" {
			t.Fatalf("legacy inspect unexpected frame %q", f.Type)
		}
	}
	if legacyDone.Status != "ok" || legacyDone.Archive == nil || len(legacyDone.Archive.Items) != len(specs) {
		t.Fatalf("legacy inspect done = %+v", legacyDone)
	}
	for i, spec := range specs {
		li := legacyDone.Archive.Items[i]
		if li.Path != spec.name || !li.HasModified {
			t.Fatalf("legacy item %d = %+v", i, li)
		}
		if got, want := li.Modified, metadataUnixFromFiletime(items[i].MTimeFiletime); got < want-1e-6 || got > want+1e-6 {
			t.Fatalf("legacy item %q modified = %.6f, metadata filetime = %.6f", spec.name, got, want)
		}
	}
	if after := metadataFileSHA(t, archive); after != before {
		t.Fatalf("metadata read modified the source archive: %s -> %s", before, after)
	}
	// A ZIP without an archive comment reports absent, not an empty value.
	plainArchive := filepath.Join(filepath.Dir(archive), "plain.zip")
	metadataCreateZIP(t, plainArchive, []metadataZIPSpec{{name: "p.txt", data: []byte("plain\n"), unixMode: 0o100644, modified: time.Unix(1700000200, 0).UTC()}}, "")
	reply = metadataWorkerQuery(t, w, 33, plainArchive, nil)
	_, plainDone := metadataCollectPages(t, reply)
	if plainDone.Metadata.ArchiveCommentState != metadataCommentAbsent || plainDone.Metadata.ArchiveComment != nil {
		t.Fatalf("plain ZIP archive comment = %+v, want absent", plainDone.Metadata)
	}
}

func TestItemMetadataSourceChangedFailsClosed(t *testing.T) {
	src := metadataTestSource(t)
	items := metadataTestItems(20, 10)
	backend := metadataNewFake(items)
	backend.onItem = func(i int) {
		if i == 7 {
			if err := os.WriteFile(src, []byte("metadata test source changed"), 0o600); err != nil {
				t.Errorf("rewrite source: %v", err)
			}
		}
	}
	frames, _ := runMetadataHandler(t, backend, &itemMetadataMsg{Type: "itemMetadata", ID: 19, Path: src}, nil)
	last := frames[len(frames)-1]
	if last.Type != "done" || last.Status != "failed" || last.Metadata != nil {
		t.Fatalf("source change frames = %+v", frames)
	}
	if metadataHasTerminalPage(frames) {
		t.Fatalf("source change emitted a terminal page: %+v", frames)
	}
	if !strings.Contains(last.Message, "source changed") {
		t.Fatalf("source change message = %q", last.Message)
	}
}

type metadata7zzItem struct {
	path       string
	modified   string
	comment    string
	attributes string
}

func metadataParse7zzListing(t *testing.T, out string) (string, []metadata7zzItem) {
	t.Helper()
	var archiveComment string
	var items []metadata7zzItem
	inItems := false
	cur := -1
	for _, rawLine := range strings.Split(out, "\n") {
		ln := strings.TrimSuffix(rawLine, "\r")
		if ln == "----------" {
			inItems = true
			cur = -1
			continue
		}
		if !inItems {
			if strings.HasPrefix(ln, "Comment = ") {
				archiveComment = strings.TrimPrefix(ln, "Comment = ")
			}
			continue
		}
		if strings.HasPrefix(ln, "Path = ") {
			items = append(items, metadata7zzItem{path: strings.TrimPrefix(ln, "Path = ")})
			cur = len(items) - 1
			continue
		}
		if cur < 0 {
			continue
		}
		switch {
		case strings.HasPrefix(ln, "Modified = "):
			items[cur].modified = strings.TrimPrefix(ln, "Modified = ")
		case strings.HasPrefix(ln, "Comment = "):
			items[cur].comment = strings.TrimPrefix(ln, "Comment = ")
		case strings.HasPrefix(ln, "Attributes = "):
			items[cur].attributes = strings.TrimSpace(strings.TrimPrefix(ln, "Attributes = "))
		}
	}
	return archiveComment, items
}

func metadataPermString(mode uint32) string {
	chars := []byte("rwxrwxrwx")
	var b strings.Builder
	for i := uint(0); i < 9; i++ {
		bit := uint32(1) << (8 - i)
		if mode&bit != 0 {
			b.WriteByte(chars[i])
		} else {
			b.WriteByte('-')
		}
	}
	return b.String()
}

func metadataOracleAvailable() bool {
	p := os.Getenv("MYGOZIP_ORACLE_7ZZ")
	if p == "" {
		p = "/opt/homebrew/bin/7zz"
	}
	_, err := os.Stat(p)
	return err == nil
}

func TestItemMetadataOracleCrossCheck(t *testing.T) {
	_ = workerBinary(t)
	archive, specs, archiveComment := metadataZIPFixture(t)
	out := runOracle(t, "", "l", "-slt", archive)
	oracleComment, oracleItems := metadataParse7zzListing(t, out)
	if oracleComment != archiveComment {
		t.Fatalf("oracle archive comment = %q, want %q", oracleComment, archiveComment)
	}
	if len(oracleItems) != len(specs) {
		t.Fatalf("oracle items = %d, want %d", len(oracleItems), len(specs))
	}
	w := startWorker(t)
	metadataHandshakeFeatures(t, w)
	reply := metadataWorkerQuery(t, w, 41, archive, nil)
	items, done := metadataCollectPages(t, reply)
	if done.Status != "ok" {
		t.Fatalf("done = %+v", done)
	}
	for i, spec := range specs {
		oi := oracleItems[i]
		it := items[i]
		if oi.path != spec.name || it.Path != spec.name {
			t.Fatalf("item %d path oracle=%q metadata=%q want=%q", i, oi.path, it.Path, spec.name)
		}
		if oi.comment != spec.comment {
			t.Fatalf("item %q oracle comment = %q, want %q", spec.name, oi.comment, spec.comment)
		}
		if it.CommentState != metadataCommentPresent && spec.comment == "" && it.CommentState != metadataCommentAbsent {
			t.Fatalf("item %q comment state = %q, want absent", spec.name, it.CommentState)
		}
		if got := metadataLocalTime(it.MTimeFiletime); got != oi.modified {
			t.Fatalf("item %q local time = %q, oracle = %q", spec.name, got, oi.modified)
		}
		wantPerm := "-" + metadataPermString(spec.unixMode&0o777)
		if oi.attributes != wantPerm {
			t.Fatalf("item %q oracle attributes = %q, want %q", spec.name, oi.attributes, wantPerm)
		}
		if got := it.PosixMode & 0o777; got != spec.unixMode&0o777 {
			t.Fatalf("item %q posix mode = %o, want %o", spec.name, got, spec.unixMode&0o777)
		}
	}
}

func TestItemMetadataSevenZipCommentUnsupported(t *testing.T) {
	_ = workerBinary(t)
	dir := t.TempDir()
	in := filepath.Join(dir, "in")
	if err := os.MkdirAll(in, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(in, "x.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(dir, "a.7z")
	runOracle(t, dir, "a", "-bso0", "-bsp0", archive, "in")
	w := startWorker(t)
	metadataHandshakeFeatures(t, w)
	reply := metadataWorkerQuery(t, w, 42, archive, nil)
	items, done := metadataCollectPages(t, reply)
	if done.Metadata.ArchiveCommentState != metadataCommentUnsupported || done.Metadata.ArchiveComment != nil {
		t.Fatalf("7z archive comment = %+v, want unsupported", done.Metadata)
	}
	if !done.Metadata.HasFileTimeType || done.Metadata.FileTimeType != "windows" {
		t.Fatalf("7z archive fileTimeType = %+v", done.Metadata)
	}
	if len(items) < 2 {
		t.Fatalf("7z items = %d", len(items))
	}
	for _, it := range items {
		if it.CommentState != metadataCommentUnsupported || it.Comment != nil {
			t.Fatalf("7z item %q comment = %q/%v, want unsupported", it.Path, it.CommentState, it.Comment)
		}
		if it.HasTimeType || it.TimeType != "" {
			t.Fatalf("7z item %q timeType = %v/%q, want absent", it.Path, it.HasTimeType, it.TimeType)
		}
		if !it.HasMTime || it.MTimePrec != 23 {
			t.Fatalf("7z item %q mtime = %+v, want prec 23", it.Path, it)
		}
	}
}

func TestItemMetadataLongCommentAndArchiveComment(t *testing.T) {
	_ = workerBinary(t)
	dir := t.TempDir()
	archive := filepath.Join(dir, "long.zip")
	longItem := strings.Repeat("L", 65535)
	longArchive := strings.Repeat("A", 65535)
	specs := []metadataZIPSpec{
		{name: "long.txt", data: []byte("long\n"), comment: longItem, unixMode: 0o100644, modified: time.Unix(1700001000, 0).UTC()},
	}
	metadataCreateZIP(t, archive, specs, longArchive)
	w := startWorker(t)
	metadataHandshakeFeatures(t, w)
	reply := metadataWorkerQuery(t, w, 43, archive, nil)
	items, done := metadataCollectPages(t, reply)
	if len(items) != 1 || items[0].CommentState != metadataCommentPresent || items[0].Comment == nil || *items[0].Comment != longItem {
		t.Fatalf("long item comment state=%q len=%d, want exact %d", items[0].CommentState, len(deref(items[0].Comment)), len(longItem))
	}
	if done.Metadata.ArchiveCommentState != metadataCommentPresent || done.Metadata.ArchiveComment == nil || *done.Metadata.ArchiveComment != longArchive {
		t.Fatalf("long archive comment state=%q len=%d, want exact %d", done.Metadata.ArchiveCommentState, len(deref(done.Metadata.ArchiveComment)), len(longArchive))
	}
	if !metadataOracleAvailable() {
		return
	}
	out := runOracle(t, "", "l", "-slt", archive)
	oracleComment, oracleItems := metadataParse7zzListing(t, out)
	if oracleComment != longArchive {
		t.Fatalf("oracle archive comment length = %d, want %d", len(oracleComment), len(longArchive))
	}
	if len(oracleItems) != 1 || oracleItems[0].comment != longItem {
		t.Fatalf("oracle item comment changed (items=%d len=%d)", len(oracleItems), len(oracleItems[0].comment))
	}
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func TestItemMetadata68kZIPPages(t *testing.T) {
	_ = workerBinary(t)
	dir := t.TempDir()
	archive := filepath.Join(dir, "many.zip")
	const count = 68000
	f, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for i := 0; i < count; i++ {
		h := &zip.FileHeader{Name: fmt.Sprintf("目录/%05d.txt", i), Method: zip.Store}
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatalf("zip header %d: %v", i, err)
		}
		if _, err := w.Write(nil); err != nil {
			t.Fatalf("zip write %d: %v", i, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	w := startWorker(t)
	metadataHandshakeFeatures(t, w)
	reply := metadataWorkerQuery(t, w, 44, archive, nil)
	items, done := metadataCollectPages(t, reply)
	if done.Metadata.ItemCount != count || len(items) != count {
		t.Fatalf("68k metadata count = %d (collected %d)", done.Metadata.ItemCount, len(items))
	}
	if len(reply.frames)-1 < 2 {
		t.Fatalf("68k metadata fit in %d page(s), expected multiple bounded pages", len(reply.frames)-1)
	}
	if items[0].Path != "目录/00000.txt" || items[count-1].Path != "目录/67999.txt" {
		t.Fatalf("68k endpoints = %q .. %q", items[0].Path, items[count-1].Path)
	}
	if metadataOracleAvailable() {
		out := runOracle(t, "", "l", "-ba", archive)
		lineCount := 0
		for _, ln := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
			if ln != "" {
				lineCount++
			}
		}
		if lineCount != count {
			t.Fatalf("oracle -ba line count = %d, want %d", lineCount, count)
		}
	}
}

func TestItemMetadataEncryptedArchivePasswordOnlyThroughPrompt(t *testing.T) {
	_ = workerBinary(t)
	dir := t.TempDir()
	in := filepath.Join(dir, "in")
	if err := os.MkdirAll(in, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(in, "secret.txt"), []byte("secret body\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(dir, "encrypted.7z")
	runOracle(t, dir, "a", "-bso0", "-bsp0", "-t7z", "-p"+testPassword, "-mhe=on", archive, "in")
	w := startWorker(t)
	metadataHandshakeFeatures(t, w)
	answer := testPassword
	reply := metadataWorkerQuery(t, w, 45, archive, &answer)
	if len(reply.prompts) == 0 {
		t.Fatalf("encrypted metadata read did not prompt for the source password")
	}
	for _, p := range reply.prompts {
		if p.Kind != "password" {
			t.Fatalf("metadata password prompt kind = %q", p.Kind)
		}
	}
	items, done := metadataCollectPages(t, reply)
	if len(items) < 2 || done.Status != "ok" {
		t.Fatalf("encrypted metadata items = %d done = %+v", len(items), done)
	}
	for _, raw := range reply.raws {
		if bytes.Contains(raw, []byte(testPassword)) {
			t.Fatalf("metadata reply leaked the source password")
		}
	}
	if strings.Contains(w.stderr.String(), testPassword) {
		t.Fatalf("worker stderr leaked the source password")
	}
}

func metadataForbiddenLegacyItemKeys(keys map[string]json.RawMessage) string {
	for _, k := range []string{"comment", "commentState", "mtimePrec", "mtimeNs100", "hasTimeType", "timeType", "hasFileTimeType", "fileTimeType"} {
		if _, ok := keys[k]; ok {
			return k
		}
	}
	return ""
}

func metadataDoneHasMetadataKey(t *testing.T, raw []byte) bool {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("done JSON: %v", err)
	}
	_, ok := m["metadata"]
	return ok
}

func TestItemMetadataLegacyInspectFramesUnchanged(t *testing.T) {
	_ = workerBinary(t)
	archive, specs, _ := metadataZIPFixture(t)
	w := startWorker(t)
	metadataHandshakeFeatures(t, w)
	// Legacy single-frame inspect keeps its exact item field shape.
	w.send(t, inspectMsg{Type: "inspect", ID: 46, Path: archive})
	var legacyRaw []byte
	for {
		rm := w.next(t)
		var f metadataTestFrame
		if err := json.Unmarshal(rm.raw, &f); err != nil {
			t.Fatalf("legacy frame: %v", err)
		}
		if f.Type == "done" {
			legacyRaw = rm.raw
			if len(f.Archive.Items) != len(specs) {
				t.Fatalf("legacy items = %d, want %d", len(f.Archive.Items), len(specs))
			}
			break
		}
		if f.Type != "progress" {
			t.Fatalf("unexpected legacy frame %q", f.Type)
		}
	}
	if metadataDoneHasMetadataKey(t, legacyRaw) {
		t.Fatalf("legacy inspect done gained a metadata field")
	}
	var legacy struct {
		Archive struct {
			Items []map[string]json.RawMessage `json:"items"`
		} `json:"archive"`
	}
	if err := json.Unmarshal(legacyRaw, &legacy); err != nil {
		t.Fatalf("legacy done JSON: %v", err)
	}
	for i, item := range legacy.Archive.Items {
		if bad := metadataForbiddenLegacyItemKeys(item); bad != "" {
			t.Fatalf("legacy inspect item %d gained field %q", i, bad)
		}
	}
	// Paged inspect pages and done keep the same legacy item shape too.
	w.send(t, inspectPagedMsg{Type: "inspectPaged", ID: 47, Path: archive})
	var pagedDone []byte
	for {
		rm := w.next(t)
		var f metadataTestFrame
		if err := json.Unmarshal(rm.raw, &f); err != nil {
			t.Fatalf("paged frame: %v", err)
		}
		switch f.Type {
		case "inspectPage":
			var page struct {
				Items []map[string]json.RawMessage `json:"items"`
			}
			if err := json.Unmarshal(rm.raw, &page); err != nil {
				t.Fatalf("page JSON: %v", err)
			}
			if metadataDoneHasMetadataKey(t, rm.raw) {
				t.Fatalf("inspectPage gained a metadata field")
			}
			for i, item := range page.Items {
				if bad := metadataForbiddenLegacyItemKeys(item); bad != "" {
					t.Fatalf("inspectPaged item %d gained field %q", i, bad)
				}
			}
		case "done":
			pagedDone = rm.raw
		}
		if f.Type == "done" {
			break
		}
		if f.Type != "inspectPage" && f.Type != "progress" {
			t.Fatalf("unexpected paged frame %q", f.Type)
		}
	}
	if metadataDoneHasMetadataKey(t, pagedDone) {
		t.Fatalf("inspectPaged done gained a metadata field")
	}
}

func TestItemMetadataExternal7zFixture(t *testing.T) {
	path := os.Getenv("MYGOZIP_METADATA_7Z_FIXTURE")
	if path == "" {
		t.Skip("MYGOZIP_METADATA_7Z_FIXTURE is not set")
	}
	if _, err := os.Stat(path); err != nil {
		t.Skipf("external 7z fixture: %v", err)
	}
	_ = workerBinary(t)
	w := startWorker(t)
	metadataHandshakeFeatures(t, w)
	reply := metadataWorkerQuery(t, w, 48, path, nil)
	items, done := metadataCollectPages(t, reply)
	if len(items) == 0 {
		t.Fatalf("external 7z fixture returned no items")
	}
	if done.Metadata.ArchiveCommentState != metadataCommentUnsupported {
		t.Fatalf("external 7z archive comment state = %q", done.Metadata.ArchiveCommentState)
	}
	if !done.Metadata.HasFileTimeType || done.Metadata.FileTimeType != "windows" {
		t.Fatalf("external 7z archive fileTimeType = %+v", done.Metadata)
	}
	for _, it := range items {
		if it.CommentState != metadataCommentUnsupported {
			t.Fatalf("external 7z item %q comment state = %q", it.Path, it.CommentState)
		}
		if it.HasTimeType {
			t.Fatalf("external 7z item %q has timeType %q", it.Path, it.TimeType)
		}
		if !it.HasMTime || it.MTimePrec != 23 {
			t.Fatalf("external 7z item %q mtime = %+v", it.Path, it)
		}
	}
}

func TestItemMetadataArchiveCommentOverLimitIsUnsupported(t *testing.T) {
	src := metadataTestSource(t)
	backend := metadataNewFake([]ItemMetadata{{Index: 0, Path: "a.txt", CommentState: metadataCommentAbsent}})
	backend.archive.ArchiveCommentState = metadataCommentPresent
	backend.archive.ArchiveComment = strings.Repeat("A", itemMetadataMaxTextBytes+1)
	frames, payloads := runMetadataHandler(t, backend, &itemMetadataMsg{Type: "itemMetadata", ID: 21, Path: src}, nil)
	if len(frames) != 1 || frames[0].Type != "done" || frames[0].Status != "unsupported" || frames[0].Metadata != nil {
		t.Fatalf("over-limit archive comment frames = %+v (raws %d)", frames, len(payloads))
	}
	if metadataHasTerminalPage(frames) {
		t.Fatalf("over-limit archive comment emitted a terminal page: %+v", frames)
	}
}

// TestItemMetadataSevenZipRawAttrib proves the negotiated itemAttrib path on a
// real 7z handler: raw kpidAttrib is present for files, directories, a
// zero-byte file and a Windows-readonly (0444) file, the legacy request keeps
// its exact old shape, and the source archive stays unchanged.
func TestItemMetadataSevenZipRawAttrib(t *testing.T) {
	_ = workerBinary(t)
	dir := t.TempDir()
	in := filepath.Join(dir, "in")
	if err := os.MkdirAll(filepath.Join(in, "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	files := []struct {
		name string
		mode os.FileMode
		data []byte
	}{
		{"exec.sh", 0o755, []byte("#!/bin/sh\n")},
		{"plain.txt", 0o644, []byte("plain\n")},
		{"readonly.txt", 0o444, []byte("readonly\n")},
		{"empty.bin", 0o644, nil},
	}
	for _, f := range files {
		p := filepath.Join(in, f.name)
		if err := os.WriteFile(p, f.data, f.mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, f.mode); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(filepath.Join(in, "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(dir, "attrib.7z")
	runOracle(t, dir, "a", "-bso0", "-bsp0", archive, "in")
	before := metadataFileSHA(t, archive)
	w := startWorker(t)
	if feats := metadataHandshakeFeatures(t, w); !slicesContains(feats, itemAttribFeature) {
		t.Fatalf("worker manifest protocolFeatures = %v, missing %s", feats, itemAttribFeature)
	}
	// An old request must not gain any new field.
	oldReply := metadataWorkerQuery(t, w, 51, archive, nil)
	if oldReply.frameType != "done" {
		t.Fatalf("old 7z reply = %+v", oldReply)
	}
	oldItems, _ := metadataCollectPages(t, oldReply)
	for _, raw := range oldReply.raws {
		if bytes.Contains(raw, []byte(`"hasAttrib"`)) || bytes.Contains(raw, []byte(`"attrib"`)) {
			t.Fatalf("old 7z request reply contains new fields: %s", raw)
		}
	}
	reply := metadataWorkerQueryWithAttrib(t, w, 52, archive, true, nil)
	if reply.frameType != "done" {
		t.Fatalf("attrib 7z reply = %+v", reply)
	}
	items, done := metadataCollectPages(t, reply)
	if done.Status != "ok" || len(items) != len(oldItems) {
		t.Fatalf("attrib done = %+v, items = %d, old = %d", done, len(items), len(oldItems))
	}
	// Raw kpidAttrib from the 7z handler on macOS: low DOS bits | 0x8000 Unix
	// extension | (st_mode & 0xFFFF) << 16 (st_mode includes the file type).
	want := map[string]uint32{
		"in":              0x41ed8010,
		"in/dir":          0x41ed8010,
		"in/exec.sh":      0x81ed8020,
		"in/plain.txt":    0x81a48020,
		"in/readonly.txt": 0x81248021,
		"in/empty.bin":    0x81a48020,
	}
	for _, it := range items {
		if it.HasAttrib == nil || it.Attrib == nil {
			t.Fatalf("item %q is missing hasAttrib/attrib", it.Path)
		}
		if !*it.HasAttrib {
			t.Fatalf("item %q hasAttrib=false, want a present raw attribute", it.Path)
		}
		wantAttrib, ok := want[it.Path]
		if !ok {
			t.Fatalf("unexpected 7z item %q", it.Path)
		}
		if *it.Attrib != wantAttrib {
			t.Fatalf("item %q attrib = 0x%08x, want 0x%08x", it.Path, *it.Attrib, wantAttrib)
		}
		if *it.Attrib&0x8000 == 0 {
			t.Fatalf("item %q lacks the 0x8000 Unix extension flag", it.Path)
		}
	}
	// Legacy metadata fields are unchanged by the new request.
	for i := range items {
		o, a := oldItems[i], items[i]
		if o.Path != a.Path || o.HasMTime != a.HasMTime || o.MTimeFiletime != a.MTimeFiletime ||
			o.HasPosixMode != a.HasPosixMode || o.PosixMode != a.PosixMode || o.CommentState != a.CommentState {
			t.Fatalf("legacy metadata changed at item %d: old=%+v new=%+v", i, o, a)
		}
	}
	if after := metadataFileSHA(t, archive); after != before {
		t.Fatalf("raw attrib read modified the source archive: %s -> %s", before, after)
	}
}

// TestItemAttribOldLibWorkerOmitsFeature is run explicitly with
// MYGOZIP_OLD_LIB_WORKER pointing at a worker built from this source but
// linked against an engine library that predates nz_get_item_attrib. Such a
// worker must still link/run, must not advertise itemAttrib, must keep the
// old metadata request working, and must reject includeAttrib instead of
// calling a missing symbol.
func TestItemAttribOldLibWorkerOmitsFeature(t *testing.T) {
	bin := os.Getenv("MYGOZIP_OLD_LIB_WORKER")
	if bin == "" {
		t.Skip("set MYGOZIP_OLD_LIB_WORKER to a new worker linked against an old engine library")
	}
	t.Setenv("MYGOZIP_WORKER_BIN", bin)
	archive, specs, _ := metadataZIPFixture(t)
	before := metadataFileSHA(t, archive)
	w := startWorker(t)
	feats := metadataHandshakeFeatures(t, w)
	if slicesContains(feats, itemAttribFeature) {
		t.Fatalf("old-lib worker advertised %s: %v", itemAttribFeature, feats)
	}
	if !slicesContains(feats, itemMetadataFeature) {
		t.Fatalf("old-lib worker manifest protocolFeatures = %v, missing %s", feats, itemMetadataFeature)
	}
	reply := metadataWorkerQuery(t, w, 61, archive, nil)
	if reply.frameType != "done" {
		t.Fatalf("old-lib old request reply = %+v", reply)
	}
	items, done := metadataCollectPages(t, reply)
	if done.Status != "ok" || len(items) != len(specs) {
		t.Fatalf("old-lib old request items = %d done = %+v", len(items), done)
	}
	for _, raw := range reply.raws {
		if bytes.Contains(raw, []byte(`"hasAttrib"`)) || bytes.Contains(raw, []byte(`"attrib"`)) {
			t.Fatalf("old-lib old reply contains new fields: %s", raw)
		}
	}
	reply = metadataWorkerQueryWithAttrib(t, w, 62, archive, true, nil)
	if reply.frameType != "error" || reply.errCode != "invalidRequest" {
		t.Fatalf("old-lib includeAttrib reply = %+v", reply)
	}
	// The worker must remain usable after the rejected request.
	reply = metadataWorkerQuery(t, w, 63, archive, nil)
	if reply.frameType != "done" {
		t.Fatalf("old-lib worker unusable after rejected includeAttrib: %+v", reply)
	}
	if after := metadataFileSHA(t, archive); after != before {
		t.Fatalf("old-lib metadata read modified the source: %s -> %s", before, after)
	}
}

// TestItemMetadataExternal7zAttribFixture runs the negotiated includeAttrib
// request against a prebuilt 7z fixture. The fixture is created by the host
// oracle (with 0755/0644/dir/0444/zero-byte entries) so the same test can run
// with the macOS worker and, under Wine, the Windows worker.
func TestItemMetadataExternal7zAttribFixture(t *testing.T) {
	path := os.Getenv("MYGOZIP_METADATA_7Z_FIXTURE")
	if path == "" {
		t.Skip("MYGOZIP_METADATA_7Z_FIXTURE is not set")
	}
	_ = workerBinary(t)
	before := metadataFileSHA(t, path)
	w := startWorker(t)
	if feats := metadataHandshakeFeatures(t, w); !slicesContains(feats, itemAttribFeature) {
		t.Fatalf("worker manifest protocolFeatures = %v, missing %s", feats, itemAttribFeature)
	}
	reply := metadataWorkerQueryWithAttrib(t, w, 71, path, true, nil)
	if reply.frameType != "done" {
		t.Fatalf("external 7z attrib reply = %+v", reply)
	}
	items, done := metadataCollectPages(t, reply)
	if done.Status != "ok" || len(items) == 0 {
		t.Fatalf("external 7z attrib items = %d done = %+v", len(items), done)
	}
	want := map[string]uint32{
		"in":              0x41ed8010,
		"in/dir":          0x41ed8010,
		"in/exec.sh":      0x81ed8020,
		"in/plain.txt":    0x81a48020,
		"in/readonly.txt": 0x81248021,
		"in/empty.bin":    0x81a48020,
	}
	for _, it := range items {
		if it.HasAttrib == nil || it.Attrib == nil {
			t.Fatalf("item %q is missing hasAttrib/attrib", it.Path)
		}
		wantAttrib, ok := want[it.Path]
		if !ok {
			t.Fatalf("unexpected external 7z item %q", it.Path)
		}
		if !*it.HasAttrib || *it.Attrib != wantAttrib {
			t.Fatalf("item %q attrib = has %v value 0x%08x, want true/0x%08x", it.Path, *it.HasAttrib, *it.Attrib, wantAttrib)
		}
	}
	if after := metadataFileSHA(t, path); after != before {
		t.Fatalf("external 7z attrib read modified the source: %s -> %s", before, after)
	}
}

// TestItemMetadataOldWorkerReplyByteEqual compares the old request reply of
// the new worker with the reply of the pre-change worker binary for the same
// archive. The legacy itemMetadata frame bytes must be identical.
func TestItemMetadataOldWorkerReplyByteEqual(t *testing.T) {
	oldBin := os.Getenv("MYGOZIP_OLD_WORKER")
	if oldBin == "" {
		t.Skip("set MYGOZIP_OLD_WORKER to a worker built before the itemAttrib change")
	}
	archive, _, _ := metadataZIPFixture(t)
	newWorker := startWorker(t)
	metadataHandshakeFeatures(t, newWorker)
	newReply := metadataWorkerQuery(t, newWorker, 81, archive, nil)
	if newReply.frameType != "done" {
		t.Fatalf("new worker old request reply = %+v", newReply)
	}
	t.Setenv("MYGOZIP_WORKER_BIN", oldBin)
	oldWorker := startWorker(t)
	metadataHandshakeFeatures(t, oldWorker)
	oldReply := metadataWorkerQuery(t, oldWorker, 81, archive, nil)
	if oldReply.frameType != "done" {
		t.Fatalf("old worker old request reply = %+v", oldReply)
	}
	if len(newReply.raws) != len(oldReply.raws) {
		t.Fatalf("old request frame count: new=%d old=%d", len(newReply.raws), len(oldReply.raws))
	}
	for i := range oldReply.raws {
		if !bytes.Equal(newReply.raws[i], oldReply.raws[i]) {
			t.Fatalf("old request frame %d differs:\n new %s\n old %s", i, newReply.raws[i], oldReply.raws[i])
		}
	}
}

func TestItemMetadataSevenZipHeaderEncryptedAttribPrompt(t *testing.T) {
	_ = workerBinary(t)
	dir := t.TempDir()
	in := filepath.Join(dir, "in")
	if err := os.MkdirAll(in, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(in, "exec.sh")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, 0o755); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(dir, "encrypted-attrib.7z")
	runOracle(t, dir, "a", "-bso0", "-bsp0", "-t7z", "-p"+testPassword, "-mhe=on", archive, "in")
	w := startWorker(t)
	if feats := metadataHandshakeFeatures(t, w); !slicesContains(feats, itemAttribFeature) {
		t.Fatalf("worker manifest protocolFeatures = %v, missing %s", feats, itemAttribFeature)
	}
	answer := testPassword
	reply := metadataWorkerQueryWithAttrib(t, w, 53, archive, true, &answer)
	if len(reply.prompts) == 0 {
		t.Fatal("encrypted attrib read did not prompt for the source password")
	}
	for _, prompt := range reply.prompts {
		if prompt.Kind != "password" {
			t.Fatalf("metadata password prompt kind = %q", prompt.Kind)
		}
	}
	items, done := metadataCollectPages(t, reply)
	if done.Status != "ok" || len(items) < 2 {
		t.Fatalf("encrypted attrib items = %d done = %+v", len(items), done)
	}
	found := false
	for _, it := range items {
		if it.Path != "in/exec.sh" {
			continue
		}
		found = true
		if it.HasAttrib == nil || !*it.HasAttrib || it.Attrib == nil || *it.Attrib != 0x81ed8020 {
			t.Fatalf("encrypted item raw attrib = %+v, want 0x81ed8020", it)
		}
	}
	if !found {
		t.Fatalf("encrypted attrib read returned no in/exec.sh item: %+v", items)
	}
	for _, raw := range reply.raws {
		if bytes.Contains(raw, []byte(testPassword)) {
			t.Fatalf("attrib reply leaked the source password")
		}
	}
	if strings.Contains(w.stderr.String(), testPassword) {
		t.Fatalf("worker stderr leaked the source password")
	}
}

// ---- raw kpidAttrib (itemAttrib) tests -----------------------------------

// metadataAttribFakeBackend wraps the metadata fake with the optional
// itemAttrib seams. available models whether the additive raw getter symbol
// is present in the linked engine library (Darwin old-lib case).
type metadataAttribFakeBackend struct {
	*metadataFakeBackend
	available bool
}

func (b *metadataAttribFakeBackend) itemAttribAvailable() bool { return b.available }

func (b *metadataAttribFakeBackend) itemMetadataStreamAttrib(path string, bridge Bridge, meta func(*ArchiveMetadata) error, item func(ItemMetadata) error) error {
	return b.metadataFakeBackend.itemMetadataStream(path, bridge, meta, item)
}

func metadataManifestFeaturesFor(t *testing.T, backend nativeBackend) []string {
	t.Helper()
	base := platformBackend
	platformBackend = backend
	defer func() { platformBackend = base }()
	var src sourceManifest
	if err := json.Unmarshal(sourceManifestJSON, &src); err != nil {
		t.Fatalf("source manifest: %v", err)
	}
	dir := t.TempDir()
	build := map[string]any{
		"schema":     1,
		"abiVersion": src.ABIVersion,
		"upstream": map[string]string{
			"tag":       src.Upstream.Tag,
			"tagObject": src.Upstream.TagObject,
			"commit":    src.Upstream.Commit,
		},
	}
	rawBuild, err := json.Marshal(build)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "engine-build.json"), rawBuild, 0o600); err != nil {
		t.Fatal(err)
	}
	raw, err := loadManifest(dir)
	if err != nil {
		t.Fatalf("loadManifest: %v", err)
	}
	var m struct {
		ProtocolFeatures []string `json:"protocolFeatures"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("manifest JSON: %v", err)
	}
	return m.ProtocolFeatures
}

func TestItemAttribFeatureGateAndManifest(t *testing.T) {
	base := platformBackend
	defer func() { platformBackend = base }()
	platformBackend = metadataBaseBackend{}
	if supportsItemAttrib() {
		t.Fatal("base backend advertised item attrib")
	}
	if feats := metadataManifestFeaturesFor(t, metadataBaseBackend{}); slicesContains(feats, itemAttribFeature) {
		t.Fatalf("base backend manifest features = %v", feats)
	}
	// Metadata-only backend: itemMetadata but no itemAttrib.
	platformBackend = metadataNewFake(nil)
	if supportsItemAttrib() {
		t.Fatal("metadata-only backend advertised item attrib")
	}
	for _, f := range advertisedProtocolFeatures() {
		if f == itemAttribFeature {
			t.Fatalf("metadata-only backend advertised %s", itemAttribFeature)
		}
	}
	// Symbol present but unavailable (old engine library): no feature.
	platformBackend = &metadataAttribFakeBackend{metadataFakeBackend: metadataNewFake(nil), available: false}
	if supportsItemAttrib() {
		t.Fatal("unavailable item attrib getter advertised")
	}
	if feats := metadataManifestFeaturesFor(t, platformBackend); slicesContains(feats, itemAttribFeature) {
		t.Fatalf("unavailable getter manifest features = %v", feats)
	}
	// Available getter: exactly one itemAttrib feature and still itemMetadata.
	platformBackend = &metadataAttribFakeBackend{metadataFakeBackend: metadataNewFake(nil), available: true}
	if !supportsItemAttrib() || !supportsItemMetadata() {
		t.Fatal("available attrib backend not detected")
	}
	count := 0
	for _, f := range advertisedProtocolFeatures() {
		if f == itemAttribFeature {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("advertisedProtocolFeatures = %v, itemAttrib count = %d", advertisedProtocolFeatures(), count)
	}
	if feats := metadataManifestFeaturesFor(t, platformBackend); !slicesContains(feats, itemAttribFeature) || !slicesContains(feats, itemMetadataFeature) {
		t.Fatalf("available getter manifest features = %v", feats)
	}
}

func TestDecodeItemMetadataIncludeAttribStrictness(t *testing.T) {
	msg, perr := decodeInbound([]byte(`{"type":"itemMetadata","id":7,"path":"/tmp/a.zip","includeAttrib":true}`))
	if perr != nil {
		t.Fatalf("valid itemMetadata with includeAttrib rejected: %v", perr)
	}
	im, ok := msg.(*itemMetadataMsg)
	if !ok || im.ID != 7 || !im.IncludeAttrib {
		t.Fatalf("decoded itemMetadata = %#v", msg)
	}
	msg, perr = decodeInbound([]byte(`{"type":"itemMetadata","id":7,"path":"/tmp/a.zip","includeAttrib":false}`))
	if perr != nil {
		t.Fatalf("valid itemMetadata with includeAttrib=false rejected: %v", perr)
	}
	if im, ok := msg.(*itemMetadataMsg); !ok || im.IncludeAttrib {
		t.Fatalf("decoded includeAttrib=false = %#v", msg)
	}
	for _, body := range []string{
		`{"type":"itemMetadata","id":1,"path":"/tmp/a","includeAttrib":"yes"}`,
		`{"type":"itemMetadata","id":1,"path":"/tmp/a","includeAttrib":1}`,
	} {
		if _, perr := decodeInbound([]byte(body)); perr == nil || perr.Code != "badField" {
			t.Fatalf("body %s: perr = %v, want badField", body, perr)
		}
	}
}

func TestItemMetadataIncludeAttribRequestGate(t *testing.T) {
	src := metadataTestSource(t)
	// No backend support: the feature is not advertised and includeAttrib is
	// rejected before any getter is touched.
	for name, backend := range map[string]nativeBackend{
		"base":          metadataBaseBackend{},
		"metadata-only": metadataNewFake(nil),
		"unavailable":   &metadataAttribFakeBackend{metadataFakeBackend: metadataNewFake(nil), available: false},
	} {
		frames, _ := runMetadataHandler(t, backend, &itemMetadataMsg{Type: "itemMetadata", ID: 3, Path: src, IncludeAttrib: true}, nil)
		if len(frames) != 1 || frames[0].Type != "error" || frames[0].Code != "invalidRequest" {
			t.Fatalf("%s includeAttrib frames = %+v", name, frames)
		}
	}
	// Available getter: the same request succeeds.
	items := []ItemMetadata{{Index: 0, Path: "a.txt", CommentState: metadataCommentAbsent, HasAttrib: true, Attrib: 0}}
	frames, _ := runMetadataHandler(t, &metadataAttribFakeBackend{metadataFakeBackend: metadataNewFake(items), available: true}, &itemMetadataMsg{Type: "itemMetadata", ID: 4, Path: src, IncludeAttrib: true}, nil)
	if len(frames) != 2 || frames[1].Type != "done" || frames[1].Status != "ok" || frames[1].Metadata == nil {
		t.Fatalf("available includeAttrib frames = %+v", frames)
	}
}

func TestItemMetadataIncludeAttribReplyAndOldBytes(t *testing.T) {
	src := metadataTestSource(t)
	oldItems := []ItemMetadata{
		{Index: 0, Path: "a.txt", CommentState: metadataCommentAbsent},
		{Index: 1, Path: "b.txt", CommentState: metadataCommentPresent, Comment: "c"},
	}
	_, oldRaws := runMetadataHandler(t, metadataNewFake(oldItems), &itemMetadataMsg{Type: "itemMetadata", ID: 1, Path: src}, nil)
	attribItems := []ItemMetadata{
		{Index: 0, Path: "a.txt", CommentState: metadataCommentAbsent, HasAttrib: true, Attrib: 0},
		{Index: 1, Path: "b.txt", CommentState: metadataCommentPresent, Comment: "c", HasAttrib: true, Attrib: 0x81a48020},
	}
	backend := &metadataAttribFakeBackend{metadataFakeBackend: metadataNewFake(attribItems), available: true}
	// An old request to the new backend must produce byte-identical frames and
	// must not leak the new field names.
	_, newRaws := runMetadataHandler(t, backend, &itemMetadataMsg{Type: "itemMetadata", ID: 1, Path: src}, nil)
	if len(oldRaws) != len(newRaws) {
		t.Fatalf("old reply frame count = %d, baseline = %d", len(newRaws), len(oldRaws))
	}
	for i := range oldRaws {
		if !bytes.Equal(oldRaws[i], newRaws[i]) {
			t.Fatalf("old reply frame %d changed:\n got %s\nwant %s", i, newRaws[i], oldRaws[i])
		}
		if bytes.Contains(newRaws[i], []byte(`"hasAttrib"`)) || bytes.Contains(newRaws[i], []byte(`"attrib"`)) {
			t.Fatalf("old reply frame %d contains new attrib fields: %s", i, newRaws[i])
		}
	}
	// Explicit includeAttrib=false is also the old shape.
	_, falseRaws := runMetadataHandler(t, backend, &itemMetadataMsg{Type: "itemMetadata", ID: 1, Path: src, IncludeAttrib: false}, nil)
	for i := range oldRaws {
		if !bytes.Equal(oldRaws[i], falseRaws[i]) {
			t.Fatalf("includeAttrib=false frame %d changed: %s", i, falseRaws[i])
		}
	}
	// The negotiated request adds exactly hasAttrib and attrib per item, at
	// the end of each item object, with present zero and known absence.
	frames, raws := runMetadataHandler(t, backend, &itemMetadataMsg{Type: "itemMetadata", ID: 2, Path: src, IncludeAttrib: true}, nil)
	if len(frames) != 2 || frames[0].Type != "itemMetadataPage" || frames[0].Count != 2 || !frames[0].Terminal || frames[1].Type != "done" || frames[1].Status != "ok" {
		t.Fatalf("includeAttrib frames = %+v", frames)
	}
	got := frames[0].Items
	if got[0].HasAttrib == nil || !*got[0].HasAttrib || got[0].Attrib == nil || *got[0].Attrib != 0 {
		t.Fatalf("present zero attrib item = %+v", got[0])
	}
	if got[1].HasAttrib == nil || !*got[1].HasAttrib || got[1].Attrib == nil || *got[1].Attrib != 0x81a48020 {
		t.Fatalf("present 0644 attrib item = %+v", got[1])
	}
	if !bytes.Contains(raws[0], []byte(`"hasAttrib":true,"attrib":0`)) {
		t.Fatalf("includeAttrib page JSON = %s", raws[0])
	}
	if !bytes.Contains(raws[0], []byte(`"hasAttrib":true,"attrib":2175041568`)) {
		t.Fatalf("includeAttrib page JSON missing 0644 raw value: %s", raws[0])
	}
	// Known absence is explicit false/0, never a missing field.
	absent := []ItemMetadata{{Index: 0, Path: "none.txt", CommentState: metadataCommentAbsent, HasAttrib: false, Attrib: 0}}
	frames, raws = runMetadataHandler(t, &metadataAttribFakeBackend{metadataFakeBackend: metadataNewFake(absent), available: true}, &itemMetadataMsg{Type: "itemMetadata", ID: 5, Path: src, IncludeAttrib: true}, nil)
	if len(frames) != 2 || frames[0].Items[0].HasAttrib == nil || *frames[0].Items[0].HasAttrib || frames[0].Items[0].Attrib == nil || *frames[0].Items[0].Attrib != 0 {
		t.Fatalf("absent attrib frames = %+v", frames)
	}
	if !bytes.Contains(raws[0], []byte(`"hasAttrib":false,"attrib":0`)) {
		t.Fatalf("absent attrib page JSON = %s", raws[0])
	}
}

func TestItemMetadataIncludeAttribRejectsInconsistentAbsence(t *testing.T) {
	src := metadataTestSource(t)
	items := []ItemMetadata{{Index: 0, Path: "a.txt", CommentState: metadataCommentAbsent, HasAttrib: false, Attrib: 7}}
	frames, _ := runMetadataHandler(t, &metadataAttribFakeBackend{metadataFakeBackend: metadataNewFake(items), available: true}, &itemMetadataMsg{Type: "itemMetadata", ID: 6, Path: src, IncludeAttrib: true}, nil)
	last := frames[len(frames)-1]
	if last.Type != "done" || last.Status != "failed" || last.Metadata != nil {
		t.Fatalf("inconsistent absence frames = %+v", frames)
	}
	if metadataHasTerminalPage(frames) {
		t.Fatalf("inconsistent absence emitted a terminal page: %+v", frames)
	}
}

func TestItemMetadataIncludeAttribStreamsBoundedPages(t *testing.T) {
	items := metadataTestItems(5000, 60)
	for i := range items {
		if i%2 == 0 {
			items[i].HasAttrib = true
			items[i].Attrib = 0x81a48020
		} else {
			items[i].HasAttrib = false
			items[i].Attrib = 0
		}
	}
	backend := &metadataAttribFakeBackend{metadataFakeBackend: metadataNewFake(items), available: true}
	frames, payloads := runMetadataHandler(t, backend, &itemMetadataMsg{Type: "itemMetadata", ID: 9, Path: metadataTestSource(t), IncludeAttrib: true}, nil)
	if len(frames) < 3 {
		t.Fatalf("expected multiple pages plus done, got %d frames", len(frames))
	}
	done := frames[len(frames)-1]
	if done.Type != "done" || done.Status != "ok" || done.Metadata == nil {
		t.Fatalf("done = %+v", done)
	}
	total := 0
	for i, f := range frames[:len(frames)-1] {
		if f.Type != "itemMetadataPage" || f.Seq != uint64(i) || f.Count != len(f.Items) || f.Total != uint32(len(items)) || f.Terminal != (i == len(frames)-2) {
			t.Fatalf("page %d = %+v", i, f)
		}
		if len(payloads[i]) > maxFrameBytes {
			t.Fatalf("page %d payload %d exceeds the hard frame limit", i, len(payloads[i]))
		}
		if len(payloads[i]) > itemMetadataPageTargetBytes && f.Count > 1 {
			t.Fatalf("page %d payload %d exceeds the target with %d items", i, len(payloads[i]), f.Count)
		}
		for _, it := range f.Items {
			want := items[total]
			if it.HasAttrib == nil || it.Attrib == nil || *it.HasAttrib != want.HasAttrib || *it.Attrib != want.Attrib {
				t.Fatalf("item %d attrib = %v/%v, want %v/%d", total, it.HasAttrib, it.Attrib, want.HasAttrib, want.Attrib)
			}
			total++
		}
	}
	if total != len(items) {
		t.Fatalf("streamed %d items, want %d", total, len(items))
	}
	// The 8 MiB hard frame limit still fails closed when includeAttrib is on.
	huge := strings.Repeat("\x00", itemMetadataMaxTextBytes)
	hugeItems := []ItemMetadata{{Index: 0, Path: huge, CommentState: metadataCommentPresent, Comment: huge, HasAttrib: true, Attrib: 0x81a48020}}
	frames, _ = runMetadataHandler(t, &metadataAttribFakeBackend{metadataFakeBackend: metadataNewFake(hugeItems), available: true}, &itemMetadataMsg{Type: "itemMetadata", ID: 10, Path: metadataTestSource(t), IncludeAttrib: true}, nil)
	if len(frames) != 1 || frames[0].Type != "done" || frames[0].Status != "unsupported" || frames[0].Metadata != nil || metadataHasTerminalPage(frames) {
		t.Fatalf("includeAttrib hard-limit frames = %+v", frames)
	}
}

func TestItemMetadataIncludeAttribMidStreamCancel(t *testing.T) {
	items := metadataTestItems(5000, 60)
	for i := range items {
		items[i].HasAttrib = true
		items[i].Attrib = 0x81a48020
	}
	var srv *server
	cancel := &metadataAttribFakeBackend{metadataFakeBackend: metadataNewFake(items), available: true}
	cancel.onItem = func(i int) {
		if i == 4000 {
			srv.active.Load().cancel()
		}
	}
	frames, _ := runMetadataHandler(t, cancel, &itemMetadataMsg{Type: "itemMetadata", ID: 13, Path: metadataTestSource(t), IncludeAttrib: true}, func(s *server) { srv = s })
	if len(frames) < 2 {
		t.Fatalf("cancel before a page was flushed: %+v", frames)
	}
	last := frames[len(frames)-1]
	if last.Type != "done" || last.Status != "cancelled" || last.Metadata != nil || metadataHasTerminalPage(frames) {
		t.Fatalf("cancel frames = %+v", frames)
	}
}
