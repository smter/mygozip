package enginehost

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mygozip/internal/archive"
	"mygozip/internal/resourcebudget"
	"mygozip/internal/safefs"
)

func testUpdateGates() archive.StageGates {
	return archive.StageGates{
		archive.GateRead: true, archive.GateExtractSafe: true, archive.GateCreate: true, archive.GateModify: true,
	}
}

func updateWriteFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestUpdateCeilingsDerivation(t *testing.T) {
	type tc struct {
		name          string
		r, o, d, i    int64
		perFile       int64
		wantErr       bool
		wantA         int64
		wantOldDecode int64
		wantNewDecode int64
		wantOldPeak   int64
		wantVerify    int64
	}
	cases := []tc{
		{name: "even remainder", r: 100, o: 40, d: 20, i: 10, wantA: 15, wantOldDecode: 60, wantNewDecode: 30, wantOldPeak: 60, wantVerify: 100},
		{name: "odd remainder keeps one spare byte", r: 101, o: 20, d: 10, i: 10, wantA: 30, wantOldDecode: 81, wantNewDecode: 21, wantOldPeak: 30, wantVerify: 100},
		{name: "minimum two spare bytes", r: 12, o: 4, d: 3, i: 3, wantA: 1, wantOldDecode: 8, wantNewDecode: 6, wantOldPeak: 7, wantVerify: 12},
		{name: "no new content reserves decode byte", r: 100, o: 10, d: 0, i: 0, wantA: 44, wantOldDecode: 90, wantNewDecode: 2, wantOldPeak: 10, wantVerify: 98},
		{name: "no new content odd spare", r: 100, o: 97, d: 0, i: 0, wantA: 1, wantOldDecode: 3, wantNewDecode: 1, wantOldPeak: 97, wantVerify: 99},
		{name: "retained near ceiling odd spare", r: 100, o: 10, d: 80, i: 5, wantA: 2, wantOldDecode: 90, wantNewDecode: 86, wantOldPeak: 90, wantVerify: 99},
		{name: "per-file clamp main", r: 100, o: 40, d: 20, i: 10, perFile: 7, wantA: 15, wantOldDecode: 60, wantNewDecode: 30, wantOldPeak: 60, wantVerify: 100},
		{name: "per-file above stage", r: 100, o: 40, d: 20, i: 10, perFile: 1000, wantA: 15, wantOldDecode: 60, wantNewDecode: 30, wantOldPeak: 60, wantVerify: 100},
		{name: "old at ceiling", r: 100, o: 100, d: 0, i: 0, wantErr: true},
		{name: "old above ceiling", r: 100, o: 101, d: 0, i: 0, wantErr: true},
		{name: "retained exceeds old window", r: 100, o: 10, d: 95, i: 1, wantErr: true},
		{name: "v exceeds old window", r: 100, o: 10, d: 80, i: 10, wantErr: true},
		{name: "one spare byte", r: 100, o: 10, d: 80, i: 9, wantErr: true},
		{name: "zero spare bytes", r: 100, o: 10, d: 80, i: 10, wantErr: true},
		{name: "no new content two spare bytes", r: 100, o: 98, d: 0, i: 0, wantErr: true},
		{name: "old zero", r: 100, o: 0, d: 0, i: 0, wantErr: true},
		{name: "negative retained", r: 100, o: 10, d: -1, i: 0, wantErr: true},
		{name: "negative input", r: 100, o: 10, d: 0, i: -1, wantErr: true},
		{name: "retained+input overflow", r: 100, o: 10, d: int64(^uint64(0) >> 1), i: 1, wantErr: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := newRunBudget(resourcebudget.Policy{MaxRunBytes: c.r, PerFileBytes: c.perFile})
			got, err := b.Update(c.o, c.d, c.i)
			if c.wantErr {
				if err == nil {
					t.Fatalf("Update(%d,%d,%d) succeeded: %+v", c.o, c.d, c.i, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("Update(%d,%d,%d): %v", c.o, c.d, c.i, err)
			}
			v := c.d + c.i
			if got.SourceBytes != c.o || got.RetainedBytes != c.d || got.InputBytes != c.i || got.VerifyBytes != v {
				t.Fatalf("accounting = %+v, want O=%d Dold=%d I=%d V=%d", got, c.o, c.d, c.i, v)
			}
			if got.Main.TotalBytes != c.wantA || got.Main.TotalBytes != got.NewSnapshot.TotalBytes {
				t.Fatalf("Main/NewSnapshot = %d/%d, want A=%d", got.Main.TotalBytes, got.NewSnapshot.TotalBytes, c.wantA)
			}
			if got.OldDecode.TotalBytes != c.wantOldDecode {
				t.Fatalf("OldDecode = %d, want R-O=%d", got.OldDecode.TotalBytes, c.wantOldDecode)
			}
			if got.NewDecode.TotalBytes != c.wantNewDecode {
				t.Fatalf("NewDecode = %d, want R-O-2A=%d", got.NewDecode.TotalBytes, c.wantNewDecode)
			}
			if got.NewDecode.TotalBytes != c.r-c.o-2*got.Main.TotalBytes || got.NewDecode.TotalBytes < v {
				t.Fatalf("NewDecode %d does not cover V=%d or formula R-O-2A", got.NewDecode.TotalBytes, v)
			}
			if got.OldDecodePeakBytes != c.o+c.d || got.VerifyPeakBytes != c.o+2*got.Main.TotalBytes+v || got.MaxPeakBytes != c.wantVerify {
				t.Fatalf("peaks old=%d verify=%d max=%d, want old=%d verify=%d max=%d",
					got.OldDecodePeakBytes, got.VerifyPeakBytes, got.MaxPeakBytes, c.o+c.d, c.o+2*got.Main.TotalBytes+v, c.wantVerify)
			}
			if got.OldDecodePeakBytes > c.r || got.VerifyPeakBytes > c.r || got.MaxPeakBytes > c.r || c.o+got.Main.TotalBytes > c.r {
				t.Fatalf("a private peak exceeds R=%d: %+v", c.r, got)
			}
			if want := minInt64(c.perFile, got.Main.TotalBytes); c.perFile > 0 {
				if got.Main.PerFileBytes != want {
					t.Fatalf("Main per-file = %d, want %d", got.Main.PerFileBytes, want)
				}
			}
			for name, lim := range map[string]StageLimits{
				"main": got.Main, "oldDecode": got.OldDecode, "newDecode": got.NewDecode,
				"newSnapshot": {TotalBytes: got.NewSnapshot.TotalBytes},
			} {
				if err := lim.Validate(); err != nil {
					t.Fatalf("%s limits invalid: %v (%+v)", name, err, lim)
				}
			}
		})
	}
}

func minInt64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}

func testMetadataItem(index uint32, path string) itemMetadataItemWire {
	u32 := func(v uint32) *uint32 { return &v }
	b := func(v bool) *bool { return &v }
	s := func(v string) *string { return &v }
	u64 := func(v uint64) *uint64 { return &v }
	return itemMetadataItemWire{
		Index: u32(index), Path: s(path), HasMTime: b(true), MTimeFiletime: u64(123), MTimePrec: u32(23),
		MTimeNs100: u32(0), HasTimeType: b(true), TimeType: s(archive.UpdateTimeTypeWindows),
		HasPosixMode: b(true), PosixMode: u32(0o100644), CommentState: s(archive.MetadataCommentAbsent),
	}
}

func TestUpdateMetadataItemValidation(t *testing.T) {
	valid := testMetadataItem(0, "a.txt")
	item, err := validateMetadataItemWire(valid, 0, false)
	if err != nil {
		t.Fatalf("valid metadata item: %v", err)
	}
	if item.Path != "a.txt" || !item.HasMTime || item.MTimeFiletime != 123 || item.PosixMode != 0o100644 {
		t.Fatalf("parsed item = %+v", item)
	}
	present := testMetadataItem(0, "a.txt")
	present.CommentState = func() *string { s := archive.MetadataCommentPresent; return &s }()
	present.Comment = func() *string { s := "note"; return &s }()
	if got, err := validateMetadataItemWire(present, 0, false); err != nil || got.Comment != "note" {
		t.Fatalf("present comment = %+v, %v", got, err)
	}
	tooLong := strings.Repeat("x", updateTextLimitBytes+1)
	cases := map[string]func(*itemMetadataItemWire){
		"missing path":            func(w *itemMetadataItemWire) { w.Path = nil },
		"non-sequential index":    func(w *itemMetadataItemWire) { v := uint32(5); w.Index = &v },
		"precision too large":     func(w *itemMetadataItemWire) { v := uint32(26); w.MTimePrec = &v },
		"ns100 too large":         func(w *itemMetadataItemWire) { v := uint32(100); w.MTimeNs100 = &v },
		"ns100 without precision": func(w *itemMetadataItemWire) { a, b := uint32(0), uint32(1); w.MTimePrec = &a; w.MTimeNs100 = &b },
		"invalid time type":       func(w *itemMetadataItemWire) { v := "bogus"; w.TimeType = &v },
		"time type without flag":  func(w *itemMetadataItemWire) { v := false; w.HasTimeType = &v },
		"invalid comment state":   func(w *itemMetadataItemWire) { v := "bogus"; w.CommentState = &v },
		"present comment missing": func(w *itemMetadataItemWire) {
			v := archive.MetadataCommentPresent
			w.CommentState = &v
		},
		"absent comment value":  func(w *itemMetadataItemWire) { v := "unexpected"; w.Comment = &v },
		"path above text limit": func(w *itemMetadataItemWire) { v := tooLong; w.Path = &v },
		"comment above text limit": func(w *itemMetadataItemWire) {
			st, c := archive.MetadataCommentPresent, tooLong
			w.CommentState, w.Comment = &st, &c
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			w := testMetadataItem(0, "a.txt")
			mutate(&w)
			if _, err := validateMetadataItemWire(w, 0, false); err == nil {
				t.Fatal("invalid metadata item accepted")
			}
		})
	}
	// The old request never carries hasAttrib/attrib; the negotiated
	// includeAttrib request requires both fields on every item and refuses a
	// value without its presence flag.
	unexpected := testMetadataItem(0, "a.txt")
	unexpected.HasAttrib = func() *bool { v := true; return &v }()
	unexpected.Attrib = func() *uint32 { v := uint32(0x81ed); return &v }()
	if _, err := validateMetadataItemWire(unexpected, 0, false); err == nil {
		t.Fatal("old request accepted unrequested attribute fields")
	}
	attrib := testMetadataItem(0, "a.txt")
	attrib.HasAttrib = func() *bool { v := true; return &v }()
	attrib.Attrib = func() *uint32 { v := uint32(0x81ed); return &v }()
	got, err := validateMetadataItemWire(attrib, 0, true)
	if err != nil || !got.HasAttrib || got.Attrib != 0x81ed {
		t.Fatalf("negotiated attrib item = %+v, %v", got, err)
	}
	absent := testMetadataItem(0, "a.txt")
	absent.HasAttrib = func() *bool { v := false; return &v }()
	absent.Attrib = func() *uint32 { v := uint32(0); return &v }()
	if got, err := validateMetadataItemWire(absent, 0, true); err != nil || got.HasAttrib || got.Attrib != 0 {
		t.Fatalf("negotiated absent attrib item = %+v, %v", got, err)
	}
	badAttrib := map[string]func(*itemMetadataItemWire){
		"requested attrib missing":    func(w *itemMetadataItemWire) { w.HasAttrib, w.Attrib = nil, nil },
		"requested presence missing":  func(w *itemMetadataItemWire) { w.HasAttrib = nil },
		"requested value missing":     func(w *itemMetadataItemWire) { w.Attrib = nil },
		"value without presence flag": func(w *itemMetadataItemWire) { v := false; w.HasAttrib = &v },
	}
	for name, mutate := range badAttrib {
		t.Run(name, func(t *testing.T) {
			w := testMetadataItem(0, "a.txt")
			w.HasAttrib = func() *bool { v := true; return &v }()
			w.Attrib = func() *uint32 { v := uint32(0x81ed); return &v }()
			mutate(&w)
			if _, err := validateMetadataItemWire(w, 0, true); err == nil {
				t.Fatal("invalid attribute item accepted")
			}
		})
	}
}

func TestUpdateMetadataPagesCollector(t *testing.T) {
	limits := &resourcebudget.ListingLimits{MaxEntries: 10, MaxBytes: 1 << 20}
	p := newUpdateMetadataPages(limits)
	page := func(seq uint64, total uint32, terminal bool, items ...itemMetadataItemWire) *itemMetadataPageWire {
		return &itemMetadataPageWire{Type: "itemMetadataPage", ID: func() *uint64 { v := uint64(7); return &v }(),
			Seq: &seq, Count: func() *int { v := len(items); return &v }(), Total: &total, Terminal: &terminal, Items: items}
	}
	if err := p.add(page(0, 2, false, testMetadataItem(0, "a.txt"))); err != nil {
		t.Fatalf("page 0: %v", err)
	}
	if p.terminal || p.nextSeq != 1 || len(p.items) != 1 {
		t.Fatalf("after page 0: %+v", p)
	}
	if err := p.add(page(1, 2, true, testMetadataItem(1, "b.txt"))); err != nil {
		t.Fatalf("page 1: %v", err)
	}
	if !p.terminal || p.nextSeq != 2 || len(p.items) != 2 || p.total != 2 {
		t.Fatalf("after terminal page: %+v", p)
	}
	if err := p.add(page(2, 2, true)); err == nil {
		t.Fatal("page after terminal accepted")
	}

	expectAddErr := func(name string, limits *resourcebudget.ListingLimits, pages ...*itemMetadataPageWire) {
		t.Helper()
		c := newUpdateMetadataPages(limits)
		var err error
		for _, pg := range pages {
			if err = c.add(pg); err != nil {
				break
			}
		}
		if err == nil {
			t.Fatalf("%s: invalid page accepted", name)
		}
	}
	expectAddErr("wrong sequence", limits, page(1, 1, true))
	mismatchCount := page(0, 1, true, testMetadataItem(0, "a.txt"))
	v := 2
	mismatchCount.Count = &v
	expectAddErr("count mismatch", limits, mismatchCount)
	expectAddErr("total changed between pages", limits, page(0, 2, false, testMetadataItem(0, "a.txt")), page(1, 3, true, testMetadataItem(1, "b.txt")))
	expectAddErr("non-sequential item indices", limits, page(0, 2, true, testMetadataItem(1, "a.txt")))
	expectAddErr("missing fields", limits, &itemMetadataPageWire{Type: "itemMetadataPage", Items: []itemMetadataItemWire{}})
	entryLimited := newUpdateMetadataPages(&resourcebudget.ListingLimits{MaxEntries: 1, MaxBytes: 1 << 20})
	if err := entryLimited.add(page(0, 2, true, testMetadataItem(0, "a.txt"), testMetadataItem(1, "b.txt"))); !errors.Is(err, errUpdateMetadataQuota) {
		t.Fatalf("entry quota error = %v", err)
	}
	if entryLimited.quota == nil || entryLimited.quota.Kind != resourcebudget.LimitListingEntries || len(entryLimited.items) != 1 {
		t.Fatalf("entry quota collector = %+v", entryLimited)
	}
	byteLimited := newUpdateMetadataPages(&resourcebudget.ListingLimits{MaxEntries: 10, MaxBytes: 10})
	if err := byteLimited.add(page(0, 1, true, testMetadataItem(0, "a.txt"))); !errors.Is(err, errUpdateMetadataQuota) {
		t.Fatalf("byte quota error = %v", err)
	}
	if byteLimited.quota == nil || byteLimited.quota.Kind != resourcebudget.LimitListingBytes {
		t.Fatalf("byte quota collector = %+v", byteLimited)
	}
}

