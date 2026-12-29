package enginehost

import (
	"context"
	"reflect"
	"runtime"
	"testing"

	"mygozip/internal/archive"
)

func TestSfxEngineGatesOnlyReadAndExtractSafe(t *testing.T) {
	passed := archive.StageGates{
		archive.GateRead: true, archive.GateExtractSafe: true,
		archive.GateCreate: true, archive.GateModify: true, archive.GateHash: true,
		archive.GateNativeExtension: true, archive.GateShare: true, archive.GateSFX: true,
	}
	got := engineGatesForMode(passed, engineModeSFX)
	if len(got) != 2 || !got.Verified(archive.GateRead) || !got.Verified(archive.GateExtractSafe) {
		t.Fatalf("SFX gates = %v; want exactly read and extractSafe", got)
	}
	for _, g := range []archive.Gate{archive.GateCreate, archive.GateModify, archive.GateHash, archive.GateNativeExtension, archive.GateShare, archive.GateSFX} {
		if got.Verified(g) {
			t.Fatalf("SFX gates must not include %s: %v", g, got)
		}
	}
	if normal := engineGatesForMode(passed, engineModeNormal); !reflect.DeepEqual(normal, engineGates(passed)) {
		t.Fatalf("normal gates changed: got %v want %v", normal, engineGates(passed))
	}
}

func TestSfxOperationAllowlist(t *testing.T) {
	for _, op := range []archive.Operation{archive.OperationTest, archive.OperationExtract} {
		if !sfxOperationAllowed(op) {
			t.Fatalf("operation %q should be allowed in SFX mode", op)
		}
	}
	for _, op := range []archive.Operation{archive.OperationCreate, archive.OperationModify, archive.OperationHash, ""} {
		if sfxOperationAllowed(op) {
			t.Fatalf("operation %q must be rejected in SFX mode", op)
		}
	}
	e := &Engine{mode: engineModeSFX}
	if err := e.sfxRejectOperation("plan", archive.OperationCreate); err == nil || err.Code != CodeUnsupported {
		t.Fatalf("sfxRejectOperation(create) = %v; want Unsupported", err)
	}
	if err := e.sfxRejectOperation("plan", archive.OperationExtract); err != nil {
		t.Fatalf("sfxRejectOperation(extract) = %v; want nil", err)
	}
	if err := (&Engine{mode: engineModeNormal}).sfxRejectOperation("plan", archive.OperationCreate); err != nil {
		t.Fatalf("normal engine rejected create: %v", err)
	}
}

func TestSfxCapabilitiesUsableRequires7zAndSafeExtract(t *testing.T) {
	good := archive.Capabilities{SupportsSafeExtract: true, Formats: []archive.FormatCapability{{Format: archive.Format7z, Read: true}}}
	if !sfxCapabilitiesUsable(good) {
		t.Fatal("7z read + safe extract should be usable")
	}
	no7z := archive.Capabilities{SupportsSafeExtract: true, Formats: []archive.FormatCapability{{Format: archive.FormatZip, Read: true}}}
	if sfxCapabilitiesUsable(no7z) {
		t.Fatal("SFX engine must require 7z, not any readable format")
	}
	noSafe := archive.Capabilities{Formats: []archive.FormatCapability{{Format: archive.Format7z, Read: true}}}
	if sfxCapabilitiesUsable(noSafe) {
		t.Fatal("SFX engine must require safe extraction support")
	}
}

func TestSfxClientStageWriteAllowedIsPerModeAndOperation(t *testing.T) {
	sfx := &Client{mode: engineModeSFX}
	normal := &Client{}
	if runtime.GOOS == "windows" {
		if !sfx.stageWriteAllowed("extractApproved") {
			t.Fatal("SFX client on Windows must admit extractApproved")
		}
		if sfx.stageWriteAllowed("createToStage") || sfx.stageWriteAllowed("updateToStage") || sfx.stageWriteAllowed("") {
			t.Fatal("SFX client must not admit create/update/empty operations")
		}
	} else if sfx.stageWriteAllowed("extractApproved") {
		t.Fatal("SFX client must not admit extraction writes off Windows")
	}
	if normal.stageWriteAllowed("extractApproved") != stagedWriteSupported() {
		t.Fatal("normal client staged-write admission changed")
	}
	if runtime.GOOS == "windows" && normal.stageWriteAllowed("extractApproved") {
		t.Fatal("default Windows client must still refuse staged extraction")
	}
}

func TestSfxClientHashIsRejected(t *testing.T) {
	c := &Client{mode: engineModeSFX}
	before := sfxClientNextSeq(c)
	res, err := c.Hash(context.Background(), HashRequest{Inputs: []string{"/tmp/a"}, Algorithms: []string{"CRC32"}}, nil)
	if err == nil {
		t.Fatal("SFX client hash must be rejected")
	}
	if ee, ok := err.(*Error); !ok || ee.Code != CodeUnsupported {
		t.Fatalf("SFX client hash error = %v; want Unsupported", err)
	}
	if after := sfxClientNextSeq(c); after != before {
		t.Fatalf("SFX client hash sent a request: nextSeq %d -> %d", before, after)
	}
	if len(res.Files) != 0 || len(res.Failures) != 0 {
		t.Fatalf("SFX client hash returned data: %+v", res)
	}
}

func sfxClientNextSeq(c *Client) uint64 {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	return c.nextSeq
}

func TestSfxEnginePlanAndRunRejectNonReadExtractOperations(t *testing.T) {
	e := &Engine{mode: engineModeSFX}
	ctx := context.Background()
	for _, op := range []archive.Operation{archive.OperationCreate, archive.OperationModify, archive.OperationHash} {
		if _, err := e.Plan(ctx, archive.Request{Operation: op}); err == nil {
			t.Fatalf("Plan(%s) = %v; want Unsupported", op, err)
		} else if ee, ok := err.(*Error); !ok || ee.Code != CodeUnsupported {
			t.Fatalf("Plan(%s) = %v; want Unsupported", op, err)
		}
		if _, err := e.Run(ctx, archive.OperationPlan{Operation: op}, archive.RunOptions{}); err == nil {
			t.Fatalf("Run(%s) = %v; want Unsupported", op, err)
		} else if ee, ok := err.(*Error); !ok || ee.Code != CodeUnsupported {
			t.Fatalf("Run(%s) = %v; want Unsupported", op, err)
		}
	}
}

func TestSfxOpenRejectsInvalidOptions(t *testing.T) {
	_, err := OpenSfxEngine(context.Background(), SfxEngineOptions{})
	if err == nil {
		t.Fatal("OpenSfxEngine with empty paths must fail")
	}
	ee, ok := err.(*Error)
	if !ok {
		t.Fatalf("OpenSfxEngine error = %T %v; want *Error", err, err)
	}
	if runtime.GOOS == "windows" {
		if ee.Code != CodeInvalidRequest {
			t.Fatalf("OpenSfxEngine(empty) on Windows = %v; want InvalidRequest", ee)
		}
	} else if ee.Code != CodeUnsupported {
		t.Fatalf("OpenSfxEngine off Windows = %v; want Unsupported", ee)
	}
}
