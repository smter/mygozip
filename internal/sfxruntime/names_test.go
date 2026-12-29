package sfxruntime

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestValidateWindowsComponentSuperset(t *testing.T) {
	bad := []string{
		"CON", "con", "CON.txt", "NUL.x", "PRN", "AUX", "CLOCK$", "CONIN$.txt", "CONOUT$",
		"COM0", "COM1", "COM9", "COM1.txt", "COM¹", "COM²", "COM³", "com¹.txt", "COM².log",
		"LPT0", "LPT1", "LPT9", "LPT¹", "LPT²", "LPT³", "lpt³.txt",
		"CON ", "CON .txt", "foo.", "foo ", "a:b", "a<b", "a>b", `a"b`, "a|b", "a?b", "a*b", "a\x01b",
		"", ".", "..", " .",
	}
	for _, s := range bad {
		if err := validateWindowsComponent(s); err == nil {
			t.Errorf("unsafe Windows component %q was accepted", s)
		}
	}
	good := []string{
		"hello.txt", "报告.txt", "a b.txt", "COM10.txt", "LPT10", "console.txt", "con_", "conx",
		"COM¹0", "LPT²0", "a-b_c.txt", "x.y.z", "ライセンス.md",
	}
	for _, s := range good {
		if err := validateWindowsComponent(s); err != nil {
			t.Errorf("safe Windows component %q was rejected: %v", s, err)
		}
	}
}

func TestValidateWindowsRelativePath(t *testing.T) {
	bad := []string{"", "/abs", "\\abs", "a//b", "a/", "a/../b", "a/./b", "a/COM¹.txt", "a\\LPT²", "licenses/CON", "C:foo", "a/b/"}
	for _, s := range bad {
		if err := validateWindowsRelativePath(s); err == nil {
			t.Errorf("unsafe Windows path %q was accepted", s)
		}
	}
	good := []string{"licenses/NanaZip-License.md", "报告/文件.txt", "a/b c.txt", "runtime/engine-worker.exe"}
	for _, s := range good {
		if err := validateWindowsRelativePath(s); err != nil {
			t.Errorf("safe Windows path %q was rejected: %v", s, err)
		}
	}
}

func TestVerifyEmbeddedRejectsSuperscriptDeviceResourceName(t *testing.T) {
	sfx := buildTestSFX(t, func(b *testSFXBuilder) {
		for i := range b.resources {
			if b.resources[i].Name == "licenses/NanaZip-License.md" {
				b.resources[i].Name = "licenses/COM¹.txt"
			}
		}
		b.files["licenses/COM¹.txt"] = b.files["licenses/NanaZip-License.md"]
		delete(b.files, "licenses/NanaZip-License.md")
	})
	self, err := openSelf(sfx.Path)
	if err != nil {
		t.Fatalf("openSelf: %v", err)
	}
	defer self.Close()
	if _, err := verifyEmbedded(sfx.Embedded, self.manifest); !isErrCode(err, CodeUnsafeName) {
		t.Fatalf("superscript device resource name error = %v, want UnsafeName", err)
	}
}