func TestUpdateMetadataSummaryValidation(t *testing.T) {
	u32 := func(v uint32) *uint32 { return &v }
	b := func(v bool) *bool { return &v }
	valid := func() *metadataSummaryWire {
		return &metadataSummaryWire{Format: "zip", ItemCount: u32(1), ArchiveCommentState: archive.MetadataCommentAbsent,
			HasFileTimeType: b(true), FileTimeType: archive.UpdateTimeTypeWindows}
	}
	got, err := validateMetadataSummaryWire(valid())
	if err != nil || got.Format != "zip" || got.ItemCount != 1 || !got.HasFileTimeType {
		t.Fatalf("valid summary = %+v, %v", got, err)
	}
	present := valid()
	present.ArchiveCommentState = archive.MetadataCommentPresent
	present.ArchiveComment = func() *string { v := "archive note"; return &v }()
	if got, err := validateMetadataSummaryWire(present); err != nil || got.ArchiveComment != "archive note" {
		t.Fatalf("present archive comment = %+v, %v", got, err)
	}
	cases := map[string]func(*metadataSummaryWire){
		"missing item count":    func(w *metadataSummaryWire) { w.ItemCount = nil },
		"missing format":        func(w *metadataSummaryWire) { w.Format = "" },
		"invalid comment state": func(w *metadataSummaryWire) { w.ArchiveCommentState = "bogus" },
		"invalid time type":     func(w *metadataSummaryWire) { w.FileTimeType = "bogus" },
		"file time type without flag": func(w *metadataSummaryWire) {
			w.HasFileTimeType = b(false)
		},
		"present comment missing": func(w *metadataSummaryWire) {
			w.ArchiveCommentState = archive.MetadataCommentPresent
		},
		"absent comment value": func(w *metadataSummaryWire) {
			v := "unexpected"
			w.ArchiveComment = &v
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			w := valid()
			mutate(w)
			if _, err := validateMetadataSummaryWire(w); err == nil {
				t.Fatal("invalid summary accepted")
			}
		})
	}
	tooLong := valid()
	tooLong.ArchiveCommentState = archive.MetadataCommentPresent
	v := strings.Repeat("x", updateTextLimitBytes+1)
	tooLong.ArchiveComment = &v
	if _, err := validateMetadataSummaryWire(tooLong); err == nil {
		t.Fatal("oversized archive comment accepted")
	}
}

func TestUpdateReceiptValidation(t *testing.T) {
	i64 := func(v int64) *int64 { return &v }
	u32p := func(v int) *int { return &v }
	header := strings.Repeat("a", 64)
	in := UpdateToStageInput{
		Archive: "old.zip", Mode: archive.UpdateUpdateAndAdd,
		Inputs:            []UpdateStageInput{{Source: "/abs/a.txt", Path: "a.txt"}},
		SourceFingerprint: UpdateFingerprint{Size: 100, MTimeNano: 200, HeaderSHA256: header},
	}
	valid := func() *updateReceiptWire {
		return &updateReceiptWire{Operation: "updateToStage", StageIdentity: "stage-id", StagedArchive: "old.zip",
			SourceSize: i64(100), SourceMTimeNano: i64(200), SourceHeaderSHA256: strings.ToUpper(header),
			InputCount: u32p(1), UpdateMode: string(in.Mode)}
	}
	got, err := validateUpdateReceipt(valid(), in, "stage-id")
	if err != nil || got.SourceHeaderSHA256 != header || got.InputCount != 1 || got.UpdateMode != string(in.Mode) {
		t.Fatalf("valid receipt = %+v, %v", got, err)
	}
	explicit := in
	explicit.Mode, explicit.Inputs = "", nil
	explicitReceipt := valid()
	explicitReceipt.InputCount = u32p(0)
	explicitReceipt.UpdateMode = ""
	if _, err := validateUpdateReceipt(explicitReceipt, explicit, "stage-id"); err != nil {
		t.Fatalf("valid explicit receipt: %v", err)
	}
	cases := map[string]struct {
		mutate func(*updateReceiptWire)
		stage  string
	}{
		"operation":          {mutate: func(w *updateReceiptWire) { w.Operation = "extractApproved" }},
		"stage identity":     {mutate: func(w *updateReceiptWire) { w.StageIdentity = "other" }},
		"staged archive":     {mutate: func(w *updateReceiptWire) { w.StagedArchive = "other.zip" }},
		"source size":        {mutate: func(w *updateReceiptWire) { w.SourceSize = i64(101) }},
		"source mtime":       {mutate: func(w *updateReceiptWire) { w.SourceMTimeNano = i64(201) }},
		"source header":      {mutate: func(w *updateReceiptWire) { w.SourceHeaderSHA256 = strings.Repeat("b", 64) }},
		"input count":        {mutate: func(w *updateReceiptWire) { w.InputCount = u32p(2) }},
		"mode mismatch":      {mutate: func(w *updateReceiptWire) { w.UpdateMode = string(archive.UpdateFreshen) }},
		"missing receipt":    {mutate: func(w *updateReceiptWire) {}},
		"stage identity arg": {mutate: func(w *updateReceiptWire) {}, stage: "other-stage"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if name == "missing receipt" {
				if _, err := validateUpdateReceipt(nil, in, "stage-id"); err == nil {
					t.Fatal("nil receipt accepted")
				}
				return
			}
			w := valid()
			tc.mutate(w)
			stage := "stage-id"
			if tc.stage != "" {
				stage = tc.stage
			}
			if _, err := validateUpdateReceipt(w, in, stage); err == nil {
				t.Fatal("invalid receipt accepted")
			}
		})
	}
	// A receipt carrying a mode without inputs is rejected, and one without
	// inputs must have an empty mode.
	bad := explicitReceipt
	bad.UpdateMode = "addAndReplace"
	if _, err := validateUpdateReceipt(bad, explicit, "stage-id"); err == nil {
		t.Fatal("mode without inputs accepted")
	}
}

func TestUpdateFrameStrictness(t *testing.T) {
	decode := func(s string) (*inboundFrame, error) {
		t.Helper()
		fr, err := decodeFrame([]byte(s))
		if err != nil {
			return nil, err
		}
		return fr, nil
	}
	validDone := `{"type":"done","id":7,"status":"ok","fileCount":1,"folderCount":0,"failureCount":0,"updateReceipt":{"operation":"updateToStage","stageIdentity":"s","stagedArchive":"a","sourceSize":1,"sourceMTimeNano":2,"sourceHeaderSha256":"h","inputCount":0}}`
	fr, err := decode(validDone)
	if err != nil || fr.kind != frameDone || fr.done.UpdateReceipt == nil {
		t.Fatalf("valid update done = %+v, %v", fr, err)
	}
	validMetadataDone := `{"type":"done","id":7,"status":"ok","metadata":{"format":"zip","itemCount":0,"archiveCommentState":"absent","hasFileTimeType":true,"fileTimeType":"windows"}}`
	fr, err = decode(validMetadataDone)
	if err != nil || fr.kind != frameDone || fr.done.Metadata == nil {
		t.Fatalf("valid metadata done = %+v, %v", fr, err)
	}
	validPage := `{"type":"itemMetadataPage","id":7,"seq":0,"count":1,"total":1,"terminal":true,"items":[{"index":0,"path":"a.txt","hasMTime":true,"mtimeFiletime":1,"mtimePrec":23,"mtimeNs100":0,"hasTimeType":true,"timeType":"windows","hasPosixMode":false,"posixMode":0,"commentState":"absent"}]}`
	fr, err = decode(validPage)
	if err != nil || fr.kind != frameItemMetadataPage || fr.metaPage == nil {
		t.Fatalf("valid metadata page = %+v, %v", fr, err)
	}
	bad := map[string]string{
		"unknown top field":        strings.Replace(validDone, `"type":"done"`, `"type":"done","bogus":1`, 1),
		"unknown receipt field":    strings.Replace(validDone, `"inputCount":0`, `"inputCount":0,"bogus":1`, 1),
		"unknown metadata field":   strings.Replace(validMetadataDone, `"format":"zip"`, `"format":"zip","bogus":1`, 1),
		"unknown page item field":  strings.Replace(validPage, `"commentState":"absent"`, `"commentState":"absent","bogus":1`, 1),
		"page without terminal":    strings.Replace(validPage, `"terminal":true,`, "", 1),
		"page without items array": `{"type":"itemMetadataPage","id":7,"seq":0,"count":0,"total":0,"terminal":true}`,
		"page negative count":      strings.Replace(validPage, `"count":1`, `"count":-1`, 1),
		"error with receipt":       `{"type":"error","id":7,"code":"io","updateReceipt":{}}`,
	}
	for name, payload := range bad {
		t.Run(name, func(t *testing.T) {
			if _, err := decode(payload); err == nil {
				t.Fatalf("invalid frame accepted: %s", payload)
			} else if ee, ok := err.(*Error); !ok || ee.Code != CodeEngineProtocol {
				t.Fatalf("invalid frame error = %v", err)
			}
		})
	}
}

func TestUpdateRouteDoneConsistency(t *testing.T) {
	id := uint64(7)
	receipt := &updateReceiptWire{Operation: "updateToStage"}
	meta := &metadataSummaryWire{Format: "zip"}
	done := func(status string, receipt *updateReceiptWire, meta *metadataSummaryWire) *inboundFrame {
		s := status
		return &inboundFrame{kind: frameDone, done: &doneWire{Type: "done", ID: &id, Status: &s, UpdateReceipt: receipt, Metadata: meta}}
	}
	cases := []struct {
		name         string
		kind         string
		frame        *inboundFrame
		wantProtocol bool
	}{
		{"update ok with receipt", "updateToStage", done("ok", receipt, nil), false},
		{"update failed without receipt", "updateToStage", done("failed", nil, nil), false},
		{"update failed with receipt", "updateToStage", done("failed", receipt, nil), true},
		{"update ok without receipt", "updateToStage", done("ok", nil, nil), true},
		{"update ok with receipt and metadata", "updateToStage", done("ok", receipt, meta), true},
		{"metadata ok with summary", "itemMetadata", done("ok", nil, meta), false},
		{"metadata failed without summary", "itemMetadata", done("failed", nil, nil), false},
		{"metadata failed with summary", "itemMetadata", done("failed", nil, meta), true},
		{"metadata ok without summary", "itemMetadata", done("ok", nil, nil), true},
		{"inspect ok with receipt", "inspect", done("ok", receipt, nil), true},
		{"inspect ok with metadata", "inspect", done("ok", nil, meta), true},
		{"inspect ok plain", "inspect", done("ok", nil, nil), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ex := newExchange(tc.kind, id, false, "path")
			c := &Client{}
			c.ex.Store(ex)
			c.route(tc.frame)
			term := ex.terminal()
			if term == nil {
				t.Fatal("route produced no terminal result")
			}
			if tc.wantProtocol {
				if term.kind != termProtocol || !c.killed.Load() {
					t.Fatalf("protocol violation not enforced: terminal=%+v killed=%v", term, c.killed.Load())
				}
				if dead := c.getDead(); dead == nil || dead.Code != CodeEngineProtocol {
					t.Fatalf("dead error = %+v", dead)
				}
			} else if term.kind != termDone {
				t.Fatalf("valid done frame rejected: terminal=%+v dead=%+v", term, c.getDead())
			}
		})
	}
}

