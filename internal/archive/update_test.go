package archive

import (
	"encoding/json"
	"errors"
	"hash/crc32"
	"strings"
	"testing"
	"time"
)

func testUpdateFT(t time.Time) uint64 {
	ns := t.UnixNano()
	sec := ns / 1_000_000_000
	nsec := ns % 1_000_000_000
	if nsec < 0 {
		nsec += 1_000_000_000
		sec--
	}
	return uint64(sec+unixTimeOffset)*10_000_000 + uint64(nsec/100)
}

func testOldFile(idx uint32, path string, size int64, mt time.Time) UpdateOldEntry {
	return UpdateOldEntry{
		Index: idx, Path: path, Size: size, HasSize: true,
		CRC32: crc32.ChecksumIEEE([]byte(path)), HasCRC: true,
		Method: "Deflate", HasMTime: true, MTimeFiletime: testUpdateFT(mt),
		MTimePrec: 23, HasTimeType: true, TimeType: UpdateTimeTypeWindows,
		HasFileTimeType: true, FileTimeType: UpdateTimeTypeWindows,
		CommentState: MetadataCommentAbsent,
	}
}

func testOldDir(idx uint32, path string, mt time.Time) UpdateOldEntry {
	e := testOldFile(idx, path, 0, mt)
	e.Directory = true
	e.HasCRC = false
	e.CRC32 = 0
	e.Method = "Store"
	return e
}

func testInputFile(path string, size int64, mt time.Time, sha string) UpdateInputEntry {
	return UpdateInputEntry{
		Path: path, Source: "/abs/" + path, Size: size, StatSize: size,
		MTimeNano: mt.UnixNano(), CRC32: crc32.ChecksumIEEE([]byte(sha)), SHA256: sha,
	}
}

func testInputDir(path string, mt time.Time) UpdateInputEntry {
	return UpdateInputEntry{Path: path, Source: "/abs/" + path, Directory: true, MTimeNano: mt.UnixNano()}
}

func testInputSpec(mode UpdateMode, paths ...string) UpdateSpec {
	spec := UpdateSpec{Mode: mode}
	for _, p := range paths {
		spec.Inputs = append(spec.Inputs, UpdateInput{Source: "/abs/" + p, Path: p})
	}
	return spec
}

func TestUpdateModeAndValidateRequest(t *testing.T) {
	for _, mode := range []UpdateMode{UpdateAddAndReplace, UpdateUpdateAndAdd, UpdateFreshen, UpdateSynchronize} {
		if !mode.Valid() {
			t.Fatalf("mode %q is not valid", mode)
		}
	}
	for _, mode := range []UpdateMode{"", "replaceAll", "sync"} {
		if mode.Valid() {
			t.Fatalf("mode %q unexpectedly valid", mode)
		}
	}

	if err := (UpdateRequest{Mode: UpdateAddAndReplace, Inputs: []UpdateInput{{Source: "/abs/a.txt", Path: "a.txt"}}}).Validate(); err != nil {
		t.Fatalf("valid input request rejected: %v", err)
	}
	for name, req := range map[string]UpdateRequest{
		"mode without inputs": {Mode: UpdateFreshen},
		"inputs without mode": {Inputs: []UpdateInput{{Source: "/abs/a.txt", Path: "a.txt"}}},
		"empty actions":       {},
		"mixed actions": {Mode: UpdateAddAndReplace, Inputs: []UpdateInput{{Source: "/abs/a.txt", Path: "a.txt"}},
			DeleteIndices: []uint32{0}},
		"duplicate input path": {Mode: UpdateAddAndReplace, Inputs: []UpdateInput{
			{Source: "/abs/a.txt", Path: "a.txt"}, {Source: "/other/a.txt", Path: "a.txt"}}},
		"input name mismatch":   {Mode: UpdateAddAndReplace, Inputs: []UpdateInput{{Source: "/abs/a.txt", Path: "b.txt"}}},
		"relative input source": {Mode: UpdateAddAndReplace, Inputs: []UpdateInput{{Source: "a.txt", Path: "a.txt"}}},
		"bad input path":        {Mode: UpdateAddAndReplace, Inputs: []UpdateInput{{Source: "/abs/a.txt", Path: "../a.txt"}}},
		"duplicate delete":      {DeleteIndices: []uint32{1, 1}},
		"duplicate rename":      {Renames: []UpdateRename{{Index: 0, Path: "x"}, {Index: 0, Path: "y"}}},
		"rename deleted":        {DeleteIndices: []uint32{0}, Renames: []UpdateRename{{Index: 0, Path: "x"}}},
		"comment deleted":       {DeleteIndices: []uint32{0}, Comments: []UpdateComment{{Index: 0, Comment: "x"}}},
		"duplicate comment":     {Comments: []UpdateComment{{Index: 0, Comment: "x"}, {Index: 0, Comment: "y"}}},
		"comment with NUL":      {Comments: []UpdateComment{{Index: 0, Comment: "a\x00b"}}},
		"comment too long":      {Comments: []UpdateComment{{Index: 0, Comment: strings.Repeat("x", UpdateMaxCommentBytes+1)}}},
		"bad rename path":       {Renames: []UpdateRename{{Index: 0, Path: "/abs"}}},
	} {
		if err := req.Validate(); err == nil {
			t.Fatalf("%s: invalid request accepted", name)
		}
	}
}

