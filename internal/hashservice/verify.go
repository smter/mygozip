package hashservice

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"mygozip/internal/archive"
)

// Computed is one target's hash result supplied by the caller (the engine
// worker). FailureCode is non-empty when the target could not be hashed, for
// example sourceChanged or io; no digest text is present in that case.
type Computed struct {
	Path        string
	Size        int64
	Digests     map[string]string // canonical or any-case algorithm name -> display hex
	FailureCode string
}

// ComputeFunc hashes the given absolute regular-file paths with the requested
// runtime algorithms in the isolated worker. It must not choose a default
// algorithm or fabricate a result for a missing path.
type ComputeFunc func(ctx context.Context, paths []string, algorithms []string) ([]Computed, error)

// VerifyInput is one checksum verification. Entries must already have canonical
// runtime algorithm names resolved against the live capability snapshot;
// DigestSizes optionally supplies each algorithm's digest size so a wrong-length
// recorded digest is reported as unsupported instead of a bogus mismatch.
type VerifyInput struct {
	ChecksumFile string
	Entries      []Entry
	DigestSizes  map[string]uint32
	Compute      ComputeFunc
}

// Verify checks a checksum file's recorded digests against the real files below
// the checksum file's directory. It never follows a symbolic link in the
// relative path, reports missing/changed/mismatch/unsupported truthfully, and
// never writes, renames or deletes any file. A per-entry failure is part of the
// report; only an overall I/O or callback failure returns an error.
func Verify(ctx context.Context, in VerifyInput) (archive.ChecksumReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if !filepath.IsAbs(in.ChecksumFile) || strings.ContainsRune(in.ChecksumFile, 0) {
		return archive.ChecksumReport{}, fmt.Errorf("%w: checksum file path must be absolute", ErrUnsafePath)
	}
	if len(in.Entries) == 0 {
		return archive.ChecksumReport{}, fmt.Errorf("%w: checksum file has no entries", ErrMalformedLine)
	}
	base := filepath.Dir(in.ChecksumFile)
	report := archive.ChecksumReport{File: in.ChecksumFile, Entries: make([]archive.ChecksumEntry, len(in.Entries))}
	seen := make(map[string]struct{}, len(in.Entries))
	// Each entry either has its final status already or is a hash candidate.
	type candidate struct {
		index      int
		target     string
		entry      Entry
		wantDigest string
	}
	var candidates []candidate
	for i, entry := range in.Entries {
		if err := ValidateRelativePath(entry.Path); err != nil {
			return archive.ChecksumReport{}, err
		}
		key := strings.ToLower(entry.Path)
		if _, dup := seen[key]; dup {
			return archive.ChecksumReport{}, ErrDuplicatePath
		}
		seen[key] = struct{}{}
		if !archive.HashName(entry.Algorithm).Valid() {
			return archive.ChecksumReport{}, fmt.Errorf("%w: invalid entry algorithm", ErrUnknownAlgorithm)
		}
		want, herr := validateHex(entry.Digest)
		if herr != nil {
			return archive.ChecksumReport{}, herr
		}
		out := archive.ChecksumEntry{Path: entry.Path, Algorithm: entry.Algorithm, Expected: want, Status: archive.ChecksumOK}
		target, status, msg := inspectChecksumTarget(base, entry.Path)
		if status != "" {
			out.Status = status
			out.Message = msg
			report.Entries[i] = out
			continue
		}
		if in.DigestSizes != nil {
			size, ok := lookupDigestSize(in.DigestSizes, entry.Algorithm)
			if !ok || size == 0 || uint32(len(want)/2) != size {
				out.Status = archive.ChecksumUnsupported
				out.Message = "recorded digest length does not match the algorithm"
				report.Entries[i] = out
				continue
			}
		}
		report.Entries[i] = out
		candidates = append(candidates, candidate{index: i, target: target, entry: entry, wantDigest: want})
	}

	if len(candidates) > 0 {
		if in.Compute == nil {
			return archive.ChecksumReport{}, fmt.Errorf("checksum verification requires a hash provider")
		}
		var paths []string
		pathSeen := make(map[string]struct{}, len(candidates))
		var algorithms []string
		algSeen := make(map[string]struct{}, len(candidates))
		for _, c := range candidates {
			if _, ok := pathSeen[c.target]; !ok {
				pathSeen[c.target] = struct{}{}
				paths = append(paths, c.target)
			}
			key := strings.ToLower(c.entry.Algorithm)
			if _, ok := algSeen[key]; !ok {
				algSeen[key] = struct{}{}
				algorithms = append(algorithms, c.entry.Algorithm)
			}
		}
		computed, err := in.Compute(ctx, paths, algorithms)
		if err != nil {
			return archive.ChecksumReport{}, err
		}
		byPath := make(map[string]Computed, len(computed))
		for _, c := range computed {
			byPath[c.Path] = c
		}
		for _, c := range candidates {
			out := &report.Entries[c.index]
			comp, ok := byPath[c.target]
			if !ok {
				out.Status = archive.ChecksumChanged
				out.Message = "no hash result was produced for the target"
				continue
			}
			if comp.FailureCode != "" {
				out.Status = archive.ChecksumChanged
				out.Message = "target changed or could not be read during verification"
				continue
			}
			actual := ""
			for algorithm, digest := range comp.Digests {
				if strings.EqualFold(algorithm, c.entry.Algorithm) {
					actual = digest
					break
				}
			}
			if actual == "" {
				out.Status = archive.ChecksumChanged
				out.Message = "the hash result did not contain the required algorithm"
				continue
			}
			out.Actual = strings.ToLower(actual)
			if strings.EqualFold(strings.ToLower(actual), c.wantDigest) {
				out.Status = archive.ChecksumOK
			} else {
				out.Status = archive.ChecksumMismatch
			}
		}
	}

	for _, e := range report.Entries {
		switch e.Status {
		case archive.ChecksumOK:
			report.OK++
		case archive.ChecksumMismatch:
			report.Mismatch++
		case archive.ChecksumMissing:
			report.Missing++
		case archive.ChecksumChanged:
			report.Changed++
		case archive.ChecksumUnsupported:
			report.Unsupported++
		}
	}
	if err := report.Validate(); err != nil {
		return archive.ChecksumReport{}, err
	}
	return report, nil
}

