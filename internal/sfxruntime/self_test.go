package sfxruntime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mygozip/internal/archive"
	"mygozip/internal/sfxformat"
)

func TestOpenSelfValid(t *testing.T) {
	sfx := buildTestSFX(t, nil)
	self, err := openSelf(sfx.Path)
	if err != nil {
		t.Fatalf("openSelf: %v", err)
	}
	defer self.Close()
	if self.manifest.Format != sfxformat.Format7z || self.manifest.TargetArch != testArch() {
		t.Fatalf("unexpected manifest: %+v", self.manifest)
	}
	if self.container.HasEmbeddedCertificate() {
		t.Fatal("unsigned container reports a certificate table")
	}
}

func TestOpenSelfRejectsTamperedPayload(t *testing.T) {
	sfx := buildTestSFX(t, nil)
	data, err := os.ReadFile(sfx.Path)
	if err != nil {
		t.Fatal(err)
	}
	// Flip a byte in the payload (right after the PE image).
	idx := len(data) - sfxformat.FooterSize - int(sfx.Manifest.Payload.Size) + 10
	data[idx] ^= 0xff
	bad := filepath.Join(t.TempDir(), "bad.exe")
	if err := os.WriteFile(bad, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := openSelf(bad); err == nil {
		t.Fatal("tampered payload accepted")
	} else if !isErrCode(err, CodeSelfInvalid) {
		t.Fatalf("tampered payload error = %v, want SelfInvalid", err)
	}
}

func TestOpenSelfRejectsOtherArch(t *testing.T) {
	other := otherArch(testArch())
	sfx := buildTestSFX(t, func(b *testSFXBuilder) {
		b.arch = other
		b.template = testPE(testMachine(other))
		b.files[EngineBuildFileName] = testEngineBuildJSON(other, b.resources)
	})
	if _, err := openSelf(sfx.Path); err == nil {
		t.Fatal("other-arch SFX accepted")
	} else if !isErrCode(err, CodeSelfArchMismatch) {
		t.Fatalf("other-arch error = %v, want SelfArchMismatch", err)
	}
}

func TestOpenSelfRejectsTemplateBuildID(t *testing.T) {
	sfx := buildTestSFX(t, func(b *testSFXBuilder) {
		b.templateBuildID = "some-other-template"
	})
	if _, err := openSelf(sfx.Path); err == nil {
		t.Fatal("unknown template build id accepted")
	} else if !isErrCode(err, CodeSelfInvalid) {
		t.Fatalf("template build id error = %v, want SelfInvalid", err)
	}
}

func TestVerifyEmbeddedMatches(t *testing.T) {
	sfx := buildTestSFX(t, nil)
	self, err := openSelf(sfx.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer self.Close()
	rt, err := verifyEmbedded(sfx.Embedded, self.manifest)
	if err != nil {
		t.Fatalf("verifyEmbedded: %v", err)
	}
	if rt.workerName != "engine-worker.exe" || len(rt.files) != len(sfx.Manifest.Resources) {
		t.Fatalf("unexpected runtime: %+v", rt)
	}
	if rt.engineBuildID != sfx.Manifest.CreatedBy.EngineBuildID {
		t.Fatal("runtime build id mismatch")
	}
}

func TestVerifyEmbeddedRejectsTamperedResource(t *testing.T) {
	sfx := buildTestSFX(t, nil)
	sfx.Embedded["engine-worker.exe"] = &fstestMapFile{Data: []byte("WORKER-BYTES")}
	self, err := openSelf(sfx.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer self.Close()
	if _, err := verifyEmbedded(sfx.Embedded, self.manifest); err == nil {
		t.Fatal("tampered embedded resource accepted")
	} else if !isErrCode(err, CodeResourceMismatch) {
		t.Fatalf("tampered resource error = %v, want ResourceMismatch", err)
	}
}

func TestVerifyEmbeddedRejectsMissingAndExtraFiles(t *testing.T) {
	sfx := buildTestSFX(t, nil)
	self, err := openSelf(sfx.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer self.Close()

	t.Run("missing", func(t *testing.T) {
		fsys := cloneMapFS(sfx.Embedded)
		delete(fsys, "NanaZip.Core.dll")
		if _, err := verifyEmbedded(fsys, self.manifest); !isErrCode(err, CodeResourceMismatch) {
			t.Fatalf("missing resource error = %v, want ResourceMismatch", err)
		}
	})
	t.Run("extra", func(t *testing.T) {
		fsys := cloneMapFS(sfx.Embedded)
		fsys["extra.dll"] = &fstestMapFile{Data: []byte("x")}
		if _, err := verifyEmbedded(fsys, self.manifest); !isErrCode(err, CodeResourceMismatch) {
			t.Fatalf("extra file error = %v, want ResourceMismatch", err)
		}
	})
	t.Run("placeholder only", func(t *testing.T) {
		fsys := fstestMapFS{"PLACEHOLDER": &fstestMapFile{Data: []byte("placeholder")}}
		if _, err := verifyEmbedded(fsys, self.manifest); !isErrCode(err, CodeResourceMismatch) || !strings.Contains(err.Error(), "placeholder") {
			t.Fatalf("placeholder error = %v, want placeholder ResourceMismatch", err)
		}
	})
}

func TestVerifyEmbeddedRejectsEngineBuildMismatch(t *testing.T) {
	sfx := buildTestSFX(t, nil)
	self, err := openSelf(sfx.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer self.Close()
	fsys := cloneMapFS(sfx.Embedded)
	eb := string(fsys[EngineBuildFileName].Data)
	eb = strings.Replace(eb, `"readOnly":false`, `"readOnly":true`, 1)
	fsys[EngineBuildFileName] = &fstestMapFile{Data: []byte(eb)}
	if _, err := verifyEmbedded(fsys, self.manifest); !isErrCode(err, CodeResourceMismatch) {
		t.Fatalf("read-only adapter error = %v, want ResourceMismatch", err)
	}
}

func TestVerifyEmbeddedRejectsRuntimeBuildIDMismatch(t *testing.T) {
	sfx := buildTestSFX(t, func(b *testSFXBuilder) {
		b.engineBuildID = "sfx-runtime-sha256:deadbeef"
	})
	self, err := openSelf(sfx.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer self.Close()
	if _, err := verifyEmbedded(sfx.Embedded, self.manifest); !isErrCode(err, CodeRuntimeMismatch) {
		t.Fatalf("runtime build id error = %v, want RuntimeMismatch", err)
	}
}

func TestRuntimeBuildIDDeterministicAndOrderIndependent(t *testing.T) {
	res := defaultTestResources()
	eb := testEngineBuildJSON(testArch(), res)
	a := RuntimeBuildID(res, eb)
	rev := append([]sfxformat.Resource(nil), res...)
	for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
		rev[i], rev[j] = rev[j], rev[i]
	}
	b := RuntimeBuildID(rev, eb)
	if a != b || !strings.HasPrefix(a, "sfx-runtime-sha256:") {
		t.Fatalf("RuntimeBuildID not stable: %q vs %q", a, b)
	}
	if RuntimeBuildID(res, append(eb, ' ')) == a {
		t.Fatal("RuntimeBuildID ignores engine-build.json changes")
	}
}

func TestSafeStem(t *testing.T) {
	cases := []struct {
		path string
		want string
		bad  bool
	}{
		{"report.exe", "report", false},
		{"REPORT.EXE", "REPORT", false},
		{"archive", "archive", false},
		{"报告.exe", "报告", false},
		{"a b.exe", "a b", false},
		{"CON.exe", "", true},
		{"foo..exe", "", true},
		{"trail .exe", "", true},
		{"..exe", "", true},
		{"COM¹.exe", "", true},
		{"LPT².exe", "", true},
	}
	for _, c := range cases {
		got, err := safeStem(c.path)
		if c.bad {
			if err == nil || !isErrCode(err, CodeUnsafeStem) {
				t.Errorf("safeStem(%q) = %q, %v; want UnsafeStem", c.path, got, err)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("safeStem(%q) = %q, %v; want %q", c.path, got, err, c.want)
		}
	}
}

func TestCheckSfxMethods(t *testing.T) {
	ok := archiveListing(archive.Format7z, "Copy", "LZMA", "LZMA2", "PPMd", "")
	if err := checkSfxMethods(ok); err != nil {
		t.Fatalf("allowed methods rejected: %v", err)
	}
	for _, bad := range []archive.ArchiveListing{
		archiveListing(archive.FormatZip, "LZMA2"),
		archiveListing(archive.Format7z, "Deflate"),
		archiveListing(archive.Format7z, "BZip2"),
	} {
		if err := checkSfxMethods(bad); !isErrCode(err, CodeUnsupportedPayload) {
			t.Errorf("bad listing %+v error = %v, want UnsupportedPayload", bad, err)
		}
	}
}