func TestUpdateSpecValidateAndClone(t *testing.T) {
	base := UpdateSpec{
		Mode:          UpdateAddAndReplace,
		Inputs:        []UpdateInput{{Source: "/abs/a.txt", Path: "a.txt"}},
		DeleteIndices: []uint32{1, 2},
		Renames:       []UpdateRename{{Index: 3, Path: "new.txt"}},
		Comments:      []UpdateComment{{Index: 4, Comment: "note"}},
		SourceSHA256:  strings.Repeat("a", 64), SourceSize: 10, SourceMTimeNano: 11,
		TargetIdentity:     "v1:0000000000000001:00000000000000000000000000000002",
		TargetRootIdentity: "v1:0000000000000001:00000000000000000000000000000003",
		SourceEncrypted:    true,
	}
	// Inputs and explicit actions are mutually exclusive; use two specs for a
	// valid input spec and a valid explicit spec.
	inputSpec := base
	inputSpec.DeleteIndices, inputSpec.Renames, inputSpec.Comments = nil, nil, nil
	if err := inputSpec.Validate(); err != nil {
		t.Fatalf("valid input spec rejected: %v", err)
	}
	explicit := base
	explicit.Mode, explicit.Inputs = "", nil
	if err := explicit.Validate(); err != nil {
		t.Fatalf("valid explicit spec rejected: %v", err)
	}
	for name, mutate := range map[string]func(*UpdateSpec){
		"short sha":           func(s *UpdateSpec) { s.SourceSHA256 = "abc" },
		"uppercase sha":       func(s *UpdateSpec) { s.SourceSHA256 = strings.Repeat("A", 64) },
		"zero size":           func(s *UpdateSpec) { s.SourceSize = 0 },
		"empty target id":     func(s *UpdateSpec) { s.TargetIdentity = "" },
		"padded target id":    func(s *UpdateSpec) { s.TargetIdentity = " v1:x " },
		"newline root id":     func(s *UpdateSpec) { s.TargetRootIdentity = "v1:x\ny" },
		"bad mode":            func(s *UpdateSpec) { s.Mode = "bogus" },
		"no mode with inputs": func(s *UpdateSpec) { s.Mode = "" },
	} {
		cp := inputSpec
		mutate(&cp)
		if err := cp.Validate(); err == nil {
			t.Fatalf("%s: invalid spec accepted", name)
		}
	}

	clone := base.Clone()
	clone.Inputs[0].Path = "changed"
	clone.DeleteIndices[0] = 99
	clone.Renames[0].Path = "changed"
	clone.Comments[0].Comment = "changed"
	if base.Inputs[0].Path != "a.txt" || base.DeleteIndices[0] != 1 ||
		base.Renames[0].Path != "new.txt" || base.Comments[0].Comment != "note" {
		t.Fatalf("Clone aliased mutable slices: %+v", base)
	}
	req := UpdateRequest{Mode: base.Mode, Inputs: base.Inputs, DeleteIndices: base.DeleteIndices,
		Renames: base.Renames, Comments: base.Comments}
	rclone := req.Clone()
	rclone.Inputs[0].Path = "changed"
	if req.Inputs[0].Path != "a.txt" {
		t.Fatalf("UpdateRequest.Clone aliased inputs")
	}
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	var back UpdateRequest
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if len(back.Inputs) != 1 || back.Inputs[0] != req.Inputs[0] || len(back.DeleteIndices) != 2 {
		t.Fatalf("request JSON roundtrip = %+v", back)
	}
	if strings.Contains(strings.ToLower(string(raw)), "password") || strings.Contains(strings.ToLower(string(raw)), "secret") {
		t.Fatalf("request JSON has a credential-like field: %s", raw)
	}
}

func TestValidateUpdatePath(t *testing.T) {
	for _, p := range []string{"a", "a.txt", "dir/b.txt", "caf\u00e9/\u65e5\u672c\u8a9e.txt"} {
		if err := ValidateUpdatePath(p); err != nil {
			t.Fatalf("path %q rejected: %v", p, err)
		}
	}
	for _, p := range []string{
		"", "/abs", "a\\b", "../a", "a/./b", "a//b", "a/", "a/ ", "a./b", "a/b.", "a:b",
		"CON", "dir/nul.txt", "COM1", "a\x00b", "a\x01b", strings.Repeat("x", UpdateMaxPathBytes+1),
		"cafe\u0301/a",
	} {
		if err := ValidateUpdatePath(p); err == nil {
			t.Fatalf("path %q accepted", p)
		}
	}
}

