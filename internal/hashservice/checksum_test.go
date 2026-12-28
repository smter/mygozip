package hashservice

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"mygozip/internal/archive"
)

const hashABC = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
const hashSHA1ABC = "a9993e364706816aba3e25717850c26c9cd0d89d"

func testHashers() []archive.RuntimeHasher {
	return []archive.RuntimeHasher{
		{Name: "BLAKE2sp", DigestSize: 32}, {Name: "CRC32", DigestSize: 4}, {Name: "CRC64", DigestSize: 8},
		{Name: "SHA1", DigestSize: 20}, {Name: "SHA256", DigestSize: 32}, {Name: "SHA3-224", DigestSize: 28},
		{Name: "SHA3-256", DigestSize: 32}, {Name: "SHA3-384", DigestSize: 48}, {Name: "SHA3-512", DigestSize: 64},
		{Name: "SHAKE128", DigestSize: 16}, {Name: "SHAKE256", DigestSize: 32}, {Name: "SHAKE128-256", DigestSize: 32},
		{Name: "SHAKE256-512", DigestSize: 64}, {Name: "SHA512-224", DigestSize: 28}, {Name: "SHA512-256", DigestSize: 32},
		{Name: "SHA384", DigestSize: 48}, {Name: "SHA512", DigestSize: 64},
	}
}

func TestParseGNUAndBSD(t *testing.T) {
	data := []byte("\xef\xbb\xbf; leading comment\r\n" +
		hashABC + "  dir/file.txt\r\n" +
		"\r\n" +
		"a9993e364706816aba3e25717850c26c9cd0d89d *bin.dat\r\n")
	entries, err := Parse(data, "sha256")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("entries = %+v, want 2", entries)
	}
	if entries[0].Path != "dir/file.txt" || entries[0].Algorithm != "sha256" || entries[0].Digest != hashABC {
		t.Errorf("GNU entry = %+v", entries[0])
	}
	if entries[1].Path != "bin.dat" || entries[1].Digest != hashSHA1ABC {
		t.Errorf("binary-marker entry = %+v", entries[1])
	}

	bsd := []byte("SHA256 (dir/file.txt) = " + strings.ToUpper(hashABC) + "\n" +
		"SHA1 (bin.dat) = " + hashSHA1ABC + "\n")
	bsdEntries, err := Parse(bsd, "")
	if err != nil {
		t.Fatalf("Parse BSD: %v", err)
	}
	if len(bsdEntries) != 2 || bsdEntries[0].Algorithm != "SHA256" || bsdEntries[0].Path != "dir/file.txt" || bsdEntries[0].Digest != hashABC {
		t.Errorf("BSD entries = %+v", bsdEntries)
	}
	if bsdEntries[1].Algorithm != "SHA1" || bsdEntries[1].Path != "bin.dat" {
		t.Errorf("BSD second entry = %+v", bsdEntries[1])
	}

	// A BSD method name that is syntactically a token is carried as-is; the
	// resolver, not the parser, rejects methods absent from the runtime.
	unknown, err := Parse([]byte("MD5 (x.txt) = "+strings.Repeat("a", 32)+"\n"), "")
	if err != nil {
		t.Fatalf("Parse BSD unknown method: %v", err)
	}
	if unknown[0].Algorithm != "MD5" {
		t.Errorf("BSD unknown method = %+v", unknown[0])
	}
	if _, _, ok := ResolveAlgorithm(unknown[0].Algorithm, testHashers()); ok {
		t.Error("ResolveAlgorithm fabricated MD5")
	}
}

