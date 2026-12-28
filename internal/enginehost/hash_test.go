package enginehost

import (
	"bytes"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"mygozip/internal/archive"
	"mygozip/internal/hashservice"
)

var hashCoreNames = []string{
	"BLAKE2sp", "CRC32", "CRC64", "SHA1", "SHA256", "SHA3-224", "SHA3-256",
	"SHA3-384", "SHA3-512", "SHAKE128", "SHAKE128-256", "SHAKE256", "SHAKE256-512",
	"SHA384", "SHA512", "SHA512-224", "SHA512-256",
}

func hashWrite(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func hashRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}

func hashTestEngine(t *testing.T) *Engine {
	t.Helper()
	return openPlannerEngine(t, archive.StageGates{archive.GateHash: true})
}

func hashErrorCode(t *testing.T, err error, want ErrorCode) {
	t.Helper()
	code, ok := ErrorCodeOf(err)
	if err == nil || !ok || code != want {
		t.Fatalf("error = %v (code=%q ok=%v), want %s", err, code, ok, want)
	}
}

func hashLoadVectors(t *testing.T) map[string]map[string]string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(repoRoot(t), "native", "hash", "vectors.json"))
	if err != nil {
		t.Fatalf("read vectors: %v", err)
	}
	var out map[string]map[string]string
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("parse vectors: %v", err)
	}
	return out
}

func hashVectorInputs() map[string][]byte {
	large := make([]byte, 0, 1048593)
	for i := 0; i < 4096; i++ {
		for b := 0; b < 256; b++ {
			large = append(large, byte(b))
		}
	}
	for b := 0; b < 17; b++ {
		large = append(large, byte(b))
	}
	return map[string][]byte{"abc": []byte("abc"), "empty": {}, "large": large}
}

