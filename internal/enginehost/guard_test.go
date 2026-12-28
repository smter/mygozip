package enginehost

import (
	"strings"
	"testing"

	"mygozip/internal/archive"
	"mygozip/internal/safefs"
)

var (
	guardBS    = string(rune(92))
	guardAcute = string(rune(0x301))
)

func guardItem(index uint32, path string, dir bool, link string) IndexedItem {
	return IndexedItem{Index: index, Entry: archive.Entry{Path: path, Directory: dir, LinkTarget: link}}
}

func TestNormalizeArchivePath(t *testing.T) {
	safe := []struct {
		raw, want string
	}{
		{"hello.txt", "hello.txt"},
		{"./hello.txt", "hello.txt"},
		{"././a/b.txt", "a/b.txt"},
		{".hidden", ".hidden"},
		{"a..b", "a..b"},
		{"dir" + guardBS + "file.txt", "dir/file.txt"},
		{"." + guardBS + "hello.txt", "hello.txt"},
	}
	for _, tc := range safe {
		got, root, err := normalizeArchivePath(tc.raw)
		if err != nil || root || got != tc.want {
			t.Fatalf("normalize(%q) = %q root=%v err=%v, want %q", tc.raw, got, root, err, tc.want)
		}
	}
	for _, raw := range []string{".", "./"} {
		got, root, err := normalizeArchivePath(raw)
		if err != nil || !root || got != "" {
			t.Fatalf("normalize(%q) = %q root=%v err=%v, want root marker", raw, got, root, err)
		}
	}
	unsafe := []string{
		"", "../x", "a/../b", "sub/..", "..", "/abs", "C:/x", "C:x",
		"C:" + guardBS + "x", guardBS + guardBS + "server" + guardBS + "share",
		"CON", "nul.txt", "COM1", "a:b", "a.", "a ", "a//b", "a/./b", "dir/",
		"a" + guardBS + ".." + guardBS + "b",
		"a" + string(rune(0)) + "b", "a" + string(rune(1)) + "b", "a" + string(rune(0x7f)) + "b",
		string([]byte{0xff, 'x'}),
	}
	for _, raw := range unsafe {
		if got, root, err := normalizeArchivePath(raw); err == nil || root {
			t.Fatalf("normalize(%q) = %q root=%v err=%v, want UnsafePath", raw, got, root, err)
		} else if code, _ := ErrorCodeOf(err); code != CodeUnsafePath {
			t.Fatalf("normalize(%q) code = %s, want %s", raw, code, CodeUnsafePath)
		}
	}
}

func TestGuardEntriesTarDotPrefixAndKinds(t *testing.T) {
	items := []IndexedItem{
		guardItem(0, ".", true, ""),
		guardItem(1, "./hello.txt", false, ""),
		guardItem(2, "./in", true, ""),
		guardItem(3, "./in/sub/nested.txt", false, ""),
	}
	g, err := guardEntries(items)
	if err != nil {
		t.Fatalf("guardEntries: %v", err)
	}
	if g.empty || len(g.entries) != 3 || g.singleDir {
		t.Fatalf("guard = %+v", g)
	}
	if got := strings.Join(g.topLevels, ","); got != "hello.txt,in" {
		t.Fatalf("topLevels = %q", got)
	}
	if g.entries[0].Path.String() != "hello.txt" || g.entries[1].Path.String() != "in" || g.entries[2].Path.String() != "in/sub/nested.txt" {
		t.Fatalf("entries = %+v", g.entries)
	}
	if g.entries[1].Kind != safefs.OutputDir || g.entries[2].Kind != safefs.OutputFile {
		t.Fatalf("kinds = %+v", g.entries)
	}
	empty, err := guardEntries([]IndexedItem{guardItem(0, "./", true, "")})
	if err != nil || !empty.empty || len(empty.topLevels) != 0 {
		t.Fatalf("root-only archive = %+v err=%v", empty, err)
	}
}

