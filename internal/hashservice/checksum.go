// Package hashservice implements the pure, filesystem-independent checksum
// file rules: strict relative paths, bounded untrusted input, GNU and BSD
// checksum lines, deterministic generation, and verification orchestration.
// Native hashing itself runs in the isolated engine worker; this package never
// executes native code, never writes files, and never deletes user data.
package hashservice

import (
	"bytes"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"mygozip/internal/archive"
)

// Bounds for untrusted checksum files. A checksum file is not an archive: it is
// parsed in the host, so its size, line length and entry count are capped with
// clear errors instead of being allowed to exhaust memory.
const (
	MaxChecksumFileBytes = 8 << 20
	MaxChecksumLineBytes = 4096
	MaxChecksumEntries   = 65536
	MaxChecksumPathBytes = 4096
)

// Stable parser/verifier errors. Messages identify the line number and the rule
// category; they never echo a complete untrusted line, path or digest value.
var (
	ErrInvalidEncoding  = errors.New("checksum: unsupported encoding")
	ErrTooLarge         = errors.New("checksum: input exceeds the size limit")
	ErrUnsafePath       = errors.New("checksum: unsafe relative path")
	ErrDuplicatePath    = errors.New("checksum: duplicate path")
	ErrMalformedLine    = errors.New("checksum: malformed line")
	ErrUnknownAlgorithm = errors.New("checksum: unknown hash algorithm")
)

// Entry is one checksum line. Path is a validated forward-slash relative path;
// Algorithm is the method hint (from the checksum file context or a BSD tag);
// Digest is lowercase hex (the parser accepts either case).
type Entry struct {
	Path      string
	Algorithm string
	Digest    string
}

// Parse parses a UTF-8 checksum file (optional UTF-8 BOM, LF or CRLF). GNU
// lines are `<hex>  <path>` or `<hex> *<path>` and use algorithmHint (normally
// inferred from the checksum file name). BSD tag lines are
// `<METHOD> (<path>) = <hex>` and carry their own method. Empty lines and a
// single leading `; ` comment are ignored. Paths are validated strictly and
// duplicates (case-insensitive) are rejected; the first failure identifies only
// the line number and rule, never the whole line.
func Parse(data []byte, algorithmHint string) ([]Entry, error) {
	if len(data) > MaxChecksumFileBytes {
		return nil, fmt.Errorf("%w: %d bytes exceeds %d", ErrTooLarge, len(data), MaxChecksumFileBytes)
	}
	if bytes.HasPrefix(data, []byte{0xEF, 0xBB, 0xBF}) {
		data = data[3:]
	}
	if len(data) >= 2 && ((data[0] == 0xFF && data[1] == 0xFE) || (data[0] == 0xFE && data[1] == 0xFF)) {
		return nil, fmt.Errorf("%w: UTF-16 checksum files are not supported; save as UTF-8", ErrInvalidEncoding)
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return nil, fmt.Errorf("%w: file contains NUL bytes; expected UTF-8 text", ErrInvalidEncoding)
	}
	if !utf8.Valid(data) {
		return nil, fmt.Errorf("%w: file is not valid UTF-8", ErrInvalidEncoding)
	}
	text := string(data)
	lines := strings.Split(text, "\n")
	entries := make([]Entry, 0, len(lines))
	seen := make(map[string]struct{}, len(lines))
	firstContent := true
	for i, line := range lines {
		lineNo := i + 1
		line = strings.TrimSuffix(line, "\r")
		if line == "" {
			continue
		}
		if len(line) > MaxChecksumLineBytes {
			return nil, fmt.Errorf("%w: line %d exceeds %d bytes", ErrTooLarge, lineNo, MaxChecksumLineBytes)
		}
		if firstContent {
			firstContent = false
			if strings.HasPrefix(line, "; ") {
				continue
			}
		}
		entry, err := parseLine(line, algorithmHint)
		if err != nil {
			return nil, fmt.Errorf("%w at line %d", err, lineNo)
		}
		if err := ValidateRelativePath(entry.Path); err != nil {
			return nil, fmt.Errorf("%w at line %d", err, lineNo)
		}
		key := strings.ToLower(entry.Path)
		if _, dup := seen[key]; dup {
			return nil, fmt.Errorf("%w at line %d", ErrDuplicatePath, lineNo)
		}
		seen[key] = struct{}{}
		entries = append(entries, entry)
		if len(entries) > MaxChecksumEntries {
			return nil, fmt.Errorf("%w: more than %d entries", ErrTooLarge, MaxChecksumEntries)
		}
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("%w: checksum file has no entries", ErrMalformedLine)
	}
	return entries, nil
}