// TestRealHashCore17Vectors checks all 17 runtime hashers against vectors
// produced by independent oracles (7zz 26.06 and Python hashlib); see
// native/hash/README.md. It also proves that "*" expands from the live
// capability snapshot instead of a hard-coded table.
func TestRealHashCore17Vectors(t *testing.T) {
	e := hashTestEngine(t)
	caps, err := e.Capabilities(shortCtx(t))
	if err != nil {
		t.Fatalf("Capabilities: %v", err)
	}
	for _, name := range hashCoreNames {
		if !caps.HasHasher(name) {
			t.Fatalf("core hasher %s missing from runtime: %+v", name, caps.Hashers)
		}
	}
	vectors := hashLoadVectors(t)
	inputsByLabel := hashVectorInputs()
	dir := t.TempDir()
	paths := map[string]string{}
	for _, label := range []string{"abc", "empty", "large"} {
		p := filepath.Join(dir, label+".bin")
		hashWrite(t, p, inputsByLabel[label])
		paths[label] = p
	}
	inputs := []string{paths["abc"], paths["empty"], paths["large"]}
	plan, err := e.Plan(shortCtx(t), archive.Request{
		Operation: archive.OperationHash,
		Inputs:    inputs,
		Hash:      &archive.HashOptions{Mode: archive.HashModeDigest, Algorithms: []archive.HashName{archive.HashAllName}},
	})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(plan.Hash.Algorithms) != len(caps.Hashers) {
		t.Fatalf("expanded algorithms = %d, want %d live hashers: %+v", len(plan.Hash.Algorithms), len(caps.Hashers), plan.Hash.Algorithms)
	}
	for i, h := range caps.Hashers {
		if plan.Hash.Algorithms[i] != archive.HashName(h.Name) {
			t.Fatalf("expanded algorithm[%d] = %q, want %q", i, plan.Hash.Algorithms[i], h.Name)
		}
	}
	res, err := e.Run(shortCtx(t), plan, archive.RunOptions{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Status != archive.RunCompleted || len(res.Failures) != 0 {
		t.Fatalf("result = %+v", res)
	}
	wantBytes := int64(len(inputsByLabel["abc"]) + len(inputsByLabel["empty"]) + len(inputsByLabel["large"]))
	if res.Files != 3 || res.Bytes != wantBytes || len(res.Hashes) != 3 {
		t.Fatalf("counts = files %d bytes %d hashes %d, want 3/%d/3", res.Files, res.Bytes, len(res.Hashes), wantBytes)
	}
	gotByPath := map[string]archive.FileHash{}
	for _, f := range res.Hashes {
		gotByPath[f.Path] = f
	}
	for _, label := range []string{"abc", "empty", "large"} {
		f, ok := gotByPath[paths[label]]
		if !ok {
			t.Fatalf("no result for %s", label)
		}
		if f.Size != int64(len(inputsByLabel[label])) {
			t.Errorf("%s size = %d, want %d", label, f.Size, len(inputsByLabel[label]))
		}
		if len(f.Digests) != len(caps.Hashers) {
			t.Errorf("%s digests = %d, want %d", label, len(f.Digests), len(caps.Hashers))
		}
		gotHex := map[string]string{}
		for _, d := range f.Digests {
			gotHex[d.Algorithm] = d.Hex
		}
		for alg, want := range vectors[label] {
			if got := gotHex[alg]; got != want {
				t.Errorf("%s/%s = %q, want %q", label, alg, got, want)
			}
		}
	}
}

func TestRealHashPlanRejectionsAndStale(t *testing.T) {
	e := hashTestEngine(t)
	dir := t.TempDir()
	file := filepath.Join(dir, "data.bin")
	hashWrite(t, file, []byte("alpha"))
	ctx := shortCtx(t)
	caps, cerr := e.Capabilities(ctx)
	if cerr != nil {
		t.Fatalf("Capabilities: %v", cerr)
	}

	// Bare legacy hash requests stay Unsupported at Plan.
	_, err := e.Plan(ctx, archive.Request{Operation: archive.OperationHash, Inputs: []string{file}})
	hashErrorCode(t, err, CodeUnsupported)
	// An algorithm that no runtime provides is rejected, never defaulted.
	_, err = e.Plan(ctx, archive.Request{Operation: archive.OperationHash, Inputs: []string{file}, Hash: &archive.HashOptions{Mode: archive.HashModeDigest, Algorithms: []archive.HashName{"NO-SUCH-HASH"}}})
	hashErrorCode(t, err, CodeUnsupported)
	// MD5 is supplied by the extra hasher module. A runtime that has it must
	// plan and run MD5; one that lacks it defers MD5 without substituting
	// another algorithm.
	if caps.HasHasher("MD5") {
		md5Plan, perr := e.Plan(ctx, archive.Request{Operation: archive.OperationHash, Inputs: []string{file}, Hash: &archive.HashOptions{Mode: archive.HashModeDigest, Algorithms: []archive.HashName{"MD5"}}})
		if perr != nil {
			t.Fatalf("Plan MD5: %v", perr)
		}
		md5Res, rerr := e.Run(ctx, md5Plan, archive.RunOptions{})
		if rerr != nil {
			t.Fatalf("Run MD5: %v", rerr)
		}
		if md5Res.Status != archive.RunCompleted || len(md5Res.Hashes) != 1 || len(md5Res.Hashes[0].Digests) != 1 {
			t.Fatalf("MD5 result = %+v", md5Res)
		}
		if got := md5Res.Hashes[0].Digests[0]; got.Algorithm != "MD5" || got.DigestSize != 16 || got.Hex != hashMD5Hex([]byte("alpha")) {
			t.Fatalf("MD5 digest = %+v, want %s", got, hashMD5Hex([]byte("alpha")))
		}
	} else {
		_, err = e.Plan(ctx, archive.Request{Operation: archive.OperationHash, Inputs: []string{file}, Hash: &archive.HashOptions{Mode: archive.HashModeDigest, Algorithms: []archive.HashName{"MD5"}}})
		hashErrorCode(t, err, CodeUnsupported)
	}
	// Create-only fields are rejected.
	for _, req := range []archive.Request{
		{Operation: archive.OperationHash, Inputs: []string{file}, Format: archive.FormatZip, Hash: &archive.HashOptions{Mode: archive.HashModeDigest, Algorithms: []archive.HashName{"SHA256"}}},
		{Operation: archive.OperationHash, Inputs: []string{file}, Codec: archive.CodecDeflate, Hash: &archive.HashOptions{Mode: archive.HashModeDigest, Algorithms: []archive.HashName{"SHA256"}}},
		{Operation: archive.OperationHash, Inputs: []string{file}, TargetDir: dir, Hash: &archive.HashOptions{Mode: archive.HashModeDigest, Algorithms: []archive.HashName{"SHA256"}}},
		{Operation: archive.OperationHash, Inputs: []string{file}, OutputName: "x", Hash: &archive.HashOptions{Mode: archive.HashModeDigest, Algorithms: []archive.HashName{"SHA256"}}},
		{Operation: archive.OperationHash, Hash: &archive.HashOptions{Mode: archive.HashModeDigest, Algorithms: []archive.HashName{"SHA256"}}},
	} {
		if _, err := e.Plan(ctx, req); err == nil {
			t.Errorf("hash plan with invalid option was accepted: %+v", req)
		}
	}
	// A directory requires recursion.
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	hashWrite(t, filepath.Join(sub, "inner.bin"), []byte("inner"))
	_, err = e.Plan(ctx, archive.Request{Operation: archive.OperationHash, Inputs: []string{sub}, Hash: &archive.HashOptions{Mode: archive.HashModeDigest, Algorithms: []archive.HashName{"SHA256"}}})
	hashErrorCode(t, err, CodeInvalidRequest)
	// Overlapping dir + child inputs would duplicate a path; reject at Plan.
	_, err = e.Plan(ctx, archive.Request{Operation: archive.OperationHash, Inputs: []string{sub, filepath.Join(sub, "inner.bin")}, Hash: &archive.HashOptions{Mode: archive.HashModeDigest, Algorithms: []archive.HashName{"SHA256"}, Recursive: true}})
	hashErrorCode(t, err, CodeInvalidRequest)
	// A symlink input is refused instead of followed.
	link := filepath.Join(dir, "link.bin")
	if err := os.Symlink(file, link); err != nil {
		t.Fatal(err)
	}
	_, err = e.Plan(ctx, archive.Request{Operation: archive.OperationHash, Inputs: []string{link}, Hash: &archive.HashOptions{Mode: archive.HashModeDigest, Algorithms: []archive.HashName{"SHA256"}}})
	hashErrorCode(t, err, CodeUnsafePath)
	// Hash options belong only to hash operations.
	if _, err := e.Plan(ctx, archive.Request{Operation: archive.OperationTest, Archive: &archive.ArchiveRef{Path: file}, Hash: &archive.HashOptions{Mode: archive.HashModeDigest, Algorithms: []archive.HashName{"SHA256"}}}); err == nil {
		t.Error("test plan accepted hash options")
	}
	// Checksum file publication is next to the source; a different target directory is rejected.
	otherDir := t.TempDir()
	if _, err := e.Plan(ctx, archive.Request{Operation: archive.OperationHash, Inputs: []string{file}, TargetDir: otherDir, Hash: &archive.HashOptions{Mode: archive.HashModeChecksumFile, Algorithms: []archive.HashName{"SHA256"}}}); err == nil {
		t.Error("checksum plan accepted a different target directory")
	}
	if _, err := e.Plan(ctx, archive.Request{Operation: archive.OperationHash, Inputs: []string{link}, Hash: &archive.HashOptions{Mode: archive.HashModeChecksumFile, Algorithms: []archive.HashName{"SHA256"}}}); err == nil {
		t.Error("checksum plan accepted a symlink source")
	}

	// Plan pins size/mtime; a changed input makes Run stale without hashing.
	plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationHash, Inputs: []string{file}, Hash: &archive.HashOptions{Mode: archive.HashModeDigest, Algorithms: []archive.HashName{"SHA256"}}})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	hashWrite(t, file, []byte("alpha-changed"))
	_, err = e.Run(ctx, plan, archive.RunOptions{})
	hashErrorCode(t, err, CodePlanStale)

	// GateHash is enforced at Run; no unverified hash path runs.
	ungated := openPlannerEngine(t, nil)
	plan, err = ungated.Plan(ctx, archive.Request{Operation: archive.OperationHash, Inputs: []string{file}, Hash: &archive.HashOptions{Mode: archive.HashModeDigest, Algorithms: []archive.HashName{"SHA256"}}})
	if err != nil {
		t.Fatalf("Plan without GateHash: %v", err)
	}
	_, err = ungated.Run(ctx, plan, archive.RunOptions{})
	hashErrorCode(t, err, CodeUnsupported)
}

