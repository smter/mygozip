package enginehost

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mygozip/internal/archive"
)

func hashGateWorker(t *testing.T, env, relative string) (string, string) {
	t.Helper()
	path := os.Getenv(env)
	if path == "" {
		path = filepath.Join(repoRoot(t), relative)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(abs); err != nil {
		t.Skipf("worker fixture not built at %s; set %s", abs, env)
	}
	return abs, filepath.Dir(abs)
}

// hashGateOldWorker is the read-only copy of the pre-hash worker build
// (197409e9): it advertises runtime hasher metadata but has no hash RPC.
func hashGateOldWorker(t *testing.T) (string, string) {
	return hashGateWorker(t, "MYGOZIP_HASH_GATE_OLD_WORKER", "tmp/hash-worker-capability-gate/old/build/darwin-arm64/bin/engine-worker")
}

// hashGateNewWorker is the read-only copy of the hash-capable 44e54c8 worker
// build (dd2e520a).
func hashGateNewWorker(t *testing.T) (string, string) {
	return hashGateWorker(t, "MYGOZIP_HASH_GATE_NEW_WORKER", "tmp/hash-worker-capability-gate/new/build/darwin-arm64/bin/engine-worker")
}

func hashProbeTempEntries(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(os.TempDir())
	if err != nil {
		t.Fatalf("read temp dir: %v", err)
	}
	var out []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "mygozip-hash-probe-") {
			out = append(out, entry.Name())
		}
	}
	return out
}

func hashProbeNewTempEntries(before, after []string) []string {
	seen := make(map[string]bool, len(before))
	for _, name := range before {
		seen[name] = true
	}
	var out []string
	for _, name := range after {
		if !seen[name] {
			out = append(out, name)
		}
	}
	return out
}

func hashGateRawHasher(raw []RawHasher, name string) bool {
	for _, h := range raw {
		if strings.EqualFold(h.Name, name) {
			return true
		}
	}
	return false
}

func TestHashCapabilityGateOldWorkerMetadataIsNotExecutable(t *testing.T) {
	bin, moduleDir := hashGateOldWorker(t)
	ctx := shortCtx(t)

	// The old worker still advertises the runtime hasher metadata on its
	// handshake; that metadata alone is what must no longer be trusted.
	rawClient, err := Start(bin, moduleDir)
	if err != nil {
		t.Fatalf("Start old worker: %v", err)
	}
	manifest, herr := rawClient.Hello(ctx)
	_ = rawClient.Close()
	if herr != nil {
		t.Fatalf("old worker Hello: %v", herr)
	}
	if len(manifest.Capabilities.Hashers) < 10 || !hashGateRawHasher(manifest.Capabilities.Hashers, "SHA256") {
		t.Fatalf("old worker fixture no longer advertises metadata hashers: %+v", manifest.Capabilities.Hashers)
	}

	before := hashProbeTempEntries(t)
	e, err := OpenEngine(ctx, EngineOptions{
		WorkerPath: bin, ModuleDir: moduleDir,
		Gates: archive.StageGates{archive.GateRead: true, archive.GateHash: true},
	})
	if err != nil {
		t.Fatalf("OpenEngine old worker: %v", err)
	}
	t.Cleanup(func() { _ = e.Close() })

	caps, err := e.Capabilities(ctx)
	if err != nil {
		t.Fatalf("Capabilities: %v", err)
	}
	if len(caps.Hashers) != 0 || caps.HasHasher("SHA256") {
		t.Fatalf("old worker metadata was published as executable hashers: %+v", caps.Hashers)
	}
	if len(caps.Formats) == 0 {
		t.Fatalf("old worker readable formats disappeared after the probe")
	}
	if extra := hashProbeNewTempEntries(before, hashProbeTempEntries(t)); len(extra) != 0 {
		t.Fatalf("probe left private temp data behind: %v", extra)
	}

	// Hash planning is refused because no hasher is actually executable; the
	// request never reaches the resident reader.
	dir := t.TempDir()
	file := filepath.Join(dir, "input.txt")
	hashWrite(t, file, []byte("abc"))
	if _, err := e.Plan(ctx, archive.Request{
		Operation: archive.OperationHash, Inputs: []string{file},
		Hash: &archive.HashOptions{Mode: archive.HashModeDigest, Algorithms: []archive.HashName{"SHA256"}},
	}); err == nil {
		t.Fatalf("hash plan accepted without executable hashers")
	} else {
		hashErrorCode(t, err, CodeUnsupported)
	}

	// The resident reader survived: Inspect and Test still work on the same
	// engine after the probe child was killed by the unknown hash message.
	tarPath := filepath.Join(dir, "live.tar")
	writePlannerTar(t, tarPath, []plannerTarEntry{{name: "a.txt", data: "A"}})
	ref := plannerRef(t, tarPath)
	listing, err := e.Inspect(ctx, ref, archive.InspectOptions{})
	if err != nil {
		t.Fatalf("Inspect after probe: %v", err)
	}
	if listing.Format != archive.FormatTar || len(listing.Entries) != 1 || listing.Entries[0].Path != "a.txt" {
		t.Fatalf("Inspect listing = %+v", listing)
	}
	testPlan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationTest, Archive: &ref})
	if err != nil {
		t.Fatalf("Test plan after probe: %v", err)
	}
	testRes, err := e.Run(ctx, testPlan, archive.RunOptions{})
	if err != nil {
		t.Fatalf("Test run after probe: %v", err)
	}
	if testRes.Status != archive.RunCompleted {
		t.Fatalf("Test status = %q, want completed", testRes.Status)
	}
	again, err := e.Capabilities(ctx)
	if err != nil || len(again.Hashers) != 0 {
		t.Fatalf("capabilities changed after read operations: hashers=%+v err=%v", again.Hashers, err)
	}
}

