package taskservice

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mygozip/internal/archive"
	"mygozip/internal/command"
)

// captureObserved returns the fields of a plan as the engine actually saw them.
// It copies every slice so a later mutation can never rewrite what the engine
// observed.
type capturedPlan struct {
	planID      string
	target      archive.Target
	inputs      []string
	archivePath string
	volumes     []string
	params      []archive.ParameterValue
	level       archive.LevelSelection
	hash        *archive.HashOptions
	overwrite   archive.OverwritePolicy
	warnings    []archive.Warning
}

func capturePlan(plan archive.OperationPlan) capturedPlan {
	got := capturedPlan{
		planID:    plan.PlanID,
		target:    plan.Target,
		inputs:    append([]string(nil), plan.Source.Inputs...),
		overwrite: plan.Overwrite,
		warnings:  append([]archive.Warning(nil), plan.Warnings...),
	}
	if plan.Source.Archive != nil {
		got.archivePath = plan.Source.Archive.Path
		got.volumes = append([]string(nil), plan.Source.Archive.Volumes...)
	}
	if plan.Parameters != nil {
		got.params = append([]archive.ParameterValue(nil), plan.Parameters.Parameters...)
		got.level = plan.Parameters.Level
	}
	if plan.Hash != nil {
		hash := plan.Hash.Clone()
		got.hash = &hash
	}
	return got
}

func waitForObserved(t *testing.T, ch <-chan capturedPlan, count int) map[string]capturedPlan {
	t.Helper()
	out := make(map[string]capturedPlan, count)
	deadline := time.After(10 * time.Second)
	for len(out) < count {
		select {
		case got := <-ch:
			out[got.planID] = got
		case <-deadline:
			t.Fatalf("observed %d of %d engine runs: %+v", len(out), count, out)
		}
	}
	return out
}

