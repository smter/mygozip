package enginehost

import (
	"testing"

	"mygozip/internal/archive"
)

func TestPlanDigestDeterministicAndContentBound(t *testing.T) {
	ref := archive.ArchiveRef{Path: "/tmp/sample.7z"}
	plan := archive.OperationPlan{
		SnapshotID: "snapshot:sha256:abc",
		Build:      archive.BuildInfo{UpstreamTag: "7.0.1935.0", UpstreamCommit: "b41904d1c7d5ea8401af91b107f8f6c9411d3df5", Patch: "sha256:abc", Protocol: 1},
		Operation:  archive.OperationTest,
		Format:     archive.Format7z,
		Source:     archive.Source{Archive: &ref, Fingerprint: "fp1:sha256:abc"},
		Overwrite:  archive.OverwriteAsk,
	}
	first := planDigest(plan)
	if first == "" || first != planDigest(plan) {
		t.Fatalf("planDigest is not deterministic: %q vs %q", first, planDigest(plan))
	}
	// The PlanID field itself is excluded while hashing.
	withID := plan
	withID.PlanID = first
	if got := planDigest(withID); got != first {
		t.Fatalf("PlanID field changed the digest: %q vs %q", got, first)
	}
	// Any content change changes the digest.
	changedFingerprint := plan
	changedFingerprint.Source.Fingerprint = "fp1:sha256:different"
	if planDigest(changedFingerprint) == first {
		t.Fatalf("source fingerprint change did not change the digest")
	}
	changedTarget := plan
	changedTarget.Target = archive.Target{Root: "/tmp/other"}
	if planDigest(changedTarget) == first {
		t.Fatalf("target change did not change the digest")
	}
	changedWarnings := plan
	changedWarnings.Warnings = []archive.Warning{{Code: warnTargetExists, Message: "exists"}}
	if planDigest(changedWarnings) == first {
		t.Fatalf("warning change did not change the digest")
	}
}

func TestEnginePlanDeterministicSnapshotStable(t *testing.T) {
	fx := newPlannerFixtures(t)
	ctx := shortCtx(t)
	e1 := openPlannerEngine(t, nil)
	e2 := openPlannerEngine(t, nil)
	ref := plannerRef(t, fx.single7z)

	// The same request against the same build/source yields the same PlanID,
	// SnapshotID and Build across calls and across Engine instances: no time
	// or random nonce enters the plan.
	p1, err := e1.Plan(ctx, archive.Request{Operation: archive.OperationTest, Archive: &ref})
	if err != nil {
		t.Fatalf("Plan 1: %v", err)
	}
	p2, err := e1.Plan(ctx, archive.Request{Operation: archive.OperationTest, Archive: &ref})
	if err != nil {
		t.Fatalf("Plan 2: %v", err)
	}
	p3, err := e2.Plan(ctx, archive.Request{Operation: archive.OperationTest, Archive: &ref})
	if err != nil {
		t.Fatalf("Plan 3: %v", err)
	}
	if p1.PlanID != p2.PlanID || p1.PlanID != p3.PlanID {
		t.Fatalf("PlanID differs: %q / %q / %q", p1.PlanID, p2.PlanID, p3.PlanID)
	}
	if p1.PlanID != planDigest(p1) {
		t.Fatalf("PlanID does not match content digest")
	}
	if p1.SnapshotID != p3.SnapshotID || p1.Build != p3.Build {
		t.Fatalf("snapshot/build differs across instances: %+v vs %+v", p1.Build, p3.Build)
	}
	if p1.Source.Fingerprint != p2.Source.Fingerprint {
		t.Fatalf("source fingerprint is not stable across plans")
	}
	// A plan from one Engine instance on the same build/snapshot runs on
	// another instance (state comes from the plan plus recomputed metadata).
	res, err := e2.Run(ctx, p1, archive.RunOptions{})
	if err != nil || res.Status != archive.RunCompleted || res.Files != 1 {
		t.Fatalf("cross-instance Run = %+v err=%v", res, err)
	}

	// Extract plans are deterministic for the same target root and differ for
	// a different target root (target identity is part of the fingerprint).
	targetA := t.TempDir()
	targetB := t.TempDir()
	ex1, err := e1.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &ref, TargetDir: targetA, Layout: archive.ExtractSmart})
	if err != nil {
		t.Fatalf("Extract plan A1: %v", err)
	}
	ex2, err := e1.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &ref, TargetDir: targetA, Layout: archive.ExtractSmart})
	if err != nil {
		t.Fatalf("Extract plan A2: %v", err)
	}
	exB, err := e2.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &ref, TargetDir: targetB, Layout: archive.ExtractSmart})
	if err != nil {
		t.Fatalf("Extract plan B: %v", err)
	}
	if ex1.PlanID != ex2.PlanID {
		t.Fatalf("repeat Extract PlanID differs: %q vs %q", ex1.PlanID, ex2.PlanID)
	}
	if exB.PlanID == ex1.PlanID {
		t.Fatalf("different target root kept the same PlanID")
	}
	exCross, err := e2.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &ref, TargetDir: targetA, Layout: archive.ExtractSmart})
	if err != nil || exCross.PlanID != ex1.PlanID {
		t.Fatalf("cross-instance Extract PlanID = %q err=%v want %q", exCross.PlanID, err, ex1.PlanID)
	}
}
