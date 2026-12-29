package shellbridge

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"mygozip/internal/archive"
	"mygozip/internal/command"
)

func validWindowsReq() Request {
	return Request{
		Version: Version,
		Surface: SurfaceWin11Modern,
		Command: "archive.extract.smart",
		Paths:   []string{"C:\\Users\\alice\\archive.7z"},
		CWD:     "C:\\Users\\alice",
	}
}

func validMacReq() Request {
	return Request{
		Version: Version,
		Surface: SurfaceMacFinder,
		Command: "archive.open",
		Paths:   []string{"/Users/alice/archive.7z"},
	}
}

func encodeRaw(t *testing.T, payload string) string {
	t.Helper()
	return base64.RawURLEncoding.EncodeToString([]byte(payload))
}

func TestAllowlistMatchesCommandRegistry(t *testing.T) {
	specs := Commands()
	if len(specs) != 20 {
		t.Fatalf("shell command count = %d, want 20", len(specs))
	}
	seen := map[string]bool{}
	legacy := 0
	for i, spec := range specs {
		if spec.ID == "" || strings.TrimSpace(spec.ID) != spec.ID {
			t.Fatalf("spec %d has invalid ID %q", i, spec.ID)
		}
		if seen[spec.ID] {
			t.Fatalf("duplicate shell command ID %q", spec.ID)
		}
		seen[spec.ID] = true
		if _, ok := command.DefaultRegistry().Entry(command.ID(spec.ID)); !ok {
			t.Fatalf("shell command %q is not in the command registry", spec.ID)
		}
		if spec.LegacyOnly {
			legacy++
		}
		if specID := command.ID(spec.ID); specID != "archive.openWith" && spec.Params != ParamsNone {
			t.Fatalf("non-openWith command %q has params kind %d", spec.ID, spec.Params)
		}
		if spec.ID == "archive.openWith" && spec.Params != ParamsOpenType {
			t.Fatalf("archive.openWith params kind = %d, want ParamsOpenType", spec.Params)
		}
	}
	if legacy != 3 {
		t.Fatalf("legacy-only command count = %d, want 3", legacy)
	}
	wantLegacy := map[string]bool{
		"archive.openWith":          true,
		"archive.hash.sha256ToFile": true,
		"archive.test.checksum":     true,
	}
	for _, spec := range specs {
		if wantLegacy[spec.ID] != spec.LegacyOnly {
			t.Fatalf("command %q LegacyOnly = %v, want %v", spec.ID, spec.LegacyOnly, wantLegacy[spec.ID])
		}
	}
	ids := CommandIDs()
	if !reflect.DeepEqual(ids, []string{
		"archive.open", "archive.test", "archive.extract", "archive.extract.here",
		"archive.extract.smart", "archive.extract.to", "archive.create", "archive.create.7z",
		"archive.create.zip", "archive.create.andShare", "archive.create.7z.andShare",
		"archive.create.zip.andShare", "archive.hash.crc32", "archive.hash.crc64",
		"archive.hash.sha1", "archive.hash.sha256", "archive.hash.all", "archive.openWith",
		"archive.hash.sha256ToFile", "archive.test.checksum",
	}) {
		t.Fatalf("CommandIDs order changed: %v", ids)
	}
	// Returned metadata is a copy.
	specs[0].ID = "tampered"
	if Commands()[0].ID != "archive.open" {
		t.Fatal("Commands returned shared storage")
	}
	ids[0] = "tampered"
	if CommandIDs()[0] != "archive.open" {
		t.Fatal("CommandIDs returned shared storage")
	}
	for _, id := range CommandIDs() {
		if !IsShellCommand(id) {
			t.Fatalf("IsShellCommand(%q) = false", id)
		}
	}
	for _, id := range []string{"", "archive.present", "file.delete", "archive.open ", "archive.create.7z.andShare.extra", "TOPSECRET"} {
		if IsShellCommand(id) {
			t.Fatalf("IsShellCommand(%q) = true", id)
		}
	}
	open := OpenTypes()
	catalog := archive.OpenTypes()
	wantOpen := make([]string, len(catalog))
	for i, ot := range catalog {
		wantOpen[i] = ot.Value
	}
	if len(catalog) != 8 {
		t.Fatalf("archive open type count = %d, want 8", len(catalog))
	}
	if !reflect.DeepEqual(open, wantOpen) {
		t.Fatalf("OpenTypes = %v, want archive catalog values %v", open, wantOpen)
	}
	for _, value := range open {
		if !openTypeAllowed(value) {
			t.Fatalf("openTypeAllowed(%q) = false", value)
		}
	}
	if openTypeAllowed("TOPSECRET") {
		t.Fatal("openTypeAllowed accepted an unknown type")
	}
	open[0] = "tampered"
	if OpenTypes()[0] != "" {
		t.Fatal("OpenTypes returned shared storage")
	}
}