func TestCompareUpdateTimesWindowsAndFallback(t *testing.T) {
	base := time.Date(2020, 1, 2, 3, 4, 5, 123456700, time.UTC)
	summary := UpdateMetadataSummary{HasFileTimeType: true, FileTimeType: UpdateTimeTypeWindows}
	old := UpdateOldEntry{HasMTime: true, MTimeFiletime: testUpdateFT(base), MTimePrec: 23,
		HasTimeType: true, TimeType: UpdateTimeTypeWindows}
	comp := func(tm time.Time) int {
		t.Helper()
		got, err := CompareUpdateTimes(old, testInputFile("a.txt", 1, tm, "sha"), summary)
		if err != nil {
			t.Fatalf("CompareUpdateTimes(%v): %v", tm, err)
		}
		return got
	}
	if got := comp(base); got != 0 {
		t.Fatalf("equal 100ns time = %d", got)
	}
	if got := comp(base.Add(50 * time.Nanosecond)); got != 0 {
		t.Fatalf("+50ns below 100ns precision = %d, want 0", got)
	}
	if got := comp(base.Add(99 * time.Nanosecond)); got != 0 {
		t.Fatalf("+99ns below 100ns tick = %d, want 0", got)
	}
	if got := comp(base.Add(100 * time.Nanosecond)); got != 1 {
		t.Fatalf("+100ns = %d, want 1", got)
	}
	if got := comp(base.Add(-100 * time.Nanosecond)); got != -1 {
		t.Fatalf("-100ns = %d, want -1", got)
	}

	// Old pre-precision metadata falls back to the archive file time type.
	fallbackOld := UpdateOldEntry{HasMTime: true, MTimeFiletime: testUpdateFT(base)}
	got, err := CompareUpdateTimes(fallbackOld, testInputFile("a.txt", 1, base.Add(50*time.Nanosecond), "sha"), summary)
	if err != nil || got != 0 {
		t.Fatalf("windows fallback +50ns = %d, %v; want 0", got, err)
	}
	got, err = CompareUpdateTimes(fallbackOld, testInputFile("a.txt", 1, base.Add(100*time.Nanosecond), "sha"), summary)
	if err != nil || got != 1 {
		t.Fatalf("windows fallback +100ns = %d, %v; want 1", got, err)
	}

	// A per-item kpidTimeType value overrides the archive file time type.
	timeTypedOld := UpdateOldEntry{HasMTime: true, MTimeFiletime: testUpdateFT(base), HasTimeType: true, TimeType: UpdateTimeTypeWindows}
	unixSummary := UpdateMetadataSummary{HasFileTimeType: true, FileTimeType: UpdateTimeTypeUnix}
	got, err = CompareUpdateTimes(timeTypedOld, testInputFile("a.txt", 1, base.Add(50*time.Nanosecond), "sha"), unixSummary)
	if err != nil || got != 0 {
		t.Fatalf("windows time type over unix summary +50ns = %d, %v; want 0", got, err)
	}
}

func TestCompareUpdateTimesUnix(t *testing.T) {
	base := time.Date(2020, 1, 2, 3, 4, 6, 500_000_000, time.UTC)
	old := UpdateOldEntry{HasMTime: true, MTimeFiletime: testUpdateFT(base), HasTimeType: true, TimeType: UpdateTimeTypeUnix}
	summary := UpdateMetadataSummary{HasFileTimeType: true, FileTimeType: UpdateTimeTypeWindows}
	check := func(tm time.Time, want int) {
		t.Helper()
		got, err := CompareUpdateTimes(old, testInputFile("a.txt", 1, tm, "sha"), summary)
		if err != nil || got != want {
			t.Fatalf("unix compare %v = %d, %v; want %d", tm, got, err, want)
		}
	}
	check(base, 0)
	check(base.Add(400*time.Millisecond), 0) // same Unix second
	check(base.Add(500*time.Millisecond), 1) // next second
	check(base.Add(-600*time.Millisecond), -1)
	// Saturation: archive Unix timestamp 0 compares in 32-bit mode.
	epoch := time.Unix(0, 0).UTC()
	satOld := UpdateOldEntry{HasMTime: true, MTimeFiletime: testUpdateFT(epoch), MTimePrec: 1}
	got, err := CompareUpdateTimes(satOld, testInputFile("a.txt", 1, epoch.Add(500*time.Millisecond), "sha"), summary)
	if err != nil || got != 0 {
		t.Fatalf("unix epoch saturation +0.5s = %d, %v; want 0", got, err)
	}
	got, err = CompareUpdateTimes(satOld, testInputFile("a.txt", 1, epoch.Add(1*time.Second), "sha"), summary)
	if err != nil || got != 1 {
		t.Fatalf("unix epoch saturation +1s = %d, %v; want 1", got, err)
	}
}