func TestRealHashArchiveAsBytesAndExplicitNames(t *testing.T) {
	e := hashTestEngine(t)
	dir := t.TempDir()
	tarPath := filepath.Join(dir, "bundle.tar")
	writePlannerTar(t, tarPath, []plannerTarEntry{{name: "a.txt", data: "A"}, {name: "b.txt", data: "B"}})
	raw := hashRead(t, tarPath)
	wantSHA := sha256.Sum256(raw)
	ctx := shortCtx(t)
	plan, err := e.Plan(ctx, archive.Request{
		Operation: archive.OperationHash,
		Archive:   &archive.ArchiveRef{Path: tarPath},
		Hash:      &archive.HashOptions{Mode: archive.HashModeDigest, Algorithms: []archive.HashName{"sha256", "crc32"}},
	})
	if err != nil {
		t.Fatalf("Plan archive hash: %v", err)
	}
	if plan.Source.Archive == nil || plan.Source.Archive.Path != tarPath || len(plan.Source.Inputs) != 0 {
		t.Fatalf("archive source = %+v", plan.Source)
	}
	if !reflect.DeepEqual(plan.Hash.Algorithms, []archive.HashName{"SHA256", "CRC32"}) {
		t.Fatalf("algorithms = %+v", plan.Hash.Algorithms)
	}
	// Hashing an archive file is byte hashing, not archive-index hashing.
	res, err := e.Run(ctx, plan, archive.RunOptions{})
	if err != nil {
		t.Fatalf("Run archive hash: %v", err)
	}
	if res.Status != archive.RunCompleted || len(res.Hashes) != 1 || res.Hashes[0].Path != tarPath || res.Hashes[0].Size != int64(len(raw)) {
		t.Fatalf("archive hash result = %+v", res)
	}
	if got := res.Hashes[0].Digests[0].Hex; got != hex.EncodeToString(wantSHA[:]) {
		t.Errorf("archive SHA256 = %s, want %s", got, hex.EncodeToString(wantSHA[:]))
	}
	if res.Artifacts != nil {
		t.Errorf("digest wrote artifacts: %+v", res.Artifacts)
	}
}

