package archive_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"mygozip/internal/archive"
)

func TestHashOptionsValidate(t *testing.T) {
	valid := []archive.HashOptions{
		{Mode: archive.HashModeDigest, Algorithms: []archive.HashName{"SHA256"}},
		{Mode: archive.HashModeDigest, Algorithms: []archive.HashName{"*"}},
		{Mode: archive.HashModeDigest, Algorithms: []archive.HashName{"sha256", "crc32"}, Recursive: true},
		{Mode: archive.HashModeChecksumFile, Algorithms: []archive.HashName{"sha256"}},
		{Mode: archive.HashModeVerifyChecksum},
	}
	for _, h := range valid {
		if err := h.Validate(); err != nil {
			t.Errorf("HashOptions %+v rejected: %v", h, err)
		}
	}
	invalid := []archive.HashOptions{
		{},
		{Mode: "bogus", Algorithms: []archive.HashName{"SHA256"}},
		{Mode: archive.HashModeDigest},
		{Mode: archive.HashModeDigest, Algorithms: []archive.HashName{"bad name"}},
		{Mode: archive.HashModeDigest, Algorithms: []archive.HashName{"*", "SHA256"}},
		{Mode: archive.HashModeDigest, Algorithms: []archive.HashName{"SHA256", "sha256"}},
		{Mode: archive.HashModeChecksumFile, Algorithms: []archive.HashName{"SHA1"}},
		{Mode: archive.HashModeChecksumFile, Algorithms: []archive.HashName{"SHA256", "CRC32"}},
		{Mode: archive.HashModeChecksumFile, Algorithms: []archive.HashName{"SHA256"}, Recursive: true},
		{Mode: archive.HashModeVerifyChecksum, Algorithms: []archive.HashName{"SHA256"}},
		{Mode: archive.HashModeVerifyChecksum, Recursive: true},
	}
	for _, h := range invalid {
		if err := h.Validate(); !errors.Is(err, archive.ErrInvalid) {
			t.Errorf("HashOptions %+v error = %v, want ErrInvalid", h, err)
		}
	}

	clone := archive.HashOptions{Mode: archive.HashModeDigest, Algorithms: []archive.HashName{"SHA256"}}
	c := clone.Clone()
	c.Algorithms[0] = "MUTATED"
	if clone.Algorithms[0] != "SHA256" {
		t.Fatalf("Clone shares its Algorithms slice")
	}
}

func TestCatalogHashSpecs(t *testing.T) {
	catalog := archive.DefaultCatalog()
	cases := []struct {
		algorithm archive.HashAlgorithm
		mode      archive.HashMode
		algs      []archive.HashName
		all       bool
	}{
		{archive.HashCRC32, archive.HashModeDigest, []archive.HashName{"CRC32"}, false},
		{archive.HashCRC64, archive.HashModeDigest, []archive.HashName{"CRC64"}, false},
		{archive.HashSHA1, archive.HashModeDigest, []archive.HashName{"SHA1"}, false},
		{archive.HashSHA256, archive.HashModeDigest, []archive.HashName{"SHA256"}, false},
		{archive.HashAll, archive.HashModeDigest, nil, true},
		{archive.HashSHA256ToFile, archive.HashModeChecksumFile, []archive.HashName{"SHA256"}, false},
		{archive.HashChecksumTest, archive.HashModeVerifyChecksum, nil, false},
	}
	for _, tc := range cases {
		if !tc.algorithm.Valid() {
			t.Errorf("HashAlgorithm %q is not Valid", tc.algorithm)
		}
		spec, ok := catalog.HashSpec(tc.algorithm)
		if !ok {
			t.Fatalf("HashSpec(%q) missing", tc.algorithm)
		}
		if spec.Mode != tc.mode || spec.All != tc.all || !reflect.DeepEqual(spec.Algorithms, tc.algs) {
			t.Errorf("HashSpec(%q) = %+v, want mode=%s algs=%v all=%v", tc.algorithm, spec, tc.mode, tc.algs, tc.all)
		}
	}
	if _, ok := catalog.HashSpec(archive.HashAlgorithm("bogus")); ok {
		t.Error("unknown hash algorithm must not have a spec")
	}
}

