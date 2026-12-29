package assets

import (
	"io/fs"
	"strings"
	"testing"
)

// TestNoticesTree checks the embedded notices in a built host source copy.
// In a plain source checkout only notices/PLACEHOLDER exists; the build script
// replaces it and runs this test in the private host source copy.
func TestNoticesTree(t *testing.T) {
	if Runtime() == nil {
		t.Fatal("Runtime() is nil")
	}
	n := Notices()
	if n == nil {
		t.Fatal("Notices() is nil")
	}
	if _, err := fs.Stat(n, "PLACEHOLDER"); err == nil {
		if _, terr := NoticesText(); terr == nil {
			t.Fatal("placeholder checkout unexpectedly embeds NOTICES.txt")
		}
		return
	}
	text, err := NoticesText()
	if err != nil {
		t.Fatalf("built notices: %v", err)
	}
	for _, want := range []string{
		"MyGoZip SFX host", "NanaZip", "Mile.Mobility", "Go standard library",
		"golang.org/x/sys", "golang.org/x/text", "SOURCE_INSTRUCTIONS.md",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("NOTICES.txt lacks %q", want)
		}
	}
	for _, f := range []string{
		"LICENSE", "THIRD_PARTY_NOTICES.md", "SOURCE_INSTRUCTIONS.md",
		"licenses/README.md", "licenses/manifest.json",
		"licenses/Go-1.27.3-LICENSE.txt", "licenses/x-sys-v0.50.0-LICENSE.txt",
		"licenses/x-text-v0.43.0-LICENSE.txt", "licenses/NanaZip-License.md",
		"licenses/Mile.Mobility-License.md", "licenses/LGPL-2.1.txt",
	} {
		if _, serr := fs.Stat(n, f); serr != nil {
			t.Fatalf("notices file %q missing: %v", f, serr)
		}
	}
}