func parseLine(line, algorithmHint string) (Entry, error) {
	// BSD tag lines begin with a method name; its leading ASCII-hex run is
	// shorter than four characters (SHA256, MD5, CRC32, ED2K, ...). GNU lines
	// begin with an even-length hex digest of at least four bytes.
	hexRun := leadingHex(line)
	if hexRun < 4 {
		return parseBSDLine(line)
	}
	if hexRun%2 != 0 || hexRun < 2 {
		return Entry{}, fmt.Errorf("%w: digest is not an even number of hex digits", ErrMalformedLine)
	}
	if hexRun+2 > len(line) || line[hexRun] != ' ' {
		return Entry{}, fmt.Errorf("%w: GNU checksum line needs a separator after the digest", ErrMalformedLine)
	}
	marker := line[hexRun+1]
	if marker != ' ' && marker != '*' {
		return Entry{}, fmt.Errorf("%w: GNU checksum separator must be two spaces or space-asterisk", ErrMalformedLine)
	}
	path := line[hexRun+2:]
	if path == "" {
		return Entry{}, fmt.Errorf("%w: GNU checksum line has no path", ErrMalformedLine)
	}
	if algorithmHint == "" {
		return Entry{}, fmt.Errorf("%w: cannot infer the hash algorithm from the checksum file name; use a recognized extension or BSD tags", ErrUnknownAlgorithm)
	}
	digest, err := validateHex(line[:hexRun])
	if err != nil {
		return Entry{}, err
	}
	return Entry{Path: path, Algorithm: algorithmHint, Digest: digest}, nil
}

func parseBSDLine(line string) (Entry, error) {
	// METHOD (path) = digest, matching NanaZip's hash handler (an optional
	// space before '(' is accepted and '/' in the method maps to '-').
	methodEnd := 0
	for methodEnd < len(line) && line[methodEnd] != ' ' && line[methodEnd] != '(' {
		methodEnd++
	}
	if methodEnd == 0 || methodEnd >= len(line) {
		return Entry{}, fmt.Errorf("%w: BSD checksum line needs METHOD (path) = digest", ErrMalformedLine)
	}
	method := strings.ReplaceAll(line[:methodEnd], "/", "-")
	if !archive.HashName(method).Valid() {
		return Entry{}, fmt.Errorf("%w: invalid BSD hash method", ErrMalformedLine)
	}
	rest := line[methodEnd:]
	if strings.HasPrefix(rest, " ") {
		rest = rest[1:]
	}
	if !strings.HasPrefix(rest, "(") {
		return Entry{}, fmt.Errorf("%w: BSD checksum line needs an opening parenthesis", ErrMalformedLine)
	}
	closeParen := strings.LastIndex(rest, ")")
	if closeParen <= 0 {
		return Entry{}, fmt.Errorf("%w: BSD checksum line has no closing parenthesis", ErrMalformedLine)
	}
	path := rest[1:closeParen]
	after := strings.TrimSpace(rest[closeParen+1:])
	if !strings.HasPrefix(after, "=") {
		return Entry{}, fmt.Errorf("%w: BSD checksum line needs '=' after the path", ErrMalformedLine)
	}
	digest, err := validateHex(strings.TrimSpace(after[1:]))
	if err != nil {
		return Entry{}, err
	}
	return Entry{Path: path, Algorithm: method, Digest: digest}, nil
}

func leadingHex(line string) int {
	i := 0
	for i < len(line) && isHexDigit(line[i]) {
		i++
	}
	return i
}