func TestHashCapabilityGateNewWorkerExecutesWithHashOnlyGate(t *testing.T) {
	bin, moduleDir := hashGateNewWorker(t)
	ctx := shortCtx(t)
	before := hashProbeTempEntries(t)

	// Only GateHash is verified; there is no ArchiveRead gate or read format.
	e, err := OpenEngine(ctx, EngineOptions{
		WorkerPath: bin, ModuleDir: moduleDir,
		Gates: archive.StageGates{archive.GateHash: true},
	})
	if err != nil {
		t.Fatalf("OpenEngine new worker: %v", err)
	}
	t.Cleanup(func() { _ = e.Close() })

	caps, err := e.Capabilities(ctx)
	if err != nil {
		t.Fatalf("Capabilities: %v", err)
	}
	if len(caps.Formats) != 0 {
		t.Fatalf("HashOnlyGate advertised readable formats: %+v", caps.Formats)
	}
	if len(caps.Hashers) == 0 {
		t.Fatalf("new worker has no executable hashers")
	}
	for _, name := range hashCoreNames {
		if !caps.HasHasher(name) {
			t.Fatalf("new worker executable hashers are missing %s: %+v", name, caps.Hashers)
		}
	}
	if extra := hashProbeNewTempEntries(before, hashProbeTempEntries(t)); len(extra) != 0 {
		t.Fatalf("probe left private temp data behind: %v", extra)
	}

	// The returned capability snapshot is a copy; mutating it cannot change
	// the engine cache.
	first := caps.Hashers[0].Name
	firstSize := caps.Hashers[0].DigestSize
	caps.Hashers[0].Name = "MUTATED-BY-CALLER"
	caps.Hashers[0].DigestSize = 999
	again, err := e.Capabilities(ctx)
	if err != nil {
		t.Fatalf("Capabilities again: %v", err)
	}
	if again.Hashers[0].Name != first || again.Hashers[0].DigestSize != firstSize {
		t.Fatalf("engine hasher cache was mutated through returned snapshot: %+v", again.Hashers[0])
	}

	// Without GateRead the archive path remains unavailable, while the hash
	// path does not borrow ArchiveRead.
	dir := t.TempDir()
	tarPath := filepath.Join(dir, "sample.tar")
	writePlannerTar(t, tarPath, []plannerTarEntry{{name: "a.txt", data: "A"}})
	if _, err := e.Inspect(ctx, plannerRef(t, tarPath), archive.InspectOptions{}); err == nil {
		t.Fatalf("Inspect succeeded without GateRead")
	} else {
		hashErrorCode(t, err, CodeUnsupported)
	}

	// Real digest execution under the HashOnlyGate.
	file := filepath.Join(dir, "data.txt")
	data := []byte("abc")
	hashWrite(t, file, data)
	plan, err := e.Plan(ctx, archive.Request{
		Operation: archive.OperationHash, Inputs: []string{file},
		Hash: &archive.HashOptions{Mode: archive.HashModeDigest, Algorithms: []archive.HashName{"SHA256", "CRC32"}},
	})
	if err != nil {
		t.Fatalf("Plan digest: %v", err)
	}
	res, err := e.Run(ctx, plan, archive.RunOptions{})
	if err != nil {
		t.Fatalf("Run digest: %v", err)
	}
	if res.Status != archive.RunCompleted || len(res.Hashes) != 1 || len(res.Hashes[0].Digests) != 2 {
		t.Fatalf("digest result = %+v", res)
	}
	if res.Hashes[0].Digests[0].Algorithm != "SHA256" || res.Hashes[0].Digests[0].Hex != hashSHA256Hex(data) {
		t.Fatalf("SHA256 digest = %+v", res.Hashes[0].Digests[0])
	}
	if res.Hashes[0].Digests[1].Algorithm != "CRC32" || res.Hashes[0].Digests[1].Hex != "352441C2" {
		t.Fatalf("CRC32 digest = %+v", res.Hashes[0].Digests[1])
	}

	// Real checksum file publication and verification under the HashOnlyGate.
	checkDir := filepath.Join(dir, "checksum")
	if err := os.MkdirAll(checkDir, 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(checkDir, "data.txt")
	checksumData := []byte("hello checksum\n")
	hashWrite(t, src, checksumData)
	cp, err := e.Plan(ctx, archive.Request{
		Operation: archive.OperationHash, Inputs: []string{src},
		Hash:      &archive.HashOptions{Mode: archive.HashModeChecksumFile, Algorithms: []archive.HashName{"SHA256"}},
		Overwrite: archive.OverwriteAsk,
	})
	if err != nil {
		t.Fatalf("Plan checksumFile: %v", err)
	}
	cres, err := e.Run(ctx, cp, archive.RunOptions{})
	if err != nil {
		t.Fatalf("Run checksumFile: %v", err)
	}
	finalPath := filepath.Join(checkDir, "data.txt.sha256")
	if cres.Status != archive.RunCompleted || len(cres.Artifacts) != 1 || cres.Artifacts[0] != finalPath {
		t.Fatalf("checksumFile result = %+v", cres)
	}
	wantContent := hashSHA256Hex(checksumData) + "  data.txt\n"
	if got := string(hashRead(t, finalPath)); got != wantContent {
		t.Fatalf("checksum content = %q, want %q", got, wantContent)
	}
	vp, err := e.Plan(ctx, archive.Request{
		Operation: archive.OperationHash, Inputs: []string{finalPath},
		Hash: &archive.HashOptions{Mode: archive.HashModeVerifyChecksum},
	})
	if err != nil {
		t.Fatalf("Plan verify: %v", err)
	}
	vres, err := e.Run(ctx, vp, archive.RunOptions{})
	if err != nil {
		t.Fatalf("Run verify: %v", err)
	}
	if vres.Status != archive.RunCompleted || vres.Checksum == nil || vres.Checksum.OK != 1 || vres.Checksum.Mismatch != 0 {
		t.Fatalf("verify result = %+v", vres)
	}
}

func TestHashCapabilityGateNoProbeWithoutGateHash(t *testing.T) {
	bin, moduleDir := hashGateOldWorker(t)
	ctx := shortCtx(t)
	before := hashProbeTempEntries(t)
	e, err := OpenEngine(ctx, EngineOptions{
		WorkerPath: bin, ModuleDir: moduleDir,
		Gates: archive.StageGates{archive.GateRead: true},
	})
	if err != nil {
		t.Fatalf("OpenEngine: %v", err)
	}
	t.Cleanup(func() { _ = e.Close() })

	// Without GateHash no probe runs: the pre-probe planning snapshot remains,
	// no private probe files are created, Plan stays planning-only and Run is
	// gated off.
	caps, err := e.Capabilities(ctx)
	if err != nil {
		t.Fatalf("Capabilities: %v", err)
	}
	if len(caps.Hashers) == 0 || !caps.HasHasher("SHA256") {
		t.Fatalf("no-probe planning snapshot lost its runtime hashers: %+v", caps.Hashers)
	}
	if extra := hashProbeNewTempEntries(before, hashProbeTempEntries(t)); len(extra) != 0 {
		t.Fatalf("probe ran or left temp data without GateHash: %v", extra)
	}
	file := filepath.Join(t.TempDir(), "input.txt")
	hashWrite(t, file, []byte("abc"))
	plan, err := e.Plan(ctx, archive.Request{
		Operation: archive.OperationHash, Inputs: []string{file},
		Hash: &archive.HashOptions{Mode: archive.HashModeDigest, Algorithms: []archive.HashName{"SHA256"}},
	})
	if err != nil {
		t.Fatalf("Plan without GateHash: %v", err)
	}
	if _, err := e.Run(ctx, plan, archive.RunOptions{}); err == nil {
		t.Fatalf("Run without GateHash succeeded")
	} else {
		hashErrorCode(t, err, CodeUnsupported)
	}
}

func TestHashProbeReferenceDigestsMatchKnownVectors(t *testing.T) {
	got := hashProbeReferenceDigests([]byte("abc"))
	vectors := hashLoadVectors(t)["abc"]
	for name, want := range vectors {
		key := strings.ToLower(name)
		exp, ok := got[key]
		if !ok {
			continue
		}
		if !strings.EqualFold(exp, want) {
			t.Errorf("%s reference = %s, known vector = %s", name, exp, want)
		}
	}
	// BLAKE2sp has no standard-library reference here; the probe checks only
	// execution and the declared digest size and must not claim a value check.
	if _, ok := got["blake2sp"]; ok {
		t.Fatalf("BLAKE2sp must not have a standard-library reference value")
	}
	for _, name := range hashCoreNames {
		_, covered := got[strings.ToLower(name)]
		if name == "BLAKE2sp" {
			if covered {
				t.Errorf("unexpected reference for %s", name)
			}
			continue
		}
		if !covered {
			t.Errorf("core hasher %s has no reference digest", name)
		}
	}
}

func TestHashCapabilityProbeIsBoundedForHangingWorker(t *testing.T) {
	fs := newFakeSetup(t, "hang")
	raw, err := json.MarshalIndent(fs.diskBuild, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fs.moduleDir, "engine-build.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	fs.scenario.Manifest = mustJSON(fs.ackManifest)
	fs.scenario.Capabilities = fs.ackCaps
	fs.scenario.Protocol = fs.ackProtocol
	fs.scenario.ABIVersion = fs.ackABI
	fs.scenario.Limits = fs.ackLimits
	if err := os.WriteFile(filepath.Join(fs.moduleDir, "scenario.json"), mustJSON(fs.scenario), 0o644); err != nil {
		t.Fatal(err)
	}
	prev := hashCapabilityProbeTimeout
	hashCapabilityProbeTimeout = 300 * time.Millisecond
	t.Cleanup(func() { hashCapabilityProbeTimeout = prev })
	start := time.Now()
	out := probeHashCapabilities(context.Background(), fs.workerPath, fs.moduleDir, []archive.RuntimeHasher{{Name: "CRC32", DigestSize: 4}})
	elapsed := time.Since(start)
	if len(out) != 0 {
		t.Fatalf("hanging worker reported executable hashers: %+v", out)
	}
	if elapsed > 6*time.Second {
		t.Fatalf("hanging worker probe exceeded its bound: %v", elapsed)
	}
}