func TestVerifyEmbeddedRejectsBasicManifest(t *testing.T) {
	sfx := buildTestSFX(t, func(b *testSFXBuilder) {
		b.files[EngineBuildFileName] = testEngineBuildJSON(b.arch, b.resources)
	})
	self, err := openSelf(sfx.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer self.Close()
	if _, err := verifyEmbedded(sfx.Embedded, self.manifest); !isErrCode(err, CodeResourceMismatch) {
		t.Fatalf("basic manifest error = %v, want ResourceMismatch", err)
	}
}

func TestVerifyEmbeddedFullManifest(t *testing.T) {
	sfx := buildTestSFX(t, func(b *testSFXBuilder) {
		b.files[EngineBuildFileName] = testFullEngineBuildJSON(b.arch, b.resources)
	})
	self, err := openSelf(sfx.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer self.Close()
	if _, err := verifyEmbedded(sfx.Embedded, self.manifest); err != nil {
		t.Fatalf("full manifest rejected: %v", err)
	}
	mutate := func(fn func(map[string]any)) error {
		var doc map[string]any
		if err := json.Unmarshal(sfx.Embedded[EngineBuildFileName].Data, &doc); err != nil {
			return err
		}
		fn(doc)
		out, err := json.Marshal(doc)
		if err != nil {
			return err
		}
		fsys := cloneMapFS(sfx.Embedded)
		fsys[EngineBuildFileName] = &fstestMapFile{Data: out}
		_, verr := verifyEmbedded(fsys, self.manifest)
		return verr
	}
	if err := mutate(func(doc map[string]any) {
		doc["artifacts"].(map[string]any)["runtime/engine-worker.exe"].(map[string]any)["sha256"] = strings.Repeat("0", 64)
	}); !isErrCode(err, CodeResourceMismatch) {
		t.Fatalf("tampered artifact error = %v, want ResourceMismatch", err)
	}
	if err := mutate(func(doc map[string]any) {
		doc["capabilities"].(map[string]any)["unknownField"] = true
	}); !isErrCode(err, CodeResourceMismatch) {
		t.Fatalf("unknown capabilities field error = %v, want ResourceMismatch", err)
	}
	if err := mutate(func(doc map[string]any) {
		doc["capabilities"].(map[string]any)["formats"].([]any)[0].(map[string]any)["unknownField"] = 1
	}); !isErrCode(err, CodeResourceMismatch) {
		t.Fatalf("unknown format field error = %v, want ResourceMismatch", err)
	}
	if err := mutate(func(doc map[string]any) {
		doc["capabilities"].(map[string]any)["formats"] = []any{}
	}); !isErrCode(err, CodeResourceMismatch) {
		t.Fatalf("empty formats error = %v, want ResourceMismatch", err)
	}
	if err := mutate(func(doc map[string]any) {
		doc["capabilities"].(map[string]any)["formats"].([]any)[0].(map[string]any)["canExtract"] = false
	}); !isErrCode(err, CodeResourceMismatch) {
		t.Fatalf("non-extractable 7z error = %v, want ResourceMismatch", err)
	}
	if err := mutate(func(doc map[string]any) {
		doc["capabilities"].(map[string]any)["formats"].([]any)[0].(map[string]any)["name"] = "zip"
	}); !isErrCode(err, CodeResourceMismatch) {
		t.Fatalf("missing 7z capability error = %v, want ResourceMismatch", err)
	}
	if err := mutate(func(doc map[string]any) {
		delete(doc["artifacts"].(map[string]any), "runtime/engine-worker.exe")
	}); !isErrCode(err, CodeResourceMismatch) {
		t.Fatalf("missing artifact error = %v, want ResourceMismatch", err)
	}
	if err := mutate(func(doc map[string]any) {
		delete(doc, "source")
	}); !isErrCode(err, CodeResourceMismatch) {
		t.Fatalf("incomplete full manifest error = %v, want ResourceMismatch", err)
	}
	if err := mutate(func(doc map[string]any) {
		doc["source"].(map[string]any)["preparedTreeCommit"] = "deadbeef"
	}); !isErrCode(err, CodeResourceMismatch) {
		t.Fatalf("bad source commit error = %v, want ResourceMismatch", err)
	}
	// engine-build.json is not a manifest resource and must never be listed as
	// its own artifact: the container binds it through the PE template hash
	// (manifest.Template.SHA256) and RuntimeBuildID/CreatedBy.EngineBuildID,
	// so artifacts cover exactly the worker/Core/support/license resources.
	for _, r := range self.manifest.Resources {
		if r.Name == EngineBuildFileName {
			t.Fatal("engine-build.json must not be a manifest resource")
		}
	}
	if err := mutate(func(doc map[string]any) {
		doc["artifacts"].(map[string]any)["runtime/"+EngineBuildFileName] = map[string]any{"sha256": strings.Repeat("0", 64), "bytes": 1}
	}); !isErrCode(err, CodeResourceMismatch) {
		t.Fatalf("self-referential engine-build artifact error = %v, want ResourceMismatch", err)
	}
}
