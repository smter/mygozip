package app

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mygozip/internal/archive"
	"mygozip/internal/command"
	"mygozip/internal/task"
)

func awaitAppTerminalEvents(t *testing.T, sub *Subscription, ids ...string) map[string]TaskEvent {
	t.Helper()
	want := make(map[string]bool, len(ids))
	for _, id := range ids {
		want[id] = true
	}
	got := make(map[string]TaskEvent, len(ids))
	deadline := time.After(60 * time.Second)
	for len(got) < len(want) {
		select {
		case ev, ok := <-sub.Events():
			if !ok {
				t.Fatalf("subscription closed with terminal events missing: got %v", got)
			}
			if !want[ev.TaskID] || got[ev.TaskID].TaskID != "" || !ev.State.IsTerminal() {
				continue
			}
			got[ev.TaskID] = ev
		case <-deadline:
			t.Fatalf("timed out waiting for terminal events; got %v", got)
		}
	}
	return got
}

func TestAppHashQueuedPlanMutationDoesNotChangeSubmittedWork(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "held")
	other := filepath.Join(base, "other")
	appMkdir(t, dir)
	appMkdir(t, other)
	victim := filepath.Join(dir, "victim.txt")
	target := filepath.Join(dir, "target.txt")
	evil := filepath.Join(other, "evil.txt")
	appWrite(t, victim, "VICTIM")
	appWrite(t, target, "TARGET")
	appWrite(t, evil, "EVIL")

	plat := &filePlatform{
		bucket:    filepath.Join(base, "bucket"),
		blockPath: victim,
		started:   make(chan string, 1),
		release:   make(chan struct{}),
	}
	svc, _ := newHashApp(t, plat)
	ctx := context.Background()

	trashPlan, err := svc.PlanFile(ctx, FileRequest{Op: OpTrash, Sources: []string{victim}})
	if err != nil {
		t.Fatalf("PlanFile(trash): %v", err)
	}
	trashConfirm, err := svc.ConfirmFile(trashPlan)
	if err != nil {
		t.Fatalf("ConfirmFile(trash): %v", err)
	}
	holdViews, err := svc.SubmitFileBatch([]FileIntent{{BatchID: task.BatchID("clone-hold-file"), CommandID: command.IDFileDelete, Plan: trashPlan, Confirmation: trashConfirm}})
	if err != nil {
		t.Fatalf("SubmitFileBatch(hold): %v", err)
	}
	select {
	case <-plat.started:
	case <-time.After(5 * time.Second):
		t.Fatal("hold trash did not start")
	}

	plan, err := svc.Plan(ctx, hashDigestRequest([]string{target}, false))
	if err != nil {
		t.Fatalf("Plan(digest): %v", err)
	}
	views, err := svc.SubmitBatch([]JobIntent{{BatchID: "clone-queued-hash", CommandID: command.IDArchiveHashSHA256, Plan: plan}})
	if err != nil {
		t.Fatalf("SubmitBatch(hash): %v", err)
	}
	hashID := views[0].ID
	awaitAppQueued(t, svc, hashID)

	plan.Source.Inputs[0] = evil
	plan.Hash.Algorithms[0] = "CRC32"
	plan.Hash.Recursive = true
	plan.Target.Root = other
	plan.Target.Name = "tampered.7z"
	plan.Overwrite = archive.OverwriteReplace

	plat.mu.Lock()
	release := plat.release
	plat.mu.Unlock()
	close(release)
	awaitAppTerminal(t, svc, holdViews[0].ID)
	view := awaitAppTerminal(t, svc, hashID)
	if view.State != task.Completed || view.Error != nil || view.Result == nil {
		t.Fatalf("queued hash task = %+v", view)
	}
	if len(view.Result.Hashes) != 1 {
		t.Fatalf("queued hash result hashes = %+v", view.Result.Hashes)
	}
	hash := view.Result.Hashes[0]
	if hash.Path != target {
		t.Errorf("queued hash used caller-mutated Source.Inputs path %q, want %q", hash.Path, target)
	}
	if len(hash.Digests) != 1 || hash.Digests[0].Algorithm != "SHA256" || hash.Digests[0].Hex != appSHA256Hex([]byte("TARGET")) {
		t.Errorf("queued hash used caller-mutated HashOptions: %+v", hash.Digests)
	}
}