func TestRealHashRecursiveNoFollow(t *testing.T) {
	e := hashTestEngine(t)
	dir := t.TempDir()
	root := filepath.Join(dir, "tree")
	outside := filepath.Join(dir, "outside")
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	hashWrite(t, filepath.Join(root, "a.txt"), []byte("A"))
	hashWrite(t, filepath.Join(root, "sub", "b.txt"), []byte("B"))
	hashWrite(t, filepath.Join(outside, "secret.txt"), []byte("SECRET"))
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(root, "link.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "dir-link")); err != nil {
		t.Fatal(err)
	}
	ctx := shortCtx(t)
	plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationHash, Inputs: []string{root}, Hash: &archive.HashOptions{Mode: archive.HashModeDigest, Algorithms: []archive.HashName{"SHA256"}, Recursive: true}})
	if err != nil {
		t.Fatalf("Plan recursive: %v", err)
	}
	res, err := e.Run(ctx, plan, archive.RunOptions{})
	if err != nil {
		t.Fatalf("Run recursive: %v", err)
	}
	if res.Status != archive.RunCompletedWithFailures {
		t.Fatalf("status = %q, want completedWithFailures; result=%+v", res.Status, res)
	}
	if len(res.Hashes) != 2 {
		t.Fatalf("hashes = %d, want 2 (a.txt, sub/b.txt): %+v", len(res.Hashes), res.Hashes)
	}
	paths := map[string]bool{}
	for _, h := range res.Hashes {
		paths[h.Path] = true
		if strings.Contains(h.Path, "secret") || strings.Contains(h.Path, "link") {
			t.Errorf("symlinked content was hashed: %s", h.Path)
		}
	}
	if !paths[filepath.Join(root, "a.txt")] || !paths[filepath.Join(root, "sub", "b.txt")] {
		t.Errorf("hashed paths = %+v", paths)
	}
	failed := map[string]string{}
	for _, f := range res.Failures {
		failed[f.Path] = f.Code
	}
	if failed[filepath.Join(root, "link.txt")] != "unsafePath" || failed[filepath.Join(root, "dir-link")] != "unsafePath" {
		t.Errorf("symlink failures = %+v, want unsafePath for both links", failed)
	}
}

func hashSHA256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func hashMD5Hex(data []byte) string {
	sum := md5.Sum(data)
	return hex.EncodeToString(sum[:])
}