func TestSubmittedCreatePlanAndFollowUpsAreIsolatedFromCallerMutations(t *testing.T) {
	root := t.TempDir()
	started := make(chan struct{})
	release := make(chan struct{})
	observed := make(chan capturedPlan, 2)
	shareCalls := make(chan []string, 1)
	engine := &fakeEngine{run: func(_ context.Context, plan archive.OperationPlan, _ archive.RunOptions) (archive.RunResult, error) {
		if plan.PlanID == "plan-hold-create" {
			close(started)
			select {
			case <-release:
			case <-time.After(5 * time.Second):
				return archive.RunResult{Status: archive.RunCancelled}, nil
			}
		}
		observed <- capturePlan(plan)
		return archive.RunResult{Status: archive.RunCompleted, Files: 1, Artifacts: []string{filepath.Join(root, plan.Target.Name)}}, nil
	}}
	share := func(files []string, _ string) error {
		shareCalls <- append([]string(nil), files...)
		return nil
	}
	svc := newTestService(t, engine, share)

	hold := testCreatePlan(t, "hold-create", root, "hold.7z")
	holdView, err := svc.Submit(JobIntent{BatchID: "clone-hold-c", CommandID: command.IDArchiveCreate7z, Plan: hold}, SubmitOptions{})
	if err != nil {
		t.Fatalf("Submit(hold): %v", err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("hold task did not start")
	}

	param, err := archive.NewCustomParameter("pass", "2")
	if err != nil {
		t.Fatalf("NewCustomParameter: %v", err)
	}
	second := testCreatePlan(t, "second-create", root, "second.7z")
	second.Parameters.Parameters = []archive.ParameterValue{param}
	second.Warnings = []archive.Warning{{Code: "keep-warning", Message: "keep"}}
	originalInput := second.Source.Inputs[0]
	originalShare := filepath.Join(root, "original-share.7z")
	followUps := []command.FollowUp{{Kind: command.FollowUpSharePresent, Files: []string{originalShare}}}
	secondView, err := svc.Submit(JobIntent{
		BatchID:   "clone-second-c",
		CommandID: command.IDArchiveCreate7z,
		Plan:      second,
		FollowUps: followUps,
	}, SubmitOptions{})
	if err != nil {
		t.Fatalf("Submit(second): %v", err)
	}

	// Mutate every caller-owned mutable field after Submit has returned.
	second.Source.Inputs[0] = "/tampered/input"
	second.Parameters.Parameters[0].Value = "tampered"
	second.Warnings[0].Code = "tampered"
	followUps[0].Files[0] = "/tampered/share"
	close(release)

	awaitTerminal(t, svc, holdView.ID)
	awaitTerminal(t, svc, secondView.ID)
	runs := waitForObserved(t, observed, 2)
	got := runs["plan-second-create"]
	if got.inputs[0] != originalInput {
		t.Errorf("queued plan Source.Inputs changed after submit: got %q, want %q", got.inputs[0], originalInput)
	}
	if len(got.params) != 1 || got.params[0].Value != "2" {
		t.Errorf("queued plan Parameters changed after submit: %+v", got.params)
	}
	if len(got.warnings) != 1 || got.warnings[0].Code != "keep-warning" {
		t.Errorf("queued plan Warnings changed after submit: %+v", got.warnings)
	}
	select {
	case files := <-shareCalls:
		if len(files) != 1 || files[0] != originalShare {
			t.Errorf("follow-up Files changed after submit: %v, want [%s]", files, originalShare)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("share follow-up did not run")
	}
}

func TestSubmittedModifyPlanIsolatedFromCallerMutations(t *testing.T) {
	root := t.TempDir()
	archivePath := filepath.Join(root, "existing.7z")
	inputPath := filepath.Join(root, "added.txt")
	started := make(chan struct{})
	release := make(chan struct{})
	observed := make(chan capturedPlan, 2)
	engine := &fakeEngine{run: func(_ context.Context, plan archive.OperationPlan, _ archive.RunOptions) (archive.RunResult, error) {
		if plan.PlanID == "plan-hold-modify" {
			close(started)
			select {
			case <-release:
			case <-time.After(5 * time.Second):
				return archive.RunResult{Status: archive.RunCancelled}, nil
			}
		}
		observed <- capturePlan(plan)
		return archive.RunResult{Status: archive.RunCompleted}, nil
	}}
	svc := newTestService(t, engine, nil)

	hold := testCreatePlan(t, "hold-modify", root, "hold.7z")
	holdView, err := svc.Submit(JobIntent{BatchID: "clone-hold-m", CommandID: command.IDArchiveCreate7z, Plan: hold}, SubmitOptions{})
	if err != nil {
		t.Fatalf("Submit(hold): %v", err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("hold task did not start")
	}

	param, err := archive.NewCustomParameter("pass", "4")
	if err != nil {
		t.Fatalf("NewCustomParameter: %v", err)
	}
	modify := archive.OperationPlan{
		PlanID:     "plan-modify",
		SnapshotID: "snap-test",
		Build:      testEngineCaps().Build,
		Operation:  archive.OperationModify,
		Format:     archive.Format7z,
		Source: archive.Source{
			Archive:     &archive.ArchiveRef{Path: archivePath, Volumes: []string{archivePath}},
			Inputs:      []string{inputPath},
			Fingerprint: "fp-modify",
		},
		Target:     archive.Target{Root: root},
		Parameters: &archive.ResolvedParameters{Level: archive.AutoLevel(), Encryption: archive.Encryption{Mode: archive.EncryptionNone}, Parameters: []archive.ParameterValue{param}},
		Overwrite:  archive.OverwriteAsk,
		Warnings:   []archive.Warning{{Code: "modify-warning", Message: "keep"}},
	}
	if err := modify.Validate(); err != nil {
		t.Fatalf("modify plan invalid: %v", err)
	}
	modifyView, err := svc.Submit(JobIntent{BatchID: "clone-modify-m", CommandID: command.IDArchiveModifyAdd, Plan: modify}, SubmitOptions{})
	if err != nil {
		t.Fatalf("Submit(modify): %v", err)
	}

	modify.Source.Archive.Path = "/tampered/archive"
	modify.Source.Archive.Volumes[0] = "/tampered/volume"
	modify.Source.Inputs[0] = "/tampered/modify-input"
	modify.Parameters.Parameters[0].Value = "tampered"
	modify.Warnings[0].Code = "tampered"
	close(release)

	awaitTerminal(t, svc, holdView.ID)
	awaitTerminal(t, svc, modifyView.ID)
	runs := waitForObserved(t, observed, 2)
	got := runs["plan-modify"]
	if got.archivePath != archivePath {
		t.Errorf("queued ArchiveRef.Path changed after submit: got %q, want %q", got.archivePath, archivePath)
	}
	if len(got.volumes) != 1 || got.volumes[0] != archivePath {
		t.Errorf("queued ArchiveRef.Volumes changed after submit: %v, want [%s]", got.volumes, archivePath)
	}
	if len(got.inputs) != 1 || got.inputs[0] != inputPath {
		t.Errorf("queued modify Source.Inputs changed after submit: %v, want [%s]", got.inputs, inputPath)
	}
	if len(got.params) != 1 || got.params[0].Value != "4" {
		t.Errorf("queued modify Parameters changed after submit: %+v", got.params)
	}
	if len(got.warnings) != 1 || got.warnings[0].Code != "modify-warning" {
		t.Errorf("queued modify Warnings changed after submit: %+v", got.warnings)
	}
}

func TestCloneOperationPlanDeepCopiesUpdate(t *testing.T) {
	plan := archive.OperationPlan{
		Operation: archive.OperationModify,
		Update: &archive.UpdateSpec{
			Mode:               archive.UpdateAddAndReplace,
			Inputs:             []archive.UpdateInput{{Source: "/abs/a.txt", Path: "a.txt"}},
			DeleteIndices:      []uint32{1},
			Renames:            []archive.UpdateRename{{Index: 2, Path: "renamed.txt"}},
			Comments:           []archive.UpdateComment{{Index: 3, Comment: "note"}},
			SourceSHA256:       strings.Repeat("a", 64),
			SourceSize:         10,
			SourceMTimeNano:    11,
			TargetIdentity:     "v1:0000000000000001:00000000000000000000000000000002",
			TargetRootIdentity: "v1:0000000000000001:00000000000000000000000000000003",
			SourceEncrypted:    true,
			InputBinding: &archive.UpdateInputBinding{
				Entries: []archive.UpdateInputBindingEntry{{
					Path: "a.txt", Source: "/abs/a.txt", Size: 3, MTimeNano: 11, CRC32: 7,
					SHA256:         strings.Repeat("c", 64),
					Identity:       "v1:0000000000000001:00000000000000000000000000000004",
					ParentIdentity: "v1:0000000000000001:00000000000000000000000000000001",
				}},
				SHA256: strings.Repeat("e", 64),
			},
		},
	}
	clone := cloneOperationPlan(plan)
	if clone.Update == nil || clone.Update == plan.Update {
		t.Fatalf("clone did not copy Update pointer: %+v", clone.Update)
	}
	if clone.Update.Mode != plan.Update.Mode || clone.Update.SourceSHA256 != plan.Update.SourceSHA256 ||
		clone.Update.SourceSize != plan.Update.SourceSize || clone.Update.SourceMTimeNano != plan.Update.SourceMTimeNano ||
		clone.Update.TargetIdentity != plan.Update.TargetIdentity || clone.Update.TargetRootIdentity != plan.Update.TargetRootIdentity ||
		clone.Update.SourceEncrypted != plan.Update.SourceEncrypted {
		t.Fatalf("clone changed scalar Update fields: %+v", clone.Update)
	}
	clone.Update.Mode = archive.UpdateSynchronize
	clone.Update.Inputs[0].Source = "/tampered/input"
	clone.Update.DeleteIndices[0] = 99
	clone.Update.Renames[0].Path = "tampered.txt"
	clone.Update.Comments[0].Comment = "tampered"
	clone.Update.SourceSHA256 = strings.Repeat("b", 64)
	if clone.Update.InputBinding == nil || clone.Update.InputBinding == plan.Update.InputBinding {
		t.Fatalf("clone did not copy the input binding pointer: %+v", clone.Update.InputBinding)
	}
	clone.Update.InputBinding.Entries[0].Path = "tampered.txt"
	clone.Update.InputBinding.Entries[0].SHA256 = strings.Repeat("f", 64)
	clone.Update.InputBinding.Entries[0].Identity = "v1:0000000000000001:00000000000000000000000000000009"
	clone.Update.InputBinding.SHA256 = strings.Repeat("f", 64)
	if plan.Update.Mode != archive.UpdateAddAndReplace || plan.Update.Inputs[0].Source != "/abs/a.txt" ||
		plan.Update.DeleteIndices[0] != 1 || plan.Update.Renames[0].Path != "renamed.txt" ||
		plan.Update.Comments[0].Comment != "note" || plan.Update.SourceSHA256 != strings.Repeat("a", 64) {
		t.Fatalf("mutating clone changed original Update: %+v", plan.Update)
	}
	if plan.Update.InputBinding.Entries[0].Path != "a.txt" || plan.Update.InputBinding.Entries[0].SHA256 != strings.Repeat("c", 64) ||
		plan.Update.InputBinding.Entries[0].Identity != "v1:0000000000000001:00000000000000000000000000000004" ||
		plan.Update.InputBinding.SHA256 != strings.Repeat("e", 64) {
		t.Fatalf("mutating clone changed original input binding: %+v", plan.Update.InputBinding)
	}
}

func TestSubmittedHashPlanIsolatedFromCallerMutations(t *testing.T) {
	root := t.TempDir()
	input := filepath.Join(root, "hash-input.bin")
	started := make(chan struct{})
	release := make(chan struct{})
	observed := make(chan capturedPlan, 2)
	engine := &fakeEngine{run: func(_ context.Context, plan archive.OperationPlan, _ archive.RunOptions) (archive.RunResult, error) {
		if plan.PlanID == "plan-hash-hold" {
			close(started)
			select {
			case <-release:
			case <-time.After(5 * time.Second):
				return archive.RunResult{Status: archive.RunCancelled}, nil
			}
		}
		observed <- capturePlan(plan)
		return archive.RunResult{Status: archive.RunCompleted}, nil
	}}
	svc := newTestService(t, engine, nil)

	hold := archive.OperationPlan{
		PlanID:     "plan-hash-hold",
		SnapshotID: "snap-test",
		Build:      testEngineCaps().Build,
		Operation:  archive.OperationHash,
		Source:     archive.Source{Inputs: []string{input}, Fingerprint: "fp-hash-hold"},
		Hash:       &archive.HashOptions{Mode: archive.HashModeDigest, Algorithms: []archive.HashName{"SHA256"}},
		Overwrite:  archive.OverwriteAsk,
	}
	if err := hold.Validate(); err != nil {
		t.Fatalf("hold hash plan invalid: %v", err)
	}
	holdView, err := svc.Submit(JobIntent{BatchID: "clone-hold-h", CommandID: command.IDArchiveHashSHA256, Plan: hold}, SubmitOptions{})
	if err != nil {
		t.Fatalf("Submit(hold): %v", err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("hold hash task did not start")
	}

	second := archive.OperationPlan{
		PlanID:     "plan-hash-second",
		SnapshotID: "snap-test",
		Build:      testEngineCaps().Build,
		Operation:  archive.OperationHash,
		Source:     archive.Source{Inputs: []string{input}, Fingerprint: "fp-hash-second"},
		Hash:       &archive.HashOptions{Mode: archive.HashModeDigest, Algorithms: []archive.HashName{"SHA256", "CRC32"}, Recursive: true},
		Overwrite:  archive.OverwriteAsk,
	}
	if err := second.Validate(); err != nil {
		t.Fatalf("second hash plan invalid: %v", err)
	}
	secondView, err := svc.Submit(JobIntent{BatchID: "clone-second-h", CommandID: command.IDArchiveHashSHA256, Plan: second}, SubmitOptions{})
	if err != nil {
		t.Fatalf("Submit(second): %v", err)
	}

	second.Source.Inputs[0] = "/tampered/hash-input"
	second.Hash.Mode = archive.HashModeVerifyChecksum
	second.Hash.Algorithms[0] = "MD5"
	second.Hash.Algorithms = append(second.Hash.Algorithms, "SHA1")
	second.Hash.Recursive = false
	close(release)

	awaitTerminal(t, svc, holdView.ID)
	awaitTerminal(t, svc, secondView.ID)
	runs := waitForObserved(t, observed, 2)
	got := runs["plan-hash-second"]
	if len(got.inputs) != 1 || got.inputs[0] != input {
		t.Errorf("queued hash Source.Inputs changed after submit: %v, want [%s]", got.inputs, input)
	}
	if got.hash == nil {
		t.Fatal("queued hash options disappeared")
	}
	if got.hash.Mode != archive.HashModeDigest {
		t.Errorf("queued HashOptions.Mode changed after submit: %q", got.hash.Mode)
	}
	if !got.hash.Recursive {
		t.Error("queued HashOptions.Recursive changed after submit: got false, want true")
	}
	wantAlgorithms := []archive.HashName{"SHA256", "CRC32"}
	if len(got.hash.Algorithms) != len(wantAlgorithms) || got.hash.Algorithms[0] != wantAlgorithms[0] || got.hash.Algorithms[1] != wantAlgorithms[1] {
		t.Errorf("queued HashOptions.Algorithms changed after submit: %v, want %v", got.hash.Algorithms, wantAlgorithms)
	}
}

func hashTestResult(root string) archive.RunResult {
	hex256 := strings.Repeat("ab", 32)
	hex1 := strings.Repeat("cd", 20)
	return archive.RunResult{
		Status:    archive.RunCompletedWithFailures,
		Failures:  []archive.ItemFailure{{Path: filepath.Join(root, "data.bin"), Code: "keep-failure", Message: "keep"}},
		Artifacts: []string{filepath.Join(root, "artifact.7z")},
		Warnings:  []archive.Warning{{Code: "keep-warning", Message: "keep"}},
		Hashes: []archive.FileHash{
			{Path: filepath.Join(root, "data.bin"), Size: 3, Digests: []archive.HashDigest{
				{Algorithm: "SHA256", DigestSize: 32, Hex: hex256},
				{Algorithm: "SHA1", DigestSize: 20, Hex: hex1},
			}},
			{Path: filepath.Join(root, "second.bin"), Size: 4, Digests: []archive.HashDigest{{Algorithm: "SHA256", DigestSize: 32, Hex: hex256}}},
		},
		Checksum: &archive.ChecksumReport{
			File: filepath.Join(root, "SUMS.sha256"),
			Entries: []archive.ChecksumEntry{
				{Path: "data.bin", Algorithm: "SHA256", Expected: hex256, Actual: hex256, Status: archive.ChecksumOK, Message: "keep"},
				{Path: "missing.bin", Algorithm: "SHA256", Expected: hex256, Status: archive.ChecksumMissing, Message: "gone"},
			},
			OK:      1,
			Missing: 1,
		},
	}
}

func assertHashTestResultOriginal(t *testing.T, label string, res *archive.RunResult, root string) {
	t.Helper()
	if res == nil {
		t.Fatalf("%s: result is nil", label)
	}
	if res.Status != archive.RunCompletedWithFailures {
		t.Errorf("%s: status = %q", label, res.Status)
	}
	if len(res.Failures) != 1 || res.Failures[0].Code != "keep-failure" {
		t.Errorf("%s: Failures changed: %+v", label, res.Failures)
	}
	if len(res.Artifacts) != 1 || res.Artifacts[0] != filepath.Join(root, "artifact.7z") {
		t.Errorf("%s: Artifacts changed: %+v", label, res.Artifacts)
	}
	if len(res.Warnings) != 1 || res.Warnings[0].Code != "keep-warning" {
		t.Errorf("%s: Warnings changed: %+v", label, res.Warnings)
	}
	if len(res.Hashes) != 2 {
		t.Fatalf("%s: Hashes length = %d, want 2", label, len(res.Hashes))
	}
	if res.Hashes[0].Path != filepath.Join(root, "data.bin") {
		t.Errorf("%s: Hashes[0].Path changed: %q", label, res.Hashes[0].Path)
	}
	if len(res.Hashes[0].Digests) != 2 || res.Hashes[0].Digests[0].Hex != strings.Repeat("ab", 32) || res.Hashes[0].Digests[1].Hex != strings.Repeat("cd", 20) {
		t.Errorf("%s: Hashes[0].Digests changed: %+v", label, res.Hashes[0].Digests)
	}
	if res.Hashes[1].Path != filepath.Join(root, "second.bin") {
		t.Errorf("%s: Hashes[1].Path changed: %q", label, res.Hashes[1].Path)
	}
	if res.Checksum == nil {
		t.Fatalf("%s: Checksum is nil", label)
	}
	if len(res.Checksum.Entries) != 2 || res.Checksum.Entries[0].Path != "data.bin" || res.Checksum.Entries[1].Path != "missing.bin" {
		t.Errorf("%s: Checksum.Entries changed: %+v", label, res.Checksum.Entries)
	}
	if res.Checksum.Entries[0].Status != archive.ChecksumOK || res.Checksum.Entries[1].Status != archive.ChecksumMissing {
		t.Errorf("%s: Checksum entry status changed: %+v", label, res.Checksum.Entries)
	}
	if res.Checksum.OK != 1 || res.Checksum.Missing != 1 {
		t.Errorf("%s: Checksum counters changed: %+v", label, res.Checksum)
	}
}

func TestCloneRunResultDeepCopiesHashesChecksumAndSlices(t *testing.T) {
	root := t.TempDir()
	original := hashTestResult(root)
	clone := cloneRunResult(&original)
	if clone == nil {
		t.Fatal("cloneRunResult returned nil")
	}
	clone.Hashes[0].Path = "/tampered/path"
	clone.Hashes[0].Digests[0].Hex = "00"
	clone.Hashes[0].Digests[1].Algorithm = "MD5"
	clone.Hashes[1].Path = "/tampered/second"
	clone.Checksum.File = "/tampered/checksum"
	clone.Checksum.Entries[0].Path = "tampered.txt"
	clone.Checksum.Entries[0].Status = archive.ChecksumMismatch
	clone.Checksum.Entries[1].Path = "tampered-missing.txt"
	clone.Checksum.OK = 99
	clone.Checksum.Missing = 77
	clone.Failures[0].Code = "tampered"
	clone.Artifacts[0] = "/tampered/artifact"
	clone.Warnings[0].Code = "tampered"
	assertHashTestResultOriginal(t, "original after clone mutation", &original, root)
	if clone == &original {
		t.Fatal("cloneRunResult returned the original pointer")
	}
}

func TestRunResultSnapshotsAndEventsDoNotAliasRecord(t *testing.T) {
	root := t.TempDir()
	result := hashTestResult(root)
	engine := &fakeEngine{run: func(context.Context, archive.OperationPlan, archive.RunOptions) (archive.RunResult, error) {
		return result, nil
	}}
	svc := newTestService(t, engine, nil)

	subA := svc.Subscribe()
	defer subA.Close()
	subB := svc.Subscribe()
	defer subB.Close()

	view, err := svc.Submit(testIntent(t, "hash-result", "clone-result", root, "artifact.7z", command.IDArchiveCreate7z, nil), SubmitOptions{})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	eventA := awaitCloneTerminalEvent(t, subA, view.ID)
	eventB := awaitCloneTerminalEvent(t, subB, view.ID)
	if eventA.Result == nil || eventB.Result == nil {
		t.Fatalf("terminal events missing result: A=%+v B=%+v", eventA, eventB)
	}
	assertHashTestResultOriginal(t, "event A", eventA.Result, root)
	assertHashTestResultOriginal(t, "event B", eventB.Result, root)

	// Two Tasks snapshots must not alias each other or the record.
	snap1 := findView(svc, view.ID)
	snap2 := findView(svc, view.ID)
	if snap1 == nil || snap2 == nil {
		t.Fatal("task snapshot missing")
	}
	snap1.Result.Hashes[0].Path = "/tampered/snap1"
	snap1.Result.Hashes[0].Digests[0].Hex = "11"
	snap1.Result.Hashes[1].Path = "/tampered/snap1-second"
	snap1.Result.Checksum.Entries[0].Path = "tampered-snap1.txt"
	snap1.Result.Checksum.Entries[1].Status = archive.ChecksumChanged
	snap1.Result.Checksum.OK = 55
	snap1.Result.Checksum.Missing = 66
	snap1.Result.Failures[0].Code = "tampered-snap1"
	snap1.Result.Artifacts[0] = "/tampered/snap1-artifact"
	snap1.Result.Warnings[0].Code = "tampered-snap1"
	assertHashTestResultOriginal(t, "second Tasks snapshot", snap2.Result, root)
	fresh := findView(svc, view.ID)
	if fresh == nil {
		t.Fatal("fresh snapshot missing")
	}
	assertHashTestResultOriginal(t, "fresh Tasks after view mutation", fresh.Result, root)

	// Mutating subscriber A's live terminal payload must not affect B's
	// payload, the internal record, or a later subscription snapshot.
	eventA.Result.Hashes[0].Path = "/tampered/event-a"
	eventA.Result.Hashes[0].Digests[0].Hex = "22"
	eventA.Result.Checksum.Entries[0].Path = "tampered-event-a.txt"
	eventA.Result.Checksum.OK = 44
	eventA.Result.Failures[0].Code = "tampered-event-a"
	eventA.Result.Artifacts[0] = "/tampered/event-a-artifact"
	eventA.Result.Warnings[0].Code = "tampered-event-a"
	if eventA.Progress != nil {
		eventA.Progress.Done = 999
	}
	assertHashTestResultOriginal(t, "subscriber B event after A mutation", eventB.Result, root)
	fresh = findView(svc, view.ID)
	if fresh == nil {
		t.Fatal("fresh snapshot missing after event mutation")
	}
	assertHashTestResultOriginal(t, "fresh Tasks after event mutation", fresh.Result, root)
	if fresh.Progress.Phase != PhaseDone {
		t.Errorf("fresh Progress.Phase = %q after event progress mutation", fresh.Progress.Phase)
	}
	late := svc.Subscribe()
	defer late.Close()
	lateEvent := awaitCloneTerminalEvent(t, late, view.ID)
	assertHashTestResultOriginal(t, "late subscriber event", lateEvent.Result, root)
}

func awaitCloneTerminalEvent(t *testing.T, sub *Subscription, taskID string) TaskEvent {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case ev, ok := <-sub.Events():
			if !ok {
				t.Fatalf("subscription closed while waiting for %s", taskID)
			}
			if ev.TaskID == taskID && ev.State.IsTerminal() {
				return ev
			}
		case <-deadline:
			t.Fatalf("timed out waiting for terminal event of %s", taskID)
		}
	}
}