func isHexDigit(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func validateHex(raw string) (string, error) {
	if raw == "" || len(raw)%2 != 0 {
		return "", fmt.Errorf("%w: checksum digest must be non-empty even-length hex", ErrMalformedLine)
	}
	for i := 0; i < len(raw); i++ {
		if !isHexDigit(raw[i]) {
			return "", fmt.Errorf("%w: checksum digest is not hex", ErrMalformedLine)
		}
	}
	return strings.ToLower(raw), nil
}

// ValidateRelativePath applies the strict checksum path rules: a non-empty,
// forward-slash, relative UTF-8 path with no absolute/drive/UNC prefix, no
// backslash, no NUL/control/ADS/invalid-Windows characters, no '.' or '..'
// segments, no empty segments, no trailing dot/space on a segment, and no
// Windows reserved device names. The error names the rule, not the path.
func ValidateRelativePath(raw string) error {
	if raw == "" {
		return fmt.Errorf("%w: empty path", ErrUnsafePath)
	}
	if len(raw) > MaxChecksumPathBytes {
		return fmt.Errorf("%w: path is too long", ErrUnsafePath)
	}
	if !utf8.ValidString(raw) {
		return fmt.Errorf("%w: path is not valid UTF-8", ErrUnsafePath)
	}
	if strings.ContainsRune(raw, 0) {
		return fmt.Errorf("%w: path contains NUL", ErrUnsafePath)
	}
	if strings.Contains(raw, "\\") {
		return fmt.Errorf("%w: backslash is not a supported checksum separator", ErrUnsafePath)
	}
	if strings.HasPrefix(raw, "/") {
		return fmt.Errorf("%w: absolute path", ErrUnsafePath)
	}
	if len(raw) >= 2 && raw[1] == ':' {
		return fmt.Errorf("%w: drive or stream colon", ErrUnsafePath)
	}
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("%w: control character", ErrUnsafePath)
		}
	}
	if strings.ContainsAny(raw, "*?\"<>|:") {
		return fmt.Errorf("%w: Windows-invalid or stream character", ErrUnsafePath)
	}
	segments := strings.Split(raw, "/")
	if len(segments) > 256 {
		return fmt.Errorf("%w: too many path segments", ErrUnsafePath)
	}
	for _, segment := range segments {
		if segment == "" {
			return fmt.Errorf("%w: empty path segment", ErrUnsafePath)
		}
		if segment == "." || segment == ".." {
			return fmt.Errorf("%w: relative traversal segment", ErrUnsafePath)
		}
		if strings.HasSuffix(segment, ".") || strings.HasSuffix(segment, " ") {
			return fmt.Errorf("%w: segment ends with a dot or space", ErrUnsafePath)
		}
		base := segment
		if i := strings.IndexByte(base, '.'); i >= 0 {
			base = base[:i]
		}
		base = strings.TrimRight(base, " .")
		if isWindowsReserved(base) {
			return fmt.Errorf("%w: Windows reserved device name", ErrUnsafePath)
		}
	}
	return nil
}

func isWindowsReserved(name string) bool {
	up := strings.ToUpper(name)
	switch up {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
		return true
	}
	if len(up) == 4 && (strings.HasPrefix(up, "COM") || strings.HasPrefix(up, "LPT")) && up[3] >= '1' && up[3] <= '9' {
		return true
	}
	return false
}

var hashMethodAliases = map[string]string{
	"ripemd160":    "RIPEMD-160",
	"snefru128":    "SNEFRU-128",
	"snefru256":    "SNEFRU-256",
	"edonr224":     "EDON-R-224",
	"edonr256":     "EDON-R-256",
	"edonr384":     "EDON-R-384",
	"edonr512":     "EDON-R-512",
	"xxh32":        "XXH32",
	"xxh64":        "XXH64",
	"xxh3_64bits":  "XXH3_64bits",
	"xxh3_128bits": "XXH3_128bits",
	"blake2sp":     "BLAKE2sp",
	"blake2b":      "BLAKE2b",
}

var knownFilenameMethods = map[string]bool{
	"sha256": true, "sha1": true, "sha224": true, "sha384": true, "sha512": true,
	"sha512-224": true, "sha512-256": true, "sha3-224": true, "sha3-256": true, "sha3-384": true, "sha3-512": true,
	"md2": true, "md4": true, "md5": true, "blake2s": true, "blake2b": true, "blake2sp": true,
	"xxh32": true, "xxh64": true, "xxh3_64bits": true, "xxh3_128bits": true,
	"crc32": true, "crc64": true, "tiger": true, "tiger2": true, "whirlpool": true,
	"ripemd160": true, "ed2k": true, "aich": true, "tth": true, "sm3": true,
	"gost94": true, "gost94cryptopro": true, "gost12-256": true, "gost12-512": true,
	"has-160": true, "edon-r-224": true, "edon-r-256": true, "edon-r-384": true, "edon-r-512": true,
	"snefru-128": true, "snefru-256": true, "btih": true,
}