func lookupDigestSize(sizes map[string]uint32, algorithm string) (uint32, bool) {
	for name, size := range sizes {
		if strings.EqualFold(name, algorithm) {
			return size, true
		}
	}
	return 0, false
}

// inspectChecksumTarget walks the untrusted relative path from base without
// following symbolic links in any component. It returns a non-empty status for
// missing, changed or unsafe entries and an empty status for a regular target.
func inspectChecksumTarget(base, rel string) (string, archive.ChecksumStatus, string) {
	segments := strings.Split(rel, "/")
	cur := base
	for _, segment := range segments[:len(segments)-1] {
		cur = filepath.Join(cur, segment)
		info, err := os.Lstat(cur)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return "", archive.ChecksumMissing, "checksum target is missing"
			}
			return "", archive.ChecksumChanged, "checksum target path could not be inspected"
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", archive.ChecksumChanged, "checksum target path contains a symbolic link"
		}
		if !info.IsDir() {
			return "", archive.ChecksumChanged, "checksum target path component is not a directory"
		}
	}
	target := filepath.Join(cur, segments[len(segments)-1])
	info, err := os.Lstat(target)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", archive.ChecksumMissing, "checksum target is missing"
		}
		return "", archive.ChecksumChanged, "checksum target could not be inspected"
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", archive.ChecksumChanged, "checksum target is a symbolic link and is not followed"
	}
	if !info.Mode().IsRegular() {
		return "", archive.ChecksumChanged, "checksum target is not a regular file"
	}
	return target, "", ""
}