func TestCompareUpdateTimesDOS(t *testing.T) {
	// 7-Zip's FileTime_To_DosTime adds (2s - 1 quantum) and truncates to
	// seconds, so a DOS timestamp represents the next even second. The real
	// worker was probed with an old even-second DOS ZIP at T0:
	// T0 and T0-1s/T0-0.5s compare equal; T0+1s, T0+2s and T0+0.1s are newer;
	// T0-2s is older.
	t0 := time.Date(2020, 1, 2, 3, 4, 6, 0, time.UTC)
	old := UpdateOldEntry{HasMTime: true, MTimeFiletime: testUpdateFT(t0), MTimePrec: 2,
		HasTimeType: true, TimeType: UpdateTimeTypeDOS}
	summary := UpdateMetadataSummary{HasFileTimeType: true, FileTimeType: UpdateTimeTypeWindows}
	check := func(tm time.Time, want int) {
		t.Helper()
		got, err := CompareUpdateTimes(old, testInputFile("a.txt", 1, tm, "sha"), summary)
		if err != nil || got != want {
			t.Fatalf("dos compare delta %v = %d, %v; want %d", tm.Sub(t0), got, err, want)
		}
	}
	check(t0, 0)
	check(t0.Add(-1*time.Second), 0)
	check(t0.Add(-500*time.Millisecond), 0)
	check(t0.Add(-2*time.Second), -1)
	check(t0.Add(1*time.Second), 1)
	check(t0.Add(2*time.Second), 1)
	check(t0.Add(100*time.Millisecond), 1)
	check(t0.Add(500*time.Millisecond), 1)
	check(t0.Add(-3*time.Second), -1)

	// Fallback to the archive file time type when item precision/time type is
	// absent.
	fallbackOld := UpdateOldEntry{HasMTime: true, MTimeFiletime: testUpdateFT(t0)}
	dosSummary := UpdateMetadataSummary{HasFileTimeType: true, FileTimeType: UpdateTimeTypeDOS}
	got, err := CompareUpdateTimes(fallbackOld, testInputFile("a.txt", 1, t0.Add(time.Second), "sha"), dosSummary)
	if err != nil || got != 1 {
		t.Fatalf("dos fallback +1s = %d, %v; want 1", got, err)
	}
}

func TestCompareUpdateTimesHighPrecisionAndInvalid(t *testing.T) {
	base := time.Date(2020, 1, 2, 3, 4, 5, 123456750, time.UTC)
	ft := testUpdateFT(base)
	old := UpdateOldEntry{HasMTime: true, MTimeFiletime: ft, MTimePrec: 25, MTimeNs100: 50}
	summary := UpdateMetadataSummary{HasFileTimeType: true, FileTimeType: UpdateTimeType1ns}
	check := func(tm time.Time, want int) {
		t.Helper()
		got, err := CompareUpdateTimes(old, testInputFile("a.txt", 1, tm, "sha"), summary)
		if err != nil || got != want {
			t.Fatalf("1ns compare = %d, %v; want %d", got, err, want)
		}
	}
	check(base, 0)
	// Adding 1ns changes only the sub-100ns part.
	check(base.Add(time.Nanosecond), 1)
	check(base.Add(-time.Nanosecond), -1)
	check(base.Add(50*time.Nanosecond), 1)
	check(base.Add(100*time.Nanosecond), 1)

	noMTime := UpdateOldEntry{}
	if got, err := CompareUpdateTimes(noMTime, testInputFile("a.txt", 1, base, "sha"), summary); err != nil || got != 0 {
		t.Fatalf("no mtime = %d, %v; want 0, nil", got, err)
	}
	for name, bad := range map[string]UpdateOldEntry{
		"precision too large": {HasMTime: true, MTimePrec: 26},
		"ns100 too large":     {HasMTime: true, MTimePrec: 25, MTimeNs100: 100},
		"ns100 without prec":  {HasMTime: true, MTimePrec: 0, MTimeNs100: 1},
	} {
		if _, err := CompareUpdateTimes(bad, testInputFile("a.txt", 1, base, "sha"), summary); err == nil {
			t.Fatalf("%s: invalid old time accepted", name)
		} else if !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s: error %v is not ErrInvalid", name, err)
		}
	}
	for name, sum := range map[string]UpdateMetadataSummary{
		"bad file time type": {HasFileTimeType: true, FileTimeType: "bogus"},
	} {
		bad := UpdateOldEntry{HasMTime: true, MTimeFiletime: ft}
		if _, err := CompareUpdateTimes(bad, testInputFile("a.txt", 1, base, "sha"), sum); err == nil {
			t.Fatalf("%s: invalid summary accepted", name)
		}
	}
	badTT := UpdateOldEntry{HasMTime: true, MTimeFiletime: ft, HasTimeType: true, TimeType: "bogus"}
	if _, err := CompareUpdateTimes(badTT, testInputFile("a.txt", 1, base, "sha"), summary); err == nil {
		t.Fatalf("invalid per-item time type accepted")
	}
}

