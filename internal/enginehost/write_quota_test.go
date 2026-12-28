package enginehost

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mygozip/internal/archive"
	"mygozip/internal/safefs"
)

func quotaStagedFiles(t *testing.T, stage *safefs.Stage) []safefs.StageEntry {
	t.Helper()
	entries, err := stage.Entries(context.Background())
	if err != nil {
		t.Fatalf("Stage.Entries: %v", err)
	}
	var out []safefs.StageEntry
	for _, e := range entries {
		if e.Kind == safefs.OutputFile {
			out = append(out, e)
		}
	}
	return out
}

func TestStageLimitsValidationAndWire(t *testing.T) {
	valid := []*StageLimits{nil, {TotalBytes: 1}, {TotalBytes: 100, PerFileBytes: 100}}
	for _, l := range valid {
		if err := validateStageLimits(l); err != nil {
			t.Fatalf("validateStageLimits(%+v): %v", l, err)
		}
	}
	invalid := []*StageLimits{{TotalBytes: 0}, {TotalBytes: -1}, {TotalBytes: 10, PerFileBytes: -1}, {TotalBytes: 10, PerFileBytes: 11}}
	for _, l := range invalid {
		if err := validateStageLimits(l); err == nil {
			t.Fatalf("validateStageLimits(%+v) accepted invalid limits", l)
		}
	}

	legacyExtract, err := json.Marshal(extractApprovedWire{
		Type: "extractApproved", ID: 1, Path: "/tmp/a.7z", StageFD: 3,
		StageIdentity: "v1:1:2", Entries: []approvedEntryWire{},
	})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(legacyExtract, &fields); err != nil {
		t.Fatal(err)
	}
	if _, ok := fields["limits"]; ok {
		t.Fatalf("nil limits emitted a limits field: %s", legacyExtract)
	}
	legacyCreate, err := json.Marshal(createToStageWire{
		Type: "createToStage", ID: 2, StageFD: 3, StageIdentity: "v1:1:2",
		Archive: "out.7z", Format: "7z", Inputs: []string{"/tmp/in"}, Properties: []propertyWire{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(legacyCreate), "limits") {
		t.Fatalf("nil limits emitted a limits field: %s", legacyCreate)
	}

	withExtract, err := json.Marshal(extractApprovedWire{
		Type: "extractApproved", ID: 3, Path: "/tmp/a.7z", StageFD: 3,
		StageIdentity: "v1:1:2", Entries: []approvedEntryWire{},
		Limits: &StageLimits{TotalBytes: 2048, PerFileBytes: 512},
	})
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Limits *StageLimits `json:"limits"`
	}
	if err := json.Unmarshal(withExtract, &got); err != nil {
		t.Fatal(err)
	}
	if got.Limits == nil || got.Limits.TotalBytes != 2048 || got.Limits.PerFileBytes != 512 {
		t.Fatalf("extract limits wire = %s", withExtract)
	}
	withCreate, err := json.Marshal(createToStageWire{
		Type: "createToStage", ID: 4, StageFD: 3, StageIdentity: "v1:1:2",
		Archive: "out.7z", Format: "7z", Inputs: []string{"/tmp/in"}, Properties: []propertyWire{},
		Limits: &StageLimits{TotalBytes: 4096},
	})
	if err != nil {
		t.Fatal(err)
	}
	var createFields map[string]json.RawMessage
	if err := json.Unmarshal(withCreate, &createFields); err != nil {
		t.Fatal(err)
	}
	var createLimits map[string]json.RawMessage
	if err := json.Unmarshal(createFields["limits"], &createLimits); err != nil {
		t.Fatal(err)
	}
	if len(createLimits) != 1 || string(createLimits["totalBytes"]) != "4096" {
		t.Fatalf("create limits wire = %s", withCreate)
	}
}

func TestStageLimitsInvalidPreflightNoWorkerWrite(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged write output is only implemented on macOS")
	}
	srcPath := filepath.Join(t.TempDir(), "source.bin")
	if err := os.WriteFile(srcPath, []byte("source"), 0o600); err != nil {
		t.Fatal(err)
	}
	src, err := NewFileSource(srcPath)
	if err != nil {
		t.Fatal(err)
	}
	entries := []ApprovedEntry{{Index: 0, Path: writeRel(t, "out/file.txt"), Kind: safefs.OutputFile}}
	badLimits := []struct {
		name   string
		limits *StageLimits
	}{
		{"zero-total", &StageLimits{TotalBytes: 0}},
		{"negative-total", &StageLimits{TotalBytes: -1}},
		{"per-file-over-total", &StageLimits{TotalBytes: 10, PerFileBytes: 11}},
	}
	for _, tc := range badLimits {
		t.Run("extract "+tc.name, func(t *testing.T) {
			e, c := newWriteFake(t, "error-map")
			res, err := c.ExtractApproved(writeCtx(t), ExtractApprovedInput{
				Source: src, StageIdentifier: e.stage.Identity(), Map: entries, Limits: tc.limits,
			}, nil)
			requireCode(t, err, CodeInvalidRequest)
			if res.Outcome != StageOutcomePartialFailure || res.Receipt != nil || !res.Stats.NoArtifact ||
				!res.Stats.Failure || res.Stats.Code != CodeInvalidRequest || res.Stats.MapMismatch ||
				res.Stats.MissingItems != len(entries) {
				t.Fatalf("invalid limits result = %+v", res)
			}
			if _, perr := c.CapabilitiesRaw(writeCtx(t)); perr != nil {
				t.Fatalf("worker unusable after preflight rejection: %v", perr)
			}
			writeAssertNoEntry(t, filepath.Join(e.target, "out"))
		})
	}
	for _, tc := range badLimits {
		t.Run("create "+tc.name, func(t *testing.T) {
			e, c := newWriteFake(t, "error-map")
			res, err := c.CreateToStage(writeCtx(t), CreateToStageInput{
				StageIdentifier: e.stage.Identity(), OutputName: "x.7z", Format: archive.Format7z,
				InputPaths: []string{t.TempDir()}, Limits: tc.limits,
			}, nil)
			requireCode(t, err, CodeInvalidRequest)
			if res.Outcome != StageOutcomePartialFailure || res.Receipt != nil || !res.Stats.NoArtifact ||
				!res.Stats.Failure || res.Stats.Code != CodeInvalidRequest || res.Stats.MapMismatch ||
				res.Stats.MissingItems != 0 {
				t.Fatalf("invalid limits result = %+v", res)
			}
			if _, perr := c.CapabilitiesRaw(writeCtx(t)); perr != nil {
				t.Fatalf("worker unusable after preflight rejection: %v", perr)
			}
			writeAssertNoEntry(t, filepath.Join(e.target, "x.7z"))
		})
	}
}