func TestRealHashChecksumFilePublishAndVerify(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("checksum file publication needs the SafeFS write bridge")
	}
	e := hashTestEngine(t)
	ctx := shortCtx(t)
	dir := t.TempDir()
	src := filepath.Join(dir, "data.txt")
	first := []byte("hello checksum\n")
	hashWrite(t, src, first)

	plan, err := e.Plan(ctx, archive.Request{
		Operation: archive.OperationHash, Inputs: []string{src},
		Hash:      &archive.HashOptions{Mode: archive.HashModeChecksumFile, Algorithms: []archive.HashName{"SHA256"}},
		Overwrite: archive.OverwriteAsk,
	})
	if err != nil {
		t.Fatalf("Plan checksum: %v", err)
	}
	finalPath := filepath.Join(dir, "data.txt.sha256")
	if plan.Target.Root != dir || plan.Target.Name != "data.txt.sha256" {
		t.Fatalf("target = %+v, want dir=%s name=data.txt.sha256", plan.Target, dir)
	}
	if plan.Hash.Mode != archive.HashModeChecksumFile || len(plan.Hash.Algorithms) != 1 || plan.Hash.Algorithms[0] != "SHA256" {
		t.Fatalf("hash options = %+v", plan.Hash)
	}
	if len(plan.Warnings) != 0 {
		t.Fatalf("unexpected warnings for fresh target: %+v", plan.Warnings)
	}
	res, err := e.Run(ctx, plan, archive.RunOptions{})
	if err != nil {
		t.Fatalf("Run checksum: %v", err)
	}
	if res.Status != archive.RunCompleted || len(res.Artifacts) != 1 || res.Artifacts[0] != finalPath {
		t.Fatalf("checksum result = %+v", res)
	}
	wantContent := []byte(hashSHA256Hex(first) + "  data.txt\n")
	if got := hashRead(t, finalPath); !bytes.Equal(got, wantContent) {
		t.Fatalf("checksum content = %q, want %q", got, wantContent)
	}
	if got := hashRead(t, src); !bytes.Equal(got, first) {
		t.Fatalf("source changed during checksum publication")
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".mygozip-staging-*")); len(left) != 0 {
		t.Fatalf("staging left behind: %v", left)
	}
	if len(res.Hashes) != 1 || res.Hashes[0].Path != src || res.Hashes[0].Digests[0].Hex != hashSHA256Hex(first) {
		t.Fatalf("checksum source hash = %+v", res.Hashes)
	}

	// Verify the generated checksum file through the real worker.
	verifyPlan, err := e.Plan(ctx, archive.Request{
		Operation: archive.OperationHash, Inputs: []string{finalPath},
		Hash: &archive.HashOptions{Mode: archive.HashModeVerifyChecksum},
	})
	if err != nil {
		t.Fatalf("Plan verify: %v", err)
	}
	vres, err := e.Run(ctx, verifyPlan, archive.RunOptions{})
	if err != nil {
		t.Fatalf("Run verify: %v", err)
	}
	if vres.Status != archive.RunCompleted || vres.Checksum == nil || vres.Checksum.OK != 1 || vres.Checksum.Mismatch != 0 || len(vres.Failures) != 0 {
		t.Fatalf("verify result = %+v", vres)
	}
	if vres.Checksum.File != finalPath || vres.Checksum.Entries[0].Path != "data.txt" || vres.Checksum.Entries[0].Status != archive.ChecksumOK || vres.Checksum.Entries[0].Actual != hashSHA256Hex(first) {
		t.Fatalf("verify report = %+v", vres.Checksum)
	}

	// Ask refuses an existing checksum file and leaves it untouched.
	planAsk, err := e.Plan(ctx, archive.Request{
		Operation: archive.OperationHash, Inputs: []string{src},
		Hash:      &archive.HashOptions{Mode: archive.HashModeChecksumFile, Algorithms: []archive.HashName{"SHA256"}},
		Overwrite: archive.OverwriteAsk,
	})
	if err != nil {
		t.Fatalf("Plan ask: %v", err)
	}
	if len(planAsk.Warnings) != 1 || planAsk.Warnings[0].Code != warnTargetExists {
		t.Fatalf("ask warnings = %+v, want targetExists", planAsk.Warnings)
	}
	_, err = e.Run(ctx, planAsk, archive.RunOptions{})
	hashErrorCode(t, err, CodeConflict)
	if got := hashRead(t, finalPath); !bytes.Equal(got, wantContent) {
		t.Fatalf("conflicting Run changed the existing checksum file: %q", got)
	}

	// Replace updates the checksum atomically after the source changes.
	second := []byte("second version\n")
	hashWrite(t, src, second)
	planReplace, err := e.Plan(ctx, archive.Request{
		Operation: archive.OperationHash, Inputs: []string{src},
		Hash:      &archive.HashOptions{Mode: archive.HashModeChecksumFile, Algorithms: []archive.HashName{"SHA256"}},
		Overwrite: archive.OverwriteReplace,
	})
	if err != nil {
		t.Fatalf("Plan replace: %v", err)
	}
	if len(planReplace.Warnings) != 1 || planReplace.Warnings[0].Code != warnTargetExists {
		t.Fatalf("replace warnings = %+v, want targetExists", planReplace.Warnings)
	}
	if _, err := e.Run(ctx, planReplace, archive.RunOptions{}); err != nil {
		t.Fatalf("Run replace: %v", err)
	}
	wantSecond := []byte(hashSHA256Hex(second) + "  data.txt\n")
	if got := hashRead(t, finalPath); !bytes.Equal(got, wantSecond) {
		t.Fatalf("replaced checksum = %q, want %q", got, wantSecond)
	}
	if got := hashRead(t, src); !bytes.Equal(got, second) {
		t.Fatalf("source changed during replace: %q", got)
	}

	// A checksum rewritten after planning (source tampered) is reported as a
	// mismatch, not a silent success, and verification writes nothing.
	verifyPlan2, err := e.Plan(ctx, archive.Request{
		Operation: archive.OperationHash, Inputs: []string{finalPath},
		Hash: &archive.HashOptions{Mode: archive.HashModeVerifyChecksum},
	})
	if err != nil {
		t.Fatalf("Plan verify2: %v", err)
	}
	tampered := []byte("tampered after checksum\n")
	hashWrite(t, src, tampered)
	vres2, err := e.Run(ctx, verifyPlan2, archive.RunOptions{})
	if err != nil {
		t.Fatalf("Run verify2: %v", err)
	}
	if vres2.Status != archive.RunCompletedWithFailures || vres2.Checksum == nil || vres2.Checksum.Mismatch != 1 || len(vres2.Failures) != 1 {
		t.Fatalf("mismatch verify result = %+v", vres2)
	}
	if vres2.Failures[0].Code != "checksumMismatch" || vres2.Failures[0].Path != src {
		t.Fatalf("mismatch failure = %+v", vres2.Failures[0])
	}
	if got := hashRead(t, finalPath); !bytes.Equal(got, wantSecond) {
		t.Fatalf("verification modified the checksum file: %q", got)
	}
	if got := hashRead(t, src); !bytes.Equal(got, tampered) {
		t.Fatalf("verification modified the target: %q", got)
	}

	// A source change between Plan and Run makes checksum publication stale.
	fresh := filepath.Join(dir, "fresh.txt")
	hashWrite(t, fresh, []byte("one\n"))
	freshPlan, err := e.Plan(ctx, archive.Request{
		Operation: archive.OperationHash, Inputs: []string{fresh},
		Hash:      &archive.HashOptions{Mode: archive.HashModeChecksumFile, Algorithms: []archive.HashName{"SHA256"}},
		Overwrite: archive.OverwriteAsk,
	})
	if err != nil {
		t.Fatalf("Plan fresh: %v", err)
	}
	hashWrite(t, fresh, []byte("changed before run\n"))
	_, err = e.Run(ctx, freshPlan, archive.RunOptions{})
	hashErrorCode(t, err, CodePlanStale)
	if _, serr := os.Lstat(filepath.Join(dir, "fresh.txt.sha256")); !os.IsNotExist(serr) {
		t.Fatalf("stale checksum run published a file: %v", serr)
	}

	// Replace must not overwrite a target that changed into a symlink after
	// planning; the victim stays intact.
	targetDir := t.TempDir()
	victim := filepath.Join(targetDir, "victim.bin")
	hashWrite(t, victim, []byte("victim\n"))
	src2 := filepath.Join(targetDir, "entry.txt")
	hashWrite(t, src2, []byte("entry\n"))
	if _, err := e.Run(ctx, mustHashPlan(t, e, archive.Request{
		Operation: archive.OperationHash, Inputs: []string{src2},
		Hash:      &archive.HashOptions{Mode: archive.HashModeChecksumFile, Algorithms: []archive.HashName{"SHA256"}},
		Overwrite: archive.OverwriteReplace,
	}), archive.RunOptions{}); err != nil {
		t.Fatalf("initial checksum for replace scenario: %v", err)
	}
	targetPath := filepath.Join(targetDir, "entry.txt.sha256")
	if err := os.Remove(targetPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, targetPath); err != nil {
		t.Fatal(err)
	}
	swapPlan, err := e.Plan(ctx, archive.Request{
		Operation: archive.OperationHash, Inputs: []string{src2},
		Hash:      &archive.HashOptions{Mode: archive.HashModeChecksumFile, Algorithms: []archive.HashName{"SHA256"}},
		Overwrite: archive.OverwriteReplace,
	})
	if err != nil {
		t.Fatalf("Plan replace against symlink target: %v", err)
	}
	_, err = e.Run(ctx, swapPlan, archive.RunOptions{})
	hashErrorCode(t, err, CodeConflict)
	if got := hashRead(t, victim); !bytes.Equal(got, []byte("victim\n")) {
		t.Fatalf("conflicting replace overwrote the symlink victim: %q", got)
	}
}

