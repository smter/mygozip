package enginehost

import (
	"context"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha3"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"hash/crc32"
	"hash/crc64"
	"os"
	"path/filepath"
	"strings"
	"time"

	"mygozip/internal/archive"
)

const (
	// hashCapabilityProbeTimeout bounds an isolated probe worker from startup
	// through the last hash request. A worker that hangs cannot block engine
	// startup or keep the caller's context alive indefinitely.
	defaultHashCapabilityProbeTimeout = 8 * time.Second
	// hashCapabilityProbeBytes is the size of the private random sample hashed
	// by every probed algorithm. It is small enough for startup and large
	// enough that a metadata echo or empty digest cannot match a reference.
	hashCapabilityProbeBytes = 53
)

var hashCapabilityProbeTimeout = defaultHashCapabilityProbeTimeout

// probeHashCapabilities determines which candidate hashers the worker can
// actually execute over its Hash RPC. It spawns a short-lived isolated worker:
// a worker that only advertises hasher metadata and rejects the hash message
// fails or exits on this child, while the resident reader used by the Engine
// never receives a message it might not implement. Only a completed result
// with the declared digest size and, where Go's standard library provides a
// reference, the expected digest value is accepted.
func probeHashCapabilities(ctx context.Context, workerPath, moduleDir string, candidates []archive.RuntimeHasher) []archive.RuntimeHasher {
	if len(candidates) == 0 {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	probeCtx, cancel := context.WithTimeout(ctx, hashCapabilityProbeTimeout)
	defer cancel()

	sample := make([]byte, hashCapabilityProbeBytes)
	if _, err := rand.Read(sample); err != nil {
		return nil
	}
	expected := hashProbeReferenceDigests(sample)

	// The sample lives in its own private directory and is removed on every
	// return path. It is random throwaway data, never user data, and its path
	// or value is never logged.
	dir, err := os.MkdirTemp("", "mygozip-hash-probe-*")
	if err != nil {
		return nil
	}
	defer os.RemoveAll(dir)
	probePath := filepath.Join(dir, "sample.bin")
	if err := os.WriteFile(probePath, sample, 0o600); err != nil {
		return nil
	}

	client, err := Start(workerPath, moduleDir)
	if err != nil {
		return nil
	}
	defer client.Close()
	if _, err := client.Hello(probeCtx); err != nil {
		return nil
	}

	// Probe one algorithm per request so a single unsupported or broken
	// algorithm cannot hide the ones that do execute, and so each returned
	// digest is closed against its declared size and reference value.
	executable := make([]archive.RuntimeHasher, 0, len(candidates))
	for _, cand := range candidates {
		if probeCtx.Err() != nil {
			break
		}
		res, herr := client.Hash(probeCtx, HashRequest{Inputs: []string{probePath}, Algorithms: []string{cand.Name}}, nil)
		if herr != nil {
			// A worker without the hash RPC violates the protocol on this
			// isolated child and is dead here, so further requests cannot help.
			// A worker that rejects only this request stays usable for the rest.
			if probeCtx.Err() != nil || client.getDead() != nil || probeHashFailureStops(herr) {
				break
			}
			continue
		}
		if probeHashResultMatches(res, probePath, cand, expected) {
			executable = append(executable, cand)
		}
	}
	return executable
}

// probeHashResultMatches accepts one hash response only when it is the single
// requested file, has exactly one digest for the requested algorithm and
// declared size, is valid hex, and matches the standard-library reference when
// one exists.
func probeHashResultMatches(res HashResult, probePath string, cand archive.RuntimeHasher, expected map[string]string) bool {
	if len(res.Failures) != 0 || len(res.Files) != 1 {
		return false
	}
	file := res.Files[0]
	if file.Path != probePath || file.Size != int64(hashCapabilityProbeBytes) || len(file.Digests) != 1 {
		return false
	}
	digest := file.Digests[0]
	if !strings.EqualFold(digest.Algorithm, cand.Name) || digest.DigestSize != cand.DigestSize {
		return false
	}
	if err := digest.Validate(); err != nil {
		return false
	}
	if want, known := expected[strings.ToLower(cand.Name)]; known && len(want) == int(cand.DigestSize)*2 && !strings.EqualFold(digest.Hex, want) {
		return false
	}
	return true
}

// hashProbeReferenceDigests computes reference values for the private probe
// input with Go's standard library. It covers the SHA family and CRC32/CRC64
// in NanaZip display form; other runtime hashers (for example BLAKE2sp) have
// no standard-library reference here and are checked only for successful
// execution and the declared digest size.
func hashProbeReferenceDigests(sample []byte) map[string]string {
	out := make(map[string]string, 18)
	md5Sum := md5.Sum(sample)
	out["md5"] = hex.EncodeToString(md5Sum[:])
	sha1Sum := sha1.Sum(sample)
	out["sha1"] = hex.EncodeToString(sha1Sum[:])
	sha224Sum := sha256.Sum224(sample)
	out["sha224"] = hex.EncodeToString(sha224Sum[:])
	sha256Sum := sha256.Sum256(sample)
	out["sha256"] = hex.EncodeToString(sha256Sum[:])
	sha384Sum := sha512.Sum384(sample)
	out["sha384"] = hex.EncodeToString(sha384Sum[:])
	sha512Sum := sha512.Sum512(sample)
	out["sha512"] = hex.EncodeToString(sha512Sum[:])
	sha512224Sum := sha512.Sum512_224(sample)
	out["sha512-224"] = hex.EncodeToString(sha512224Sum[:])
	sha512256Sum := sha512.Sum512_256(sample)
	out["sha512-256"] = hex.EncodeToString(sha512256Sum[:])
	sha3_224Sum := sha3.Sum224(sample)
	out["sha3-224"] = hex.EncodeToString(sha3_224Sum[:])
	sha3_256Sum := sha3.Sum256(sample)
	out["sha3-256"] = hex.EncodeToString(sha3_256Sum[:])
	sha3_384Sum := sha3.Sum384(sample)
	out["sha3-384"] = hex.EncodeToString(sha3_384Sum[:])
	sha3_512Sum := sha3.Sum512(sample)
	out["sha3-512"] = hex.EncodeToString(sha3_512Sum[:])
	out["shake128"] = hex.EncodeToString(sha3.SumSHAKE128(sample, 16))
	out["shake128-256"] = hex.EncodeToString(sha3.SumSHAKE128(sample, 32))
	out["shake256"] = hex.EncodeToString(sha3.SumSHAKE256(sample, 32))
	out["shake256-512"] = hex.EncodeToString(sha3.SumSHAKE256(sample, 64))
	out["crc32"] = fmt.Sprintf("%08X", crc32.ChecksumIEEE(sample))
	out["crc64"] = fmt.Sprintf("%016X", crc64.Checksum(sample, crc64.MakeTable(crc64.ECMA)))
	return out
}

// probeHashFailureStops reports whether a hash error means the probe child can
// no longer make progress (protocol violation, crash, close, timeout or
// cancellation), as opposed to a per-request rejection the child survived.
func probeHashFailureStops(err error) bool {
	code, ok := ErrorCodeOf(err)
	if !ok {
		return false
	}
	switch code {
	case CodeEngineProtocol, CodeEngineCrashed, CodeEngineUnavailable, CodeTimeout, CodeCancelled, CodeClosed:
		return true
	}
	return false
}

// narrowManifestHashers returns a verified-manifest copy whose advertised
// hashers are narrowed to the executable set. Build identity stays derived
// from the original manifest; the caller recomputes the capability snapshot
// id from this narrowed manifest so published state matches what can run.
func narrowManifestHashers(manifest EngineManifest, executable []archive.RuntimeHasher) EngineManifest {
	out := manifest
	out.Capabilities = manifest.Capabilities
	if len(executable) == 0 {
		out.Capabilities.Hashers = nil
		return out
	}
	keep := make(map[string]bool, len(executable))
	for _, h := range executable {
		keep[strings.ToLower(h.Name)] = true
	}
	out.Capabilities.Hashers = make([]RawHasher, 0, len(executable))
	for _, h := range manifest.Capabilities.Hashers {
		key := strings.ToLower(h.Name)
		if !keep[key] {
			continue
		}
		keep[key] = false
		out.Capabilities.Hashers = append(out.Capabilities.Hashers, RawHasher{Name: h.Name, DigestSize: h.DigestSize})
	}
	return out
}