func TestResolveUpdateModes(t *testing.T) {
	t0 := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	old := []UpdateOldEntry{
		testOldFile(0, "newer.txt", 5, t0),
		testOldFile(1, "older.txt", 5, t0),
		testOldFile(2, "same.txt", 3, t0),
		testOldFile(3, "unknown.txt", 3, t0),
		testOldFile(4, "onlyin.txt", 2, t0),
		testOldFile(5, "outside.txt", 2, t0),
		testOldDir(6, "dir", t0),
		testOldFile(7, "dir/inside.txt", 4, t0),
	}
	inputs := []UpdateInputEntry{
		testInputFile("newer.txt", 5, t0.Add(-10*time.Second), "newer-input"), // NewInArchive
		testInputFile("older.txt", 5, t0.Add(10*time.Second), "older-input"),  // OldInArchive
		testInputFile("same.txt", 3, t0, "same-input"),                        // SameFiles
		testInputFile("unknown.txt", 4, t0, "unknown-input"),                  // UnknowNewer
		testInputFile("new.txt", 3, t0.Add(5*time.Second), "new-input"),       // OnlyOnDisk
		testInputDir("dir", t0), // SameFiles directory
		testInputFile("dir/other.txt", 3, t0.Add(5*time.Second), "other-input"), // OnlyOnDisk
	}
	top := []string{"newer.txt", "older.txt", "same.txt", "unknown.txt", "new.txt", "dir"}
	cases := []struct {
		mode      UpdateMode
		absent    []string
		fromInput map[string]bool
	}{
		{UpdateAddAndReplace, nil, map[string]bool{
			"newer.txt": true, "older.txt": true, "same.txt": true, "unknown.txt": true,
			"new.txt": true, "onlyin.txt": false, "outside.txt": false,
			"dir": true, "dir/inside.txt": false, "dir/other.txt": true,
		}},
		{UpdateUpdateAndAdd, nil, map[string]bool{
			"newer.txt": false, "older.txt": true, "same.txt": false, "unknown.txt": true,
			"new.txt": true, "onlyin.txt": false, "outside.txt": false,
			"dir": false, "dir/inside.txt": false, "dir/other.txt": true,
		}},
		{UpdateFreshen, []string{"new.txt", "dir/other.txt"}, map[string]bool{
			"newer.txt": false, "older.txt": true, "same.txt": false, "unknown.txt": true,
			"onlyin.txt": false, "outside.txt": false,
			"dir": false, "dir/inside.txt": false,
		}},
		{UpdateSynchronize, []string{"dir/inside.txt"}, map[string]bool{
			"newer.txt": false, "older.txt": true, "same.txt": false, "unknown.txt": true,
			"new.txt": true, "onlyin.txt": false, "outside.txt": false,
			"dir": false, "dir/other.txt": true,
		}},
	}
	for _, tc := range cases {
		t.Run(string(tc.mode), func(t *testing.T) {
			res, err := ResolveUpdate(old, inputs, testInputSpec(tc.mode, top...))
			if err != nil {
				t.Fatalf("ResolveUpdate: %v", err)
			}
			want := len(tc.fromInput)
			if len(res.Expected) != want {
				t.Fatalf("expected paths = %v (len %d), want len %d", res.FinalPaths, len(res.Expected), want)
			}
			for _, p := range tc.absent {
				if _, ok := res.Expected[p]; ok {
					t.Fatalf("path %q should be absent in mode %s", p, tc.mode)
				}
			}
			for p, wantInput := range tc.fromInput {
				exp, ok := res.Expected[p]
				if !ok {
					t.Fatalf("path %q missing from expected %v", p, res.FinalPaths)
				}
				if wantInput {
					if exp.FromOldIndex != nil || exp.FromInputSource == "" {
						t.Fatalf("path %q should come from input: %+v", p, exp)
					}
					if exp.FromInputSource != "/abs/"+p {
						t.Fatalf("path %q input source = %q", p, exp.FromInputSource)
					}
				} else {
					if exp.FromOldIndex == nil || exp.FromInputSource != "" {
						t.Fatalf("path %q should come from old: %+v", p, exp)
					}
					if exp.FromOldPath != p {
						t.Fatalf("path %q old path = %q", p, exp.FromOldPath)
					}
				}
			}
			wantRetained := make([]uint32, 0)
			for _, e := range old {
				p := e.Path
				if tc.mode == UpdateSynchronize && p == "dir/inside.txt" {
					continue
				}
				if wantInput, ok := tc.fromInput[p]; ok && !wantInput {
					wantRetained = append(wantRetained, e.Index)
				}
			}
			if len(res.RetainedOld) != len(wantRetained) {
				t.Fatalf("RetainedOld = %v, want %v", res.RetainedOld, wantRetained)
			}
			for i := range wantRetained {
				if res.RetainedOld[i] != wantRetained[i] {
					t.Fatalf("RetainedOld = %v, want %v", res.RetainedOld, wantRetained)
				}
			}
			if len(res.WireDelete) != 0 || len(res.WireRenames) != 0 || len(res.WireComments) != 0 {
				t.Fatalf("input update should have no explicit wire actions: %+v", res)
			}
		})
	}
}