func mustHashPlan(t *testing.T, e *Engine, req archive.Request) archive.OperationPlan {
	t.Helper()
	plan, err := e.Plan(shortCtx(t), req)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	return plan
}

func TestRealHashVerifyStatusesAndBounds(t *testing.T) {
	e := hashTestEngine(t)
	ctx := shortCtx(t)
	dir := t.TempDir()
	goodPath := filepath.Join(dir, "good.txt")
	badPath := filepath.Join(dir, "bad.txt")
	shortPath := filepath.Join(dir, "short.txt")
	linkPath := filepath.Join(dir, "link.txt")
	goodData := []byte("good\n")
	badData := []byte("bad\n")
	shortData := []byte("short\n")
	hashWrite(t, goodPath, goodData)
	hashWrite(t, badPath, badData)
	hashWrite(t, shortPath, shortData)
	if err := os.Symlink(goodPath, linkPath); err != nil {
		t.Fatal(err)
	}
	checksumName := "SUMS.sha256"
	checksumPath := filepath.Join(dir, checksumName)
	wrong := strings.Repeat("0", 64)
	shortDigest := strings.Repeat("a", 40) // 20 bytes, not SHA-256's 32
	lines := []string{
		hashSHA256Hex(goodData) + "  good.txt",
		wrong + "  bad.txt",
		hashSHA256Hex([]byte("missing\n")) + "  missing.txt",
		shortDigest + "  short.txt",
		hashSHA256Hex(goodData) + "  link.txt",
	}
	hashWrite(t, checksumPath, []byte(strings.Join(lines, "\n")+"\n"))
	before := map[string][]byte{
		goodPath:     append([]byte(nil), goodData...),
		badPath:      append([]byte(nil), badData...),
		shortPath:    append([]byte(nil), shortData...),
		checksumPath: hashRead(t, checksumPath),
	}

	plan, err := e.Plan(ctx, archive.Request{
		Operation: archive.OperationHash, Inputs: []string{checksumPath},
		Hash: &archive.HashOptions{Mode: archive.HashModeVerifyChecksum},
	})
	if err != nil {
		t.Fatalf("Plan verify: %v", err)
	}
	res, err := e.Run(ctx, plan, archive.RunOptions{})
	if err != nil {
		t.Fatalf("Run verify: %v", err)
	}
	if res.Status != archive.RunCompletedWithFailures || res.Checksum == nil {
		t.Fatalf("verify result = %+v", res)
	}
	report := res.Checksum
	if report.File != checksumPath || report.OK != 1 || report.Mismatch != 1 || report.Missing != 1 || report.Changed != 1 || report.Unsupported != 1 {
		t.Fatalf("report counts = %+v", report)
	}
	if res.Files != 1 || len(res.Failures) != 4 || res.Artifacts != nil {
		t.Fatalf("verify failures/files/artifacts = %+v", res)
	}
	byPath := map[string]archive.ChecksumEntry{}
	for _, entry := range report.Entries {
		byPath[entry.Path] = entry
	}
	if got := byPath["good.txt"]; got.Status != archive.ChecksumOK || got.Expected != hashSHA256Hex(goodData) || got.Actual != hashSHA256Hex(goodData) {
		t.Errorf("good entry = %+v", got)
	}
	if got := byPath["bad.txt"]; got.Status != archive.ChecksumMismatch || got.Expected != wrong || got.Actual != hashSHA256Hex(badData) {
		t.Errorf("bad entry = %+v", got)
	}
	if got := byPath["missing.txt"]; got.Status != archive.ChecksumMissing || got.Actual != "" {
		t.Errorf("missing entry = %+v", got)
	}
	if got := byPath["short.txt"]; got.Status != archive.ChecksumUnsupported {
		t.Errorf("short entry = %+v", got)
	}
	if got := byPath["link.txt"]; got.Status != archive.ChecksumChanged || got.Actual != "" {
		t.Errorf("symlink entry = %+v", got)
	}
	failCodes := map[string]string{}
	for _, f := range res.Failures {
		failCodes[f.Path] = f.Code
	}
	wantCodes := map[string]string{
		filepath.Join(dir, "bad.txt"):     "checksumMismatch",
		filepath.Join(dir, "missing.txt"): "checksumMissing",
		filepath.Join(dir, "link.txt"):    "checksumChanged",
		filepath.Join(dir, "short.txt"):   "checksumUnsupported",
	}
	for path, code := range wantCodes {
		if failCodes[path] != code {
			t.Errorf("failure code for %s = %q, want %q (all=%+v)", path, failCodes[path], code, failCodes)
		}
	}
	for path, want := range before {
		if got := hashRead(t, path); !bytes.Equal(got, want) {
			t.Errorf("verification modified %s", path)
		}
	}
	linkTarget, lerr := os.Readlink(linkPath)
	if lerr != nil || linkTarget != goodPath {
		t.Errorf("verification changed symlink: target=%q err=%v", linkTarget, lerr)
	}

	// Unsafe checksum paths are rejected before any target is read.
	unsafe := filepath.Join(dir, "unsafe.sha256")
	hashWrite(t, unsafe, []byte(hashSHA256Hex(goodData)+"  ../escape.txt\n"))
	_, err = e.Plan(ctx, archive.Request{Operation: archive.OperationHash, Inputs: []string{unsafe}, Hash: &archive.HashOptions{Mode: archive.HashModeVerifyChecksum}})
	hashErrorCode(t, err, CodeUnsafePath)
	// Checksum algorithms are resolved against the live runtime; an unknown
	// extension or method is rejected, never defaulted.
	caps, cerr := e.Capabilities(ctx)
	if cerr != nil {
		t.Fatalf("Capabilities: %v", cerr)
	}
	if caps.HasHasher("MD5") {
		// A live extra module makes `.md5` a real checksum method: an actual
		// MD5 checksum file verifies end to end.
		md5Name := filepath.Join(dir, "SUMS.md5")
		hashWrite(t, md5Name, []byte(hashMD5Hex(goodData)+"  good.txt\n"))
		md5Plan, perr := e.Plan(ctx, archive.Request{Operation: archive.OperationHash, Inputs: []string{md5Name}, Hash: &archive.HashOptions{Mode: archive.HashModeVerifyChecksum}})
		if perr != nil {
			t.Fatalf("Plan MD5 verify: %v", perr)
		}
		md5Res, rerr := e.Run(ctx, md5Plan, archive.RunOptions{})
		if rerr != nil {
			t.Fatalf("Run MD5 verify: %v", rerr)
		}
		if md5Res.Status != archive.RunCompleted || md5Res.Checksum == nil || md5Res.Files != 1 || len(md5Res.Failures) != 0 {
			t.Fatalf("MD5 verify result = %+v", md5Res)
		}
		got := md5Res.Checksum
		if got.File != md5Name || got.OK != 1 || got.Mismatch != 0 || got.Missing != 0 || got.Changed != 0 || got.Unsupported != 0 || len(got.Entries) != 1 {
			t.Fatalf("MD5 verify report = %+v", got)
		}
		if entry := got.Entries[0]; entry.Path != "good.txt" || entry.Algorithm != "MD5" || entry.Status != archive.ChecksumOK || entry.Expected != hashMD5Hex(goodData) || entry.Actual != hashMD5Hex(goodData) {
			t.Fatalf("MD5 verify entry = %+v", entry)
		}
		// A SHA-256-sized digest under a `.md5` name is not guessed as
		// SHA-256; the entry stays Unsupported.
		mislabeled := filepath.Join(dir, "mislabeled.md5")
		hashWrite(t, mislabeled, []byte(hashSHA256Hex(goodData)+"  good.txt\n"))
		misPlan, perr := e.Plan(ctx, archive.Request{Operation: archive.OperationHash, Inputs: []string{mislabeled}, Hash: &archive.HashOptions{Mode: archive.HashModeVerifyChecksum}})
		if perr != nil {
			t.Fatalf("Plan mislabeled MD5 checksum: %v", perr)
		}
		misRes, rerr := e.Run(ctx, misPlan, archive.RunOptions{})
		if rerr != nil {
			t.Fatalf("Run mislabeled MD5 checksum: %v", rerr)
		}
		if misRes.Status != archive.RunCompletedWithFailures || misRes.Checksum == nil || misRes.Checksum.Unsupported != 1 || len(misRes.Failures) != 1 || misRes.Failures[0].Code != "checksumUnsupported" {
			t.Fatalf("mislabeled MD5 result = %+v", misRes)
		}
	} else {
		// Without the extra module `.md5` is deferred as Unsupported rather
		// than defaulted to another method.
		md5Name := filepath.Join(dir, "SUMS.md5")
		hashWrite(t, md5Name, []byte(hashMD5Hex(goodData)+"  good.txt\n"))
		_, err = e.Plan(ctx, archive.Request{Operation: archive.OperationHash, Inputs: []string{md5Name}, Hash: &archive.HashOptions{Mode: archive.HashModeVerifyChecksum}})
		hashErrorCode(t, err, CodeUnsupported)
	}
	// A syntactically valid BSD method that no runtime provides is rejected.
	unknownMethod := filepath.Join(dir, "unknown.checksum")
	hashWrite(t, unknownMethod, []byte("NO-SUCH-HASH (good.txt) = "+hashSHA256Hex(goodData)+"\n"))
	_, err = e.Plan(ctx, archive.Request{Operation: archive.OperationHash, Inputs: []string{unknownMethod}, Hash: &archive.HashOptions{Mode: archive.HashModeVerifyChecksum}})
	hashErrorCode(t, err, CodeUnsupported)
	noHint := filepath.Join(dir, "plain.txt")
	hashWrite(t, noHint, []byte(hashSHA256Hex(goodData)+"  good.txt\n"))
	_, err = e.Plan(ctx, archive.Request{Operation: archive.OperationHash, Inputs: []string{noHint}, Hash: &archive.HashOptions{Mode: archive.HashModeVerifyChecksum}})
	hashErrorCode(t, err, CodeUnsupported)
	// Symlinked checksum files are refused.
	linkChecksum := filepath.Join(dir, "link.sha256")
	if err := os.Symlink(checksumPath, linkChecksum); err != nil {
		t.Fatal(err)
	}
	_, err = e.Plan(ctx, archive.Request{Operation: archive.OperationHash, Inputs: []string{linkChecksum}, Hash: &archive.HashOptions{Mode: archive.HashModeVerifyChecksum}})
	hashErrorCode(t, err, CodeUnsafePath)
	// Oversized checksum files are bounded at Plan.
	big := filepath.Join(dir, "big.sha256")
	bf, berr := os.Create(big)
	if berr != nil {
		t.Fatal(berr)
	}
	if err := bf.Truncate(int64(hashservice.MaxChecksumFileBytes) + 1); err != nil {
		bf.Close()
		t.Fatal(err)
	}
	if err := bf.Close(); err != nil {
		t.Fatal(err)
	}
	_, err = e.Plan(ctx, archive.Request{Operation: archive.OperationHash, Inputs: []string{big}, Hash: &archive.HashOptions{Mode: archive.HashModeVerifyChecksum}})
	hashErrorCode(t, err, CodeInvalidRequest)
	// Invalid UTF-16 content is rejected without echoing lines.
	utf16 := filepath.Join(dir, "utf16.sha256")
	hashWrite(t, utf16, []byte{0xff, 0xfe, 's', 0, 'e', 0, 'c', 0, 'r', 0, 'e', 0, 't', 0})
	_, err = e.Plan(ctx, archive.Request{Operation: archive.OperationHash, Inputs: []string{utf16}, Hash: &archive.HashOptions{Mode: archive.HashModeVerifyChecksum}})
	hashErrorCode(t, err, CodeInvalidRequest)
	if err != nil && strings.Contains(err.Error(), "secret") {
		t.Fatalf("checksum error leaked rejected content: %v", err)
	}
}