func TestCodecConstruction(t *testing.T) {
	if _, err := NewCodec(); !errors.Is(err, ErrInvalidSurface) {
		t.Fatalf("NewCodec() error = %v, want ErrInvalidSurface", err)
	}
	if _, err := NewCodec(Surface("win11")); !errors.Is(err, ErrInvalidSurface) {
		t.Fatalf("NewCodec(invalid) error = %v, want ErrInvalidSurface", err)
	}
	if _, err := NewCodec(SurfaceMacFinder, SurfaceMacFinder); !errors.Is(err, ErrInvalidSurface) {
		t.Fatalf("NewCodec(duplicate) error = %v, want ErrInvalidSurface", err)
	}
	var nilCodec *Codec
	if _, err := nilCodec.Encode(validMacReq()); !errors.Is(err, ErrInvalidSurface) {
		t.Fatalf("nil codec Encode error = %v", err)
	}
	if _, err := nilCodec.Decode("AAAA"); !errors.Is(err, ErrInvalidSurface) {
		t.Fatalf("nil codec Decode error = %v", err)
	}
	c, err := NewCodec(SurfaceMacFinder)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Encode(validWindowsReq()); !errors.Is(err, ErrInvalidSurface) {
		t.Fatalf("wrong surface encode error = %v", err)
	}
	token, err := DefaultCodec().Encode(validWindowsReq())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Decode(token); !errors.Is(err, ErrInvalidSurface) {
		t.Fatalf("wrong surface decode error = %v, want ErrInvalidSurface", err)
	}
}

func TestRoundTripAllCommandsSurfaces(t *testing.T) {
	codec := DefaultCodec()
	for _, surface := range allSurfaces {
		p := "/Users/alice/a.7z"
		if surface != SurfaceMacFinder {
			p = "C:\\Users\\alice\\a.7z"
		}
		for _, spec := range Commands() {
			req := Request{Version: Version, Surface: surface, Command: spec.ID, Paths: []string{p}}
			if spec.ID == "archive.openWith" {
				req.Params = &Params{OpenType: "#:e"}
			}
			if spec.ID == "archive.extract" {
				if surface == SurfaceMacFinder {
					req.CWD = "/Users/alice"
				} else {
					req.CWD = "C:\\Users\\alice"
				}
			}
			token, err := codec.Encode(req)
			if err != nil {
				t.Fatalf("Encode(%s, %s): %v", surface, spec.ID, err)
			}
			if len(token) > MaxTokenASCII {
				t.Fatalf("token too long: %d", len(token))
			}
			for i := 0; i < len(token); i++ {
				c := token[i]
				if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_') {
					t.Fatalf("token has non-base64url byte %q", c)
				}
			}
			got, err := codec.Decode(token)
			if err != nil {
				t.Fatalf("Decode(%s, %s): %v", surface, spec.ID, err)
			}
			if !reflect.DeepEqual(got, req) {
				t.Fatalf("round trip mismatch\n got: %#v\nwant: %#v", got, req)
			}
		}
	}
	// openWith allows absent params and an empty openType object.
	for _, req := range []Request{
		{Version: Version, Surface: SurfaceWin10Legacy, Command: "archive.openWith", Paths: []string{"C:\\a.7z"}},
		{Version: Version, Surface: SurfaceWin10Legacy, Command: "archive.openWith", Paths: []string{"C:\\a.7z"}, Params: &Params{}},
		{Version: Version, Surface: SurfaceWin10Legacy, Command: "archive.openWith", Paths: []string{"C:\\a.7z"}, Params: &Params{OpenType: ""}},
	} {
		token, err := codec.Encode(req)
		if err != nil {
			t.Fatalf("openWith encode: %v", err)
		}
		if _, err := codec.Decode(token); err != nil {
			t.Fatalf("openWith decode: %v", err)
		}
	}
}