func TestResolveUpdateModeConflictsAndParents(t *testing.T) {
	t0 := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	old := []UpdateOldEntry{testOldFile(0, "README.md", 3, t0), testOldDir(1, "dir", t0), testOldFile(2, "dir/a.txt", 3, t0)}
	// Input path diagnostics read the archive path, not the source path. Use a
	// distinct source basename mismatch as a separate validation case; cases
	// here vary the archive tree or kind.
	baseSpec := testInputSpec(UpdateAddAndReplace, "dir")
	cases := []struct {
		name   string
		inputs []UpdateInputEntry
		spec   UpdateSpec
	}{
		{"neutral old/input collision", []UpdateInputEntry{testInputDir("dir", t0), testInputFile("readme.md", 3, t0, "sha")}, testInputSpec(UpdateAddAndReplace, "dir", "readme.md")},
		{"kind mismatch", []UpdateInputEntry{{Path: "dir", Source: "/abs/dir", Size: 3, StatSize: 3, MTimeNano: t0.UnixNano(), SHA256: "sha"}}, testInputSpec(UpdateAddAndReplace, "dir")},
		{"missing parent", []UpdateInputEntry{testInputFile("newdir/x.txt", 1, t0, "sha")}, testInputSpec(UpdateAddAndReplace, "newdir/x.txt")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ResolveUpdate(old, tc.inputs, tc.spec); err == nil {
				t.Fatal("conflict accepted")
			}
		})
	}
	// A valid input tree under an existing directory resolves.
	inputs := []UpdateInputEntry{testInputDir("dir", t0), testInputFile("dir/new.txt", 3, t0, "new")}
	if _, err := ResolveUpdate(old, inputs, baseSpec); err != nil {
		t.Fatalf("valid input tree rejected: %v", err)
	}
}

