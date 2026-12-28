package archive

import (
	"fmt"
	"strings"
)

// HashAllName asks Plan to resolve every hasher present in the live runtime
// snapshot. It is a request-only placeholder: an OperationPlan always carries
// the concrete expanded hasher names, in deterministic runtime order.
const HashAllName HashName = "*"

// HashName is one runtime hasher name as reported by the worker (for example
// "CRC32", "SHA256" or "BLAKE3"). It is a capability, not a password or a
// compression parameter; names are never guessed or defaulted.
type HashName string

// Valid reports whether n is a syntactically well-formed hasher name. Whether
// the compiled runtime includes it is answered by Capabilities.HasHasher.
func (n HashName) Valid() bool {
	return validToken(string(n))
}

// HashMode selects what a hash operation does.
type HashMode string

const (
	// HashModeDigest computes and returns digests; it writes no file.
	HashModeDigest HashMode = "digest"
	// HashModeChecksumFile computes SHA-256 for one regular file and publishes
	// the sibling <file>.sha256 checksum file atomically.
	HashModeChecksumFile HashMode = "checksumFile"
	// HashModeVerifyChecksum parses one checksum file and verifies the relative
	// paths recorded in it; it writes no file and never deletes a target.
	HashModeVerifyChecksum HashMode = "verifyChecksum"
)

// Valid reports whether m is a known hash mode.
func (m HashMode) Valid() bool {
	switch m {
	case HashModeDigest, HashModeChecksumFile, HashModeVerifyChecksum:
		return true
	}
	return false
}

// HashOptions is the typed selection for a hash operation. It is deliberately
// separate from compression parameters: Callers cannot inject arbitrary
// properties, credentials or a default algorithm through it.
type HashOptions struct {
	Mode       HashMode   `json:"mode"`
	Algorithms []HashName `json:"algorithms,omitempty"`
	// Recursive walks directory inputs without following symbolic links. It
	// applies to digest mode only; checksumFile and verifyChecksum handle a
	// single regular file.
	Recursive bool `json:"recursive,omitempty"`
}

// Validate checks the mode and the typed algorithm selection. In digest mode
// Algorithms must be non-empty, unique (case-insensitive) and may contain
// HashAllName only by itself. checksumFile requires SHA256 alone. verifyChecksum
// derives algorithms from the checksum file or its BSD tags and takes none here.
func (h HashOptions) Validate() error {
	if !h.Mode.Valid() {
		return fmt.Errorf("%w: unknown hash mode %q", ErrInvalid, h.Mode)
	}
	switch h.Mode {
	case HashModeDigest:
		if len(h.Algorithms) == 0 {
			return fmt.Errorf("%w: digest hash requires an explicit algorithm", ErrInvalid)
		}
		seen := make(map[string]struct{}, len(h.Algorithms))
		for _, name := range h.Algorithms {
			if name != HashAllName && !name.Valid() {
				return fmt.Errorf("%w: invalid hash algorithm name %q", ErrInvalid, name)
			}
			key := strings.ToLower(string(name))
			if _, dup := seen[key]; dup {
				return fmt.Errorf("%w: duplicate hash algorithm %q", ErrInvalid, name)
			}
			seen[key] = struct{}{}
		}
		if _, hasAll := seen["*"]; hasAll && len(h.Algorithms) != 1 {
			return fmt.Errorf("%w: %q must be the only requested algorithm", ErrInvalid, HashAllName)
		}
	case HashModeChecksumFile:
		if h.Recursive {
			return fmt.Errorf("%w: checksum file generation takes a single file, not recursion", ErrInvalid)
		}
		if len(h.Algorithms) != 1 || !strings.EqualFold(string(h.Algorithms[0]), "SHA256") {
			return fmt.Errorf("%w: checksum file generation requires SHA256", ErrInvalid)
		}
	case HashModeVerifyChecksum:
		if h.Recursive {
			return fmt.Errorf("%w: checksum verification does not recurse", ErrInvalid)
		}
		if len(h.Algorithms) != 0 {
			return fmt.Errorf("%w: checksum verification derives algorithms from the checksum file", ErrInvalid)
		}
	}
	return nil
}

// Clone returns a copy that owns its Algorithms slice.
func (h HashOptions) Clone() HashOptions {
	out := h
	out.Algorithms = append([]HashName(nil), h.Algorithms...)
	return out
}

// HashDigest is one computed digest. Hex follows NanaZip's HashHexToString:
// digests up to 8 bytes are uppercase with the raw bytes reversed (a 32/64-bit
// numeric value), larger digests are lowercase in original byte order.
type HashDigest struct {
	Algorithm  string `json:"algorithm"`
	DigestSize uint32 `json:"digestSize"`
	Hex        string `json:"hex"`
}

// Validate checks a digest's name, size and textual encoding.
func (d HashDigest) Validate() error {
	if !HashName(d.Algorithm).Valid() {
		return fmt.Errorf("%w: invalid hash algorithm %q", ErrInvalid, d.Algorithm)
	}
	if d.DigestSize == 0 || d.DigestSize > 128 {
		return fmt.Errorf("%w: invalid digest size %d", ErrInvalid, d.DigestSize)
	}
	if len(d.Hex) != int(d.DigestSize)*2 {
		return fmt.Errorf("%w: digest hex length does not match digest size", ErrInvalid)
	}
	for i := 0; i < len(d.Hex); i++ {
		c := d.Hex[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return fmt.Errorf("%w: digest hex contains a non-hex character", ErrInvalid)
		}
	}
	return nil
}

// FileHash is the typed digest result for one hashed regular file.
type FileHash struct {
	Path    string       `json:"path"`
	Size    int64        `json:"size"`
	Digests []HashDigest `json:"digests"`
}