func TestWorkerErrorMappingQuotaAndIO(t *testing.T) {
	c := &Client{}
	code := "quotaExceeded"
	msg := "the staged output exceeded its byte budget"
	ee := c.workerFrameError(&errorWire{Code: &code, Message: msg}, "extractApproved", "/tmp/a.7z")
	if ee.Code != CodeQuotaExceeded || !strings.Contains(ee.Error(), "quotaExceeded") {
		t.Fatalf("quota mapping = %+v (%v)", ee, ee)
	}
	code = "io"
	msg = "the staged output could not be written"
	ee = c.workerFrameError(&errorWire{Code: &code, Message: msg}, "createToStage", "out.7z")
	if ee.Code != CodeIO {
		t.Fatalf("io mapping = %+v (%v)", ee, ee)
	}
	code = "bad-but-not-quota"
	ee = c.workerFrameError(&errorWire{Code: &code, Message: "secret-value"}, "extractApproved", "/tmp/a.7z")
	if ee.Code == CodeQuotaExceeded || strings.Contains(ee.Error(), "secret-value") {
		t.Fatalf("unknown code mapping = %+v (%v)", ee, ee)
	}
}
func TestRealStageQuotaCreate(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged write output is only implemented on macOS")
	}
	_, inDir := writeCreateInput(t)
	inSnap := writeSnapshot(t, inDir)
	cases := []struct {
		name   string
		rel    string
		choice archive.Choice
	}{
		{"7z", "created.7z", archive.Choice{Format: archive.Format7z, Level: writeExplicitLevel(t, 7)}},
		{"zip", "created.zip", archive.Choice{Format: archive.FormatZip, Level: writeExplicitLevel(t, 5)}},
		{"tar", "created.tar", archive.Choice{Format: archive.FormatTar}},
	}
	for _, tc := range cases {
		t.Run("small/"+tc.name, func(t *testing.T) {
			sel := writeResolve(t, tc.choice)
			e := newWriteEnv(t)
			c := e.start(t)
			res, err := c.CreateToStage(writeCtx(t), CreateToStageInput{
				StageIdentifier: e.stage.Identity(), OutputName: tc.rel, Format: tc.choice.Format,
				InputPaths: []string{inDir}, Properties: sel.Properties,
				Limits: &StageLimits{TotalBytes: 1024},
			}, func(Progress) {})
			requireCode(t, err, CodeQuotaExceeded)
			if res.Outcome != StageOutcomePartialFailure || res.Receipt != nil || !res.Stats.NoArtifact ||
				!res.Stats.Failure || res.Stats.Code != CodeQuotaExceeded || res.Stats.MapMismatch || res.Stats.MissingItems != 0 {
				t.Fatalf("quota create result = %+v", res)
			}
			if files := quotaStagedFiles(t, e.stage); len(files) != 0 {
				t.Fatalf("quota failure left staged files: %+v", files)
			}
			writeAssertNoEntry(t, filepath.Join(e.target, filepath.FromSlash(tc.rel)))
			if _, perr := c.CapabilitiesRaw(writeCtx(t)); perr != nil {
				t.Fatalf("worker unusable after quota failure: %v", perr)
			}
			if _, cerr := e.root.Cleanup(e.stage); cerr != nil {
				t.Fatalf("Cleanup after quota failure: %v", cerr)
			}
			if entries, rerr := os.ReadDir(e.target); rerr != nil || len(entries) != 0 {
				t.Fatalf("target after quota cleanup = %v, err %v", entries, rerr)
			}
		})
		t.Run("high/"+tc.name, func(t *testing.T) {
			sel := writeResolve(t, tc.choice)
			e := newWriteEnv(t)
			c := e.start(t)
			res, err := c.CreateToStage(writeCtx(t), CreateToStageInput{
				StageIdentifier: e.stage.Identity(), OutputName: tc.rel, Format: tc.choice.Format,
				InputPaths: []string{inDir}, Properties: sel.Properties,
				Limits: &StageLimits{TotalBytes: 8 << 20, PerFileBytes: 4 << 20},
			}, func(Progress) {})
			if err != nil || res.Outcome != StageOutcomeSuccess || res.Receipt == nil {
				t.Fatalf("high-budget create failed: res=%+v err=%v", res, err)
			}
			targetArchive := filepath.Join(e.target, filepath.FromSlash(tc.rel))
			writeAssertNoEntry(t, targetArchive)
			rel := writeRel(t, tc.rel)
			if _, err := e.root.Commit(e.stage, []safefs.OutputMappingFile{{
				Path: rel, Kind: safefs.OutputFile, Overwrite: safefs.NoOverwrite(),
			}}); err != nil {
				t.Fatalf("Commit: %v", err)
			}
			runOracle(t, "", "t", targetArchive)
			out := filepath.Join(t.TempDir(), "oracle-out")
			writeOracleExtract(t, targetArchive, out, "")
			writeAssertTrees(t, tc.name, inSnap, writeSnapshot(t, filepath.Join(out, "in")))
			if _, err := e.root.Cleanup(e.stage); err != nil {
				t.Fatalf("Cleanup: %v", err)
			}
		})
	}
	t.Run("single archive per-file cap", func(t *testing.T) {
		sel := writeResolve(t, archive.Choice{Format: archive.Format7z, Level: writeExplicitLevel(t, 7)})
		e := newWriteEnv(t)
		c := e.start(t)
		res, err := c.CreateToStage(writeCtx(t), CreateToStageInput{
			StageIdentifier: e.stage.Identity(), OutputName: "cap.7z", Format: archive.Format7z,
			InputPaths: []string{inDir}, Properties: sel.Properties,
			Limits: &StageLimits{TotalBytes: 8 << 20, PerFileBytes: 1024},
		}, func(Progress) {})
		requireCode(t, err, CodeQuotaExceeded)
		if res.Receipt != nil || !res.Stats.NoArtifact || res.Stats.Code != CodeQuotaExceeded {
			t.Fatalf("per-file cap result = %+v", res)
		}
		writeAssertNoEntry(t, filepath.Join(e.target, "cap.7z"))
		if _, cerr := e.root.Cleanup(e.stage); cerr != nil {
			t.Fatalf("Cleanup after per-file cap: %v", cerr)
		}
		if entries, rerr := os.ReadDir(e.target); rerr != nil || len(entries) != 0 {
			t.Fatalf("target after per-file cap cleanup = %v, err %v", entries, rerr)
		}
	})
}