func TestResolveUpdateExplicitActions(t *testing.T) {
	t0 := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	old := []UpdateOldEntry{
		testOldFile(0, "a.txt", 3, t0),
		testOldDir(1, "dir", t0),
		testOldFile(2, "dir/b.txt", 3, t0),
		testOldFile(3, "keep.txt", 3, t0),
	}
	byPath := func(res UpdateResolved, p string) UpdateExpectedEntry {
		t.Helper()
		e, ok := res.Expected[p]
		if !ok {
			t.Fatalf("missing expected path %q in %v", p, res.FinalPaths)
		}
		return e
	}
	t.Run("delete directory cascades", func(t *testing.T) {
		res, err := ResolveUpdate(old, nil, UpdateSpec{DeleteIndices: []uint32{1}})
		if err != nil {
			t.Fatalf("resolve: %v", err)
		}
		if len(res.Expected) != 2 {
			t.Fatalf("expected = %v", res.FinalPaths)
		}
		if _, ok := res.Expected["dir"]; ok {
			t.Fatal("deleted directory still expected")
		}
		if _, ok := res.Expected["dir/b.txt"]; ok {
			t.Fatal("child of deleted directory still expected")
		}
		byPath(res, "a.txt")
		byPath(res, "keep.txt")
		if len(res.RetainedOld) != 2 || res.RetainedOld[0] != 0 || res.RetainedOld[1] != 3 {
			t.Fatalf("retained = %v", res.RetainedOld)
		}
	})
	t.Run("rename directory cascades", func(t *testing.T) {
		res, err := ResolveUpdate(old, nil, UpdateSpec{Renames: []UpdateRename{{Index: 1, Path: "newdir"}}})
		if err != nil {
			t.Fatalf("resolve: %v", err)
		}
		if len(res.Expected) != 4 {
			t.Fatalf("expected = %v", res.FinalPaths)
		}
		dir := byPath(res, "newdir")
		if dir.FromOldIndex == nil || *dir.FromOldIndex != 1 || dir.FromOldPath != "dir" || !dir.Directory {
			t.Fatalf("renamed dir = %+v", dir)
		}
		child := byPath(res, "newdir/b.txt")
		if child.FromOldIndex == nil || *child.FromOldIndex != 2 || child.FromOldPath != "dir/b.txt" {
			t.Fatalf("renamed child = %+v", child)
		}
		if _, ok := res.Expected["dir"]; ok {
			t.Fatal("old directory path still expected")
		}
		if len(res.WireRenames) != 1 || res.WireRenames[0].Path != "newdir" {
			t.Fatalf("wire renames = %+v", res.WireRenames)
		}
	})
	t.Run("delete all", func(t *testing.T) {
		res, err := ResolveUpdate(old, nil, UpdateSpec{DeleteIndices: []uint32{0, 1, 2, 3}})
		if err != nil {
			t.Fatalf("resolve: %v", err)
		}
		if len(res.Expected) != 0 || len(res.RetainedOld) != 0 || len(res.FinalPaths) != 0 {
			t.Fatalf("delete-all result = %+v", res)
		}
		if len(res.WireDelete) != 4 {
			t.Fatalf("wire delete = %v", res.WireDelete)
		}
	})
	t.Run("comment only", func(t *testing.T) {
		res, err := ResolveUpdate(old, nil, UpdateSpec{Comments: []UpdateComment{{Index: 0, Comment: "hello"}}})
		if err != nil {
			t.Fatalf("resolve: %v", err)
		}
		a := byPath(res, "a.txt")
		if a.CommentState != MetadataCommentPresent || a.Comment != "hello" {
			t.Fatalf("commented entry = %+v", a)
		}
		keep := byPath(res, "keep.txt")
		if keep.CommentState != MetadataCommentAbsent || keep.Comment != "" {
			t.Fatalf("unrelated comment changed: %+v", keep)
		}
		if len(res.WireComments) != 1 || res.WireComments[0].Comment != "hello" {
			t.Fatalf("wire comments = %+v", res.WireComments)
		}
	})
	t.Run("rename and comment on renamed item", func(t *testing.T) {
		res, err := ResolveUpdate(old, nil, UpdateSpec{Renames: []UpdateRename{{Index: 0, Path: "z.txt"}}, Comments: []UpdateComment{{Index: 0, Comment: "note"}}})
		if err != nil {
			t.Fatalf("resolve: %v", err)
		}
		z := byPath(res, "z.txt")
		if z.CommentState != MetadataCommentPresent || z.Comment != "note" || z.FromOldPath != "a.txt" {
			t.Fatalf("renamed commented entry = %+v", z)
		}
	})

	bad := map[string]UpdateSpec{
		"rename over existing path":  {Renames: []UpdateRename{{Index: 0, Path: "keep.txt"}}},
		"rename dir and child":       {Renames: []UpdateRename{{Index: 1, Path: "x"}, {Index: 2, Path: "y"}}},
		"rename below a file":        {Renames: []UpdateRename{{Index: 2, Path: "keep.txt/b.txt"}}},
		"neutral rename collision":   {Renames: []UpdateRename{{Index: 2, Path: "A.TXT"}}},
		"delete index out of range":  {DeleteIndices: []uint32{9}},
		"rename index out of range":  {Renames: []UpdateRename{{Index: 9, Path: "x"}}},
		"comment index out of range": {Comments: []UpdateComment{{Index: 9, Comment: "x"}}},
	}
	for name, spec := range bad {
		t.Run("reject "+name, func(t *testing.T) {
			if _, err := ResolveUpdate(old, nil, spec); err == nil {
				t.Fatalf("%s: invalid explicit update accepted", name)
			}
		})
	}
	if _, err := ResolveUpdate(old, nil, UpdateSpec{Comments: []UpdateComment{{Index: 0, Comment: "a"}, {Index: 3, Comment: "b"}}}); err == nil {
		t.Fatal("multiple comments accepted by this host path")
	}
}