func TestGuardEntriesSingleTopology(t *testing.T) {
	file, err := guardEntries([]IndexedItem{guardItem(0, "./hello.txt", false, "")})
	if err != nil || file.empty || file.singleDir || len(file.topLevels) != 1 || file.topLevels[0] != "hello.txt" {
		t.Fatalf("single file = %+v err=%v", file, err)
	}
	notDir, err := guardEntries([]IndexedItem{guardItem(0, "hello.txt", false, "")})
	if err != nil || notDir.singleDir {
		t.Fatalf("single plain file = %+v err=%v", notDir, err)
	}
	dir, err := guardEntries([]IndexedItem{guardItem(0, "in", true, ""), guardItem(1, "in/a.txt", false, "")})
	if err != nil || !dir.singleDir || dir.singleName != "in" || dir.topLevels[0] != "in" {
		t.Fatalf("single dir = %+v err=%v", dir, err)
	}
	implicit, err := guardEntries([]IndexedItem{guardItem(0, "in/sub/a.txt", false, "")})
	if err != nil || !implicit.singleDir || implicit.singleName != "in" {
		t.Fatalf("implicit single dir = %+v err=%v", implicit, err)
	}
	multi, err := guardEntries([]IndexedItem{guardItem(0, "in/a.txt", false, ""), guardItem(1, "top.txt", false, "")})
	if err != nil || multi.singleDir || len(multi.topLevels) != 2 {
		t.Fatalf("multi = %+v err=%v", multi, err)
	}
}

func TestGuardEntriesLinkTargets(t *testing.T) {
	safe := []struct{ path, target string }{
		{"in/link", "a.txt"},
		{"in/sub/link", "../a.txt"},
		{"in/sub/link", "../../top.txt"},
		{"in/link", "../x/y"},
		{"top-link", "in/a.txt"},
		{"in/link", "./a.txt"},
		{"in/link", "."},
		{"in/link", "a/./b"},
	}
	for _, tc := range safe {
		if _, err := guardEntries([]IndexedItem{guardItem(0, tc.path, false, tc.target)}); err != nil {
			t.Fatalf("safe link %s -> %s rejected: %v", tc.path, tc.target, err)
		}
	}
	unsafe := []struct{ path, target string }{
		{"top", "../escape"},
		{"top", "a/../../escape"},
		{"top", ".."},
		{"in/link", "../../x/y"},
		{"in/link", "../../../escape"},
		{"in/link", "/etc/passwd"},
		{"in/link", "C:/x"},
		{"in/link", "sub" + guardBS + "x"},
		{"in/link", "a:b"},
		{"in/link", "CON"},
		{"in/link", "a/"},
		{"in/link", "a//b"},
		{"in/link", "a" + string(rune(0)) + "b"},
	}
	for _, tc := range unsafe {
		_, err := guardEntries([]IndexedItem{guardItem(0, tc.path, false, tc.target)})
		if err == nil {
			t.Fatalf("unsafe link %s -> %q accepted", tc.path, tc.target)
		}
		if code, _ := ErrorCodeOf(err); code != CodeUnsafeLink {
			t.Fatalf("link %s -> %q code = %s, want %s", tc.path, tc.target, code, CodeUnsafeLink)
		}
	}
}

func TestGuardEntriesPathCollisionsAndConflicts(t *testing.T) {
	cases := []struct {
		name  string
		items []IndexedItem
	}{
		{"duplicate file", []IndexedItem{guardItem(0, "a.txt", false, ""), guardItem(1, "a.txt", false, "")}},
		{"case fold", []IndexedItem{guardItem(0, "A.txt", false, ""), guardItem(1, "a.txt", false, "")}},
		{"unicode fold", []IndexedItem{guardItem(0, "é.txt", false, ""), guardItem(1, "e"+guardAcute+".txt", false, "")}},
		{"dir case fold", []IndexedItem{guardItem(0, "In", true, ""), guardItem(1, "in", true, "")}},
		{"dir case fold children", []IndexedItem{guardItem(0, "In/a.txt", false, ""), guardItem(1, "in/b.txt", false, "")}},
		{"unicode dir fold", []IndexedItem{guardItem(0, "é/a.txt", false, ""), guardItem(1, "e"+guardAcute+"/b.txt", false, "")}},
		{"duplicate dir", []IndexedItem{guardItem(0, "d", true, ""), guardItem(1, "d", true, "")}},
		{"file then child", []IndexedItem{guardItem(0, "a", false, ""), guardItem(1, "a/b", false, "")}},
		{"child then file", []IndexedItem{guardItem(0, "a/b", false, ""), guardItem(1, "a", false, "")}},
		{"dir then file", []IndexedItem{guardItem(0, "a", true, ""), guardItem(1, "a", false, "")}},
		{"file then dir", []IndexedItem{guardItem(0, "a", false, ""), guardItem(1, "a", true, "")}},
	}
	for _, tc := range cases {
		_, err := guardEntries(tc.items)
		if err == nil {
			t.Fatalf("%s: accepted", tc.name)
		}
		if code, _ := ErrorCodeOf(err); code != CodePathConflict {
			t.Fatalf("%s: code = %s, want %s (%v)", tc.name, code, CodePathConflict, err)
		}
	}
	safe := []IndexedItem{
		guardItem(0, "a/b.txt", false, ""),
		guardItem(1, "a", true, ""),
		guardItem(2, "é.txt", false, ""),
		guardItem(3, "other", true, ""),
	}
	if _, err := guardEntries(safe); err != nil {
		t.Fatalf("safe ordering rejected: %v", err)
	}
}