func TestWindowsPathPolicy(t *testing.T) {
	good := []string{
		"C:\\",
		"C:\\Users\\alice\\a.7z",
		"c:\\Users\\alice\\a.7z",
		"Z:\\a b\\c d.tar.gz",
		"\\\\server\\share",
		"\\\\server\\share\\dir\\a.7z",
		"\\\\?\\C:\\Users\\alice\\very\\long\\name.7z",
		"\\\\?\\UNC\\server\\share\\a.7z",
		"C:\\Users\\代\\文件.7z",
	}
	for _, p := range good {
		req := Request{Version: Version, Surface: SurfaceWin10Legacy, Command: "archive.open", Paths: []string{p}}
		token, err := DefaultCodec().Encode(req)
		if err != nil {
			t.Fatalf("good Windows path %q rejected: %v", p, err)
		}
		if _, err := DefaultCodec().Decode(token); err != nil {
			t.Fatalf("good Windows path %q decode: %v", p, err)
		}
	}
	bad := []string{
		"",
		"C:foo",
		"\\foo",
		"/foo",
		"C:/Users/alice/a.7z",
		"C:\\foo\\",
		"C:\\\\foo",
		"C:\\foo\\..\\bar",
		"C:\\foo\\.\\bar",
		"C:\\foo:stream",
		"C:\\CON",
		"C:\\foo\\NUL.txt",
		"C:\\foo\\bar ",
		"C:\\foo\\bar.",
		"\\\\.\\pipe\\x",
		"\\\\",
		"\\\\server",
		"\\\\server\\",
		"\\\\?\\Volume{abc}\\a",
		"\\\\?\\C:",
		"relative\\path",
		"C:\\bad<name",
		"C:\\bad\x01name",
		"C:\\a\x00b",
	}
	for _, p := range bad {
		_, err := DefaultCodec().Encode(Request{Version: Version, Surface: SurfaceWin10Legacy, Command: "archive.open", Paths: []string{p}})
		if !errors.Is(err, ErrInvalidPath) {
			t.Fatalf("bad Windows path %q error = %v, want ErrInvalidPath", p, err)
		}
		if err != nil && strings.Contains(err.Error(), p) && p != "" {
			t.Fatalf("error leaks path %q: %v", p, err)
		}
	}
}

func TestMacPathPolicy(t *testing.T) {
	good := []string{
		"/",
		"/Users/alice/a.7z",
		"/Volumes/外接盘/a b.7z",
		"/tmp/a:b",
		"/tmp/.hidden",
	}
	for _, p := range good {
		req := Request{Version: Version, Surface: SurfaceMacFinder, Command: "archive.open", Paths: []string{p}}
		token, err := DefaultCodec().Encode(req)
		if err != nil {
			t.Fatalf("good mac path %q rejected: %v", p, err)
		}
		if _, err := DefaultCodec().Decode(token); err != nil {
			t.Fatalf("good mac path %q decode: %v", p, err)
		}
	}
	bad := []string{
		"",
		"relative/a",
		"//Users/a",
		"/Users/a/",
		"/Users/a//b",
		"/Users/a/./b",
		"/Users/a/../b",
		"/Users/a\\b",
		"/Users/a\nb",
		"/Users/a\x00b",
	}
	for _, p := range bad {
		_, err := DefaultCodec().Encode(Request{Version: Version, Surface: SurfaceMacFinder, Command: "archive.open", Paths: []string{p}})
		if !errors.Is(err, ErrInvalidPath) {
			t.Fatalf("bad mac path %q error = %v, want ErrInvalidPath", p, err)
		}
	}
}