func TestAppHashSnapshotsAndEventsDoNotAliasHistory(t *testing.T) {
	base := t.TempDir()
	dataPath := filepath.Join(base, "data.txt")
	appWrite(t, dataPath, "payload\n")
	checksumPath := filepath.Join(base, "CHECK.sha256")
	body := strings.Join([]string{
		appSHA256Hex([]byte("payload\n")) + "  data.txt",
		strings.Repeat("0", 64) + "  absent.txt",
	}, "\n") + "\n"
	appWrite(t, checksumPath, body)

	svc, _ := newHashApp(t, &fakePlatform{})
	ctx := context.Background()
	subA := svc.Subscribe()
	defer subA.Close()
	subB := svc.Subscribe()
	defer subB.Close()

	cfPlan, err := svc.Plan(ctx, hashChecksumFileRequest(dataPath, archive.OverwriteAsk))
	if err != nil {
		t.Fatalf("Plan(checksumFile): %v", err)
	}
	cfViews, err := svc.SubmitBatch([]JobIntent{{BatchID: "clone-cf", CommandID: command.IDArchiveHashSHA256ToFile, Plan: cfPlan}})
	if err != nil {
		t.Fatalf("SubmitBatch(checksumFile): %v", err)
	}
	cfID := cfViews[0].ID
	verifyPlan, err := svc.Plan(ctx, hashVerifyRequest(checksumPath))
	if err != nil {
		t.Fatalf("Plan(verify): %v", err)
	}
	verifyViews, err := svc.SubmitBatch([]JobIntent{{BatchID: "clone-verify", CommandID: command.IDArchiveTestChecksum, Plan: verifyPlan}})
	if err != nil {
		t.Fatalf("SubmitBatch(verify): %v", err)
	}
	verifyID := verifyViews[0].ID

	eventsA := awaitAppTerminalEvents(t, subA, cfID, verifyID)
	cfEventA := eventsA[cfID]
	verifyEventA := eventsA[verifyID]
	if cfEventA.State != task.Completed || cfEventA.Result == nil {
		t.Fatalf("checksumFile event = %+v", cfEventA)
	}
	if verifyEventA.State != task.CompletedWithFailures || verifyEventA.Result == nil || verifyEventA.Result.Checksum == nil || len(verifyEventA.Result.Failures) != 1 {
		t.Fatalf("verify event = %+v", verifyEventA)
	}

	wantHashPath := dataPath
	wantHex := appSHA256Hex([]byte("payload\n"))
	wantArtifact := filepath.Join(base, "data.txt.sha256")
	wantEntry0 := "data.txt"
	wantEntry1 := "absent.txt"
	wantFailureCode := verifyEventA.Result.Failures[0].Code
	if wantFailureCode == "" {
		t.Fatal("verify failure code is empty")
	}
	wantStatus0 := verifyEventA.Result.Checksum.Entries[0].Status
	wantStatus1 := verifyEventA.Result.Checksum.Entries[1].Status

	checkCF := func(label string, res *archive.RunResult) {
		t.Helper()
		if res == nil {
			t.Fatalf("%s: checksumFile result is nil", label)
		}
		if len(res.Hashes) != 1 || res.Hashes[0].Path != wantHashPath {
			t.Errorf("%s: Hashes changed: %+v", label, res.Hashes)
			return
		}
		if len(res.Hashes[0].Digests) != 1 || res.Hashes[0].Digests[0].Hex != wantHex {
			t.Errorf("%s: Digests changed: %+v", label, res.Hashes[0].Digests)
		}
		if len(res.Artifacts) != 1 || res.Artifacts[0] != wantArtifact {
			t.Errorf("%s: Artifacts changed: %+v", label, res.Artifacts)
		}
	}
	checkVerify := func(label string, res *archive.RunResult) {
		t.Helper()
		if res == nil || res.Checksum == nil {
			t.Fatalf("%s: verify result/checksum is nil", label)
		}
		report := res.Checksum
		if len(report.Entries) != 2 || report.Entries[0].Path != wantEntry0 || report.Entries[1].Path != wantEntry1 {
			t.Errorf("%s: Checksum.Entries changed: %+v", label, report.Entries)
		}
		if len(report.Entries) != 2 || report.Entries[0].Status != wantStatus0 || report.Entries[1].Status != wantStatus1 {
			t.Errorf("%s: Checksum entry statuses changed: %+v", label, report.Entries)
		}
		if report.OK != 1 || report.Missing != 1 {
			t.Errorf("%s: Checksum counters changed: %+v", label, report)
		}
		if len(res.Failures) != 1 || res.Failures[0].Code != wantFailureCode {
			t.Errorf("%s: Failures changed: %+v", label, res.Failures)
		}
	}
	checkCF("checksumFile event A", cfEventA.Result)
	checkVerify("verify event A", verifyEventA.Result)

	// Two Tasks snapshots must not alias each other or the stored record.
	cfSnap1 := findTask(svc, cfID)
	cfSnap2 := findTask(svc, cfID)
	verifySnap1 := findTask(svc, verifyID)
	verifySnap2 := findTask(svc, verifyID)
	if cfSnap1 == nil || cfSnap2 == nil || verifySnap1 == nil || verifySnap2 == nil {
		t.Fatal("task snapshots missing")
	}
	cfSnap1.Result.Hashes[0].Path = "/tampered/snap-hash"
	cfSnap1.Result.Hashes[0].Digests[0].Hex = "00"
	cfSnap1.Result.Artifacts[0] = "/tampered/snap-artifact"
	verifySnap1.Result.Checksum.Entries[0].Path = "tampered-snap.txt"
	verifySnap1.Result.Checksum.Entries[1].Status = archive.ChecksumChanged
	verifySnap1.Result.Checksum.OK = 71
	verifySnap1.Result.Checksum.Missing = 72
	verifySnap1.Result.Failures[0].Code = "tampered-failure"
	checkCF("second checksumFile Tasks snapshot", cfSnap2.Result)
	checkVerify("second verify Tasks snapshot", verifySnap2.Result)
	freshCF := findTask(svc, cfID)
	freshVerify := findTask(svc, verifyID)
	if freshCF == nil || freshVerify == nil {
		t.Fatal("fresh snapshots missing after Tasks mutation")
	}
	checkCF("fresh checksumFile Tasks after snapshot mutation", freshCF.Result)
	checkVerify("fresh verify Tasks after snapshot mutation", freshVerify.Result)

	// Mutate subscriber A's live terminal payloads. Subscriber B must still
	// receive its own untouched payloads, and internal history must stay clean.
	cfEventA.Result.Hashes[0].Path = "/tampered/event-a-hash"
	cfEventA.Result.Hashes[0].Digests[0].Hex = "11"
	cfEventA.Result.Artifacts[0] = "/tampered/event-a-artifact"
	verifyEventA.Result.Checksum.Entries[0].Path = "tampered-event-a.txt"
	verifyEventA.Result.Checksum.Entries[1].Status = archive.ChecksumUnsupported
	verifyEventA.Result.Checksum.OK = 81
	verifyEventA.Result.Checksum.Missing = 82
	verifyEventA.Result.Failures[0].Code = "tampered-event-a-failure"

	eventsB := awaitAppTerminalEvents(t, subB, cfID, verifyID)
	checkCF("checksumFile event B after A mutation", eventsB[cfID].Result)
	checkVerify("verify event B after A mutation", eventsB[verifyID].Result)
	freshCF = findTask(svc, cfID)
	freshVerify = findTask(svc, verifyID)
	if freshCF == nil || freshVerify == nil {
		t.Fatal("fresh snapshots missing after event mutation")
	}
	checkCF("fresh checksumFile Tasks after event mutation", freshCF.Result)
	checkVerify("fresh verify Tasks after event mutation", freshVerify.Result)

	late := svc.Subscribe()
	defer late.Close()
	lateEvents := awaitAppTerminalEvents(t, late, cfID, verifyID)
	checkCF("late checksumFile event", lateEvents[cfID].Result)
	checkVerify("late verify event", lateEvents[verifyID].Result)
}