func TestCapabilitiesProjectLiveHashers(t *testing.T) {
	runtime := catNativeRuntime()
	runtime.Hashers = []archive.RuntimeHasher{
		{Name: "SHA256", DigestSize: 32},
		{Name: "crc32", DigestSize: 4},
		{Name: "SHA256", DigestSize: 32},  // duplicate case-insensitive
		{Name: "bad name", DigestSize: 8}, // invalid token
		{Name: "ZERO", DigestSize: 0},     // invalid size
		{Name: "HUGE", DigestSize: 129},   // invalid size
	}
	caps := catCapabilities(t, runtime, archive.PlatformMacOS, catAllGates())
	if len(caps.Hashers) != 2 {
		t.Fatalf("projected hashers = %+v, want CRC32 + SHA256", caps.Hashers)
	}
	if caps.Hashers[0].Name != "crc32" || caps.Hashers[1].Name != "SHA256" {
		t.Fatalf("hashers order = %+v, want deterministic lowercase sort", caps.Hashers)
	}
	if !caps.HasHasher("sha256") || !caps.HasHasher("CRC32") {
		t.Errorf("HasHasher is not case-insensitive: %+v", caps.Hashers)
	}
	if caps.HasHasher("MD5") {
		t.Error("HasHasher fabricated an unavailable hasher")
	}

	// No static hasher table: an empty runtime projects an empty list.
	emptyRuntime := catNativeRuntime()
	emptyRuntime.Hashers = nil
	empty := catCapabilities(t, emptyRuntime, archive.PlatformMacOS, catAllGates())
	if len(empty.Hashers) != 0 {
		t.Fatalf("empty runtime projected hashers: %+v", empty.Hashers)
	}

	// Capability validation rejects malformed/duplicate hashers.
	for _, bad := range [][]archive.RuntimeHasher{
		{{Name: "SHA256", DigestSize: 32}, {Name: "sha256", DigestSize: 32}},
		{{Name: "SHA256", DigestSize: 0}},
		{{Name: "bad name", DigestSize: 8}},
	} {
		broken := *caps
		broken.Hashers = bad
		if err := broken.Validate(); !errors.Is(err, archive.ErrInvalid) {
			t.Errorf("Capabilities.Validate with hashers %+v = %v, want ErrInvalid", bad, err)
		}
	}
}

func hashTestPlan(h *archive.HashOptions) archive.OperationPlan {
	return archive.OperationPlan{
		PlanID: "plan:test", SnapshotID: "snap-cat-1", Build: catBuild(), Operation: archive.OperationHash,
		Source:    archive.Source{Inputs: []string{"/tmp/hash-input"}, Fingerprint: "fp"},
		Overwrite: archive.OverwriteAsk, Hash: h,
	}
}

func TestHashPlanValidationAndAgainstCaps(t *testing.T) {
	runtime := catNativeRuntime()
	runtime.Hashers = []archive.RuntimeHasher{{Name: "SHA256", DigestSize: 32}, {Name: "CRC32", DigestSize: 4}}
	caps := catCapabilities(t, runtime, archive.PlatformMacOS, catAllGates())
	good := hashTestPlan(&archive.HashOptions{Mode: archive.HashModeDigest, Algorithms: []archive.HashName{"SHA256", "CRC32"}})
	if err := good.Validate(); err != nil {
		t.Fatalf("valid hash plan: %v", err)
	}
	if err := good.ValidateAgainst(*caps); err != nil {
		t.Fatalf("valid hash plan against caps: %v", err)
	}

	// A plan must never carry the unresolved "*" placeholder.
	unresolved := hashTestPlan(&archive.HashOptions{Mode: archive.HashModeDigest, Algorithms: []archive.HashName{"*"}})
	if err := unresolved.Validate(); err != nil {
		t.Fatalf("unresolved plan shape: %v", err)
	}
	if err := unresolved.ValidateAgainst(*caps); !errors.Is(err, archive.ErrUnsupported) {
		t.Fatalf("unresolved hash plan against caps = %v, want ErrUnsupported", err)
	}
	unknown := hashTestPlan(&archive.HashOptions{Mode: archive.HashModeDigest, Algorithms: []archive.HashName{"SHA1"}})
	if err := unknown.ValidateAgainst(*caps); !errors.Is(err, archive.ErrUnsupported) {
		t.Fatalf("unavailable hasher plan = %v, want ErrUnsupported", err)
	}
	verifyNoHashers := *caps
	verifyNoHashers.Hashers = nil
	verifyPlan := hashTestPlan(&archive.HashOptions{Mode: archive.HashModeVerifyChecksum})
	if err := verifyPlan.ValidateAgainst(verifyNoHashers); !errors.Is(err, archive.ErrUnsupported) {
		t.Fatalf("verify without runtime hashers = %v, want ErrUnsupported", err)
	}
	checksumPlan := hashTestPlan(&archive.HashOptions{Mode: archive.HashModeChecksumFile, Algorithms: []archive.HashName{"SHA256"}})
	if err := checksumPlan.ValidateAgainst(verifyNoHashers); !errors.Is(err, archive.ErrUnsupported) {
		t.Fatalf("checksum file without SHA256 = %v, want ErrUnsupported", err)
	}

	// Structural rejections.
	noHash := hashTestPlan(nil)
	if err := noHash.Validate(); !errors.Is(err, archive.ErrInvalid) {
		t.Errorf("hash plan without options = %v, want ErrInvalid", err)
	}
	withParams := good
	withParams.Parameters = &archive.ResolvedParameters{}
	if err := withParams.Validate(); !errors.Is(err, archive.ErrInvalid) {
		t.Errorf("hash plan with compression parameters = %v, want ErrInvalid", err)
	}
	bothSources := good
	bothSources.Source.Archive = &archive.ArchiveRef{Path: "/tmp/a.7z"}
	if err := bothSources.Validate(); err == nil {
		t.Error("hash plan with archive and inputs was accepted")
	}
	badFormat := good
	badFormat.Format = archive.Format("bad format")
	if err := badFormat.Validate(); !errors.Is(err, archive.ErrInvalid) {
		t.Errorf("hash plan with invalid format = %v, want ErrInvalid", err)
	}
	nonHash := archive.OperationPlan{
		PlanID: "p", SnapshotID: "s", Build: catBuild(), Operation: archive.OperationTest,
		Format: archive.Format7z, Source: archive.Source{Archive: &archive.ArchiveRef{Path: "/tmp/a.7z"}, Fingerprint: "fp"},
		Overwrite: archive.OverwriteAsk, Hash: &archive.HashOptions{Mode: archive.HashModeDigest, Algorithms: []archive.HashName{"SHA256"}},
	}
	if err := nonHash.Validate(); !errors.Is(err, archive.ErrInvalid) {
		t.Errorf("non-hash plan carrying Hash = %v, want ErrInvalid", err)
	}
}