func TestEncodeValidationLimits(t *testing.T) {
	base := validMacReq()
	longPath := "/" + strings.Repeat("a", MaxPathBytes-1)
	if len(longPath) != MaxPathBytes {
		t.Fatalf("longPath len = %d", len(longPath))
	}
	maxReq := base
	maxReq.Paths = []string{longPath}
	if _, err := DefaultCodec().Encode(maxReq); err != nil {
		t.Fatalf("path at limit rejected: %v", err)
	}
	tooLong := base
	tooLong.Paths = []string{longPath + "a"}
	if _, err := DefaultCodec().Encode(tooLong); !errors.Is(err, ErrPathTooLong) {
		t.Fatalf("long path error = %v, want ErrPathTooLong", err)
	}
	// 512 short unique paths are accepted; the 513th is rejected.
	many := base
	many.Paths = nil
	for i := 1; i <= MaxPaths; i++ {
		many.Paths = append(many.Paths, "/p"+strconv.Itoa(i))
	}
	if _, err := DefaultCodec().Encode(many); err != nil {
		t.Fatalf("512 paths rejected: %v", err)
	}
	tooMany := many
	tooMany.Paths = append(append([]string(nil), many.Paths...), "/p-extra")
	if _, err := DefaultCodec().Encode(tooMany); !errors.Is(err, ErrTooManyPaths) {
		t.Fatalf("513 paths error = %v, want ErrTooManyPaths", err)
	}
	// Combined path bytes over the limit.
	total := base
	for i := 0; i < 5; i++ {
		total.Paths = append(total.Paths, "/"+string(rune('a'+i))+strings.Repeat("b", 3499))
	}
	if _, err := DefaultCodec().Encode(total); !errors.Is(err, ErrPathsTooLarge) {
		t.Fatalf("combined limit error = %v, want ErrPathsTooLarge", err)
	}
	// Payload over the decoded budget: 4 paths near 4 KiB plus a 4 KiB cwd.
	big := base
	big.CWD = longPath
	for i := 0; i < 4; i++ {
		big.Paths = append(big.Paths, "/"+string(rune('a'+i))+strings.Repeat("c", 3998))
	}
	if _, err := DefaultCodec().Encode(big); !errors.Is(err, ErrPayloadTooLarge) {
		t.Fatalf("payload limit error = %v, want ErrPayloadTooLarge", err)
	}
	// Token ASCII limit.
	_, err := DefaultCodec().Decode(strings.Repeat("A", MaxTokenASCII+1))
	if !errors.Is(err, ErrTokenTooLarge) {
		t.Fatalf("token limit error = %v, want ErrTokenTooLarge", err)
	}
	// Duplicate paths, exact and Windows case-insensitive.
	dup := Request{Version: Version, Surface: SurfaceMacFinder, Command: "archive.open", Paths: []string{"/a", "/a"}}
	if _, err := DefaultCodec().Encode(dup); !errors.Is(err, ErrDuplicatePath) {
		t.Fatalf("duplicate error = %v, want ErrDuplicatePath", err)
	}
	wdup := Request{Version: Version, Surface: SurfaceWin10Legacy, Command: "archive.open", Paths: []string{"C:\\A", "c:\\a"}}
	if _, err := DefaultCodec().Encode(wdup); !errors.Is(err, ErrDuplicatePath) {
		t.Fatalf("windows duplicate error = %v, want ErrDuplicatePath", err)
	}
	macCase := Request{Version: Version, Surface: SurfaceMacFinder, Command: "archive.open", Paths: []string{"/A", "/a"}}
	if _, err := DefaultCodec().Encode(macCase); err != nil {
		t.Fatalf("mac case-distinct paths rejected: %v", err)
	}
}

func TestEncodeParamsAndVersionValidation(t *testing.T) {
	base := validMacReq()
	bad := []struct {
		name string
		req  Request
		want error
	}{
		{"version zero", func() Request { r := base; r.Version = 0; return r }(), ErrUnsupportedVersion},
		{"version two", func() Request { r := base; r.Version = 2; return r }(), ErrUnsupportedVersion},
		{"bad surface", func() Request { r := base; r.Surface = "win11"; return r }(), ErrInvalidSurface},
		{"unknown command", func() Request { r := base; r.Command = "archive.nope"; return r }(), ErrUnknownCommand},
		{"empty command", func() Request { r := base; r.Command = ""; return r }(), ErrUnknownCommand},
		{"params on non-openWith", func() Request { r := base; r.Params = &Params{}; return r }(), ErrInvalidParams},
		{"params null-ish", func() Request { r := base; r.Params = &Params{OpenType: "rar2"}; return r }(), ErrInvalidParams},
		{"no paths", func() Request { r := base; r.Paths = nil; return r }(), ErrInvalidPath},
		{"empty path", func() Request { r := base; r.Paths = []string{""}; return r }(), ErrInvalidPath},
	}
	for _, tc := range bad {
		if _, err := DefaultCodec().Encode(tc.req); !errors.Is(err, tc.want) {
			t.Fatalf("%s: error = %v, want %v", tc.name, err, tc.want)
		}
	}
	for _, openType := range OpenTypes() {
		req := Request{Version: Version, Surface: SurfaceWin10Legacy, Command: "archive.openWith", Paths: []string{"C:\\a.7z"}, Params: &Params{OpenType: openType}}
		if _, err := DefaultCodec().Encode(req); err != nil {
			t.Fatalf("openType %q rejected: %v", openType, err)
		}
	}
	// CWD is validated when present.
	badCWD := base
	badCWD.CWD = "relative"
	if _, err := DefaultCodec().Encode(badCWD); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("invalid cwd error = %v, want ErrInvalidPath", err)
	}
}

