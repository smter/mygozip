package command_test

import (
	"reflect"
	"testing"

	"mygozip/internal/archive"
	"mygozip/internal/command"
)

func cmdHashHashers() []archive.RuntimeHasher {
	return []archive.RuntimeHasher{
		{Name: "BLAKE2sp", DigestSize: 32}, {Name: "CRC32", DigestSize: 4}, {Name: "CRC64", DigestSize: 8},
		{Name: "SHA1", DigestSize: 20}, {Name: "SHA256", DigestSize: 32}, {Name: "SHA3-224", DigestSize: 28},
		{Name: "SHA3-256", DigestSize: 32}, {Name: "SHA3-384", DigestSize: 48}, {Name: "SHA3-512", DigestSize: 64},
		{Name: "SHAKE128", DigestSize: 16}, {Name: "SHAKE256", DigestSize: 32}, {Name: "SHAKE128-256", DigestSize: 32},
		{Name: "SHAKE256-512", DigestSize: 64}, {Name: "SHA512-224", DigestSize: 28}, {Name: "SHA512-256", DigestSize: 32},
		{Name: "SHA384", DigestSize: 48}, {Name: "SHA512", DigestSize: 64},
	}
}

func cmdHashCaps(t *testing.T, hashers []archive.RuntimeHasher) *archive.Capabilities {
	t.Helper()
	runtime := cmdRuntime()
	runtime.Hashers = hashers
	caps, err := archive.ProjectCapabilities(archive.ProjectInput{
		SnapshotID: "cmd-hash-snap-1",
		Build:      archive.BuildInfo{UpstreamTag: "7.0.1935.0", UpstreamCommit: "b41904d1c7d5ea8401af91b107f8f6c9411d3df5", Patch: "cmd-hash-test", Protocol: 1},
		Platform:   archive.PlatformMacOS,
		Runtime:    runtime,
		Gates:      cmdGates(),
	})
	if err != nil {
		t.Fatalf("project hash capabilities: %v", err)
	}
	return &caps
}

func cmdHashCtx(t *testing.T, sel command.Selection, gates archive.StageGates, hashers []archive.RuntimeHasher) command.Context {
	t.Helper()
	return command.Context{Platform: archive.PlatformMacOS, Gates: gates, Capabilities: cmdHashCaps(t, hashers), Selection: sel}
}

func cmdSingleFileSel() command.Selection {
	return command.Selection{Location: command.LocationFS, Count: 1, AllFiles: true, SingleFileExists: true, SingleFileSize: 3}
}

func cmdDirSel() command.Selection {
	return command.Selection{Location: command.LocationFS, Count: 1, AllFiles: false, SingleFileExists: true, SingleFileIsDir: true}
}

func TestHashCommandsAreFilesystemOnlyAndGatedByGateHash(t *testing.T) {
	hashers := cmdHashHashers()
	gates := cmdGates()
	hashOnly := archive.StageGates{archive.GateHash: true}
	for _, id := range []command.ID{
		command.IDArchiveHashCRC32, command.IDArchiveHashCRC64, command.IDArchiveHashSHA1,
		command.IDArchiveHashSHA256, command.IDArchiveHashAll,
	} {
		// Digest hash needs only GateHash, not archive GateRead, and supports a
		// recursive directory selection.
		inv := cmdResolve(t, id, cmdHashCtx(t, cmdFS(2), hashOnly, hashers))
		cmdWantAvailable(t, inv)
		if inv.Operation != archive.OperationHash || inv.Request == nil || inv.Request.Hash == nil {
			t.Errorf("%s invocation = %+v, want typed hash request", id, inv)
		}
		dirInv := cmdResolve(t, id, cmdHashCtx(t, cmdDirSel(), hashOnly, hashers))
		cmdWantAvailable(t, dirInv)
		// Archive-internal selections are not hashed; archive files must be
		// selected on the filesystem to hash their bytes.
		archiveInv := cmdResolve(t, id, cmdHashCtx(t, cmdArchiveView(archive.Format7z, 1), hashOnly, hashers))
		cmdWantUnavailable(t, archiveInv, command.ReasonSelection, archive.StageP2)
		emptyInv := cmdResolve(t, id, cmdHashCtx(t, cmdFS(0), hashOnly, hashers))
		cmdWantUnavailable(t, emptyInv, command.ReasonSelection, archive.StageP2)
		// Without GateHash the command stays unavailable at stage P2.
		deferred := cmdResolve(t, id, cmdHashCtx(t, cmdFS(1), archive.StageGates{archive.GateRead: true}, hashers))
		cmdWantUnavailable(t, deferred, command.ReasonStageDeferred, archive.StageP2)
	}

	for _, id := range []command.ID{command.IDArchiveHashSHA256ToFile, command.IDArchiveTestChecksum} {
		// These commands act on exactly one regular filesystem file.
		inv := cmdResolve(t, id, cmdHashCtx(t, cmdSingleFileSel(), hashOnly, hashers))
		cmdWantAvailable(t, inv)
		for _, sel := range []command.Selection{cmdFS(2), cmdDirSel(), cmdFS(0)} {
			bad := cmdResolve(t, id, cmdHashCtx(t, sel, hashOnly, hashers))
			cmdWantUnavailable(t, bad, command.ReasonSelection, archive.StageP2)
		}
		archiveInv := cmdResolve(t, id, cmdHashCtx(t, cmdArchiveView(archive.Format7z, 1), hashOnly, hashers))
		cmdWantUnavailable(t, archiveInv, command.ReasonSelection, archive.StageP2)
		deferred := cmdResolve(t, id, cmdHashCtx(t, cmdSingleFileSel(), archive.StageGates{archive.GateRead: true}, hashers))
		cmdWantUnavailable(t, deferred, command.ReasonStageDeferred, archive.StageP2)
	}

	// No hasher in the live runtime means no fake availability.
	for _, id := range []command.ID{command.IDArchiveHashSHA256, command.IDArchiveHashAll, command.IDArchiveHashSHA256ToFile, command.IDArchiveTestChecksum} {
		inv := cmdResolve(t, id, cmdHashCtx(t, cmdSingleFileSel(), gates, nil))
		cmdWantUnavailable(t, inv, command.ReasonCodecNotPorted, archive.StageP2)
	}
	// A specific algorithm missing from the runtime is unavailable, while a
	// different available algorithm still works.
	onlyCRC := []archive.RuntimeHasher{{Name: "CRC32", DigestSize: 4}}
	cmdWantAvailable(t, cmdResolve(t, command.IDArchiveHashCRC32, cmdHashCtx(t, cmdSingleFileSel(), gates, onlyCRC)))
	cmdWantAvailable(t, cmdResolve(t, command.IDArchiveHashAll, cmdHashCtx(t, cmdSingleFileSel(), gates, onlyCRC)))
	cmdWantUnavailable(t, cmdResolve(t, command.IDArchiveHashSHA256, cmdHashCtx(t, cmdSingleFileSel(), gates, onlyCRC)), command.ReasonCodecNotPorted, archive.StageP2)
	cmdWantUnavailable(t, cmdResolve(t, command.IDArchiveHashSHA256ToFile, cmdHashCtx(t, cmdSingleFileSel(), gates, onlyCRC)), command.ReasonCodecNotPorted, archive.StageP2)
	// checksum verification only needs at least one runtime hasher.
	cmdWantAvailable(t, cmdResolve(t, command.IDArchiveTestChecksum, cmdHashCtx(t, cmdSingleFileSel(), gates, onlyCRC)))
	// Digest algorithms are checked against the live set, not a static list.
	cmdWantUnavailable(t, cmdResolve(t, command.IDArchiveHashCRC64, cmdHashCtx(t, cmdSingleFileSel(), gates, onlyCRC)), command.ReasonCodecNotPorted, archive.StageP2)
}

