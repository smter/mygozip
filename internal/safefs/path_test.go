package safefs

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestParseRelativePathValid(t *testing.T) {
	cases := map[string]string{
		"a":            "a",
		"a/b":          "a/b",
		"a\\b":         "a/b",
		"a/b/c.txt":    "a/b/c.txt",
		".hidden":      ".hidden",
		"A/.hidden":    "A/.hidden",
		"目录/文件.txt":    "目录/文件.txt",
		"space name/x": "space name/x",
		"console":      "console",
		"COM10":        "COM10",
		"LPT10.log":    "LPT10.log",
		".gitignore":   ".gitignore",
		"x..y/z":       "x..y/z",
	}
	for input, want := range cases {
		p, err := ParseRelativePath(input)
		if err != nil {
			t.Fatalf("ParseRelativePath(%q) error: %v", input, err)
		}
		if got := p.String(); got != want {
			t.Fatalf("ParseRelativePath(%q) = %q, want %q", input, got, want)
		}
		if err := p.validate(); err != nil {
			t.Fatalf("parsed path %q failed validate: %v", p.String(), err)
		}
	}
}

func TestParseRelativePathRejects(t *testing.T) {
	cases := []string{
		"",
		"/absolute",
		"\\absolute",
		"a/",
		"a//b",
		"a/./b",
		"a/../b",
		"../escape",
		"..",
		".",
		"a\\..\\b",
		"C:/windows",
		"C:\\windows",
		"//server/share",
		"\\\\server\\share",
		"a:b",
		"a/b:c",
		"CON",
		"con.txt",
		"NUL",
		"nul.log",
		"COM1",
		"com9.log",
		"LPT1",
		"AUX",
		"PRN",
		"COM0",
		"aux ",
		"test.",
		"test ",
		"CON .txt",
		"a\x00b",
		"a\x1fb",
		"a\x7fb",
		"bad\xffpath",
	}
	for _, input := range cases {
		if _, err := ParseRelativePath(input); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("ParseRelativePath(%q) error = %v, want ErrInvalidPath", input, err)
		}
	}
}

func TestForgedRelativePathRejected(t *testing.T) {
	forged := RelativePath{raw: "../escape"}
	if err := forged.validate(); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("forged path validate error = %v, want ErrInvalidPath", err)
	}
	err := ValidateOutputMapping([]OutputMappingFile{{Path: forged, Kind: OutputFile}})
	if !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("forged mapping error = %v, want ErrInvalidPath", err)
	}
	alt := RelativePath{raw: "a\\b"}
	if err := alt.validate(); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("non-canonical forged path error = %v, want ErrInvalidPath", err)
	}
}

func TestFileIdentityJSONRoundTrip(t *testing.T) {
	id := FileIdentity{Volume: 0x123456789abcdef0, ID: [16]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}}
	text := id.String()
	if !strings.HasPrefix(text, "v1:") || len(text) != len("v1:")+16+1+32 {
		t.Fatalf("unexpected identity text %q", text)
	}
	data, err := json.Marshal(id)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "\""+text+"\"" {
		t.Fatalf("json = %s, want quoted %q", data, text)
	}
	var got FileIdentity
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got != id {
		t.Fatalf("round trip = %v, want %v", got, id)
	}
	parsed, err := ParseFileIdentity(text)
	if err != nil || parsed != id {
		t.Fatalf("ParseFileIdentity = %v, %v; want %v", parsed, err, id)
	}
	for _, bad := range []string{"", "v1:00:00", "v2:0000000000000000:00000000000000000000000000000000", "v1:zzzzzzzzzzzzzzzz:00000000000000000000000000000000"} {
		if _, err := ParseFileIdentity(bad); !errors.Is(err, ErrInvalidIdentity) {
			t.Errorf("ParseFileIdentity(%q) error = %v, want ErrInvalidIdentity", bad, err)
		}
	}
	var badID FileIdentity
	if err := json.Unmarshal([]byte("\"nope\""), &badID); !errors.Is(err, ErrInvalidIdentity) {
		t.Fatalf("invalid JSON identity error = %v, want ErrInvalidIdentity", err)
	}
	if badID != (FileIdentity{}) {
		t.Fatalf("failed unmarshal changed identity: %v", badID)
	}
}

func mappingFor(t *testing.T, kind OutputKind, paths ...string) []OutputMappingFile {
	t.Helper()
	out := make([]OutputMappingFile, 0, len(paths))
	for _, raw := range paths {
		p, err := ParseRelativePath(raw)
		if err != nil {
			t.Fatalf("ParseRelativePath(%q): %v", raw, err)
		}
		out = append(out, OutputMappingFile{Path: p, Kind: kind})
	}
	return out
}