func TestDecodeMalformedTokens(t *testing.T) {
	valid := func() string {
		tok, err := DefaultCodec().Encode(validMacReq())
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}()
	// Non-canonical trailing bits: find a different final base64url character
	// that Go's raw decoder still maps to the same bytes.
	payload, _ := base64.RawURLEncoding.DecodeString(valid)
	alphabet := "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	for i := 0; i < len(alphabet); i++ {
		cand := valid[:len(valid)-1] + string(alphabet[i])
		if cand == valid {
			continue
		}
		dec, err := base64.RawURLEncoding.DecodeString(cand)
		if err == nil && bytes.Equal(dec, payload) {
			if _, err := DefaultCodec().Decode(cand); !errors.Is(err, ErrInvalidToken) {
				t.Fatalf("non-canonical trailing bits accepted: err=%v", err)
			}
			break
		}
	}
	// '=' padding, '+' and '/' are not base64url.
	for _, tok := range []string{valid + "=", "+" + valid, "/" + valid, valid[:4] + " " + valid[4:], valid[:4] + "\n" + valid[4:], valid[:4] + "????" + valid[4:], "é" + valid} {
		if _, err := DefaultCodec().Decode(tok); !errors.Is(err, ErrInvalidToken) {
			t.Fatalf("token %q error = %v, want ErrInvalidToken", tok[:min(len(tok), 12)], err)
		}
	}
	if _, err := DefaultCodec().Decode("A"); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("length mod 4 == 1 error = %v, want ErrInvalidToken", err)
	}
	if _, err := DefaultCodec().Decode(""); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("empty token error = %v, want ErrInvalidToken", err)
	}
	if _, err := DefaultCodec().Decode(strings.Repeat("A", MaxTokenASCII+1)); !errors.Is(err, ErrTokenTooLarge) {
		t.Fatalf("long token error = %v, want ErrTokenTooLarge", err)
	}
}