// InferAlgorithmFromFilename derives a method hint from a checksum file name,
// following NanaZip's hash handler conventions: `.sha256`, `.md5`, `.crc32`, a
// trailing `.txt`/`.asc` is ignored, and `sha256sum`/`SHA256SUMS` map to
// sha256. Unknown names return an empty hint (never a guessed default).
func InferAlgorithmFromFilename(path string) string {
	base := strings.ToLower(filepath.Base(path))
	for _, suffix := range []string{".txt", ".asc"} {
		if strings.HasSuffix(base, suffix) {
			base = strings.TrimSuffix(base, suffix)
			break
		}
	}
	method := ""
	if i := strings.LastIndexByte(base, '.'); i >= 0 && i < len(base)-1 {
		method = base[i+1:]
	} else {
		for _, suffix := range []string{"sums", "sum"} {
			if strings.HasSuffix(base, suffix) && len(base) > len(suffix) {
				method = strings.TrimSuffix(base, suffix)
				break
			}
		}
	}
	if method == "" || !knownFilenameMethods[method] {
		return ""
	}
	return method
}

// ResolveAlgorithm maps a method hint to a canonical runtime hasher name and
// digest size. It only matches hashers present in the live runtime; unknown
// names return ok=false and no default is substituted.
func ResolveAlgorithm(method string, hashers []archive.RuntimeHasher) (string, uint32, bool) {
	if method == "" {
		return "", 0, false
	}
	normalized := strings.ReplaceAll(method, "/", "-")
	if alias, ok := hashMethodAliases[strings.ToLower(normalized)]; ok {
		normalized = alias
	}
	for _, h := range hashers {
		if strings.EqualFold(h.Name, normalized) {
			return h.Name, h.DigestSize, true
		}
	}
	return "", 0, false
}

// Generate produces deterministic UTF-8 GNU checksum lines: `<digest>  <path>`
// with LF endings. All entries must name the same algorithm (GNU lines carry no
// method), paths are revalidated, duplicates are rejected and output is bounded.
func Generate(entries []Entry) ([]byte, error) {
	if len(entries) == 0 {
		return nil, fmt.Errorf("%w: no entries to generate", ErrMalformedLine)
	}
	if len(entries) > MaxChecksumEntries {
		return nil, fmt.Errorf("%w: more than %d entries", ErrTooLarge, MaxChecksumEntries)
	}
	algorithm := strings.ToLower(strings.ReplaceAll(entries[0].Algorithm, "/", "-"))
	if algorithm == "" {
		return nil, fmt.Errorf("%w: generator requires an algorithm", ErrUnknownAlgorithm)
	}
	seen := make(map[string]struct{}, len(entries))
	var b strings.Builder
	for i, entry := range entries {
		if strings.ToLower(strings.ReplaceAll(entry.Algorithm, "/", "-")) != algorithm {
			return nil, fmt.Errorf("%w: mixed algorithms in one GNU checksum file", ErrMalformedLine)
		}
		if err := ValidateRelativePath(entry.Path); err != nil {
			return nil, err
		}
		key := strings.ToLower(entry.Path)
		if _, dup := seen[key]; dup {
			return nil, ErrDuplicatePath
		}
		seen[key] = struct{}{}
		digest, err := validateHex(entry.Digest)
		if err != nil {
			return nil, err
		}
		if b.Len()+len(digest)+2+len(entry.Path)+1 > MaxChecksumFileBytes {
			return nil, fmt.Errorf("%w: generated checksum file is too large", ErrTooLarge)
		}
		if i > 0 {
			// newline is appended per entry below; nothing else separates lines
		}
		b.WriteString(digest)
		b.WriteString("  ")
		b.WriteString(entry.Path)
		b.WriteByte('\n')
	}
	return []byte(b.String()), nil
}