func TestRealStageQuotaExtract(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged write output is only implemented on macOS")
	}
	_, cases := writeExtractFixtures(t)
	for _, tc := range cases {
		if tc.name != "7z-x7" && tc.name != "zip-x5" && tc.name != "tar" {
			continue
		}
		t.Run("small/"+tc.name, func(t *testing.T) {
			e := newWriteEnv(t)
			c := e.start(t)
			src, err := NewFileSource(tc.archive)
			if err != nil {
				t.Fatal(err)
			}
			listing, err := c.InspectIndexed(writeCtx(t), src, "")
			if err != nil {
				t.Fatalf("InspectIndexed: %v", err)
			}
			entries, _ := writeApprovedFromItems(t, listing.Items)
			lim := StageLimits{TotalBytes: 1024}
			res, err := c.ExtractApproved(writeCtx(t), ExtractApprovedInput{
				Source: src, StageIdentifier: e.stage.Identity(), Map: entries, Limits: &lim,
			}, func(Progress) {})
			requireCode(t, err, CodeQuotaExceeded)
			if res.Outcome != StageOutcomePartialFailure || res.Receipt != nil || !res.Stats.NoArtifact ||
				!res.Stats.Failure || res.Stats.Code != CodeQuotaExceeded || res.Stats.MapMismatch ||
				res.Stats.MissingItems != len(entries) {
				t.Fatalf("quota extract result = %+v", res)
			}
			var staged int64
			for _, f := range quotaStagedFiles(t, e.stage) {
				if f.Size > lim.TotalBytes {
					t.Fatalf("staged file %s size %d exceeds budget %d", f.Path, f.Size, lim.TotalBytes)
				}
				staged += f.Size
			}
			if staged > lim.TotalBytes {
				t.Fatalf("staged %d bytes exceeds budget %d", staged, lim.TotalBytes)
			}
			writeAssertNoEntry(t, filepath.Join(e.target, "in"))
			if _, perr := c.CapabilitiesRaw(writeCtx(t)); perr != nil {
				t.Fatalf("worker unusable after quota failure: %v", perr)
			}
			if _, cerr := e.root.Cleanup(e.stage); cerr != nil {
				t.Fatalf("Cleanup after quota failure: %v", cerr)
			}
			if entries, rerr := os.ReadDir(e.target); rerr != nil || len(entries) != 0 {
				t.Fatalf("target after quota cleanup = %v, err %v", entries, rerr)
			}
		})
		t.Run("high/"+tc.name, func(t *testing.T) {
			e := newWriteEnv(t)
			c := e.start(t)
			src, err := NewFileSource(tc.archive)
			if err != nil {
				t.Fatal(err)
			}
			listing, err := c.InspectIndexed(writeCtx(t), src, "")
			if err != nil {
				t.Fatalf("InspectIndexed: %v", err)
			}
			entries, mapping := writeApprovedFromItems(t, listing.Items)
			res, err := c.ExtractApproved(writeCtx(t), ExtractApprovedInput{
				Source: src, StageIdentifier: e.stage.Identity(), Map: entries,
				Limits: &StageLimits{TotalBytes: 8 << 20, PerFileBytes: 4 << 20},
			}, func(Progress) {})
			if err != nil || res.Outcome != StageOutcomeSuccess || res.Receipt == nil {
				t.Fatalf("high-budget extract failed: res=%+v err=%v", res, err)
			}
			if _, err := e.root.Commit(e.stage, mapping); err != nil {
				t.Fatalf("Commit: %v", err)
			}
			out := filepath.Join(t.TempDir(), "oracle-out")
			writeOracleExtract(t, tc.archive, out, "")
			writeAssertTrees(t, tc.name, writeSnapshot(t, filepath.Join(out, "in")), writeSnapshot(t, filepath.Join(e.target, "in")))
			if _, err := e.root.Cleanup(e.stage); err != nil {
				t.Fatalf("Cleanup: %v", err)
			}
		})
	}
}
func TestRealStageQuotaEncryptedNoLeak(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged write output is only implemented on macOS")
	}
	_, cases := writeExtractFixtures(t)
	var tc writeExtractCase
	found := false
	for _, c := range cases {
		if c.name == "7z-header-aes-x7" {
			tc = c
			found = true
		}
	}
	if !found || tc.password == "" {
		t.Fatal("encrypted fixture is missing")
	}
	e := newWriteEnv(t)
	c := e.start(t)
	src, err := NewFileSource(tc.archive)
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithPrompter(writeCtx(t), promptFunc(func(context.Context, Prompt) (Secret, error) {
		return NewSecret([]byte(tc.password)), nil
	}))
	listing, err := c.InspectIndexed(ctx, src, "")
	if err != nil {
		t.Fatalf("InspectIndexed: %v", err)
	}
	entries, _ := writeApprovedFromItems(t, listing.Items)
	lim := StageLimits{TotalBytes: 1024}
	res, err := c.ExtractApproved(ctx, ExtractApprovedInput{
		Source: src, StageIdentifier: e.stage.Identity(), Map: entries, Limits: &lim,
	}, nil)
	requireCode(t, err, CodeQuotaExceeded)
	if res.Receipt != nil || !res.Stats.NoArtifact || res.Stats.Code != CodeQuotaExceeded {
		t.Fatalf("encrypted quota result = %+v", res)
	}
	for _, text := range []string{err.Error(), fmt.Sprintf("%+v", res), c.stderr.Text()} {
		if strings.Contains(text, tc.password) {
			t.Fatalf("quota failure leaked the password")
		}
	}
	writeAssertNoEntry(t, filepath.Join(e.target, "in"))
	if _, perr := c.CapabilitiesRaw(writeCtx(t)); perr != nil {
		t.Fatalf("worker unusable after encrypted quota failure: %v", perr)
	}
	if _, cerr := e.root.Cleanup(e.stage); cerr != nil {
		t.Fatalf("Cleanup: %v", cerr)
	}
}