func TestDecodeStrictSchema(t *testing.T) {
	winPathJSON := "C:\\\\Users\\\\alice\\\\a.7z"
	good := "{\"v\":1,\"surface\":\"win10.legacy\",\"command\":\"archive.open\",\"paths\":[\"" + winPathJSON + "\"]}"
	// Sanity check: the base payload decodes.
	if _, err := DefaultCodec().Decode(encodeRaw(t, good)); err != nil {
		t.Fatalf("base payload rejected: %v", err)
	}
	goodMac := "{\"v\":1,\"surface\":\"mac.finder\",\"command\":\"archive.open\",\"paths\":[\"/a\"]}"
	if _, err := DefaultCodec().Decode(encodeRaw(t, goodMac)); err != nil {
		t.Fatalf("base mac payload rejected: %v", err)
	}
	cases := []struct {
		name    string
		payload string
		want    error
	}{
		{"not utf8", "{\"v\":1,\"surface\":\"mac.finder\",\"command\":\"archive.open\",\"paths\":[\"/\xff\"]}", ErrMalformedJSON},
		{"not object", "[]", ErrInvalidRequest},
		{"null", "null", ErrInvalidRequest},
		{"truncated", "{\"v\":1,", ErrMalformedJSON},
		{"trailing data", good + "{}", ErrMalformedJSON},
		{"trailing garbage", good + "x", ErrMalformedJSON},
		{"unknown field", "{\"v\":1,\"surface\":\"mac.finder\",\"command\":\"archive.open\",\"paths\":[\"/a\"],\"url\":\"x\"}", ErrUnknownField},
		{"password field", "{\"v\":1,\"surface\":\"mac.finder\",\"command\":\"archive.open\",\"paths\":[\"/a\"],\"password\":\"TOPSECRET\"}", ErrUnknownField},
		{"missing v", "{\"surface\":\"mac.finder\",\"command\":\"archive.open\",\"paths\":[\"/a\"]}", ErrMissingField},
		{"missing surface", "{\"v\":1,\"command\":\"archive.open\",\"paths\":[\"/a\"]}", ErrMissingField},
		{"missing command", "{\"v\":1,\"surface\":\"mac.finder\",\"paths\":[\"/a\"]}", ErrMissingField},
		{"missing paths", "{\"v\":1,\"surface\":\"mac.finder\",\"command\":\"archive.open\"}", ErrMissingField},
		{"duplicate v", "{\"v\":1,\"v\":1,\"surface\":\"mac.finder\",\"command\":\"archive.open\",\"paths\":[\"/a\"]}", ErrDuplicateField},
		{"duplicate paths", "{\"v\":1,\"surface\":\"mac.finder\",\"command\":\"archive.open\",\"paths\":[\"/a\"],\"paths\":[\"/b\"]}", ErrDuplicateField},
		{"v string", "{\"v\":\"1\",\"surface\":\"mac.finder\",\"command\":\"archive.open\",\"paths\":[\"/a\"]}", ErrInvalidRequest},
		{"v float", "{\"v\":1.0,\"surface\":\"mac.finder\",\"command\":\"archive.open\",\"paths\":[\"/a\"]}", ErrInvalidRequest},
		{"v bool", "{\"v\":true,\"surface\":\"mac.finder\",\"command\":\"archive.open\",\"paths\":[\"/a\"]}", ErrInvalidRequest},
		{"v two", "{\"v\":2,\"surface\":\"mac.finder\",\"command\":\"archive.open\",\"paths\":[\"/a\"]}", ErrUnsupportedVersion},
		{"surface number", "{\"v\":1,\"surface\":3,\"command\":\"archive.open\",\"paths\":[\"/a\"]}", ErrInvalidRequest},
		{"bad surface", "{\"v\":1,\"surface\":\"mac.other\",\"command\":\"archive.open\",\"paths\":[\"/a\"]}", ErrInvalidSurface},
		{"command number", "{\"v\":1,\"surface\":\"mac.finder\",\"command\":1,\"paths\":[\"/a\"]}", ErrInvalidRequest},
		{"command unknown", "{\"v\":1,\"surface\":\"mac.finder\",\"command\":\"TOPSECRET\",\"paths\":[\"/a\"]}", ErrUnknownCommand},
		{"paths string", "{\"v\":1,\"surface\":\"mac.finder\",\"command\":\"archive.open\",\"paths\":\"/a\"}", ErrInvalidRequest},
		{"paths null", "{\"v\":1,\"surface\":\"mac.finder\",\"command\":\"archive.open\",\"paths\":null}", ErrInvalidRequest},
		{"paths null item", "{\"v\":1,\"surface\":\"mac.finder\",\"command\":\"archive.open\",\"paths\":[null]}", ErrInvalidRequest},
		{"paths number item", "{\"v\":1,\"surface\":\"mac.finder\",\"command\":\"archive.open\",\"paths\":[3]}", ErrInvalidRequest},
		{"paths empty", "{\"v\":1,\"surface\":\"mac.finder\",\"command\":\"archive.open\",\"paths\":[]}", ErrInvalidPath},
		{"paths relative", "{\"v\":1,\"surface\":\"mac.finder\",\"command\":\"archive.open\",\"paths\":[\"a\"]}", ErrInvalidPath},
		{"cwd empty", "{\"v\":1,\"surface\":\"mac.finder\",\"command\":\"archive.open\",\"paths\":[\"/a\"],\"cwd\":\"\"}", ErrInvalidPath},
		{"cwd number", "{\"v\":1,\"surface\":\"mac.finder\",\"command\":\"archive.open\",\"paths\":[\"/a\"],\"cwd\":2}", ErrInvalidRequest},
		{"cwd relative", "{\"v\":1,\"surface\":\"mac.finder\",\"command\":\"archive.open\",\"paths\":[\"/a\"],\"cwd\":\"b\"}", ErrInvalidPath},
		{"params on open", "{\"v\":1,\"surface\":\"mac.finder\",\"command\":\"archive.open\",\"paths\":[\"/a\"],\"params\":{}}", ErrInvalidParams},
		{"params null", "{\"v\":1,\"surface\":\"mac.finder\",\"command\":\"archive.openWith\",\"paths\":[\"/a\"],\"params\":null}", ErrInvalidParams},
		{"params array", "{\"v\":1,\"surface\":\"mac.finder\",\"command\":\"archive.openWith\",\"paths\":[\"/a\"],\"params\":[]}", ErrInvalidParams},
		{"params string", "{\"v\":1,\"surface\":\"mac.finder\",\"command\":\"archive.openWith\",\"paths\":[\"/a\"],\"params\":\"x\"}", ErrInvalidParams},
		{"params unknown", "{\"v\":1,\"surface\":\"mac.finder\",\"command\":\"archive.openWith\",\"paths\":[\"/a\"],\"params\":{\"password\":\"TOPSECRET\"}}", ErrUnknownField},
		{"params duplicate", "{\"v\":1,\"surface\":\"mac.finder\",\"command\":\"archive.openWith\",\"paths\":[\"/a\"],\"params\":{\"openType\":\"7z\",\"openType\":\"zip\"}}", ErrDuplicateField},
		{"params openType number", "{\"v\":1,\"surface\":\"mac.finder\",\"command\":\"archive.openWith\",\"paths\":[\"/a\"],\"params\":{\"openType\":7}}", ErrInvalidRequest},
		{"params bad openType", "{\"v\":1,\"surface\":\"mac.finder\",\"command\":\"archive.openWith\",\"paths\":[\"/a\"],\"params\":{\"openType\":\"rar2\"}}", ErrInvalidParams},
		{"params openType ok", "{\"v\":1,\"surface\":\"mac.finder\",\"command\":\"archive.openWith\",\"paths\":[\"/a\"],\"params\":{\"openType\":\"7z\"}}", nil},
		{"params empty ok", "{\"v\":1,\"surface\":\"mac.finder\",\"command\":\"archive.openWith\",\"paths\":[\"/a\"],\"params\":{}}", nil},
		{"legacy open type", "{\"v\":1,\"surface\":\"win11.modern\",\"command\":\"archive.openWith\",\"paths\":[\"C:\\\\a\"],\"params\":{\"openType\":\"#:e\"}}", nil},
		{"windows duplicate path", "{\"v\":1,\"surface\":\"win10.legacy\",\"command\":\"archive.open\",\"paths\":[\"C:\\\\A\",\"c:\\\\a\"]}", ErrDuplicatePath},
		{"paths not array closing", "{\"v\":1,\"surface\":\"mac.finder\",\"command\":\"archive.open\",\"paths\":[\"/a\"}", ErrMalformedJSON},
	}
	for _, tc := range cases {
		_, err := DefaultCodec().Decode(encodeRaw(t, tc.payload))
		if tc.want == nil {
			if err != nil {
				t.Fatalf("%s: unexpected error %v", tc.name, err)
			}
			continue
		}
		if !errors.Is(err, tc.want) {
			t.Fatalf("%s: error = %v, want %v", tc.name, err, tc.want)
		}
		if strings.Contains(err.Error(), "TOPSECRET") {
			t.Fatalf("%s: error leaks user value: %v", tc.name, err)
		}
	}
}