func TestUpdatePrompterRoles(t *testing.T) {
	var mu sync.Mutex
	calls := map[string]int{}
	inner := promptFunc(func(_ context.Context, p Prompt) (Secret, error) {
		mu.Lock()
		calls[p.Kind]++
		mu.Unlock()
		switch p.Kind {
		case updateSourcePasswordPrompt:
			return NewSecret([]byte("source-password")), nil
		case updateNewPasswordPrompt:
			return NewSecret([]byte("new-password")), nil
		}
		return Secret{}, errors.New("unexpected prompt kind " + p.Kind)
	})
	p := &updateRunPrompter{inner: inner, allowSource: true}
	ctx := context.Background()
	first, err := p.Password(ctx, Prompt{Kind: "password", Message: "source archive password"})
	if err != nil || string(first.box.read()) != "source-password" {
		t.Fatalf("generic password alias = %q, %v", string(first.box.read()), err)
	}
	second, err := p.Password(ctx, Prompt{Kind: updateSourcePasswordPrompt, Message: "source archive password"})
	if err != nil || string(second.box.read()) != "source-password" {
		t.Fatalf("cached source password = %q, %v", string(second.box.read()), err)
	}
	if calls[updateSourcePasswordPrompt] != 1 || calls["password"] != 0 {
		t.Fatalf("inner calls after cache = %v, want one sourcePassword and no generic password", calls)
	}
	if _, err := p.Password(ctx, Prompt{Kind: updateNewPasswordPrompt}); err == nil {
		t.Fatal("newPassword prompt allowed when only source is configured")
	}
	if _, err := p.Password(ctx, Prompt{Kind: "other"}); err == nil {
		t.Fatal("unknown prompt kind allowed")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := p.Password(canceled, Prompt{Kind: updateSourcePasswordPrompt}); err == nil {
		t.Fatal("canceled context accepted (including cached secrets)")
	}

	var newCalls []string
	bothInner := promptFunc(func(_ context.Context, pp Prompt) (Secret, error) {
		newCalls = append(newCalls, pp.Kind)
		switch pp.Kind {
		case updateSourcePasswordPrompt:
			return NewSecret([]byte("source-password")), nil
		case updateNewPasswordPrompt:
			return NewSecret([]byte("new-password")), nil
		}
		return Secret{}, errors.New("unexpected prompt kind")
	})
	both := &updateRunPrompter{inner: bothInner, allowSource: true, allowNew: true}
	src, err := both.Password(ctx, Prompt{Kind: updateSourcePasswordPrompt})
	if err != nil {
		t.Fatal(err)
	}
	nw, err := both.Password(ctx, Prompt{Kind: updateNewPasswordPrompt})
	if err != nil {
		t.Fatal(err)
	}
	if string(src.box.read()) != "source-password" || string(nw.box.read()) != "new-password" {
		t.Fatalf("source/new roles crossed: %q %q", string(src.box.read()), string(nw.box.read()))
	}
	if len(newCalls) != 2 || newCalls[0] != updateSourcePasswordPrompt || newCalls[1] != updateNewPasswordPrompt {
		t.Fatalf("role calls = %v", newCalls)
	}
	// Source and new credentials are cached in separate boxes and each role
	// never reuses the other role's answer.
	againNew, err := both.Password(ctx, Prompt{Kind: updateNewPasswordPrompt})
	if err != nil || string(againNew.box.read()) != "new-password" || len(newCalls) != 2 {
		t.Fatalf("new-password cache = %q calls=%v err=%v", string(againNew.box.read()), newCalls, err)
	}
	if p.newpw != nil {
		t.Fatal("source-only prompter populated a new password box")
	}
	both.wipe()
	if both.source != nil || both.newpw != nil || both.inner != nil {
		t.Fatalf("wipe left state: %+v", both)
	}
	if _, err := both.Password(ctx, Prompt{Kind: updateSourcePasswordPrompt}); err == nil {
		t.Fatal("password supplied after wipe")
	}
	// A nil inner still rejects rather than inventing a password.
	empty := &updateRunPrompter{allowSource: true}
	if _, err := empty.Password(ctx, Prompt{Kind: updateSourcePasswordPrompt}); err == nil {
		t.Fatal("nil inner prompt accepted")
	}
	plainCtx, none := withUpdateRunPrompter(ctx, true, false)
	if none != nil || plainCtx == nil {
		t.Fatal("withUpdateRunPrompter created a prompter without an inner one")
	}
	wrappedCtx, wrapped := withUpdateRunPrompter(WithPrompter(ctx, inner), true, false)
	if wrapped == nil || prompterFromContext(wrappedCtx) != wrapped {
		t.Fatal("withUpdateRunPrompter did not inject the role prompter")
	}
}

func TestWorkerUpdateErrorMapping(t *testing.T) {
	c := &Client{}
	mappings := map[string]ErrorCode{
		"invalidRequest":     CodeInvalidRequest,
		"sourceChanged":      CodeSourceChanged,
		"inputChanged":       CodePlanStale,
		"unsupported":        CodeUnsupported,
		"invalidApprovedMap": CodeInvalidApprovedMap,
		"stageUnavailable":   CodeStageUnavailable,
		"engineUnavailable":  CodeEngineUnavailable,
		"quotaExceeded":      CodeQuotaExceeded,
		"io":                 CodeIO,
	}
	for code, want := range mappings {
		w := &errorWire{Code: &code, Message: "worker detail"}
		got := c.workerFrameError(w, "updateToStage", "/abs/a.zip")
		if got.Code != want {
			t.Fatalf("worker error %q = %s, want %s", code, got.Code, want)
		}
		if got.WorkerCode != code {
			t.Fatalf("worker error %q WorkerCode = %q", code, got.WorkerCode)
		}
	}
	unknown := "futureError"
	got := c.workerFrameError(&errorWire{Code: &unknown, Message: "x"}, "updateToStage", "/abs/a.zip")
	if got.Code != CodeEngineProtocol || got.WorkerCode != "" {
		t.Fatalf("unknown worker error = %+v", got)
	}
	statusCases := []struct {
		status   RawStatus
		answered bool
		want     ErrorCode
	}{
		{RawCancelled, false, CodeCancelled},
		{RawWrongPassword, false, CodeWrongPassword},
		{RawNotAnArchive, false, CodeNotAnArchive},
		{RawUnsupported, false, CodeUnsupported},
		{RawOutOfMemory, false, CodeOutOfMemory},
		{RawIO, false, CodeIO},
		{RawFailed, false, CodeCorrupt},
		{RawFailed, true, CodeWrongPasswordUnknown},
		{RawStatus("future"), false, CodeEngineProtocol},
	}
	for _, tc := range statusCases {
		e := c.statusError(tc.status, "worker detail", "updateToStage", "/abs/a.zip", tc.answered)
		if e == nil || e.Code != tc.want {
			t.Fatalf("status %q (answered=%v) = %+v, want %s", tc.status, tc.answered, e, tc.want)
		}
	}
	if e := c.statusError(RawOK, "", "updateToStage", "/abs/a.zip", false); e != nil {
		t.Fatalf("ok status mapped to error: %+v", e)
	}
}

func TestUpdateFeatureAdvertisements(t *testing.T) {
	if !supportsUpdateToStageFeature([]string{"stageLimits", "updateToStage"}) {
		t.Fatal("updateToStage feature not detected")
	}
	if !supportsItemMetadataFeature([]string{"itemMetadata"}) {
		t.Fatal("itemMetadata feature not detected")
	}
	for _, features := range [][]string{nil, {"stageLimits"}, {"updateToStageX"}, {"itemMetadataX"}} {
		if supportsUpdateToStageFeature(features) {
			t.Fatalf("updateToStage falsely advertised by %v", features)
		}
		if supportsItemMetadataFeature(features) {
			t.Fatalf("itemMetadata falsely advertised by %v", features)
		}
	}
}

func TestUpdateClientFeatureGating(t *testing.T) {
	env := newWriteEnv(t)
	c := env.start(t)
	limits := &resourcebudget.ListingLimits{MaxEntries: 10, MaxBytes: 1 << 20}
	srcPath := filepath.Join(t.TempDir(), "a.zip")
	if err := os.WriteFile(srcPath, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	src, err := NewFileSource(srcPath)
	if err != nil {
		t.Fatal(err)
	}
	c.updateToStage = false
	_, uerr := c.UpdateToStage(shortCtx(t), UpdateToStageInput{
		StageIdentifier: env.stage.Identity(), Archive: "a.zip", Source: srcPath, Format: archive.FormatZip,
		SourceFingerprint: UpdateFingerprint{Size: 1, MTimeNano: 1, HeaderSHA256: strings.Repeat("a", 64)},
		Limits:            &StageLimits{TotalBytes: 100, PerFileBytes: 0},
	}, nil)
	if code, _ := ErrorCodeOf(uerr); code != CodeUnsupported {
		t.Fatalf("update without advertised feature = %v (code %s)", uerr, code)
	}
	c.itemMetadata = false
	if _, merr := c.ItemMetadata(shortCtx(t), src, limits); merr == nil {
		t.Fatal("itemMetadata without advertised feature succeeded")
	} else if code, _ := ErrorCodeOf(merr); code != CodeUnsupported {
		t.Fatalf("itemMetadata without advertised feature code = %s (%v)", code, merr)
	}
}
func openUpdateEngine(t *testing.T, policy *resourcebudget.Policy) *Engine {
	t.Helper()
	bin, moduleDir := publishWorkerPaths(t)
	e, err := OpenEngine(shortCtx(t), EngineOptions{WorkerPath: bin, ModuleDir: moduleDir, Gates: testUpdateGates(), RunPolicy: policy})
	if err != nil {
		t.Fatalf("OpenEngine: %v", err)
	}
	t.Cleanup(func() { _ = e.Close() })
	if e.client == nil || !e.client.updateToStage || !e.client.itemMetadata || !e.stageLimits {
		t.Skip("worker runtime does not advertise updateToStage, itemMetadata and stageLimits")
	}
	return e
}

func updateFileSHA256(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func updateDefaultSource(t *testing.T, root string) string {
	t.Helper()
	src := filepath.Join(root, "src")
	updateWriteFile(t, filepath.Join(src, "a.txt"), []byte("alpha original"))
	updateWriteFile(t, filepath.Join(src, "dir", "b.txt"), []byte("bravo original"))
	return src
}

func updateMakeArchive(t *testing.T, format archive.Format, src, target, name string, sources ...string) string {
	t.Helper()
	switches := []string{"-tzip", "-mx=5"}
	if format == archive.Format7z {
		switches = []string{"-m0=LZMA2", "-mx=5"}
	}
	return publishOracleArchive(t, target, src, name, switches, sources...)
}

func updateFixtureWithSources(t *testing.T, format archive.Format, sources ...string) (root, src, target, arc string) {
	t.Helper()
	root = t.TempDir()
	src = updateDefaultSource(t, root)
	target = filepath.Join(root, "target")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	name := "old.zip"
	if format == archive.Format7z {
		name = "old.7z"
	}
	arc = updateMakeArchive(t, format, src, target, name, sources...)
	return root, src, target, arc
}

func updateFixture(t *testing.T, format archive.Format) (root, src, target, arc string) {
	t.Helper()
	return updateFixtureWithSources(t, format, "a.txt", "dir")
}

func updateNewInput(t *testing.T, root, archivePath, data string, mt time.Time) string {
	t.Helper()
	p := filepath.Join(root, "inputs", archivePath)
	updateWriteFile(t, p, []byte(data))
	if err := os.Chtimes(p, mt, mt); err != nil {
		t.Fatal(err)
	}
	return p
}

func updateListingPaths(t *testing.T, archivePath, password string) map[string]bool {
	t.Helper()
	out := writeOracleListing(t, archivePath, password)
	paths := make(map[string]bool)
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "Path = ") {
			p := strings.TrimPrefix(line, "Path = ")
			if p != archivePath {
				paths[p] = true
			}
		}
	}
	return paths
}

func updateAssertPaths(t *testing.T, archivePath, password string, present, absent []string) {
	t.Helper()
	got := updateListingPaths(t, archivePath, password)
	for _, p := range present {
		if !got[p] {
			t.Fatalf("archive %s is missing %q; paths=%v", filepath.Base(archivePath), p, got)
		}
	}
	for _, p := range absent {
		if got[p] {
			t.Fatalf("archive %s unexpectedly contains %q; paths=%v", filepath.Base(archivePath), p, got)
		}
	}
}

func updateExtractFile(t *testing.T, archivePath, password, name string) string {
	t.Helper()
	args := []string{"x", "-so"}
	if password != "" {
		args = append(args, "-p"+password)
	}
	args = append(args, archivePath, name)
	out, err := exec.Command(oracle7zz(t), args...).Output()
	if err != nil {
		t.Fatalf("oracle extract %s from %s: %v", name, filepath.Base(archivePath), err)
	}
	return string(out)
}

func updateRawIndex(t *testing.T, e *Engine, archivePath, path string) uint32 {
	t.Helper()
	src, err := NewFileSource(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	raw, eerr := e.client.inspectRawLimited(shortCtx(t), src, e.listingLimits())
	if eerr != nil {
		t.Fatalf("inspectRawLimited: %v", eerr)
	}
	for _, item := range raw.Items {
		if item.Path == path {
			return item.Index
		}
	}
	t.Fatalf("path %q not in raw listing of %s", path, filepath.Base(archivePath))
	return 0
}

func updateRunRequest(t *testing.T, e *Engine, archivePath, target string, update *archive.UpdateRequest) archive.RunResult {
	t.Helper()
	ref := publishRef(t, archivePath)
	plan, err := e.Plan(shortCtx(t), archive.Request{
		Operation: archive.OperationModify, Archive: &ref, TargetDir: target,
		Overwrite: archive.OverwriteReplace, Update: update,
	})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	res, err := e.Run(shortCtx(t), plan, archive.RunOptions{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	return res
}

func updateAssertCompleted(t *testing.T, res archive.RunResult, files, dirs int, final, target string) {
	t.Helper()
	if res.Status != archive.RunCompleted || res.Files != files || res.Directories != dirs || len(res.Failures) != 0 || len(res.Artifacts) != 1 || res.Artifacts[0] != final {
		t.Fatalf("result = %+v, want completed files=%d dirs=%d artifact=%s", res, files, dirs, final)
	}
	info, err := os.Stat(final)
	if err != nil {
		t.Fatalf("published archive: %v", err)
	}
	if info.Size() <= 0 || info.Size() != res.Bytes {
		t.Fatalf("published size = %d, result bytes = %d", info.Size(), res.Bytes)
	}
	publishAssertNoStaging(t, target)
	entries, err := os.ReadDir(target)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != filepath.Base(final) {
		t.Fatalf("target entries = %v, want only %s", entries, filepath.Base(final))
	}
}

func TestUpdateRealWorkerFormatsAndModes(t *testing.T) {
	oracle7zz(t)
	e := openUpdateEngine(t, nil)
	future := time.Now().Add(10 * time.Second)
	oldTime := time.Now().Add(-24 * time.Hour)

	t.Run("7z add and replace", func(t *testing.T) {
		root, _, target, arc := updateFixture(t, archive.Format7z)
		newA := updateNewInput(t, root, "a.txt", "alpha updated content", future)
		newC := updateNewInput(t, root, "c.txt", "charlie new", future)
		res := updateRunRequest(t, e, arc, target, &archive.UpdateRequest{Mode: archive.UpdateAddAndReplace,
			Inputs: []archive.UpdateInput{{Source: newA, Path: "a.txt"}, {Source: newC, Path: "c.txt"}}})
		updateAssertCompleted(t, res, 3, 1, arc, target)
		updateAssertPaths(t, arc, "", []string{"a.txt", "c.txt", "dir", "dir/b.txt"}, nil)
		if got := updateExtractFile(t, arc, "", "a.txt"); got != "alpha updated content" {
			t.Fatalf("a.txt = %q", got)
		}
		if got := updateExtractFile(t, arc, "", "c.txt"); got != "charlie new" {
			t.Fatalf("c.txt = %q", got)
		}
		if got := updateExtractFile(t, arc, "", "dir/b.txt"); got != "bravo original" {
			t.Fatalf("dir/b.txt = %q", got)
		}
	})

	t.Run("zip add and replace", func(t *testing.T) {
		root, _, target, arc := updateFixture(t, archive.FormatZip)
		newA := updateNewInput(t, root, "a.txt", "alpha updated content", future)
		newC := updateNewInput(t, root, "c.txt", "charlie new", future)
		res := updateRunRequest(t, e, arc, target, &archive.UpdateRequest{Mode: archive.UpdateAddAndReplace,
			Inputs: []archive.UpdateInput{{Source: newA, Path: "a.txt"}, {Source: newC, Path: "c.txt"}}})
		updateAssertCompleted(t, res, 3, 1, arc, target)
		updateAssertPaths(t, arc, "", []string{"a.txt", "c.txt", "dir", "dir/b.txt"}, nil)
		if got := updateExtractFile(t, arc, "", "a.txt"); got != "alpha updated content" {
			t.Fatalf("a.txt = %q", got)
		}
		if got := updateExtractFile(t, arc, "", "c.txt"); got != "charlie new" {
			t.Fatalf("c.txt = %q", got)
		}
	})

	t.Run("zip update existing", func(t *testing.T) {
		root, _, target, arc := updateFixture(t, archive.FormatZip)
		newA := updateNewInput(t, root, "a.txt", "alpha updated content", future)
		res := updateRunRequest(t, e, arc, target, &archive.UpdateRequest{Mode: archive.UpdateUpdateAndAdd,
			Inputs: []archive.UpdateInput{{Source: newA, Path: "a.txt"}}})
		updateAssertCompleted(t, res, 2, 1, arc, target)
		updateAssertPaths(t, arc, "", []string{"a.txt", "dir", "dir/b.txt"}, nil)
		if got := updateExtractFile(t, arc, "", "a.txt"); got != "alpha updated content" {
			t.Fatalf("a.txt = %q", got)
		}
		if got := updateExtractFile(t, arc, "", "dir/b.txt"); got != "bravo original" {
			t.Fatalf("dir/b.txt = %q", got)
		}
	})

	t.Run("zip freshen ignores older and new", func(t *testing.T) {
		root, _, target, arc := updateFixture(t, archive.FormatZip)
		newA := updateNewInput(t, root, "a.txt", "alpha should be ignored", oldTime)
		newC := updateNewInput(t, root, "c.txt", "charlie should be ignored", future)
		res := updateRunRequest(t, e, arc, target, &archive.UpdateRequest{Mode: archive.UpdateFreshen,
			Inputs: []archive.UpdateInput{{Source: newA, Path: "a.txt"}, {Source: newC, Path: "c.txt"}}})
		updateAssertCompleted(t, res, 2, 1, arc, target)
		updateAssertPaths(t, arc, "", []string{"a.txt", "dir", "dir/b.txt"}, []string{"c.txt"})
		if got := updateExtractFile(t, arc, "", "a.txt"); got != "alpha original" {
			t.Fatalf("a.txt = %q", got)
		}
	})

	t.Run("zip synchronize directory scope", func(t *testing.T) {
		root, _, target, arc := updateFixture(t, archive.FormatZip)
		syncDir := filepath.Join(root, "inputs", "dir")
		updateWriteFile(t, filepath.Join(syncDir, "c.txt"), []byte("charlie synced"))
		if err := os.Chtimes(filepath.Join(syncDir, "c.txt"), future, future); err != nil {
			t.Fatal(err)
		}
		res := updateRunRequest(t, e, arc, target, &archive.UpdateRequest{Mode: archive.UpdateSynchronize,
			Inputs: []archive.UpdateInput{{Source: syncDir, Path: "dir"}}})
		updateAssertCompleted(t, res, 2, 1, arc, target)
		updateAssertPaths(t, arc, "", []string{"a.txt", "dir", "dir/c.txt"}, []string{"dir/b.txt"})
		if got := updateExtractFile(t, arc, "", "dir/c.txt"); got != "charlie synced" {
			t.Fatalf("dir/c.txt = %q", got)
		}
		if got := updateExtractFile(t, arc, "", "a.txt"); got != "alpha original" {
			t.Fatalf("a.txt = %q", got)
		}
	})

	t.Run("zip delete and rename", func(t *testing.T) {
		_, _, target, arc := updateFixture(t, archive.FormatZip)
		idxA := updateRawIndex(t, e, arc, "a.txt")
		idxB := updateRawIndex(t, e, arc, "dir/b.txt")
		res := updateRunRequest(t, e, arc, target, &archive.UpdateRequest{
			DeleteIndices: []uint32{idxB}, Renames: []archive.UpdateRename{{Index: idxA, Path: "z.txt"}},
		})
		updateAssertCompleted(t, res, 1, 1, arc, target)
		updateAssertPaths(t, arc, "", []string{"z.txt", "dir"}, []string{"a.txt", "dir/b.txt"})
		if got := updateExtractFile(t, arc, "", "z.txt"); got != "alpha original" {
			t.Fatalf("z.txt = %q", got)
		}
	})

	t.Run("zip delete directory cascades", func(t *testing.T) {
		_, _, target, arc := updateFixture(t, archive.FormatZip)
		idxDir := updateRawIndex(t, e, arc, "dir")
		res := updateRunRequest(t, e, arc, target, &archive.UpdateRequest{DeleteIndices: []uint32{idxDir}})
		updateAssertCompleted(t, res, 1, 0, arc, target)
		updateAssertPaths(t, arc, "", []string{"a.txt"}, []string{"dir", "dir/b.txt"})
	})

	t.Run("zip rename directory cascades", func(t *testing.T) {
		_, _, target, arc := updateFixture(t, archive.FormatZip)
		idxDir := updateRawIndex(t, e, arc, "dir")
		res := updateRunRequest(t, e, arc, target, &archive.UpdateRequest{Renames: []archive.UpdateRename{{Index: idxDir, Path: "newdir"}}})
		updateAssertCompleted(t, res, 2, 1, arc, target)
		updateAssertPaths(t, arc, "", []string{"a.txt", "newdir", "newdir/b.txt"}, []string{"dir", "dir/b.txt"})
		if got := updateExtractFile(t, arc, "", "newdir/b.txt"); got != "bravo original" {
			t.Fatalf("newdir/b.txt = %q", got)
		}
	})

	t.Run("zip comment only", func(t *testing.T) {
		_, _, target, arc := updateFixture(t, archive.FormatZip)
		idxA := updateRawIndex(t, e, arc, "a.txt")
		res := updateRunRequest(t, e, arc, target, &archive.UpdateRequest{Comments: []archive.UpdateComment{{Index: idxA, Comment: "hello comment"}}})
		updateAssertCompleted(t, res, 2, 1, arc, target)
		updateAssertPaths(t, arc, "", []string{"a.txt", "dir", "dir/b.txt"}, nil)
		listing := writeOracleListing(t, arc, "")
		if got := strings.Count(listing, "Comment = hello comment"); got != 1 {
			t.Fatalf("item comment count = %d, want 1\n%s", got, listing)
		}
		if got := updateExtractFile(t, arc, "", "a.txt"); got != "alpha original" {
			t.Fatalf("a.txt = %q", got)
		}
	})

	t.Run("zip implicit parent directories", func(t *testing.T) {
		root, _, target, arc := updateFixtureWithSources(t, archive.FormatZip, "a.txt", "dir/b.txt")
		newC := updateNewInput(t, root, "c.txt", "charlie new", future)
		res := updateRunRequest(t, e, arc, target, &archive.UpdateRequest{Mode: archive.UpdateAddAndReplace,
			Inputs: []archive.UpdateInput{{Source: newC, Path: "c.txt"}}})
		updateAssertCompleted(t, res, 3, 0, arc, target)
		updateAssertPaths(t, arc, "", []string{"a.txt", "c.txt", "dir/b.txt"}, []string{"dir"})
		if got := updateExtractFile(t, arc, "", "c.txt"); got != "charlie new" {
			t.Fatalf("c.txt = %q", got)
		}
	})

	t.Run("zip rename into implicit new parent", func(t *testing.T) {
		_, _, target, arc := updateFixtureWithSources(t, archive.FormatZip, "a.txt", "dir/b.txt")
		idxB := updateRawIndex(t, e, arc, "dir/b.txt")
		res := updateRunRequest(t, e, arc, target, &archive.UpdateRequest{Renames: []archive.UpdateRename{{Index: idxB, Path: "y/b.txt"}}})
		updateAssertCompleted(t, res, 2, 0, arc, target)
		updateAssertPaths(t, arc, "", []string{"a.txt", "y/b.txt"}, []string{"dir", "y"})
		if got := updateExtractFile(t, arc, "", "y/b.txt"); got != "bravo original" {
			t.Fatalf("y/b.txt = %q", got)
		}
	})

	t.Run("zip delete all produces empty archive", func(t *testing.T) {
		_, _, target, arc := updateFixtureWithSources(t, archive.FormatZip, "a.txt")
		idxA := updateRawIndex(t, e, arc, "a.txt")
		res := updateRunRequest(t, e, arc, target, &archive.UpdateRequest{DeleteIndices: []uint32{idxA}})
		updateAssertCompleted(t, res, 0, 0, arc, target)
		if got := updateListingPaths(t, arc, ""); len(got) != 0 {
			t.Fatalf("empty archive still lists entries: %v", got)
		}
	})
}
func updatePasswordPrompter(password string, kinds *[]string) promptFunc {
	var mu sync.Mutex
	return func(_ context.Context, p Prompt) (Secret, error) {
		mu.Lock()
		*kinds = append(*kinds, p.Kind)
		mu.Unlock()
		return NewSecret([]byte(password)), nil
	}
}

func updateEncryptedFixture(t *testing.T, format archive.Format, password string) (root, target, arc string) {
	t.Helper()
	root = t.TempDir()
	src := updateDefaultSource(t, root)
	target = filepath.Join(root, "target")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if format == archive.Format7z {
		arc = publishOracleArchive(t, target, src, "enc.7z", []string{"-m0=LZMA2", "-mx=5", "-p" + password, "-mhe=on"}, "a.txt", "dir")
	} else {
		arc = publishOracleArchive(t, target, src, "enc.zip", []string{"-tzip", "-mx=5", "-mem=AES256", "-p" + password}, "a.txt", "dir")
	}
	return root, target, arc
}

func TestUpdateRealWorkerEncrypted(t *testing.T) {
	oracle7zz(t)
	e := openUpdateEngine(t, nil)
	const password = "Update-Secret-77!\"x"
	future := time.Now().Add(10 * time.Second)

	for _, format := range []archive.Format{archive.FormatZip, archive.Format7z} {
		name := "zip-aes256"
		if format == archive.Format7z {
			name = "7z-header-aes"
		}
		t.Run(name, func(t *testing.T) {
			root, target, arc := updateEncryptedFixture(t, format, password)
			newC := updateNewInput(t, root, "c.txt", "charlie new", future)
			ref := publishRef(t, arc)
			req := archive.Request{Operation: archive.OperationModify, Archive: &ref, TargetDir: target, Overwrite: archive.OverwriteReplace,
				Update: &archive.UpdateRequest{Mode: archive.UpdateAddAndReplace, Inputs: []archive.UpdateInput{{Source: newC, Path: "c.txt"}}}}
			ctx := shortCtx(t)
			var planKinds []string
			plan, err := e.Plan(WithPrompter(ctx, updatePasswordPrompter(password, &planKinds)), req)
			if err != nil {
				t.Fatalf("Plan: %v (prompts=%v)", err, planKinds)
			}
			if plan.Update == nil || !plan.Update.SourceEncrypted {
				t.Fatalf("plan did not pin SourceEncrypted: %+v", plan.Update)
			}
			if raw := plannerPlanJSON(t, plan); strings.Contains(raw, password) || strings.Contains(strings.ToLower(raw), "password") {
				t.Fatalf("plan JSON leaked credential material: %s", raw)
			}
			var runKinds []string
			res, err := e.Run(WithPrompter(ctx, updatePasswordPrompter(password, &runKinds)), plan, archive.RunOptions{})
			if err != nil {
				t.Fatalf("Run: %v (prompts=%v)", err, runKinds)
			}
			updateAssertCompleted(t, res, 3, 1, arc, target)
			if len(runKinds) != 1 || runKinds[0] != updateSourcePasswordPrompt {
				t.Fatalf("run prompts = %v, want one sourcePassword", runKinds)
			}
			for _, k := range planKinds {
				if k == updateNewPasswordPrompt {
					t.Fatalf("plan prompted for a new password: %v", planKinds)
				}
			}
			updateAssertPaths(t, arc, password, []string{"a.txt", "c.txt", "dir", "dir/b.txt"}, nil)
			if got := updateExtractFile(t, arc, password, "c.txt"); got != "charlie new" {
				t.Fatalf("c.txt = %q", got)
			}
			if got := updateExtractFile(t, arc, password, "dir/b.txt"); got != "bravo original" {
				t.Fatalf("dir/b.txt = %q", got)
			}
		})
	}

	t.Run("7z data-only AES without header encryption", func(t *testing.T) {
		root := t.TempDir()
		src := updateDefaultSource(t, root)
		target := filepath.Join(root, "target")
		if err := os.MkdirAll(target, 0o755); err != nil {
			t.Fatal(err)
		}
		arc := publishOracleArchive(t, target, src, "data-enc.7z", []string{"-m0=LZMA2", "-mx=5", "-p" + password}, "a.txt", "dir")
		newC := updateNewInput(t, root, "c.txt", "charlie new", future)
		ref := publishRef(t, arc)
		req := archive.Request{Operation: archive.OperationModify, Archive: &ref, TargetDir: target, Overwrite: archive.OverwriteReplace,
			Update: &archive.UpdateRequest{Mode: archive.UpdateAddAndReplace, Inputs: []archive.UpdateInput{{Source: newC, Path: "c.txt"}}}}
		ctx := shortCtx(t)
		var planKinds []string
		plan, err := e.Plan(WithPrompter(ctx, updatePasswordPrompter(password, &planKinds)), req)
		if err != nil {
			t.Fatalf("Plan: %v (prompts=%v)", err, planKinds)
		}
		// Data-only AES leaves the header and metadata readable without a
		// prompt; SourceEncrypted must still be true (from the raw item flags).
		if plan.Update == nil || !plan.Update.SourceEncrypted {
			t.Fatalf("data-only encrypted 7z not pinned encrypted (prompts=%v): %+v", planKinds, plan.Update)
		}
		var runKinds []string
		res, err := e.Run(WithPrompter(ctx, updatePasswordPrompter(password, &runKinds)), plan, archive.RunOptions{})
		if err != nil {
			t.Fatalf("Run: %v (prompts=%v)", err, runKinds)
		}
		updateAssertCompleted(t, res, 3, 1, arc, target)
		if len(runKinds) != 1 || runKinds[0] != updateSourcePasswordPrompt {
			t.Fatalf("run prompts = %v, want one sourcePassword", runKinds)
		}
		if got := updateExtractFile(t, arc, password, "c.txt"); got != "charlie new" {
			t.Fatalf("c.txt = %q", got)
		}
	})

	t.Run("zip wrong and missing password", func(t *testing.T) {
		root, target, arc := updateEncryptedFixture(t, archive.FormatZip, password)
		newC := updateNewInput(t, root, "c.txt", "charlie new", future)
		ref := publishRef(t, arc)
		req := archive.Request{Operation: archive.OperationModify, Archive: &ref, TargetDir: target, Overwrite: archive.OverwriteReplace,
			Update: &archive.UpdateRequest{Mode: archive.UpdateAddAndReplace, Inputs: []archive.UpdateInput{{Source: newC, Path: "c.txt"}}}}
		ctx := shortCtx(t)
		plan, err := e.Plan(WithPrompter(ctx, updatePasswordPrompter(password, new([]string))), req)
		if err != nil {
			t.Fatalf("Plan with correct password: %v", err)
		}
		before := updateFileSHA256(t, arc)
		var wrongKinds []string
		_, rerr := e.Run(WithPrompter(ctx, updatePasswordPrompter("wrong-password", &wrongKinds)), plan, archive.RunOptions{})
		if code, _ := ErrorCodeOf(rerr); code != CodeWrongPassword {
			t.Fatalf("wrong password = %v (code %s), want WrongPassword", rerr, code)
		}
		if updateFileSHA256(t, arc) != before {
			t.Fatal("wrong password modified the archive")
		}
		updateAssertOnlyArchive(t, target, filepath.Base(arc))
		// The correct plan is reusable; missing prompter fails before commit.
		_, nerr := e.Run(ctx, plan, archive.RunOptions{})
		if code, _ := ErrorCodeOf(nerr); code != CodePasswordRequired {
			t.Fatalf("missing prompter = %v (code %s), want PasswordRequired", nerr, code)
		}
		if nerr != nil && strings.Contains(nerr.Error(), "mygozip-update-old-") {
			t.Fatalf("missing-prompter error leaked the private snapshot path: %v", nerr)
		}
		if updateFileSHA256(t, arc) != before {
			t.Fatal("missing prompter modified the archive")
		}
		updateAssertOnlyArchive(t, target, filepath.Base(arc))
		// A header-encrypted 7z cannot even be planned without a password.
		root7, target7, arc7 := updateEncryptedFixture(t, archive.Format7z, password)
		_ = root7
		ref7 := publishRef(t, arc7)
		_, perr := e.Plan(ctx, archive.Request{Operation: archive.OperationModify, Archive: &ref7, TargetDir: target7,
			Overwrite: archive.OverwriteReplace, Update: &archive.UpdateRequest{Mode: archive.UpdateAddAndReplace,
				Inputs: []archive.UpdateInput{{Source: newC, Path: "c.txt"}}}})
		if code, _ := ErrorCodeOf(perr); code != CodePasswordRequired {
			t.Fatalf("header-encrypted plan without prompter = %v (code %s), want PasswordRequired", perr, code)
		}
		updateAssertOnlyArchive(t, target7, filepath.Base(arc7))
	})
}

func updateAssertOnlyArchive(t *testing.T, target, name string) {
	t.Helper()
	publishAssertNoStaging(t, target)
	entries, err := os.ReadDir(target)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != name {
		t.Fatalf("target entries = %v, want only %s", entries, name)
	}
}

func TestUpdateRealWorkerTimeParity(t *testing.T) {
	oracle7zz(t)
	e := openUpdateEngine(t, nil)
	base7 := time.Date(2020, 1, 2, 3, 4, 5, 123456700, time.UTC)
	t.Run("7z 100ns precision", func(t *testing.T) {
		cases := []struct {
			name    string
			delta   time.Duration
			wantNew bool
		}{
			{"plus1ns", time.Nanosecond, false},
			{"plus99ns", 99 * time.Nanosecond, false},
			{"plus100ns", 100 * time.Nanosecond, true},
			{"minus100ns", -100 * time.Nanosecond, false},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				sub := t.TempDir()
				src := filepath.Join(sub, "src")
				updateWriteFile(t, filepath.Join(src, "a.txt"), []byte("AAAA"))
				oldTime := base7
				if err := os.Chtimes(filepath.Join(src, "a.txt"), oldTime, oldTime); err != nil {
					t.Fatal(err)
				}
				target := filepath.Join(sub, "target")
				if err := os.MkdirAll(target, 0o755); err != nil {
					t.Fatal(err)
				}
				arc := updateMakeArchive(t, archive.Format7z, src, target, "t.7z", "a.txt")
				in := filepath.Join(sub, "a.txt")
				updateWriteFile(t, in, []byte("BBBB"))
				mt := oldTime.Add(tc.delta)
				if err := os.Chtimes(in, mt, mt); err != nil {
					t.Fatal(err)
				}
				updateRunRequest(t, e, arc, target, &archive.UpdateRequest{Mode: archive.UpdateUpdateAndAdd,
					Inputs: []archive.UpdateInput{{Source: in, Path: "a.txt"}}})
				got := updateExtractFile(t, arc, "", "a.txt")
				if (got == "BBBB") != tc.wantNew {
					t.Fatalf("content = %q, wantNew=%v (delta=%v)", got, tc.wantNew, tc.delta)
				}
			})
		}
	})

	t.Run("zip DOS 2s buckets", func(t *testing.T) {
		py, err := exec.LookPath("python3")
		if err != nil {
			t.Skip("python3 is required to create a DOS-only ZIP fixture")
		}
		baseDOS := time.Date(2020, 1, 2, 3, 4, 6, 0, time.Local)
		cases := []struct {
			name    string
			delta   time.Duration
			wantNew bool
		}{
			{"same", 0, false},
			{"minus1s", -1 * time.Second, false},
			{"minus500ms", -500 * time.Millisecond, false},
			{"plus100ms", 100 * time.Millisecond, true},
			{"plus500ms", 500 * time.Millisecond, true},
			{"plus1s", 1 * time.Second, true},
			{"plus2s", 2 * time.Second, true},
			{"minus2s", -2 * time.Second, false},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				sub := t.TempDir()
				target := filepath.Join(sub, "target")
				if err := os.MkdirAll(target, 0o755); err != nil {
					t.Fatal(err)
				}
				arc := filepath.Join(target, "t.zip")
				script := "import zipfile,sys\nzi=zipfile.ZipInfo('a.txt', date_time=(2020,1,2,3,4,6))\nzi.compress_type=zipfile.ZIP_STORED\nz=zipfile.ZipFile(sys.argv[1],'w')\nz.writestr(zi,'AAAA')\nz.close()\n"
				if out, err := exec.Command(py, "-c", script, arc).CombinedOutput(); err != nil {
					t.Fatalf("python zip: %v %s", err, out)
				}
				in := filepath.Join(sub, "a.txt")
				updateWriteFile(t, in, []byte("BBBB"))
				mt := baseDOS.Add(tc.delta)
				if err := os.Chtimes(in, mt, mt); err != nil {
					t.Fatal(err)
				}
				updateRunRequest(t, e, arc, target, &archive.UpdateRequest{Mode: archive.UpdateUpdateAndAdd,
					Inputs: []archive.UpdateInput{{Source: in, Path: "a.txt"}}})
				got := updateExtractFile(t, arc, "", "a.txt")
				if (got == "BBBB") != tc.wantNew {
					t.Fatalf("content = %q, wantNew=%v (delta=%v)", got, tc.wantNew, tc.delta)
				}
			})
		}
	})
}