func TestRealHashCapabilitiesHashersAreCopied(t *testing.T) {
	e := hashTestEngine(t)
	caps1, err := e.Capabilities(shortCtx(t))
	if err != nil {
		t.Fatalf("Capabilities: %v", err)
	}
	if len(caps1.Hashers) == 0 {
		t.Fatal("engine reported no hashers")
	}
	orig := caps1.Hashers[0].Name
	caps1.Hashers[0].Name = "MUTATED-BY-CALLER"
	caps2, err := e.Capabilities(shortCtx(t))
	if err != nil {
		t.Fatalf("Capabilities again: %v", err)
	}
	if caps2.Hashers[0].Name != orig {
		t.Fatalf("engine cache was mutated through returned Hashers: got %q, want %q", caps2.Hashers[0].Name, orig)
	}
	caps2.Hashers[0].DigestSize = 999
	caps3, err := e.Capabilities(shortCtx(t))
	if err != nil {
		t.Fatalf("Capabilities third: %v", err)
	}
	if caps3.Hashers[0].DigestSize == 999 {
		t.Fatalf("engine cache DigestSize was mutated through returned Hashers")
	}
}

func TestCopyCapabilitiesHashersIndependent(t *testing.T) {
	orig := archive.Capabilities{Hashers: []archive.RuntimeHasher{{Name: "SHA256", DigestSize: 32}, {Name: "CRC32", DigestSize: 4}}}
	copied := copyCapabilities(orig)
	copied.Hashers[0].Name = "MUTATED"
	if orig.Hashers[0].Name != "SHA256" {
		t.Fatalf("mutating the copy changed the source: %+v", orig.Hashers)
	}
	orig.Hashers[1].Name = "CHANGED"
	if copied.Hashers[1].Name != "CRC32" {
		t.Fatalf("mutating the source changed the copy: %+v", copied.Hashers)
	}
}