func TestParseRejectsUntrustedInput(t *testing.T) {
	// Unsafe paths: the error must name the rule, never echo the path or line.
	for _, path := range []string{
		"/etc/passwd", "../escape.txt", "a/../b.txt", "./a.txt", "a/./b.txt",
		"a\\b.txt", "C:\\evil.txt", "C:evil.txt", "a:b.txt", "CON", "con.txt",
		"dir/NUL.txt", "COM1", "LPT9.log", "trailing.", "trailing ", "a//b.txt",
		"a/\x01b", "a/\x7fb",
	} {
		line := hashABC + "  " + path + "\n"
		_, err := Parse([]byte(line), "sha256")
		if !errors.Is(err, ErrUnsafePath) {
			t.Errorf("Parse path %q error = %v, want ErrUnsafePath", path, err)
		}
	}
	// Unsafe paths that contain a marker must not echo it back.
	for _, path := range []string{"../SECRETTOKEN", "SECRETTOKEN/../x", "C:SECRETTOKEN", "a/SECRETTOKEN:b"} {
		_, err := Parse([]byte(hashABC+"  "+path+"\n"), "sha256")
		if !errors.Is(err, ErrUnsafePath) {
			t.Errorf("Parse marker path %q error = %v, want ErrUnsafePath", path, err)
		}
		if err != nil && strings.Contains(err.Error(), "SECRETTOKEN") {
			t.Errorf("Parse path %q echoed line content: %v", path, err)
		}
	}
	// Malformed lines never echo the whole line.
	for _, line := range []string{
		"zzzz  SECRETTOKEN\n",
		hashABC + " SECRETTOKEN\n",
		hashABC + "  \n",
		"SHA256 (x.txt) SECRETTOKEN\n",
		"SHA256 (x.txt) = zzSECRETTOKEN\n",
		"   SECRETTOKEN\n",
	} {
		_, err := Parse([]byte(line), "sha256")
		if !errors.Is(err, ErrMalformedLine) && !errors.Is(err, ErrUnknownAlgorithm) {
			t.Errorf("Parse line %q error = %v, want malformed/unknown", line, err)
		}
		if err != nil && strings.Contains(err.Error(), "SECRETTOKEN") {
			t.Errorf("Parse echoed rejected line: %v", err)
		}
	}
	// Encoding failures.
	for name, data := range map[string][]byte{
		"utf16le": []byte{0xff, 0xfe, 'a', 0, 'b', 0},
		"utf16be": []byte{0xfe, 0xff, 0, 'a', 0, 'b'},
		"nul":     []byte("abc\x00xyz"),
		"invalid": []byte{0xff, 0xfe, 0xfd, 'S', 'E', 'C', 'R', 'E', 'T'},
	} {
		if _, err := Parse(data, "sha256"); !errors.Is(err, ErrInvalidEncoding) {
			t.Errorf("%s error = %v, want ErrInvalidEncoding", name, err)
		}
	}
	// Unknown algorithm comes only from an uninferable GNU file name.
	if _, err := Parse([]byte(hashABC+"  a.txt\n"), ""); !errors.Is(err, ErrUnknownAlgorithm) {
		t.Errorf("GNU without hint error = %v, want ErrUnknownAlgorithm", err)
	}
	// Empty and comment-only files have no entries.
	for _, data := range []string{"", "\n\r\n", "; only a comment\n"} {
		if _, err := Parse([]byte(data), "sha256"); !errors.Is(err, ErrMalformedLine) {
			t.Errorf("Parse %q error = %v, want ErrMalformedLine", data, err)
		}
	}
	// Duplicate paths are rejected case-insensitively.
	dup := hashABC + "  A.txt\n" + hashABC + "  a.txt\n"
	if _, err := Parse([]byte(dup), "sha256"); !errors.Is(err, ErrDuplicatePath) {
		t.Errorf("duplicate path error = %v, want ErrDuplicatePath", err)
	}
}