func TestHashCommandEntriesUseOnlyGateHash(t *testing.T) {
	for _, entry := range command.DefaultRegistry().Entries() {
		switch entry.ID {
		case command.IDArchiveHashCRC32, command.IDArchiveHashCRC64, command.IDArchiveHashSHA1,
			command.IDArchiveHashSHA256, command.IDArchiveHashAll, command.IDArchiveHashSHA256ToFile,
			command.IDArchiveTestChecksum:
			if !reflect.DeepEqual(entry.Gates, []archive.Gate{archive.GateHash}) {
				t.Errorf("%s gates = %v, want only GateHash", entry.ID, entry.Gates)
			}
		}
	}
}

func TestHashRequestTemplates(t *testing.T) {
	hashers := cmdHashHashers()
	ctx := cmdHashCtx(t, cmdSingleFileSel(), cmdGates(), hashers)
	cases := []struct {
		id        command.ID
		mode      archive.HashMode
		algs      []archive.HashName
		recursive bool
	}{
		{command.IDArchiveHashCRC32, archive.HashModeDigest, []archive.HashName{"CRC32"}, true},
		{command.IDArchiveHashCRC64, archive.HashModeDigest, []archive.HashName{"CRC64"}, true},
		{command.IDArchiveHashSHA1, archive.HashModeDigest, []archive.HashName{"SHA1"}, true},
		{command.IDArchiveHashSHA256, archive.HashModeDigest, []archive.HashName{"SHA256"}, true},
		{command.IDArchiveHashAll, archive.HashModeDigest, []archive.HashName{"*"}, true},
		{command.IDArchiveHashSHA256ToFile, archive.HashModeChecksumFile, []archive.HashName{"SHA256"}, false},
		{command.IDArchiveTestChecksum, archive.HashModeVerifyChecksum, nil, false},
	}
	for _, tc := range cases {
		inv := cmdResolve(t, tc.id, ctx)
		if inv.Operation != archive.OperationHash {
			t.Errorf("%s operation = %q, want hash", tc.id, inv.Operation)
		}
		if inv.Request == nil || inv.Request.Operation != archive.OperationHash || inv.Request.Hash == nil {
			t.Fatalf("%s request = %+v, want typed hash request", tc.id, inv.Request)
		}
		if inv.Request.Hash.Mode != tc.mode || inv.Request.Hash.Recursive != tc.recursive || !reflect.DeepEqual(inv.Request.Hash.Algorithms, tc.algs) {
			t.Errorf("%s hash options = %+v, want mode=%s recursive=%v algs=%v", tc.id, inv.Request.Hash, tc.mode, tc.recursive, tc.algs)
		}
		if inv.Request.Format != "" || inv.Request.TargetDir != "" || inv.Request.OutputName != "" || inv.Request.Archive != nil {
			t.Errorf("%s template pre-fills caller-owned fields: %+v", tc.id, inv.Request)
		}
	}
}