func TestHashResultValidation(t *testing.T) {
	goodHash := archive.FileHash{Path: "/tmp/a", Size: 3, Digests: []archive.HashDigest{{Algorithm: "SHA256", DigestSize: 32, Hex: strings.Repeat("a", 64)}}}
	if err := goodHash.Validate(); err != nil {
		t.Fatalf("valid FileHash: %v", err)
	}
	for _, bad := range []archive.FileHash{
		{Path: "relative", Size: 3, Digests: goodHash.Digests},
		{Path: "/tmp/a", Size: -1, Digests: goodHash.Digests},
		{Path: "/tmp/a", Size: 3},
		{Path: "/tmp/a", Size: 3, Digests: []archive.HashDigest{{Algorithm: "SHA256", DigestSize: 32, Hex: strings.Repeat("a", 63)}}},
		{Path: "/tmp/a", Size: 3, Digests: []archive.HashDigest{{Algorithm: "SHA256", DigestSize: 32, Hex: strings.Repeat("z", 64)}}},
		{Path: "/tmp/a", Size: 3, Digests: []archive.HashDigest{{Algorithm: "SHA256", DigestSize: 32, Hex: strings.Repeat("a", 64)}, {Algorithm: "sha256", DigestSize: 32, Hex: strings.Repeat("b", 66)}}},
	} {
		if err := bad.Validate(); !errors.Is(err, archive.ErrInvalid) {
			t.Errorf("FileHash %+v = %v, want ErrInvalid", bad, err)
		}
	}

	report := archive.ChecksumReport{
		File: "/tmp/SUMS.sha256",
		Entries: []archive.ChecksumEntry{
			{Path: "a.txt", Algorithm: "SHA256", Expected: strings.Repeat("a", 64), Actual: strings.Repeat("a", 64), Status: archive.ChecksumOK},
			{Path: "b.txt", Algorithm: "SHA256", Expected: strings.Repeat("b", 64), Actual: strings.Repeat("c", 64), Status: archive.ChecksumMismatch},
		},
		OK: 1, Mismatch: 1,
	}
	if err := report.Validate(); err != nil {
		t.Fatalf("valid ChecksumReport: %v", err)
	}
	badCounts := report
	badCounts.OK = 2
	if err := badCounts.Validate(); !errors.Is(err, archive.ErrInvalid) {
		t.Errorf("ChecksumReport count mismatch = %v, want ErrInvalid", err)
	}
	badPath := report
	badPath.Entries = []archive.ChecksumEntry{{Path: "../escape", Algorithm: "SHA256", Status: archive.ChecksumOK}}
	badPath.OK, badPath.Mismatch = 1, 0
	if err := badPath.Validate(); !errors.Is(err, archive.ErrInvalid) {
		t.Errorf("ChecksumReport unsafe path = %v, want ErrInvalid", err)
	}
	res := archive.RunResult{Status: archive.RunCompletedWithFailures, Hashes: []archive.FileHash{goodHash}, Checksum: &report, Failures: []archive.ItemFailure{{Path: "/tmp/b.txt", Code: "checksumMismatch", Message: "mismatch"}}}
	if err := res.Validate(); err != nil {
		t.Fatalf("RunResult with hash result: %v", err)
	}
}