func TestParseBounds(t *testing.T) {
	if _, err := Parse(bytes.Repeat([]byte("a"), MaxChecksumFileBytes+1), "sha256"); !errors.Is(err, ErrTooLarge) {
		t.Errorf("oversized file error = %v, want ErrTooLarge", err)
	}
	longLine := strings.Repeat("a", MaxChecksumLineBytes+1) + "\n"
	if _, err := Parse([]byte(longLine), "sha256"); !errors.Is(err, ErrTooLarge) {
		t.Errorf("oversized line error = %v, want ErrTooLarge", err)
	}
	var b strings.Builder
	for i := 0; i <= MaxChecksumEntries; i++ {
		b.WriteString(hashABC)
		b.WriteString("  f")
		b.WriteString(strconv.Itoa(i))
		b.WriteString("\n")
	}
	// Keep the generated file under the byte cap while exceeding the count cap.
	if b.Len() <= MaxChecksumFileBytes {
		if _, err := Parse([]byte(b.String()), "sha256"); !errors.Is(err, ErrTooLarge) {
			t.Errorf("too many entries error = %v, want ErrTooLarge", err)
		}
	}
}

func TestInferAndResolveAlgorithm(t *testing.T) {
	cases := map[string]string{
		"report.sha256":    "sha256",
		"SHA256SUMS":       "sha256",
		"report.sha1.txt":  "sha1",
		"report.crc32.asc": "crc32",
		"report.md5":       "md5",
		"report":           "",
		"report.unknown":   "",
	}
	for name, want := range cases {
		if got := InferAlgorithmFromFilename(name); got != want {
			t.Errorf("InferAlgorithmFromFilename(%q) = %q, want %q", name, got, want)
		}
	}
	hashers := testHashers()
	for _, tc := range []struct {
		method, want string
		size         uint32
		ok           bool
	}{
		{"sha256", "SHA256", 32, true},
		{"SHA3-256", "SHA3-256", 32, true},
		{"sha512-224", "SHA512-224", 28, true},
		{"blake2sp", "BLAKE2sp", 32, true},
		{"SHAKE128", "SHAKE128", 16, true},
		{"md5", "", 0, false},
		{"", "", 0, false},
	} {
		name, size, ok := ResolveAlgorithm(tc.method, hashers)
		if name != tc.want || size != tc.size || ok != tc.ok {
			t.Errorf("ResolveAlgorithm(%q) = (%q,%d,%v), want (%q,%d,%v)", tc.method, name, size, ok, tc.want, tc.size, tc.ok)
		}
	}
}

func TestGenerate(t *testing.T) {
	entries := []Entry{{Path: "a.txt", Algorithm: "SHA256", Digest: strings.ToUpper(hashABC)}, {Path: "sub/b.txt", Algorithm: "sha256", Digest: hashABC}}
	out, err := Generate(entries)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	want := hashABC + "  a.txt\n" + hashABC + "  sub/b.txt\n"
	if string(out) != want {
		t.Fatalf("Generate = %q, want %q", out, want)
	}
	if _, err := Generate(nil); !errors.Is(err, ErrMalformedLine) {
		t.Errorf("Generate empty error = %v, want ErrMalformedLine", err)
	}
	if _, err := Generate([]Entry{{Path: "a", Algorithm: "SHA256", Digest: hashABC}, {Path: "b", Algorithm: "SHA1", Digest: hashSHA1ABC}}); !errors.Is(err, ErrMalformedLine) {
		t.Errorf("Generate mixed algorithms error = %v, want ErrMalformedLine", err)
	}
	if _, err := Generate([]Entry{{Path: "../a", Algorithm: "SHA256", Digest: hashABC}}); !errors.Is(err, ErrUnsafePath) {
		t.Errorf("Generate unsafe path error = %v, want ErrUnsafePath", err)
	}
	if _, err := Generate([]Entry{{Path: "a", Algorithm: "SHA256", Digest: hashABC}, {Path: "A", Algorithm: "SHA256", Digest: hashABC}}); !errors.Is(err, ErrDuplicatePath) {
		t.Errorf("Generate duplicate path error = %v, want ErrDuplicatePath", err)
	}
	if _, err := Generate([]Entry{{Path: "a", Algorithm: "SHA256", Digest: "zz"}}); !errors.Is(err, ErrMalformedLine) {
		t.Errorf("Generate bad digest error = %v, want ErrMalformedLine", err)
	}
}