func TestUpdateRealWorkerTamperAndStale(t *testing.T) {
	oracle7zz(t)
	e := openUpdateEngine(t, nil)
	future := time.Now().Add(10 * time.Second)
	makeBig := func(t *testing.T) (root, src, target, arc string) {
		t.Helper()
		root = t.TempDir()
		src = filepath.Join(root, "src")
		updateWriteFile(t, filepath.Join(src, "big.bin"), []byte(strings.Repeat("Q", 200<<10)))
		target = filepath.Join(root, "target")
		if err := os.MkdirAll(target, 0o755); err != nil {
			t.Fatal(err)
		}
		arc = publishOracleArchive(t, target, src, "big.zip", []string{"-tzip", "-mx=0"}, "big.bin")
		return root, src, target, arc
	}
	planFor := func(t *testing.T, root, target, arc, inputPath string) archive.OperationPlan {
		t.Helper()
		ref := publishRef(t, arc)
		plan, err := e.Plan(shortCtx(t), archive.Request{Operation: archive.OperationModify, Archive: &ref, TargetDir: target,
			Overwrite: archive.OverwriteReplace, Update: &archive.UpdateRequest{Mode: archive.UpdateAddAndReplace,
				Inputs: []archive.UpdateInput{{Source: inputPath, Path: "c.txt"}}}})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		if !strings.HasPrefix(plan.Update.SourceSHA256, "") || plan.Update.SourceSHA256 == "" {
			t.Fatal("plan has no full source SHA-256")
		}
		return plan
	}
	runStale := func(t *testing.T, plan archive.OperationPlan, arc, before string) {
		t.Helper()
		_, err := e.Run(shortCtx(t), plan, archive.RunOptions{})
		if code, _ := ErrorCodeOf(err); code != CodePlanStale {
			t.Fatalf("tampered run = %v (code %s), want PlanStale", err, code)
		}
		if err != nil && strings.Contains(err.Error(), "mygozip-update-old-") {
			t.Fatalf("stale error leaked private snapshot path: %v", err)
		}
		if got := updateFileSHA256(t, arc); got != before {
			t.Fatal("stale run changed the target archive bytes")
		}
	}

	t.Run("tamper beyond 64KiB with restored mtime", func(t *testing.T) {
		root, _, target, arc := makeBig(t)
		input := updateNewInput(t, root, "c.txt", "charlie new", future)
		plan := planFor(t, root, target, arc, input)
		info, err := os.Stat(arc)
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(arc)
		if err != nil {
			t.Fatal(err)
		}
		offset := 70 << 10
		if len(data) <= offset {
			t.Fatalf("fixture archive too small: %d", len(data))
		}
		data[offset] ^= 0xff
		if err := os.WriteFile(arc, data, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(arc, info.ModTime(), info.ModTime()); err != nil {
			t.Fatal(err)
		}
		tampered := updateFileSHA256(t, arc)
		runStale(t, plan, arc, tampered)
		updateAssertOnlyArchive(t, target, filepath.Base(arc))
	})

	t.Run("tamper inside header", func(t *testing.T) {
		root, _, target, arc := makeBig(t)
		input := updateNewInput(t, root, "c.txt", "charlie new", future)
		plan := planFor(t, root, target, arc, input)
		info, err := os.Stat(arc)
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(arc)
		if err != nil {
			t.Fatal(err)
		}
		data[0] ^= 0xff
		if err := os.WriteFile(arc, data, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(arc, info.ModTime(), info.ModTime()); err != nil {
			t.Fatal(err)
		}
		tampered := updateFileSHA256(t, arc)
		runStale(t, plan, arc, tampered)
		updateAssertOnlyArchive(t, target, filepath.Base(arc))
	})

	t.Run("target identity replaced after plan", func(t *testing.T) {
		root, _, target, arc := makeBig(t)
		input := updateNewInput(t, root, "c.txt", "charlie new", future)
		plan := planFor(t, root, target, arc, input)
		// Build a different valid archive and atomically replace the target
		// path so the file identity differs from the plan.
		otherDir := filepath.Join(root, "other")
		if err := os.MkdirAll(otherDir, 0o755); err != nil {
			t.Fatal(err)
		}
		replSrc := filepath.Join(root, "replsrc")
		updateWriteFile(t, filepath.Join(replSrc, "x.txt"), []byte("replacement"))
		repl := publishOracleArchive(t, otherDir, replSrc, "repl.zip", []string{"-tzip", "-mx=5"}, "x.txt")
		if err := os.Rename(repl, arc); err != nil {
			t.Fatal(err)
		}
		replaced := updateFileSHA256(t, arc)
		runStale(t, plan, arc, replaced)
		updateAssertOnlyArchive(t, target, filepath.Base(arc))
	})

	t.Run("input size changes after plan", func(t *testing.T) {
		root, _, target, arc := makeBig(t)
		input := updateNewInput(t, root, "c.txt", "charlie new", future)
		plan := planFor(t, root, target, arc, input)
		before := updateFileSHA256(t, arc)
		if err := os.WriteFile(input, []byte("charlie changed and longer"), 0o644); err != nil {
			t.Fatal(err)
		}
		later := time.Now().Add(20 * time.Second)
		if err := os.Chtimes(input, later, later); err != nil {
			t.Fatal(err)
		}
		_, err := e.Run(shortCtx(t), plan, archive.RunOptions{})
		if code, _ := ErrorCodeOf(err); code != CodePlanStale {
			t.Fatalf("changed input = %v (code %s), want PlanStale", err, code)
		}
		if updateFileSHA256(t, arc) != before {
			t.Fatal("changed input run modified the archive")
		}
		updateAssertOnlyArchive(t, target, filepath.Base(arc))
	})
}

func TestUpdateRealWorkerBudget(t *testing.T) {
	oracle7zz(t)
	policy := resourcebudget.Policy{
		MaxRunBytes: 1 << 20, SharedBytes: 1 << 20, MaxConcurrentRuns: 1,
		MaxEntries: 1000, MaxListingBytes: 1 << 20,
	}
	e := openUpdateEngine(t, &policy)
	root, _, target, arc := updateFixture(t, archive.FormatZip)
	big := filepath.Join(root, "inputs", "big.bin")
	updateWriteFile(t, big, []byte(strings.Repeat("z", (1<<20)+1)))
	ref := publishRef(t, arc)
	plan, err := e.Plan(shortCtx(t), archive.Request{Operation: archive.OperationModify, Archive: &ref, TargetDir: target,
		Overwrite: archive.OverwriteReplace, Update: &archive.UpdateRequest{Mode: archive.UpdateAddAndReplace,
			Inputs: []archive.UpdateInput{{Source: big, Path: "big.bin"}}}})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	before := updateFileSHA256(t, arc)
	_, rerr := e.Run(shortCtx(t), plan, archive.RunOptions{})
	if code, _ := ErrorCodeOf(rerr); code != CodeQuotaExceeded {
		t.Fatalf("over-budget update = %v (code %s), want QuotaExceeded", rerr, code)
	}
	if updateFileSHA256(t, arc) != before {
		t.Fatal("over-budget update modified the archive")
	}
	updateAssertOnlyArchive(t, target, filepath.Base(arc))
}

func TestUpdateRealWorkerCancelAndClosed(t *testing.T) {
	oracle7zz(t)
	e := openUpdateEngine(t, nil)
	future := time.Now().Add(10 * time.Second)

	t.Run("cancel before run", func(t *testing.T) {
		root, _, target, arc := updateFixture(t, archive.FormatZip)
		newC := updateNewInput(t, root, "c.txt", "charlie new", future)
		ref := publishRef(t, arc)
		plan, err := e.Plan(shortCtx(t), archive.Request{Operation: archive.OperationModify, Archive: &ref, TargetDir: target,
			Overwrite: archive.OverwriteReplace, Update: &archive.UpdateRequest{Mode: archive.UpdateAddAndReplace,
				Inputs: []archive.UpdateInput{{Source: newC, Path: "c.txt"}}}})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		before := updateFileSHA256(t, arc)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		res, err := e.Run(ctx, plan, archive.RunOptions{})
		if err != nil || res.Status != archive.RunCancelled {
			t.Fatalf("canceled run = %+v, %v", res, err)
		}
		if updateFileSHA256(t, arc) != before {
			t.Fatal("canceled run modified the archive")
		}
		updateAssertOnlyArchive(t, target, filepath.Base(arc))
	})

	t.Run("cancel during encrypted old decode", func(t *testing.T) {
		const password = "Update-Cancel-99!"
		root, target, arc := updateEncryptedFixture(t, archive.FormatZip, password)
		newC := updateNewInput(t, root, "c.txt", "charlie new", future)
		ref := publishRef(t, arc)
		req := archive.Request{Operation: archive.OperationModify, Archive: &ref, TargetDir: target, Overwrite: archive.OverwriteReplace,
			Update: &archive.UpdateRequest{Mode: archive.UpdateAddAndReplace, Inputs: []archive.UpdateInput{{Source: newC, Path: "c.txt"}}}}
		ctx := shortCtx(t)
		plan, err := e.Plan(WithPrompter(ctx, updatePasswordPrompter(password, new([]string))), req)
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		before := updateFileSHA256(t, arc)
		runCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		runPrompter := promptFunc(func(_ context.Context, _ Prompt) (Secret, error) {
			cancel()
			return NewSecret([]byte(password)), nil
		})
		res, err := e.Run(WithPrompter(runCtx, runPrompter), plan, archive.RunOptions{})
		if err == nil {
			if res.Status != archive.RunCancelled {
				t.Fatalf("mid-run cancel result status = %s, want cancelled", res.Status)
			}
		} else if code, _ := ErrorCodeOf(err); code != CodeCancelled {
			t.Fatalf("mid-run cancel error = %v (code %s)", err, code)
		}
		if updateFileSHA256(t, arc) != before {
			t.Fatal("mid-run cancel modified the archive")
		}
		updateAssertOnlyArchive(t, target, filepath.Base(arc))
	})

	t.Run("closed engine refuses run", func(t *testing.T) {
		closed := openUpdateEngine(t, nil)
		root, _, target, arc := updateFixture(t, archive.FormatZip)
		newC := updateNewInput(t, root, "c.txt", "charlie new", future)
		ref := publishRef(t, arc)
		plan, err := closed.Plan(shortCtx(t), archive.Request{Operation: archive.OperationModify, Archive: &ref, TargetDir: target,
			Overwrite: archive.OverwriteReplace, Update: &archive.UpdateRequest{Mode: archive.UpdateAddAndReplace,
				Inputs: []archive.UpdateInput{{Source: newC, Path: "c.txt"}}}})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		before := updateFileSHA256(t, arc)
		if err := closed.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		if _, err := closed.Run(shortCtx(t), plan, archive.RunOptions{}); err == nil {
			t.Fatal("closed engine ran an update")
		} else if code, _ := ErrorCodeOf(err); code != CodeClosed {
			t.Fatalf("closed engine error = %v (code %s), want Closed", err, code)
		}
		if updateFileSHA256(t, arc) != before {
			t.Fatal("closed engine modified the archive")
		}
		updateAssertOnlyArchive(t, target, filepath.Base(arc))
	})
}

func TestUpdatePlanRejections(t *testing.T) {
	oracle7zz(t)
	e := openUpdateEngine(t, nil)
	root, _, target, arc := updateFixture(t, archive.FormatZip)
	future := time.Now().Add(10 * time.Second)
	newC := updateNewInput(t, root, "c.txt", "charlie new", future)
	ref := publishRef(t, arc)
	baseUpdate := func() *archive.UpdateRequest {
		return &archive.UpdateRequest{Mode: archive.UpdateAddAndReplace, Inputs: []archive.UpdateInput{{Source: newC, Path: "c.txt"}}}
	}
	baseReq := func() archive.Request {
		return archive.Request{Operation: archive.OperationModify, Archive: &ref, TargetDir: target, Overwrite: archive.OverwriteReplace, Update: baseUpdate()}
	}
	otherDir := filepath.Join(root, "other")
	if err := os.MkdirAll(otherDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		req  func() archive.Request
		code ErrorCode
	}{
		// Multiple ZIP comments now run the chained advanced update (covered by
		// the rebuild tests); 7z has no item comments and is refused at plan.
		{"multiple comments on 7z", func() archive.Request {
			_, _, target7, arc7 := updateFixture(t, archive.Format7z)
			idxA := updateRawIndex(t, e, arc7, "a.txt")
			idxB := updateRawIndex(t, e, arc7, "dir/b.txt")
			ref7 := publishRef(t, arc7)
			return archive.Request{Operation: archive.OperationModify, Archive: &ref7, TargetDir: target7, Overwrite: archive.OverwriteReplace,
				Update: &archive.UpdateRequest{Comments: []archive.UpdateComment{{Index: idxA, Comment: "a"}, {Index: idxB, Comment: "b"}}}}
		}, CodeUnsupported},
		{"encryption change", func() archive.Request {
			r := baseReq()
			r.Encryption = archive.Encryption{Mode: archive.EncryptionAES256}
			return r
		}, CodeUnsupported},
		{"different target dir", func() archive.Request {
			r := baseReq()
			r.TargetDir = otherDir
			return r
		}, CodeUnsupported},
		{"different output name", func() archive.Request {
			r := baseReq()
			r.OutputName = "other.zip"
			return r
		}, CodeUnsupported},
		{"skip overwrite policy", func() archive.Request {
			r := baseReq()
			r.Overwrite = archive.OverwriteSkip
			return r
		}, CodeUnsupported},
		{"old-style request inputs", func() archive.Request {
			r := baseReq()
			r.Inputs = []string{newC}
			return r
		}, CodeInvalidRequest},
		{"format hint on modify", func() archive.Request {
			r := baseReq()
			r.FormatHint = archive.Format7z
			return r
		}, CodeInvalidRequest},
		{"requested format mismatch", func() archive.Request {
			r := baseReq()
			r.Format = archive.Format7z
			return r
		}, CodeInvalidRequest},
		{"multi-volume source", func() archive.Request {
			r := baseReq()
			vols := *r.Archive
			vols.Volumes = []string{arc}
			r.Archive = &vols
			return r
		}, CodeUnsupported},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := e.Plan(shortCtx(t), tc.req())
			if code, _ := ErrorCodeOf(err); code != tc.code {
				t.Fatalf("Plan error = %v (code %s), want %s", err, code, tc.code)
			}
		})
	}

	t.Run("7z item comment unsupported at run", func(t *testing.T) {
		root7, _, target7, arc7 := updateFixture(t, archive.Format7z)
		_ = root7
		idxA := updateRawIndex(t, e, arc7, "a.txt")
		ref7 := publishRef(t, arc7)
		plan, err := e.Plan(shortCtx(t), archive.Request{Operation: archive.OperationModify, Archive: &ref7, TargetDir: target7,
			Overwrite: archive.OverwriteReplace, Update: &archive.UpdateRequest{Comments: []archive.UpdateComment{{Index: idxA, Comment: "nope"}}}})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		before := updateFileSHA256(t, arc7)
		_, rerr := e.Run(shortCtx(t), plan, archive.RunOptions{})
		if code, _ := ErrorCodeOf(rerr); code != CodeUnsupported {
			t.Fatalf("7z comment run = %v (code %s), want Unsupported", rerr, code)
		}
		if updateFileSHA256(t, arc7) != before {
			t.Fatal("unsupported 7z comment modified the archive")
		}
		updateAssertOnlyArchive(t, target7, filepath.Base(arc7))
	})

	t.Run("modify gate not verified", func(t *testing.T) {
		bin, moduleDir := publishWorkerPaths(t)
		noModify, err := OpenEngine(shortCtx(t), EngineOptions{WorkerPath: bin, ModuleDir: moduleDir, Gates: archive.StageGates{archive.GateRead: true}})
		if err != nil {
			t.Fatalf("OpenEngine: %v", err)
		}
		defer noModify.Close()
		if _, err := noModify.Plan(shortCtx(t), baseReq()); err == nil {
			t.Fatal("modify planned without GateModify")
		} else if code, _ := ErrorCodeOf(err); code != CodeUnsupported {
			t.Fatalf("modify without gate = %v (code %s), want Unsupported", err, code)
		}
	})
}