// Validate checks one file result.
func (f FileHash) Validate() error {
	if err := validateAbsPath("hash path", f.Path); err != nil {
		return err
	}
	if f.Size < 0 {
		return fmt.Errorf("%w: hash result size must not be negative", ErrInvalid)
	}
	if len(f.Digests) == 0 {
		return fmt.Errorf("%w: hash result for %q has no digests", ErrInvalid, f.Path)
	}
	seen := make(map[string]struct{}, len(f.Digests))
	for _, d := range f.Digests {
		if err := d.Validate(); err != nil {
			return err
		}
		key := strings.ToLower(d.Algorithm)
		if _, dup := seen[key]; dup {
			return fmt.Errorf("%w: duplicate hash algorithm %q for %q", ErrInvalid, d.Algorithm, f.Path)
		}
		seen[key] = struct{}{}
	}
	return nil
}

// ChecksumStatus is the per-entry outcome of verifying a checksum file.
type ChecksumStatus string

const (
	ChecksumOK          ChecksumStatus = "ok"
	ChecksumMismatch    ChecksumStatus = "mismatch"
	ChecksumMissing     ChecksumStatus = "missing"
	ChecksumChanged     ChecksumStatus = "changed"
	ChecksumUnsupported ChecksumStatus = "unsupported"
)

// Valid reports whether s is a known checksum verification status.
func (s ChecksumStatus) Valid() bool {
	switch s {
	case ChecksumOK, ChecksumMismatch, ChecksumMissing, ChecksumChanged, ChecksumUnsupported:
		return true
	}
	return false
}

// ChecksumEntry is one verified line of a checksum file. Path is the untrusted
// relative path from the file, kept only after strict validation; Expected and
// Actual are text digests in NanaZip display form.
type ChecksumEntry struct {
	Path      string         `json:"path"`
	Algorithm string         `json:"algorithm"`
	Expected  string         `json:"expected,omitempty"`
	Actual    string         `json:"actual,omitempty"`
	Status    ChecksumStatus `json:"status"`
	Message   string         `json:"message,omitempty"`
}

// ChecksumReport is the typed result of HashModeVerifyChecksum. It never deletes
// or modifies the checksum file or the files it refers to.
type ChecksumReport struct {
	File        string          `json:"file"`
	Entries     []ChecksumEntry `json:"entries"`
	OK          int             `json:"ok"`
	Mismatch    int             `json:"mismatch,omitempty"`
	Missing     int             `json:"missing,omitempty"`
	Changed     int             `json:"changed,omitempty"`
	Unsupported int             `json:"unsupported,omitempty"`
}

// Validate checks the report and that its counters match its entries.
func (r ChecksumReport) Validate() error {
	if err := validateAbsPath("checksum file", r.File); err != nil {
		return err
	}
	if len(r.Entries) == 0 {
		return fmt.Errorf("%w: checksum report has no entries", ErrInvalid)
	}
	counts := map[ChecksumStatus]int{}
	for _, e := range r.Entries {
		if e.Path == "" || strings.ContainsRune(e.Path, 0) || strings.HasPrefix(e.Path, "/") || strings.Contains(e.Path, "\\") {
			return fmt.Errorf("%w: checksum entry path is not a safe relative path", ErrInvalid)
		}
		for _, segment := range strings.Split(e.Path, "/") {
			if segment == "" || segment == "." || segment == ".." {
				return fmt.Errorf("%w: checksum entry path has an unsafe segment", ErrInvalid)
			}
		}
		if !HashName(e.Algorithm).Valid() {
			return fmt.Errorf("%w: invalid checksum algorithm %q", ErrInvalid, e.Algorithm)
		}
		if !e.Status.Valid() {
			return fmt.Errorf("%w: unknown checksum status %q", ErrInvalid, e.Status)
		}
		counts[e.Status]++
	}
	if counts[ChecksumOK] != r.OK || counts[ChecksumMismatch] != r.Mismatch || counts[ChecksumMissing] != r.Missing || counts[ChecksumChanged] != r.Changed || counts[ChecksumUnsupported] != r.Unsupported {
		return fmt.Errorf("%w: checksum report counters do not match its entries", ErrInvalid)
	}
	return nil
}

// HasHasher reports whether the live runtime snapshot includes the named hasher
// (case-insensitive).
func (c Capabilities) HasHasher(name string) bool {
	for _, h := range c.Hashers {
		if strings.EqualFold(h.Name, name) {
			return true
		}
	}
	return false
}

// validateHashAgainst checks a hash plan's typed algorithm selection against
// the live runtime hashers. A plan never carries the "*" placeholder: Plan
// expands it so Run validates and hashes the exact set the user confirmed.
func validateHashAgainst(h HashOptions, c Capabilities) error {
	switch h.Mode {
	case HashModeDigest:
		for _, name := range h.Algorithms {
			if name == HashAllName {
				return fmt.Errorf("%w: hash algorithm list must be resolved by Plan", ErrUnsupported)
			}
			if !c.HasHasher(string(name)) {
				return fmt.Errorf("%w: hash algorithm %q is not available in this build", ErrUnsupported, name)
			}
		}
	case HashModeChecksumFile:
		if !c.HasHasher("SHA256") {
			return fmt.Errorf("%w: hash algorithm %q is not available in this build", ErrUnsupported, "SHA256")
		}
	case HashModeVerifyChecksum:
		if len(c.Hashers) == 0 {
			return fmt.Errorf("%w: no hash algorithm is available in this build", ErrUnsupported)
		}
	}
	return nil
}