func TestVerifyStatusesAndIsolation(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good.txt")
	bad := filepath.Join(dir, "bad.txt")
	short := filepath.Join(dir, "short.txt")
	link := filepath.Join(dir, "link.txt")
	mustWrite := func(path, content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite(good, "good\n")
	mustWrite(bad, "bad\n")
	mustWrite(short, "short\n")
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	// A symlinked parent component must not be traversed either.
	outside := t.TempDir()
	mustWrite(filepath.Join(outside, "secret.txt"), "secret\n")
	if err := os.Symlink(outside, filepath.Join(dir, "linked-dir")); err != nil {
		t.Fatal(err)
	}
	wrong := strings.Repeat("0", 64)
	shortDigest := strings.Repeat("a", 40)
	entries := []Entry{
		{Path: "good.txt", Algorithm: "SHA256", Digest: hashABC},
		{Path: "bad.txt", Algorithm: "SHA256", Digest: wrong},
		{Path: "missing.txt", Algorithm: "SHA256", Digest: hashABC},
		{Path: "short.txt", Algorithm: "SHA256", Digest: shortDigest},
		{Path: "link.txt", Algorithm: "SHA256", Digest: hashABC},
		{Path: "linked-dir/secret.txt", Algorithm: "SHA256", Digest: hashABC},
	}
	var gotPaths, gotAlgorithms []string
	compute := func(ctx context.Context, paths []string, algorithms []string) ([]Computed, error) {
		if ctx == nil {
			t.Fatal("Verify passed a nil context")
		}
		gotPaths = append([]string(nil), paths...)
		gotAlgorithms = append([]string(nil), algorithms...)
		return []Computed{
			{Path: good, Size: 5, Digests: map[string]string{"SHA256": strings.ToUpper(hashABC)}},
			{Path: bad, Size: 4, Digests: map[string]string{"sha256": strings.Repeat("1", 64)}},
		}, nil
	}
	beforeGood, _ := os.ReadFile(good)
	beforeBad, _ := os.ReadFile(bad)
	report, err := Verify(context.Background(), VerifyInput{
		ChecksumFile: filepath.Join(dir, "SUMS.sha256"),
		Entries:      entries,
		DigestSizes:  map[string]uint32{"SHA256": 32},
		Compute:      compute,
	})
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if report.File != filepath.Join(dir, "SUMS.sha256") {
		t.Errorf("report file = %q", report.File)
	}
	if report.OK != 1 || report.Mismatch != 1 || report.Missing != 1 || report.Changed != 2 || report.Unsupported != 1 {
		t.Fatalf("report counts = %+v", report)
	}
	status := map[string]archive.ChecksumStatus{}
	for _, e := range report.Entries {
		status[e.Path] = e.Status
	}
	for path, want := range map[string]archive.ChecksumStatus{
		"good.txt":              archive.ChecksumOK,
		"bad.txt":               archive.ChecksumMismatch,
		"missing.txt":           archive.ChecksumMissing,
		"short.txt":             archive.ChecksumUnsupported,
		"link.txt":              archive.ChecksumChanged,
		"linked-dir/secret.txt": archive.ChecksumChanged,
	} {
		if status[path] != want {
			t.Errorf("%s status = %q, want %q", path, status[path], want)
		}
	}
	if len(gotPaths) != 2 || len(gotAlgorithms) != 1 || gotAlgorithms[0] != "SHA256" {
		t.Errorf("compute inputs = paths %v algorithms %v, want only good/bad and SHA256", gotPaths, gotAlgorithms)
	}
	for _, p := range gotPaths {
		if p != good && p != bad {
			t.Errorf("compute was asked to hash untrusted/unsafe path %q", p)
		}
	}
	if after, _ := os.ReadFile(good); !bytes.Equal(after, beforeGood) {
		t.Error("verification modified good.txt")
	}
	if after, _ := os.ReadFile(bad); !bytes.Equal(after, beforeBad) {
		t.Error("verification modified bad.txt")
	}
	if target, err := os.Readlink(link); err != nil || target != good {
		t.Errorf("verification changed symlink: %q %v", target, err)
	}
}

func TestVerifyFailuresAndValidation(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	checksum := filepath.Join(dir, "SUMS.sha256")
	entry := []Entry{{Path: "a.txt", Algorithm: "SHA256", Digest: hashABC}}
	// A per-target worker failure becomes changed, not a digest match.
	report, err := Verify(context.Background(), VerifyInput{
		ChecksumFile: checksum, Entries: entry, DigestSizes: map[string]uint32{"SHA256": 32},
		Compute: func(context.Context, []string, []string) ([]Computed, error) {
			return []Computed{{Path: filepath.Join(dir, "a.txt"), FailureCode: "sourceChanged"}}, nil
		},
	})
	if err != nil {
		t.Fatalf("Verify failure case: %v", err)
	}
	if report.Changed != 1 || report.Entries[0].Status != archive.ChecksumChanged || report.Entries[0].Actual != "" {
		t.Errorf("failure report = %+v", report)
	}
	// Missing result for a candidate is also changed.
	report, err = Verify(context.Background(), VerifyInput{
		ChecksumFile: checksum, Entries: entry, DigestSizes: map[string]uint32{"SHA256": 32},
		Compute: func(context.Context, []string, []string) ([]Computed, error) { return nil, nil },
	})
	if err != nil || report.Changed != 1 {
		t.Errorf("missing computed result: report=%+v err=%v", report, err)
	}
	// Callback errors propagate.
	boom := errors.New("boom")
	if _, err := Verify(context.Background(), VerifyInput{
		ChecksumFile: checksum, Entries: entry,
		Compute: func(context.Context, []string, []string) ([]Computed, error) { return nil, boom },
	}); !errors.Is(err, boom) {
		t.Errorf("compute error = %v, want boom", err)
	}
	// No candidates => no compute needed; missing target is reported.
	missingEntry := []Entry{{Path: "gone.txt", Algorithm: "SHA256", Digest: hashABC}}
	report, err = Verify(context.Background(), VerifyInput{ChecksumFile: checksum, Entries: missingEntry})
	if err != nil || report.Missing != 1 {
		t.Errorf("all-missing report = %+v err=%v", report, err)
	}
	// Structural validation happens before any compute call.
	for name, tc := range map[string]struct {
		entries  []Entry
		checksum string
		want     error
	}{
		"absolute path":          {[]Entry{{Path: "/etc/passwd", Algorithm: "SHA256", Digest: hashABC}}, checksum, ErrUnsafePath},
		"traversal":              {[]Entry{{Path: "../x", Algorithm: "SHA256", Digest: hashABC}}, checksum, ErrUnsafePath},
		"duplicate":              {[]Entry{{Path: "a.txt", Algorithm: "SHA256", Digest: hashABC}, {Path: "A.TXT", Algorithm: "SHA256", Digest: hashABC}}, checksum, ErrDuplicatePath},
		"empty entries":          {nil, checksum, ErrMalformedLine},
		"relative checksum file": {entry, "SUMS.sha256", ErrUnsafePath},
	} {
		_, err := Verify(context.Background(), VerifyInput{ChecksumFile: tc.checksum, Entries: tc.entries, Compute: func(context.Context, []string, []string) ([]Computed, error) {
			t.Errorf("%s: compute called for invalid input", name)
			return nil, nil
		}})
		if !errors.Is(err, tc.want) {
			t.Errorf("%s error = %v, want %v", name, err, tc.want)
		}
	}
}