func TestGuardEntriesUnsafePaths(t *testing.T) {
	for _, raw := range []string{"../evil", "/abs", "C:/x", "CON", "nul.txt", "a:b", "a.", "a ", "a" + string(rune(0)) + "b", "./../x", "a/../b"} {
		_, err := guardEntries([]IndexedItem{guardItem(0, raw, false, "")})
		if err == nil {
			t.Fatalf("%q accepted", raw)
		}
		if code, _ := ErrorCodeOf(err); code != CodeUnsafePath {
			t.Fatalf("%q code = %s, want %s", raw, code, CodeUnsafePath)
		}
		if strings.Contains(err.Error(), string(rune(0))) {
			t.Fatalf("%q error echoes NUL: %v", raw, err)
		}
	}
	if _, err := guardEntries([]IndexedItem{guardItem(0, "dir", true, "target")}); err == nil {
		t.Fatalf("directory with link target accepted")
	}
	if _, err := guardEntries([]IndexedItem{guardItem(0, ".", false, "")}); err == nil {
		t.Fatalf("file entry named . accepted")
	}
}

func guardEntriesMust(t *testing.T, items []IndexedItem) guardResult {
	t.Helper()
	g, err := guardEntries(items)
	if err != nil {
		t.Fatalf("guardEntries: %v", err)
	}
	return g
}

func TestStripTopLevel(t *testing.T) {
	g := guardEntriesMust(t, []IndexedItem{
		guardItem(0, "in", true, ""),
		guardItem(1, "in/a.txt", false, ""),
		guardItem(2, "in/sub/b.txt", false, ""),
	})
	out := stripTopLevel(g, g.singleName)
	if out.empty || len(out.entries) != 2 {
		t.Fatalf("stripped = %+v", out)
	}
	if out.entries[0].Path.String() != "a.txt" || out.entries[1].Path.String() != "sub/b.txt" {
		t.Fatalf("stripped paths = %+v", out.entries)
	}
	if got := strings.Join(out.topLevels, ","); got != "a.txt,sub" {
		t.Fatalf("stripped topLevels = %q", got)
	}
	only := stripTopLevel(guardEntriesMust(t, []IndexedItem{guardItem(0, "in", true, "")}), "in")
	if !only.empty || len(only.entries) != 0 {
		t.Fatalf("only-dir stripped = %+v", only)
	}
}

func TestArchiveBaseName(t *testing.T) {
	cases := map[string]string{
		"/x/sample.7z":     "sample",
		"/x/sample.zip":    "sample",
		"/x/report.tar.gz": "report",
		"/x/split.7z.001":  "split",
		"/x/plain":         "plain",
		"/x/name.tar":      "name",
		"/x/name.tar.zst":  "name",
		"/x/.hidden.zip":   ".hidden",
	}
	for in, want := range cases {
		if got := archiveBaseName(in); got != want {
			t.Fatalf("archiveBaseName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestValidateOutputName(t *testing.T) {
	for _, ok := range []string{"out.7z", "in", "archive.tar.gz", "note-1.zip"} {
		if got, err := validateOutputName(ok); err != nil || got != ok {
			t.Fatalf("validateOutputName(%q) = %q, %v", ok, got, err)
		}
	}
	for _, bad := range []string{"", ".", "..", "a/b", "a" + guardBS + "b", "CON", "nul.7z", "a:b", "a.", "a ", "a" + string(rune(0)) + "b"} {
		if _, err := validateOutputName(bad); err == nil {
			t.Fatalf("validateOutputName(%q) accepted", bad)
		}
	}
}
