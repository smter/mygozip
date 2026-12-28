package app

import (
	"testing"

	"mygozip/internal/archive"
	"mygozip/internal/command"
)

func appHashCaps(t *testing.T, hashers []archive.RuntimeHasher) archive.Capabilities {
	t.Helper()
	caps := readableZipCaps(t)
	caps.Hashers = hashers
	if err := caps.Validate(); err != nil {
		t.Fatalf("hash capabilities: %v", err)
	}
	return caps
}

func TestServiceResolvesHashCommandsAgainstLiveHashersAndGate(t *testing.T) {
	sel := fsSelection(1, true, false)
	allHashers := []archive.RuntimeHasher{{Name: "CRC32", DigestSize: 4}, {Name: "SHA256", DigestSize: 32}}
	cmdCtx := command.Context{Selection: sel}
	svc := newService(t, &fakeEngine{caps: appHashCaps(t, allHashers)}, &fakePlatform{}, func(o *Options) {
		o.Gates = archive.StageGates{archive.GateRead: true, archive.GateHash: true}
	})
	inv, err := svc.ResolveCommand(command.IDArchiveHashSHA256, cmdCtx)
	if err != nil {
		t.Fatalf("ResolveCommand(hash.sha256): %v", err)
	}
	if !inv.Availability.Available || inv.Operation != archive.OperationHash || inv.Request == nil || inv.Request.Hash == nil || inv.Request.Hash.Mode != archive.HashModeDigest {
		t.Fatalf("hash.sha256 invocation = %+v", inv)
	}
	inv, err = svc.ResolveCommand(command.IDArchiveHashSHA256ToFile, cmdCtx)
	if err != nil || !inv.Availability.Available || inv.Request.Hash.Mode != archive.HashModeChecksumFile {
		t.Fatalf("sha256ToFile invocation = %+v err=%v", inv, err)
	}
	inv, err = svc.ResolveCommand(command.IDArchiveTestChecksum, cmdCtx)
	if err != nil || !inv.Availability.Available || inv.Request.Hash.Mode != archive.HashModeVerifyChecksum {
		t.Fatalf("checksumTest invocation = %+v err=%v", inv, err)
	}

	// GateHash remains required at the app composition boundary.
	noHashGate := newService(t, &fakeEngine{caps: appHashCaps(t, allHashers)}, &fakePlatform{}, func(o *Options) {
		o.Gates = archive.StageGates{archive.GateRead: true}
	})
	inv, err = noHashGate.ResolveCommand(command.IDArchiveHashSHA256, cmdCtx)
	if err != nil {
		t.Fatalf("ResolveCommand(hash.sha256) without GateHash: %v", err)
	}
	if inv.Availability.Available || inv.Availability.Reason != command.ReasonStageDeferred {
		t.Fatalf("hash.sha256 without GateHash = %+v, want unavailable(stageDeferred)", inv.Availability)
	}

	// Algorithm availability follows the live runtime snapshot.
	onlyCRC := newService(t, &fakeEngine{caps: appHashCaps(t, []archive.RuntimeHasher{{Name: "CRC32", DigestSize: 4}})}, &fakePlatform{}, func(o *Options) {
		o.Gates = archive.StageGates{archive.GateRead: true, archive.GateHash: true}
	})
	inv, err = onlyCRC.ResolveCommand(command.IDArchiveHashSHA256, cmdCtx)
	if err != nil {
		t.Fatalf("ResolveCommand(hash.sha256) with only CRC32: %v", err)
	}
	if inv.Availability.Available || inv.Availability.Reason != command.ReasonCodecNotPorted {
		t.Fatalf("hash.sha256 with only CRC32 = %+v, want unavailable(codecNotPorted)", inv.Availability)
	}
	inv, err = onlyCRC.ResolveCommand(command.IDArchiveHashCRC32, cmdCtx)
	if err != nil || !inv.Availability.Available {
		t.Fatalf("hash.crc32 with only CRC32 = %+v err=%v, want available", inv.Availability, err)
	}
}