func TestBindUpdateOldContent(t *testing.T) {
	idx := func(v uint32) *uint32 { return &v }
	newResolved := func(exp UpdateExpectedEntry) *UpdateResolved {
		return &UpdateResolved{Expected: map[string]UpdateExpectedEntry{"a.txt": exp}, RetainedOld: []uint32{0}}
	}
	decoded := func(path string, size int64, sha string) map[uint32]UpdateDecodedEntry {
		return map[uint32]UpdateDecodedEntry{0: {Path: path, Size: size, CRC32: crc32.ChecksumIEEE([]byte("old")), SHA256: sha}}
	}
	good := UpdateExpectedEntry{Path: "a.txt", FromOldIndex: idx(0), FromOldPath: "a.txt", Size: 3, HasSize: true,
		CRC32: crc32.ChecksumIEEE([]byte("old")), HasCRC: true}
	res := newResolved(good)
	if err := BindUpdateOldContent(res, decoded("a.txt", 3, "sha-old")); err != nil {
		t.Fatalf("valid bind: %v", err)
	}
	bound := res.Expected["a.txt"]
	if bound.SHA256 != "sha-old" || bound.Size != 3 || !bound.HasSize || !bound.HasCRC {
		t.Fatalf("bound entry = %+v", bound)
	}
	if err := BindUpdateOldContent(newResolved(good), decoded("a.txt", 4, "sha")); err == nil {
		t.Fatal("size mismatch accepted")
	}
	if err := BindUpdateOldContent(newResolved(good), decoded("a.txt", 3, "")); err == nil {
		t.Fatal("missing decoded sha accepted")
	}
	if err := BindUpdateOldContent(newResolved(good), decoded("b.txt", 3, "sha")); err == nil {
		t.Fatal("path mismatch accepted")
	}
	badCRC := good
	badCRC.CRC32++
	if err := BindUpdateOldContent(newResolved(badCRC), decoded("a.txt", 3, "sha")); err == nil {
		t.Fatal("CRC mismatch accepted")
	}
	if err := BindUpdateOldContent(newResolved(good), map[uint32]UpdateDecodedEntry{}); err == nil {
		t.Fatal("missing decoded old entry accepted")
	}
	if err := BindUpdateOldContent(newResolved(good), map[uint32]UpdateDecodedEntry{
		0: {Path: "a.txt", Size: 3, CRC32: crc32.ChecksumIEEE([]byte("old")), SHA256: "sha"},
		1: {Path: "extra.txt", Size: 1, SHA256: "extra"},
	}); err == nil {
		t.Fatal("extra decoded entry accepted")
	}
	if err := BindUpdateOldContent(&UpdateResolved{Expected: map[string]UpdateExpectedEntry{}}, decoded("a.txt", 3, "sha")); err == nil {
		t.Fatal("decoded entry not retained accepted")
	}

	// Directories carry no SHA; links are bound by target.
	dirRes := &UpdateResolved{Expected: map[string]UpdateExpectedEntry{
		"dir": {Path: "dir", Directory: true, FromOldIndex: idx(0), FromOldPath: "dir"},
	}, RetainedOld: []uint32{0}}
	if err := BindUpdateOldContent(dirRes, map[uint32]UpdateDecodedEntry{0: {Path: "dir", Directory: true}}); err != nil {
		t.Fatalf("valid directory bind: %v", err)
	}
	if err := BindUpdateOldContent(dirRes, map[uint32]UpdateDecodedEntry{0: {Path: "dir", Directory: true, LinkTarget: "x"}}); err == nil {
		t.Fatal("directory with link target accepted")
	}
	linkRes := &UpdateResolved{Expected: map[string]UpdateExpectedEntry{
		"link": {Path: "link", LinkTarget: "target", FromOldIndex: idx(0), FromOldPath: "link"},
	}, RetainedOld: []uint32{0}}
	if err := BindUpdateOldContent(linkRes, map[uint32]UpdateDecodedEntry{0: {Path: "link", LinkTarget: "target"}}); err != nil {
		t.Fatalf("valid link bind: %v", err)
	}
	if err := BindUpdateOldContent(linkRes, map[uint32]UpdateDecodedEntry{0: {Path: "link", LinkTarget: "other"}}); err == nil {
		t.Fatal("link target mismatch accepted")
	}
}

func TestValidateUpdatePlanStructural(t *testing.T) {
	t0 := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	old := []UpdateOldEntry{testOldFile(0, "README.md", 3, t0), testOldDir(1, "dir", t0)}
	// Plan-time top inputs have no content digest yet; reuse the read-time
	// validator path only for structure via ValidateUpdatePlan.
	top := []UpdateInputEntry{{Path: "dir", Source: "/abs/dir", Directory: true, MTimeNano: t0.UnixNano(), StatSize: 0}}
	if err := ValidateUpdatePlan(old, top, testInputSpec(UpdateAddAndReplace, "dir")); err != nil {
		t.Fatalf("valid plan rejected: %v", err)
	}
	badTop := []UpdateInputEntry{{Path: "readme.md", Source: "/abs/readme.md", MTimeNano: t0.UnixNano(), StatSize: 3}}
	if err := ValidateUpdatePlan(old, badTop, testInputSpec(UpdateAddAndReplace, "readme.md")); err == nil {
		t.Fatal("neutral input collision accepted at plan time")
	}
	if err := ValidateUpdatePlan(old, nil, testInputSpec(UpdateAddAndReplace, "dir")); err == nil {
		t.Fatal("missing top-level input accepted at plan time")
	}
	if err := ValidateUpdatePlan(old, top, UpdateSpec{DeleteIndices: []uint32{0, 0}}); err == nil {
		t.Fatal("duplicate delete accepted at plan time")
	}
	if err := ValidateUpdatePlan(old, top, UpdateSpec{Renames: []UpdateRename{{Index: 0, Path: "dir"}}}); err == nil {
		t.Fatal("rename conflict accepted at plan time")
	}
}