func TestValidateOutputMappingRejectsCollisions(t *testing.T) {
	cases := []struct {
		name  string
		files []OutputMappingFile
		want  error
	}{
		{
			name:  "duplicate path",
			files: mappingFor(t, OutputFile, "a.txt", "a.txt"),
			want:  ErrPathCollision,
		},
		{
			name:  "case-fold duplicate",
			files: mappingFor(t, OutputFile, "A.txt", "a.txt"),
			want:  ErrPathCollision,
		},
		{
			name: "unicode normalization duplicate",
			files: func() []OutputMappingFile {
				a, _ := ParseRelativePath("caf\u00e9")
				b, _ := ParseRelativePath("cafe\u0301")
				return []OutputMappingFile{{Path: a, Kind: OutputFile}, {Path: b, Kind: OutputFile}}
			}(),
			want: ErrPathCollision,
		},
		{
			name:  "full case folding duplicate",
			files: mappingFor(t, OutputFile, "Stra\u00dfe", "STRASSE"),
			want:  ErrPathCollision,
		},
		{
			name:  "implicit parent case variant",
			files: mappingFor(t, OutputFile, "A/file", "a/other"),
			want:  ErrPathCollision,
		},
		{
			name:  "explicit parent case variant",
			files: append(mappingFor(t, OutputDir, "A"), mappingFor(t, OutputFile, "a/b")...),
			want:  ErrPathCollision,
		},
		{
			name:  "file used as parent",
			files: append(mappingFor(t, OutputFile, "a"), mappingFor(t, OutputFile, "a/b")...),
			want:  ErrPathCollision,
		},
		{
			name: "symlink used as parent",
			files: []OutputMappingFile{
				{Path: mustParsePath(t, "a"), Kind: OutputSymlink, LinkTarget: "x"},
				{Path: mustParsePath(t, "a/b"), Kind: OutputFile},
			},
			want: ErrPathCollision,
		},
		{
			name:  "duplicate dir",
			files: mappingFor(t, OutputDir, "a", "a"),
			want:  ErrPathCollision,
		},
		{
			name:  "dir then file same path",
			files: append(mappingFor(t, OutputDir, "a"), mappingFor(t, OutputFile, "a")...),
			want:  ErrPathCollision,
		},
		{
			name:  "file then dir same path",
			files: append(mappingFor(t, OutputFile, "a"), mappingFor(t, OutputDir, "a")...),
			want:  ErrPathCollision,
		},
		{
			name:  "invalid output kind",
			files: []OutputMappingFile{{Path: mustParsePath(t, "a"), Kind: OutputOther}},
			want:  ErrInvalidMapping,
		},
		{
			name: "overwrite on directory",
			files: []OutputMappingFile{{
				Path:      mustParsePath(t, "dir"),
				Kind:      OutputDir,
				Overwrite: OverwriteConfirmed(FileIdentity{Volume: 1, ID: [16]byte{1}}),
			}},
			want: ErrInvalidMapping,
		},
		{
			name: "overwrite with zero identity",
			files: []OutputMappingFile{{
				Path:      mustParsePath(t, "file"),
				Kind:      OutputFile,
				Overwrite: OverwriteConfirmed(FileIdentity{}),
			}},
			want: ErrInvalidIdentity,
		},
		{
			name: "link target on file",
			files: []OutputMappingFile{{
				Path:       mustParsePath(t, "file"),
				Kind:       OutputFile,
				LinkTarget: "x",
			}},
			want: ErrInvalidMapping,
		},
		{
			name: "unsafe link target",
			files: []OutputMappingFile{{
				Path:       mustParsePath(t, "dir/link"),
				Kind:       OutputSymlink,
				LinkTarget: "../../escape",
			}},
			want: ErrInvalidPath,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateOutputMapping(tc.files)
			if !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestValidateOutputMappingAllowsSafeShapes(t *testing.T) {
	cases := []struct {
		name  string
		files []OutputMappingFile
	}{
		{
			name: "dir parent with child",
			files: []OutputMappingFile{
				{Path: mustParsePath(t, "a"), Kind: OutputDir},
				{Path: mustParsePath(t, "a/b"), Kind: OutputFile},
			},
		},
		{
			name: "child before explicit dir parent",
			files: []OutputMappingFile{
				{Path: mustParsePath(t, "a/b"), Kind: OutputFile},
				{Path: mustParsePath(t, "a"), Kind: OutputDir},
			},
		},
		{
			name: "same case parent shared",
			files: []OutputMappingFile{
				{Path: mustParsePath(t, "A/file"), Kind: OutputFile},
				{Path: mustParsePath(t, "A/other"), Kind: OutputFile},
			},
		},
		{
			name: "safe relative link",
			files: []OutputMappingFile{
				{Path: mustParsePath(t, "target"), Kind: OutputFile},
				{Path: mustParsePath(t, "dir/link"), Kind: OutputSymlink, LinkTarget: "../target"},
			},
		},
		{
			name: "empty mapping",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateOutputMapping(tc.files); err != nil {
				t.Fatalf("ValidateOutputMapping: %v", err)
			}
		})
	}
}

func TestValidateLinkTarget(t *testing.T) {
	valid := []struct {
		link   string
		target string
	}{
		{"l", "x"},
		{"l", "./x"},
		{"l", "."},
		{"dir/link", "../x"},
		{"dir/link", "sub/x"},
		{"dir/link", "a/../b"},
		{"a/b/link", "../../target"},
		{"a/b/link", "../x"},
	}
	for _, tc := range valid {
		if err := validateLinkTarget(mustParsePath(t, tc.link), tc.target); err != nil {
			t.Errorf("validateLinkTarget(%q, %q) = %v, want nil", tc.link, tc.target, err)
		}
	}
	invalid := []struct {
		link   string
		target string
	}{
		{"l", ""},
		{"l", "/abs"},
		{"l", "\\abs"},
		{"l", "C:\\x"},
		{"l", "a\\b"},
		{"l", ".."},
		{"dir/link", "../../x"},
		{"l", "x/../.."},
		{"l", "a//b"},
		{"l", "a/"},
		{"l", "a."},
		{"l", "CON"},
		{"l", "x/../CON"},
		{"l", "a\x00b"},
		{"l", "a\x1fb"},
	}
	for _, tc := range invalid {
		if err := validateLinkTarget(mustParsePath(t, tc.link), tc.target); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("validateLinkTarget(%q, %q) = %v, want ErrInvalidPath", tc.link, tc.target, err)
		}
	}
}

func mustParsePath(t *testing.T, raw string) RelativePath {
	t.Helper()
	p, err := ParseRelativePath(raw)
	if err != nil {
		t.Fatalf("ParseRelativePath(%q): %v", raw, err)
	}
	return p
}