// --- frozen input content binding ------------------------------------------

func updatePlanRequest(t *testing.T, e *Engine, arc, target string, upd *archive.UpdateRequest) archive.OperationPlan {
	t.Helper()
	ref := publishRef(t, arc)
	plan, err := e.Plan(shortCtx(t), archive.Request{Operation: archive.OperationModify, Archive: &ref, TargetDir: target,
		Overwrite: archive.OverwriteReplace, Update: upd})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	return plan
}

func cloneUpdatePlan(plan archive.OperationPlan) archive.OperationPlan {
	out := plan
	if plan.Update != nil {
		u := plan.Update.Clone()
		out.Update = &u
	}
	return out
}

func updateBindingEntry(t *testing.T, b *archive.UpdateInputBinding, path string) archive.UpdateInputBindingEntry {
	t.Helper()
	if b == nil {
		t.Fatalf("plan has no input binding")
	}
	for _, e := range b.Entries {
		if e.Path == path {
			return e
		}
	}
	t.Fatalf("binding has no entry for %q: %+v", path, b.Entries)
	return archive.UpdateInputBindingEntry{}
}

func updateBytesSHA(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestUpdateInputBindingPlanFreeze(t *testing.T) {
	oracle7zz(t)
	e := openUpdateEngine(t, nil)
	future := time.Now().Add(10 * time.Second)
	root, _, target, arc := updateFixture(t, archive.FormatZip)
	input := updateNewInput(t, root, "c.txt", "charlie new", future)
	req := func() *archive.UpdateRequest {
		return &archive.UpdateRequest{Mode: archive.UpdateAddAndReplace,
			Inputs: []archive.UpdateInput{{Source: input, Path: "c.txt"}}}
	}
	plan := updatePlanRequest(t, e, arc, target, req())
	if plan.Update == nil || plan.Update.InputBinding == nil {
		t.Fatalf("plan has no frozen input binding: %+v", plan.Update)
	}
	b := plan.Update.InputBinding
	if len(b.Entries) != 1 {
		t.Fatalf("binding entries = %+v", b.Entries)
	}
	entry := b.Entries[0]
	if entry.Path != "c.txt" || entry.Source != input || entry.Directory || entry.Size != int64(len("charlie new")) {
		t.Fatalf("binding entry = %+v", entry)
	}
	if entry.SHA256 != updateBytesSHA([]byte("charlie new")) {
		t.Fatalf("binding SHA = %s, want %s", entry.SHA256, updateBytesSHA([]byte("charlie new")))
	}
	if !strings.HasPrefix(entry.Identity, "v1:") || !strings.HasPrefix(entry.ParentIdentity, "v1:") {
		t.Fatalf("binding identities are missing: %+v", entry)
	}
	planJSON := plannerPlanJSON(t, plan)
	for _, want := range []string{`"inputBinding"`, entry.SHA256, entry.Identity} {
		if !strings.Contains(planJSON, want) {
			t.Fatalf("plan JSON missing %q", want)
		}
	}
	for _, forbidden := range []string{"password", "secret", "mygozip-update-old-", "mygozip-verify-"} {
		if strings.Contains(strings.ToLower(planJSON), forbidden) {
			t.Fatalf("plan JSON leaked %q: %s", forbidden, planJSON)
		}
	}
	// Unchanged input: a second Plan has the same binding and the same PlanID.
	again := updatePlanRequest(t, e, arc, target, req())
	if again.PlanID != plan.PlanID || !reflect.DeepEqual(again.Update.InputBinding, b) {
		t.Fatalf("unchanged input changed the plan: %s vs %s", plan.PlanID, again.PlanID)
	}
	before := updateFileSHA256(t, arc)
	info, err := os.Stat(input)
	if err != nil {
		t.Fatal(err)
	}
	// Same size, same inode, restored mtime: content-only change.
	if err := os.WriteFile(input, []byte("CHARLIE NEW"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(input, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if updateFileSHA256(t, input) == entry.SHA256 {
		t.Fatal("fixture did not change input content")
	}
	changed := updatePlanRequest(t, e, arc, target, req())
	if changed.PlanID == plan.PlanID || changed.Update.InputBinding.SHA256 == b.SHA256 {
		t.Fatalf("content change did not change the PlanID/binding: %s", changed.PlanID)
	}
	if got := updateBindingEntry(t, changed.Update.InputBinding, "c.txt"); got.SHA256 != updateBytesSHA([]byte("CHARLIE NEW")) {
		t.Fatalf("changed binding SHA = %s", got.SHA256)
	}
	_, rerr := e.Run(shortCtx(t), plan, archive.RunOptions{})
	if code, _ := ErrorCodeOf(rerr); code != CodePlanStale {
		t.Fatalf("old plan run after content change = %v (code %s), want PlanStale", rerr, code)
	}
	if updateFileSHA256(t, arc) != before {
		t.Fatal("stale run changed the old archive")
	}
	updateAssertOnlyArchive(t, target, filepath.Base(arc))
	// Restoring the exact approved content and mtime restores the PlanID.
	if err := os.WriteFile(input, []byte("charlie new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(input, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	restored := updatePlanRequest(t, e, arc, target, req())
	if restored.PlanID != plan.PlanID {
		t.Fatalf("restored content changed the PlanID: %s vs %s", restored.PlanID, plan.PlanID)
	}
	// mtime-only change (same content) changes the PlanID and stales the old plan.
	later := future.Add(5 * time.Second)
	if err := os.Chtimes(input, later, later); err != nil {
		t.Fatal(err)
	}
	moved := updatePlanRequest(t, e, arc, target, req())
	if moved.PlanID == plan.PlanID {
		t.Fatal("mtime-only change did not change the PlanID")
	}
	_, rerr = e.Run(shortCtx(t), plan, archive.RunOptions{})
	if code, _ := ErrorCodeOf(rerr); code != CodePlanStale {
		t.Fatalf("old plan run after mtime change = %v (code %s), want PlanStale", rerr, code)
	}
	if updateFileSHA256(t, arc) != before {
		t.Fatal("mtime-stale run changed the old archive")
	}
	updateAssertOnlyArchive(t, target, filepath.Base(arc))
}

func TestUpdateInputBindingRejectsForgedBinding(t *testing.T) {
	oracle7zz(t)
	e := openUpdateEngine(t, nil)
	future := time.Now().Add(10 * time.Second)
	root, _, target, arc := updateFixture(t, archive.FormatZip)
	input := updateNewInput(t, root, "c.txt", "charlie new", future)
	upd := func() *archive.UpdateRequest {
		return &archive.UpdateRequest{Mode: archive.UpdateAddAndReplace,
			Inputs: []archive.UpdateInput{{Source: input, Path: "c.txt"}}}
	}
	plan := updatePlanRequest(t, e, arc, target, upd())
	before := updateFileSHA256(t, arc)
	runStale := func(t *testing.T, p archive.OperationPlan, want ErrorCode) {
		t.Helper()
		_, err := e.Run(shortCtx(t), p, archive.RunOptions{})
		if code, _ := ErrorCodeOf(err); code != want {
			t.Fatalf("forged binding run = %v (code %s), want %s", err, code, want)
		}
		if updateFileSHA256(t, arc) != before {
			t.Fatal("forged binding run changed the old archive")
		}
		updateAssertOnlyArchive(t, target, filepath.Base(arc))
	}
	// A binding edited without a valid digest fails plan validation.
	tampered := cloneUpdatePlan(plan)
	tampered.Update.InputBinding.Entries[0].SHA256 = strings.Repeat("0", 64)
	runStale(t, tampered, CodeInvalidRequest)
	// A self-consistent forged binding (valid digest) breaks the PlanID.
	forged, ferr := archive.UpdateInputBindingFromEntries([]archive.UpdateInputEntry{{
		Path: "c.txt", Source: input, Size: int64(len("charlie new")), MTimeNano: future.UnixNano(),
		CRC32: 1, SHA256: strings.Repeat("1", 64),
		Identity: plan.Update.InputBinding.Entries[0].Identity, ParentIdentity: plan.Update.InputBinding.Entries[0].ParentIdentity,
	}})
	if ferr != nil {
		t.Fatalf("forged binding: %v", ferr)
	}
	forgedPlan := cloneUpdatePlan(plan)
	forgedPlan.Update.InputBinding = &forged
	runStale(t, forgedPlan, CodeInvalidRequest)
	// Even a recomputed PlanID can not attach the forged binding to the remembered plan state.
	forgedPlan.PlanID = planDigest(forgedPlan)
	runStale(t, forgedPlan, CodePlanStale)
	// Forging the binding to match modified input bytes still goes stale.
	if err := os.WriteFile(input, []byte("CHARLIE NEW"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(input, future, future); err != nil {
		t.Fatal(err)
	}
	matched, merr := archive.UpdateInputBindingFromEntries([]archive.UpdateInputEntry{{
		Path: "c.txt", Source: input, Size: int64(len("CHARLIE NEW")), MTimeNano: future.UnixNano(),
		CRC32: 1, SHA256: updateBytesSHA([]byte("CHARLIE NEW")),
		Identity: plan.Update.InputBinding.Entries[0].Identity, ParentIdentity: plan.Update.InputBinding.Entries[0].ParentIdentity,
	}})
	if merr != nil {
		t.Fatalf("matched forged binding: %v", merr)
	}
	matchedPlan := cloneUpdatePlan(plan)
	matchedPlan.Update.InputBinding = &matched
	matchedPlan.PlanID = planDigest(matchedPlan)
	runStale(t, matchedPlan, CodePlanStale)
	// A caller-supplied inputBinding in the request JSON is ignored; Plan re-reads the real input.
	raw, jerr := json.Marshal(map[string]any{
		"operation": "modify",
		"archive":   map[string]any{"path": arc},
		"targetDir": target,
		"overwrite": "replace",
		"update": map[string]any{
			"mode":         "addAndReplace",
			"inputs":       []map[string]any{{"source": input, "path": "c.txt"}},
			"inputBinding": map[string]any{"entries": []any{}, "sha256": strings.Repeat("0", 64)},
		},
	})
	if jerr != nil {
		t.Fatal(jerr)
	}
	var req archive.Request
	if uerr := json.Unmarshal(raw, &req); uerr != nil {
		t.Fatalf("unmarshal request: %v", uerr)
	}
	realPlan := updatePlanRequest(t, e, arc, target, req.Update)
	got := updateBindingEntry(t, realPlan.Update.InputBinding, "c.txt")
	if got.SHA256 != updateBytesSHA([]byte("CHARLIE NEW")) || got.SHA256 == strings.Repeat("0", 64) {
		t.Fatalf("request binding was trusted: %+v", got)
	}
}

func TestUpdateInputBindingDirectoryMembers(t *testing.T) {
	oracle7zz(t)
	e := openUpdateEngine(t, nil)
	future := time.Now().Add(10 * time.Second)
	emptySHA := "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	type tc struct {
		name  string
		apply func(t *testing.T, dir string)
	}
	cases := []tc{
		{"add nested file", func(t *testing.T, dir string) {
			updateWriteFile(t, filepath.Join(dir, "sub", "added.txt"), []byte("added"))
		}},
		{"remove nested file", func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, "sub", "nested.txt")); err != nil {
				t.Fatal(err)
			}
		}},
		{"add empty file", func(t *testing.T, dir string) {
			updateWriteFile(t, filepath.Join(dir, "zero.txt"), nil)
		}},
		{"add empty directory", func(t *testing.T, dir string) {
			if err := os.MkdirAll(filepath.Join(dir, "newempty"), 0o755); err != nil {
				t.Fatal(err)
			}
		}},
		{"remove empty directory", func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, "emptyDir")); err != nil {
				t.Fatal(err)
			}
		}},
		{"rename nested directory", func(t *testing.T, dir string) {
			if err := os.Rename(filepath.Join(dir, "sub"), filepath.Join(dir, "sub2")); err != nil {
				t.Fatal(err)
			}
		}},
		{"same-name content change with restored mtime", func(t *testing.T, dir string) {
			p := filepath.Join(dir, "sub", "nested.txt")
			info, err := os.Stat(p)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte("NESTED v2"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(p, info.ModTime(), info.ModTime()); err != nil {
				t.Fatal(err)
			}
		}},
		{"nested mtime only", func(t *testing.T, dir string) {
			p := filepath.Join(dir, "sub", "nested.txt")
			later := future.Add(5 * time.Second)
			if err := os.Chtimes(p, later, later); err != nil {
				t.Fatal(err)
			}
		}},
		{"empty file becomes non-empty", func(t *testing.T, dir string) {
			updateWriteFile(t, filepath.Join(dir, "sub", "empty.txt"), []byte("x"))
		}},
		{"empty directory becomes non-empty", func(t *testing.T, dir string) {
			updateWriteFile(t, filepath.Join(dir, "emptyDir", "inside.txt"), []byte("in"))
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root, _, target, arc := updateFixture(t, archive.FormatZip)
			dir := filepath.Join(root, "inputs", "dir")
			updateWriteFile(t, filepath.Join(dir, "sub", "empty.txt"), nil)
			updateWriteFile(t, filepath.Join(dir, "sub", "nested.txt"), []byte("nested v1"))
			if err := os.MkdirAll(filepath.Join(dir, "emptyDir"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(filepath.Join(dir, "sub", "nested.txt"), future, future); err != nil {
				t.Fatal(err)
			}
			upd := func() *archive.UpdateRequest {
				return &archive.UpdateRequest{Mode: archive.UpdateSynchronize,
					Inputs: []archive.UpdateInput{{Source: dir, Path: "dir"}}}
			}
			plan := updatePlanRequest(t, e, arc, target, upd())
			b := plan.Update.InputBinding
			for _, path := range []string{"dir", "dir/emptyDir", "dir/sub", "dir/sub/empty.txt", "dir/sub/nested.txt"} {
				_ = updateBindingEntry(t, b, path)
			}
			empty := updateBindingEntry(t, b, "dir/sub/empty.txt")
			if empty.Directory || empty.Size != 0 || empty.SHA256 != emptySHA {
				t.Fatalf("empty file entry = %+v", empty)
			}
			emptyDir := updateBindingEntry(t, b, "dir/emptyDir")
			if !emptyDir.Directory || emptyDir.Size != 0 || emptyDir.SHA256 != "" {
				t.Fatalf("empty directory entry = %+v", emptyDir)
			}
			unchanged := updatePlanRequest(t, e, arc, target, upd())
			if unchanged.PlanID != plan.PlanID {
				t.Fatalf("unchanged directory input changed the PlanID")
			}
			before := updateFileSHA256(t, arc)
			c.apply(t, dir)
			changed := updatePlanRequest(t, e, arc, target, upd())
			if changed.PlanID == plan.PlanID {
				t.Fatalf("mutation %q did not change the PlanID", c.name)
			}
			if changed.Update.InputBinding.SHA256 == b.SHA256 {
				t.Fatalf("mutation %q did not change the binding digest", c.name)
			}
			_, rerr := e.Run(shortCtx(t), plan, archive.RunOptions{})
			if code, _ := ErrorCodeOf(rerr); code != CodePlanStale {
				t.Fatalf("old plan run after %q = %v (code %s), want PlanStale", c.name, rerr, code)
			}
			if updateFileSHA256(t, arc) != before {
				t.Fatalf("stale run after %q changed the old archive", c.name)
			}
			updateAssertOnlyArchive(t, target, filepath.Base(arc))
		})
	}
}

func TestUpdateInputBindingParentPathReplaced(t *testing.T) {
	oracle7zz(t)
	e := openUpdateEngine(t, nil)
	future := time.Now().Add(10 * time.Second)
	setup := func(t *testing.T) (root, target, arc, parent, input string) {
		t.Helper()
		root, _, target, arc = updateFixture(t, archive.FormatZip)
		parent = filepath.Join(root, "inputs", "holder")
		input = filepath.Join(parent, "c.txt")
		updateWriteFile(t, input, []byte("charlie new"))
		if err := os.Chtimes(input, future, future); err != nil {
			t.Fatal(err)
		}
		return
	}
	planFor := func(t *testing.T, arc, target, input string) archive.OperationPlan {
		t.Helper()
		return updatePlanRequest(t, e, arc, target, &archive.UpdateRequest{Mode: archive.UpdateAddAndReplace,
			Inputs: []archive.UpdateInput{{Source: input, Path: "c.txt"}}})
	}
	assertStale := func(t *testing.T, plan archive.OperationPlan, arc, target string, before string) {
		t.Helper()
		_, rerr := e.Run(shortCtx(t), plan, archive.RunOptions{})
		if code, _ := ErrorCodeOf(rerr); code != CodePlanStale {
			t.Fatalf("replaced input parent run = %v (code %s), want PlanStale", rerr, code)
		}
		if updateFileSHA256(t, arc) != before {
			t.Fatal("replaced input parent run changed the old archive")
		}
		updateAssertOnlyArchive(t, target, filepath.Base(arc))
	}
	t.Run("parent replaced by symlink to unreadable foreign file", func(t *testing.T) {
		root, target, arc, parent, input := setup(t)
		plan := planFor(t, arc, target, input)
		before := updateFileSHA256(t, arc)
		approved := parent + "-approved"
		if err := os.Rename(parent, approved); err != nil {
			t.Fatal(err)
		}
		foreign := filepath.Join(root, "foreign")
		updateWriteFile(t, filepath.Join(foreign, "c.txt"), []byte("FOREIGN DATA"))
		if err := os.Chmod(filepath.Join(foreign, "c.txt"), 0); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(foreign, parent); err != nil {
			t.Fatal(err)
		}
		assertStale(t, plan, arc, target, before)
	})
	t.Run("parent replaced by another real directory", func(t *testing.T) {
		root, target, arc, parent, input := setup(t)
		plan := planFor(t, arc, target, input)
		before := updateFileSHA256(t, arc)
		approved := parent + "-approved"
		if err := os.Rename(parent, approved); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(parent, 0o755); err != nil {
			t.Fatal(err)
		}
		copyPath := filepath.Join(parent, "c.txt")
		updateWriteFile(t, copyPath, []byte("charlie new"))
		if err := os.Chtimes(copyPath, future, future); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(copyPath, 0); err != nil {
			t.Fatal(err)
		}
		_ = root
		assertStale(t, plan, arc, target, before)
	})
	t.Run("ancestor replaced by symlink", func(t *testing.T) {
		root, target, arc, parent, input := setup(t)
		plan := planFor(t, arc, target, input)
		before := updateFileSHA256(t, arc)
		inputs := filepath.Join(root, "inputs")
		if err := os.Rename(inputs, inputs+"-approved"); err != nil {
			t.Fatal(err)
		}
		foreignInputs := filepath.Join(root, "foreign-inputs")
		foreignFile := filepath.Join(foreignInputs, "holder", "c.txt")
		updateWriteFile(t, foreignFile, []byte("FOREIGN DATA"))
		if err := os.Chmod(foreignFile, 0); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(foreignInputs, inputs); err != nil {
			t.Fatal(err)
		}
		_ = parent
		assertStale(t, plan, arc, target, before)
	})
}

func TestUpdateInputBindingScanErrorsAndCancel(t *testing.T) {
	oracle7zz(t)
	e := openUpdateEngine(t, nil)
	future := time.Now().Add(10 * time.Second)
	t.Run("plan rejects symlink input", func(t *testing.T) {
		root, _, target, arc := updateFixture(t, archive.FormatZip)
		real := filepath.Join(root, "real.txt")
		updateWriteFile(t, real, []byte("real"))
		link := filepath.Join(root, "c.txt")
		if err := os.Symlink(real, link); err != nil {
			t.Fatal(err)
		}
		before := updateFileSHA256(t, arc)
		ref := publishRef(t, arc)
		_, perr := e.Plan(shortCtx(t), archive.Request{Operation: archive.OperationModify, Archive: &ref, TargetDir: target,
			Overwrite: archive.OverwriteReplace, Update: &archive.UpdateRequest{Mode: archive.UpdateAddAndReplace,
				Inputs: []archive.UpdateInput{{Source: link, Path: "c.txt"}}}})
		if code, _ := ErrorCodeOf(perr); code != CodeUnsupported {
			t.Fatalf("symlink input plan = %v (code %s), want Unsupported", perr, code)
		}
		if updateFileSHA256(t, arc) != before {
			t.Fatal("rejected symlink plan changed the archive")
		}
	})
	t.Run("plan rejects symlink inside input directory", func(t *testing.T) {
		root, _, target, arc := updateFixture(t, archive.FormatZip)
		dir := filepath.Join(root, "inputs", "dir")
		updateWriteFile(t, filepath.Join(dir, "c.txt"), []byte("charlie new"))
		real := filepath.Join(root, "real.txt")
		updateWriteFile(t, real, []byte("real"))
		if err := os.Symlink(real, filepath.Join(dir, "link.txt")); err != nil {
			t.Fatal(err)
		}
		before := updateFileSHA256(t, arc)
		ref := publishRef(t, arc)
		_, perr := e.Plan(shortCtx(t), archive.Request{Operation: archive.OperationModify, Archive: &ref, TargetDir: target,
			Overwrite: archive.OverwriteReplace, Update: &archive.UpdateRequest{Mode: archive.UpdateSynchronize,
				Inputs: []archive.UpdateInput{{Source: dir, Path: "dir"}}}})
		if code, _ := ErrorCodeOf(perr); code != CodeUnsupported {
			t.Fatalf("symlink in input dir plan = %v (code %s), want Unsupported", perr, code)
		}
		if updateFileSHA256(t, arc) != before {
			t.Fatal("rejected symlink-in-dir plan changed the archive")
		}
	})
	t.Run("plan missing input is unavailable", func(t *testing.T) {
		root, _, target, arc := updateFixture(t, archive.FormatZip)
		missing := filepath.Join(root, "inputs", "missing.txt")
		before := updateFileSHA256(t, arc)
		ref := publishRef(t, arc)
		_, perr := e.Plan(shortCtx(t), archive.Request{Operation: archive.OperationModify, Archive: &ref, TargetDir: target,
			Overwrite: archive.OverwriteReplace, Update: &archive.UpdateRequest{Mode: archive.UpdateAddAndReplace,
				Inputs: []archive.UpdateInput{{Source: missing, Path: "missing.txt"}}}})
		if code, _ := ErrorCodeOf(perr); code != CodeSourceUnavailable {
			t.Fatalf("missing input plan = %v (code %s), want SourceUnavailable", perr, code)
		}
		if updateFileSHA256(t, arc) != before {
			t.Fatal("missing input plan changed the archive")
		}
	})
	t.Run("run stale after input removed", func(t *testing.T) {
		root, _, target, arc := updateFixture(t, archive.FormatZip)
		input := updateNewInput(t, root, "c.txt", "charlie new", future)
		plan := updatePlanRequest(t, e, arc, target, &archive.UpdateRequest{Mode: archive.UpdateAddAndReplace,
			Inputs: []archive.UpdateInput{{Source: input, Path: "c.txt"}}})
		before := updateFileSHA256(t, arc)
		if err := os.Remove(input); err != nil {
			t.Fatal(err)
		}
		_, rerr := e.Run(shortCtx(t), plan, archive.RunOptions{})
		if code, _ := ErrorCodeOf(rerr); code != CodePlanStale {
			t.Fatalf("removed input run = %v (code %s), want PlanStale", rerr, code)
		}
		if updateFileSHA256(t, arc) != before {
			t.Fatal("removed input run changed the archive")
		}
		updateAssertOnlyArchive(t, target, filepath.Base(arc))
	})
	t.Run("plan canceled before scan", func(t *testing.T) {
		root, _, target, arc := updateFixture(t, archive.FormatZip)
		input := updateNewInput(t, root, "c.txt", "charlie new", future)
		before := updateFileSHA256(t, arc)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		ref := publishRef(t, arc)
		_, perr := e.Plan(ctx, archive.Request{Operation: archive.OperationModify, Archive: &ref, TargetDir: target,
			Overwrite: archive.OverwriteReplace, Update: &archive.UpdateRequest{Mode: archive.UpdateAddAndReplace,
				Inputs: []archive.UpdateInput{{Source: input, Path: "c.txt"}}}})
		if code, _ := ErrorCodeOf(perr); code != CodeCancelled {
			t.Fatalf("canceled plan = %v (code %s), want Cancelled", perr, code)
		}
		if updateFileSHA256(t, arc) != before {
			t.Fatal("canceled plan changed the archive")
		}
	})
	t.Run("plan canceled during input read", func(t *testing.T) {
		root, _, target, arc := updateFixture(t, archive.FormatZip)
		input := updateNewInput(t, root, "big.bin", strings.Repeat("q", 16<<20), future)
		before := updateFileSHA256(t, arc)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		ref := publishRef(t, arc)
		go func() {
			time.Sleep(1 * time.Millisecond)
			cancel()
		}()
		_, perr := e.Plan(ctx, archive.Request{Operation: archive.OperationModify, Archive: &ref, TargetDir: target,
			Overwrite: archive.OverwriteReplace, Update: &archive.UpdateRequest{Mode: archive.UpdateAddAndReplace,
				Inputs: []archive.UpdateInput{{Source: input, Path: "big.bin"}}}})
		if perr == nil {
			t.Fatal("canceled 16 MiB input plan succeeded before cancellation")
		}
		if code, _ := ErrorCodeOf(perr); code != CodeCancelled {
			t.Fatalf("canceled input read plan = %v (code %s), want Cancelled", perr, code)
		}
		if updateFileSHA256(t, arc) != before {
			t.Fatal("canceled input read plan changed the archive")
		}
	})
	t.Run("plan listing quota", func(t *testing.T) {
		policy := resourcebudget.Policy{MaxRunBytes: 1 << 20, SharedBytes: 1 << 20, MaxConcurrentRuns: 1, MaxEntries: 2, MaxListingBytes: 1 << 20}
		eq := openUpdateEngine(t, &policy)
		root, _, target, arc := updateFixtureWithSources(t, archive.FormatZip, "a.txt")
		dir := filepath.Join(root, "inputs", "many")
		updateWriteFile(t, filepath.Join(dir, "one.txt"), []byte("1"))
		updateWriteFile(t, filepath.Join(dir, "two.txt"), []byte("2"))
		before := updateFileSHA256(t, arc)
		ref := publishRef(t, arc)
		_, perr := eq.Plan(shortCtx(t), archive.Request{Operation: archive.OperationModify, Archive: &ref, TargetDir: target,
			Overwrite: archive.OverwriteReplace, Update: &archive.UpdateRequest{Mode: archive.UpdateSynchronize,
				Inputs: []archive.UpdateInput{{Source: dir, Path: "many"}}}})
		if code, _ := ErrorCodeOf(perr); code != CodeQuotaExceeded {
			t.Fatalf("quota plan = %v (code %s), want QuotaExceeded", perr, code)
		}
		if updateFileSHA256(t, arc) != before {
			t.Fatal("quota plan changed the archive")
		}
	})
	t.Run("scan rejects concurrent content change", func(t *testing.T) {
		root, _, target, arc := updateFixture(t, archive.FormatZip)
		contentA := []byte(strings.Repeat("A", 512<<10))
		contentB := []byte(strings.Repeat("B", 512<<10))
		input := filepath.Join(root, "inputs", "flip.bin")
		updateWriteFile(t, input, contentA)
		if err := os.Chtimes(input, future, future); err != nil {
			t.Fatal(err)
		}
		before := updateFileSHA256(t, arc)
		stop := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(1)
		var flips int32
		go func() {
			defer wg.Done()
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				data := contentA
				if i%2 == 1 {
					data = contentB
				}
				_ = os.WriteFile(input, data, 0o644)
				mt := future.Add(time.Duration(i+1) * time.Millisecond)
				_ = os.Chtimes(input, mt, mt)
				atomic.AddInt32(&flips, 1)
			}
		}()
		ref := publishRef(t, arc)
		plan, perr := e.Plan(shortCtx(t), archive.Request{Operation: archive.OperationModify, Archive: &ref, TargetDir: target,
			Overwrite: archive.OverwriteReplace, Update: &archive.UpdateRequest{Mode: archive.UpdateAddAndReplace,
				Inputs: []archive.UpdateInput{{Source: input, Path: "flip.bin"}}}})
		close(stop)
		wg.Wait()
		if perr != nil {
			if code, _ := ErrorCodeOf(perr); code != CodeSourceChanged {
				t.Fatalf("concurrent change plan = %v (code %s), want SourceChanged", perr, code)
			}
		} else {
			got := updateBindingEntry(t, plan.Update.InputBinding, "flip.bin")
			if got.SHA256 != updateBytesSHA(contentA) && got.SHA256 != updateBytesSHA(contentB) {
				t.Fatalf("plan froze mixed input content SHA %s", got.SHA256)
			}
		}
		if updateFileSHA256(t, arc) != before {
			t.Fatal("concurrent change plan changed the archive")
		}
	})
}

func TestUpdateInputBoundedDirectoryBatch(t *testing.T) {
	oracle7zz(t)
	t.Run("plan quota rejects a huge directory", func(t *testing.T) {
		policy := resourcebudget.Policy{MaxRunBytes: 1 << 20, SharedBytes: 1 << 20, MaxConcurrentRuns: 1, MaxEntries: 50, MaxListingBytes: 1 << 20}
		e := openUpdateEngine(t, &policy)
		root, _, target, arc := updateFixtureWithSources(t, archive.FormatZip, "a.txt")
		dir := filepath.Join(root, "inputs", "many")
		const n = 5000
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < n; i++ {
			p := filepath.Join(dir, fmt.Sprintf("f%05d", i))
			if err := os.WriteFile(p, nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		before := updateFileSHA256(t, arc)
		ref := publishRef(t, arc)
		_, perr := e.Plan(shortCtx(t), archive.Request{Operation: archive.OperationModify, Archive: &ref, TargetDir: target,
			Overwrite: archive.OverwriteReplace, Update: &archive.UpdateRequest{Mode: archive.UpdateSynchronize,
				Inputs: []archive.UpdateInput{{Source: dir, Path: "many"}}}})
		if code, _ := ErrorCodeOf(perr); code != CodeQuotaExceeded {
			t.Fatalf("quota plan = %v (code %s), want QuotaExceeded", perr, code)
		}
		if updateFileSHA256(t, arc) != before {
			t.Fatal("quota plan changed the archive")
		}
		updateAssertOnlyArchive(t, target, filepath.Base(arc))
	})
	t.Run("direct scan counts bounded batches on quota", func(t *testing.T) {
		root := t.TempDir()
		dir := filepath.Join(root, "dir")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		const n = 5000
		for i := 0; i < n; i++ {
			if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%05d", i)), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		calls, names := 0, 0
		readDir := func(f *os.File, batch int) ([]os.DirEntry, error) {
			entries, err := f.ReadDir(batch)
			calls++
			names += len(entries)
			return entries, err
		}
		limits := &resourcebudget.ListingLimits{MaxEntries: 50, MaxBytes: 1 << 20}
		entries, serr := scanUpdateInputsWith(shortCtx(t), []archive.UpdateInput{{Source: dir, Path: "dir"}}, limits, nil, "plan", readDir)
		if code, _ := ErrorCodeOf(serr); code != CodeQuotaExceeded {
			t.Fatalf("direct scan = %v (code %s), want QuotaExceeded", serr, code)
		}
		if entries != nil {
			t.Fatalf("quota scan returned %d partial entries", len(entries))
		}
		if names <= 0 || names > updateInputReadDirBatchSize {
			t.Fatalf("ReadDir materialized %d names, want 1..%d (not the whole %d-entry directory)", names, updateInputReadDirBatchSize, n)
		}
		if calls > 2 {
			t.Fatalf("ReadDir called %d times, want a bounded small number", calls)
		}
	})
	t.Run("context cancel inside batch returns zero partial entries", func(t *testing.T) {
		root := t.TempDir()
		dir := filepath.Join(root, "dir")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		const n = 5000
		for i := 0; i < n; i++ {
			if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%05d", i)), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		calls, names := 0, 0
		readDir := func(f *os.File, batch int) ([]os.DirEntry, error) {
			entries, err := f.ReadDir(batch)
			calls++
			names += len(entries)
			cancel()
			return entries, err
		}
		limits := &resourcebudget.ListingLimits{MaxEntries: 100000, MaxBytes: 1 << 20}
		entries, serr := scanUpdateInputsWith(ctx, []archive.UpdateInput{{Source: dir, Path: "dir"}}, limits, nil, "plan", readDir)
		if code, _ := ErrorCodeOf(serr); code != CodeCancelled {
			t.Fatalf("canceled batch scan = %v (code %s), want Cancelled", serr, code)
		}
		if entries != nil {
			t.Fatalf("canceled scan returned %d partial entries", len(entries))
		}
		if names <= 0 || names > updateInputReadDirBatchSize {
			t.Fatalf("canceled scan ReadDir materialized %d names, want <= %d", names, updateInputReadDirBatchSize)
		}
		if calls != 1 {
			t.Fatalf("canceled scan ReadDir calls = %d, want 1", calls)
		}
	})
	t.Run("direct scan reads every batch and canonical binding is sorted", func(t *testing.T) {
		root := t.TempDir()
		dir := filepath.Join(root, "dir")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		const n = 300
		for i := 0; i < n; i++ {
			if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%05d", i)), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		calls, names := 0, 0
		readDir := func(f *os.File, batch int) ([]os.DirEntry, error) {
			entries, err := f.ReadDir(batch)
			calls++
			names += len(entries)
			return entries, err
		}
		limits := &resourcebudget.ListingLimits{MaxEntries: 10000, MaxBytes: 1 << 20}
		entries, serr := scanUpdateInputsWith(shortCtx(t), []archive.UpdateInput{{Source: dir, Path: "dir"}}, limits, nil, "plan", readDir)
		if serr != nil {
			t.Fatalf("direct scan: %v", serr)
		}
		if names != n {
			t.Fatalf("read %d names, want all %d", names, n)
		}
		wantCalls := (n + updateInputReadDirBatchSize - 1) / updateInputReadDirBatchSize
		if calls < wantCalls || calls > wantCalls+1 {
			t.Fatalf("ReadDir calls = %d, want %d bounded batches plus at most one EOF read", calls, wantCalls)
		}
		if len(entries) != n+1 {
			t.Fatalf("scan entries = %d, want %d", len(entries), n+1)
		}
		binding, berr := archive.UpdateInputBindingFromEntries(entries)
		if berr != nil {
			t.Fatalf("binding: %v", berr)
		}
		for i := 1; i < len(binding.Entries); i++ {
			if binding.Entries[i-1].Path >= binding.Entries[i].Path {
				t.Fatalf("binding entries are not canonically sorted: %q then %q", binding.Entries[i-1].Path, binding.Entries[i].Path)
			}
		}
	})
}

func TestUpdateInputListingEstimateCountsSourceAndIdentity(t *testing.T) {
	id, err := safefs.ParseFileIdentity("v1:0000000000000001:00000000000000000000000000000004")
	if err != nil {
		t.Fatal(err)
	}
	parent, err := safefs.ParseFileIdentity("v1:0000000000000001:00000000000000000000000000000001")
	if err != nil {
		t.Fatal(err)
	}
	entry := safefs.StageEntry{Identity: id}
	const source = "/abs/source/x"
	// safefs.FileIdentity.String() is "v1:" + 16 hex + ":" + 32 hex = 52 bytes.
	identityLen, parentLen := len(entry.Identity.String()), len(parent.String())
	if identityLen != 52 || parentLen != 52 {
		t.Fatalf("identity strings are not 52 bytes: %d/%d", identityLen, parentLen)
	}
	exact := int64(640 + len("p") + len(source) + identityLen + parentLen)
	meter, merr := newListingMeter(&resourcebudget.ListingLimits{MaxEntries: 10, MaxBytes: exact})
	if merr != nil {
		t.Fatal(merr)
	}
	scan := &updateInputScan{ctx: context.Background(), stage: "plan", meter: meter}
	if err := scan.chargeEntry("p", source, entry, parent.String()); err != nil {
		t.Fatalf("charge at exact estimate failed: %v", err)
	}
	if meter.Entries() != 1 || meter.Bytes() != exact {
		t.Fatalf("meter entries/bytes = %d/%d, want 1/%d (the shared 640-byte overhead is counted once)", meter.Entries(), meter.Bytes(), exact)
	}
	// One byte less than the estimate (which includes 104 identity bytes) fails.
	meterSmall, merr := newListingMeter(&resourcebudget.ListingLimits{MaxEntries: 10, MaxBytes: exact - 1})
	if merr != nil {
		t.Fatal(merr)
	}
	scanSmall := &updateInputScan{ctx: context.Background(), stage: "plan", meter: meterSmall}
	if code, _ := ErrorCodeOf(scanSmall.chargeEntry("p", source, entry, parent.String())); code != CodeQuotaExceeded {
		t.Fatalf("estimate-1 charge code = %s, want QuotaExceeded (identity bytes must count)", code)
	}
	// The same path and identities with a longer Source exceeds the same limit.
	meterLong, merr := newListingMeter(&resourcebudget.ListingLimits{MaxEntries: 10, MaxBytes: exact})
	if merr != nil {
		t.Fatal(merr)
	}
	scanLong := &updateInputScan{ctx: context.Background(), stage: "plan", meter: meterLong}
	if code, _ := ErrorCodeOf(scanLong.chargeEntry("p", "/abs/source/xxxxxxxx", entry, parent.String())); code != CodeQuotaExceeded {
		t.Fatalf("longer source charge code = %s, want QuotaExceeded (source bytes must count)", code)
	}
}

func boundedTreeSnapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return rerr
		}
		info, ierr := d.Info()
		if ierr != nil {
			return ierr
		}
		if d.IsDir() {
			out[rel] = "dir:" + info.Mode().String()
			return nil
		}
		data, rerr := os.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		sum := sha256.Sum256(data)
		out[rel] = hex.EncodeToString(sum[:]) + ":" + info.Mode().String() + ":" + info.ModTime().String()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestUpdateInputBindingReadOnlySource(t *testing.T) {
	oracle7zz(t)
	e := openUpdateEngine(t, nil)
	future := time.Now().Add(10 * time.Second)
	root, _, target, arc := updateFixture(t, archive.FormatZip)
	dir := filepath.Join(root, "inputs", "dir")
	updateWriteFile(t, filepath.Join(dir, "sub", "nested.txt"), []byte("nested v1"))
	updateWriteFile(t, filepath.Join(dir, "empty.txt"), nil)
	if err := os.MkdirAll(filepath.Join(dir, "emptyDir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(dir, "sub", "nested.txt"), future, future); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, "sub", "nested.txt"), 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, "empty.txt"), 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, "sub"), 0o500); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, "emptyDir"), 0o500); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				return os.Chmod(p, 0o755)
			}
			return os.Chmod(p, 0o644)
		})
	}()
	before := boundedTreeSnapshot(t, dir)
	plan := updatePlanRequest(t, e, arc, target, &archive.UpdateRequest{Mode: archive.UpdateSynchronize,
		Inputs: []archive.UpdateInput{{Source: dir, Path: "dir"}}})
	if got := boundedTreeSnapshot(t, dir); !reflect.DeepEqual(before, got) {
		t.Fatalf("Plan changed the read-only source tree")
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("Plan removed the source dir: %v", err)
	}
	res, err := e.Run(shortCtx(t), plan, archive.RunOptions{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Status != archive.RunCompleted {
		t.Fatalf("Run status = %s, want completed", res.Status)
	}
	if got := boundedTreeSnapshot(t, dir); !reflect.DeepEqual(before, got) {
		t.Fatalf("Run changed the read-only source tree")
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("Run removed the source dir: %v", err)
	}
	updateAssertOnlyArchive(t, target, filepath.Base(arc))
}