func TestDecodePathCountAndSizeThroughPayload(t *testing.T) {
	codec := DefaultCodec()
	// 513 unique short paths encoded through json.Marshal then token.
	req := Request{Version: Version, Surface: SurfaceMacFinder, Command: "archive.open"}
	for i := 0; i <= MaxPaths; i++ {
		req.Paths = append(req.Paths, "/p"+strconv.Itoa(i))
	}
	payload, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	_, err = codec.Decode(base64.RawURLEncoding.EncodeToString(payload))
	if !errors.Is(err, ErrTooManyPaths) {
		t.Fatalf("513 paths decode error = %v, want ErrTooManyPaths", err)
	}
	// Decimal/float formatting of v is rejected; valid UTF-8 with BOM is not JSON.
	if _, err := codec.Decode(encodeRaw(t, "\ufeff{\"v\":1,\"surface\":\"mac.finder\",\"command\":\"archive.open\",\"paths\":[\"/a\"]}")); !errors.Is(err, ErrMalformedJSON) {
		t.Fatalf("BOM error = %v, want ErrMalformedJSON", err)
	}
	if !utf8.ValidString("ok") {
		t.Fatal("unreachable")
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func TestNonNFCPathRejectedEncodeDecode(t *testing.T) {
	nfcMac := "/tmp/caf\u00e9"
	nfdMac := "/tmp/cafe\u0301"
	nfcWin := "C:\\tmp\\caf\u00e9"
	nfdWin := "C:\\tmp\\cafe\u0301"
	if !norm.NFC.IsNormalString(nfcMac) || !norm.NFC.IsNormalString(nfcWin) {
		t.Fatal("precomposed test paths must be NFC")
	}
	if norm.NFC.IsNormalString(nfdMac) || norm.NFC.IsNormalString(nfdWin) {
		t.Fatal("decomposed test paths must not be NFC")
	}
	if norm.NFC.String(nfdMac) != nfcMac || norm.NFC.String(nfdWin) != nfcWin {
		t.Fatal("decomposed test paths must normalize to the precomposed pair")
	}
	cases := []struct {
		name    string
		surface Surface
		paths   []string
		cwd     string
	}{
		{"mac nfd path", SurfaceMacFinder, []string{nfdMac}, ""},
		{"win10 nfd path", SurfaceWin10Legacy, []string{nfdWin}, ""},
		{"win11 nfd path", SurfaceWin11Modern, []string{nfdWin}, ""},
		{"mac nfd cwd", SurfaceMacFinder, []string{nfcMac}, nfdMac},
		{"win11 nfd cwd", SurfaceWin11Modern, []string{nfcWin}, nfdWin},
		{"mac mixed nfc nfd", SurfaceMacFinder, []string{nfcMac, nfdMac}, ""},
		{"win10 mixed nfd nfc", SurfaceWin10Legacy, []string{nfdWin, nfcWin}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := Request{Version: Version, Surface: tc.surface, Command: "archive.open", Paths: tc.paths, CWD: tc.cwd}
			codec := DefaultCodec()
			_, encErr := codec.Encode(req)
			if encErr == nil {
				t.Errorf("Encode accepted non-NFC path")
			} else {
				if !errors.Is(encErr, ErrInvalidPath) {
					t.Errorf("Encode error = %v, want ErrInvalidPath", encErr)
				}
				if !errors.Is(encErr, ErrNonNFCPath) {
					t.Errorf("Encode error = %v, want ErrNonNFCPath", encErr)
				}
				if errors.Is(encErr, ErrDuplicatePath) {
					t.Errorf("Encode reported non-NFC path as duplicate: %v", encErr)
				}
				if strings.Contains(encErr.Error(), nfdMac) || strings.Contains(encErr.Error(), nfdWin) {
					t.Errorf("Encode error leaks a rejected path: %v", encErr)
				}
			}
			payload, err := json.Marshal(req)
			if err != nil {
				t.Fatal(err)
			}
			token := encodeRaw(t, string(payload))
			_, decErr := codec.Decode(token)
			if decErr == nil {
				t.Errorf("Decode accepted non-NFC token")
			} else {
				if !errors.Is(decErr, ErrInvalidPath) {
					t.Errorf("Decode error = %v, want ErrInvalidPath", decErr)
				}
				if !errors.Is(decErr, ErrNonNFCPath) {
					t.Errorf("Decode error = %v, want ErrNonNFCPath", decErr)
				}
				if errors.Is(decErr, ErrDuplicatePath) {
					t.Errorf("Decode reported non-NFC path as duplicate: %v", decErr)
				}
				if strings.Contains(decErr.Error(), nfdMac) || strings.Contains(decErr.Error(), nfdWin) || strings.Contains(decErr.Error(), token) {
					t.Errorf("Decode error echoes rejected path or token: %v", decErr)
				}
			}
		})
	}
}

func TestNFCPathContractPreservesCanonicalBytes(t *testing.T) {
	cases := []struct {
		name    string
		surface Surface
		path    string
	}{
		{"mac precomposed", SurfaceMacFinder, "/tmp/caf\u00e9"},
		{"mac nfc combining mark", SurfaceMacFinder, "/tmp/q\u0307"},
		{"win10 precomposed", SurfaceWin10Legacy, "C:\\tmp\\caf\u00e9"},
		{"win11 nfc combining mark", SurfaceWin11Modern, "C:\\tmp\\q\u0307"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if !norm.NFC.IsNormalString(tc.path) {
				t.Fatalf("test path %q is not NFC", tc.path)
			}
			req := Request{Version: Version, Surface: tc.surface, Command: "archive.open", Paths: []string{tc.path}}
			token, err := DefaultCodec().Encode(req)
			if err != nil {
				t.Fatalf("Encode rejected NFC path: %v", err)
			}
			payload, err := base64.RawURLEncoding.DecodeString(token)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(tc.path, "\\") && !bytes.Contains(payload, []byte(tc.path)) {
				t.Fatalf("token payload did not preserve the original NFC bytes")
			}
			got, err := DefaultCodec().Decode(token)
			if err != nil {
				t.Fatalf("Decode rejected NFC path: %v", err)
			}
			if got.Paths[0] != tc.path {
				t.Fatalf("decoded path = %q, want original bytes %q", got.Paths[0], tc.path)
			}
		})
	}
	// All three surfaces and all 20 allowlisted commands keep working with an
	// NFC path; the existing duplicate and case rules remain intact.
	for _, surface := range allSurfaces {
		path := "/tmp/caf\u00e9"
		if surface != SurfaceMacFinder {
			path = "C:\\tmp\\caf\u00e9"
		}
		for _, spec := range Commands() {
			req := Request{Version: Version, Surface: surface, Command: spec.ID, Paths: []string{path}}
			if spec.ID == "archive.openWith" {
				req.Params = &Params{OpenType: "#:e"}
			}
			token, err := DefaultCodec().Encode(req)
			if err != nil {
				t.Fatalf("Encode(%s, %s) NFC path: %v", surface, spec.ID, err)
			}
			got, err := DefaultCodec().Decode(token)
			if err != nil {
				t.Fatalf("Decode(%s, %s) NFC path: %v", surface, spec.ID, err)
			}
			if !reflect.DeepEqual(got, req) {
				t.Fatalf("NFC round trip mismatch for %s/%s", surface, spec.ID)
			}
		}
	}
}

func TestNonNFCPathRejectedViaJSONEscapes(t *testing.T) {
	// JSON escapes decode to the same combining sequence; validation must run
	// after decoding, not only on literal UTF-8 bytes in the payload.
	raw := "{\"v\":1,\"surface\":\"mac.finder\",\"command\":\"archive.open\",\"paths\":[\"/tmp/cafe\\u0301\"]}"
	if _, err := DefaultCodec().Decode(encodeRaw(t, raw)); !errors.Is(err, ErrNonNFCPath) {
		t.Fatalf("escaped NFD decode error = %v, want ErrNonNFCPath", err)
	}
	rawWin := "{\"v\":1,\"surface\":\"win11.modern\",\"command\":\"archive.open\",\"paths\":[\"C:\\\\tmp\\\\cafe\\u0301\"]}"
	if _, err := DefaultCodec().Decode(encodeRaw(t, rawWin)); !errors.Is(err, ErrNonNFCPath) {
		t.Fatalf("escaped Windows NFD decode error = %v, want ErrNonNFCPath", err)
	}
}
