//go:build windows

package main

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type winTestBridge struct {
	mu                    sync.Mutex
	password              string
	cancelPassword        bool
	cancelOnFirstProgress bool
	prompts               int
	progress              int
	progressSeen          bool
	failures              int
	lastFailure           string
}

func (b *winTestBridge) Password() (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.prompts++
	if b.cancelPassword {
		return "", false
	}
	return b.password, true
}

func (b *winTestBridge) Progress(completed, total uint64, path string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.progress++
	if b.cancelOnFirstProgress && !b.progressSeen {
		b.progressSeen = true
		return false
	}
	return true
}

func (b *winTestBridge) Overwrite(existingPath string, existing FileStamp, incomingPath string, incoming FileStamp) OverwriteAnswer {
	return OverwriteCancel
}

func (b *winTestBridge) Failure(path, message string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.failures++
	b.lastFailure = message
}

func (b *winTestBridge) counts() (prompts, progress, failures int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.prompts, b.progress, b.failures
}

func winTestEnv(t *testing.T, name string) string {
	t.Helper()
	v := os.Getenv(name)
	if v == "" {
		t.Skipf("%s is not set; run native/scripts/test-windows-wine.sh", name)
	}
	return v
}

func winTestCopyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
	if err != nil {
		t.Fatalf("copy %s: %v", src, err)
	}
}

func winTestReadManifest(t *testing.T, dir string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "engine-build.json"))
	if err != nil {
		t.Fatalf("read engine-build.json: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("parse engine-build.json: %v", err)
	}
	return m
}

func winTestWriteManifest(t *testing.T, dir string, m map[string]any) {
	t.Helper()
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatalf("marshal engine-build.json: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "engine-build.json"), append(data, '\n'), 0o644); err != nil {
		t.Fatalf("write engine-build.json: %v", err)
	}
}

func winTestFindItem(t *testing.T, items []ArchiveItem, path string) ArchiveItem {
	t.Helper()
	for _, it := range items {
		if it.Path == path {
			return it
		}
	}
	t.Fatalf("item %q not found in %d items", path, len(items))
	return ArchiveItem{}
}

func winTestOpenError(t *testing.T, err error) *OpenError {
	t.Helper()
	var oe *OpenError
	if !errors.As(err, &oe) {
		t.Fatalf("error %v is not *OpenError", err)
	}
	return oe
}

func TestWinComLayout(t *testing.T) {
	size, unionOffset := propVariantLayout()
	if size != 24 || unionOffset != 8 {
		t.Fatalf("PROPVARIANT layout = %d/%d, want 24/8", size, unionOffset)
	}
	cases := []struct {
		name string
		got  string
		want string
	}{
		{"IUnknown", winIIDUnknown.String(), "{00000000-0000-0000-C000-000000000046}"},
		{"IInStream", winIIDIInStream.String(), "{23170F69-40C1-278A-0000-000300030000}"},
		{"IArchiveOpenCallback", winIIDIArchiveOpenCallback.String(), "{23170F69-40C1-278A-0000-000600100000}"},
		{"IArchiveExtractCallback", winIIDIArchiveExtractCallback.String(), "{23170F69-40C1-278A-0000-000600200000}"},
		{"IInArchive", winIIDIInArchive.String(), "{23170F69-40C1-278A-0000-000600600000}"},
		{"ICryptoGetTextPassword", winIIDICryptoGetTextPassword.String(), "{23170F69-40C1-278A-0000-000500100000}"},
		{"IHashers", winIIDIHashers.String(), "{23170F69-40C1-278A-0000-000400C10000}"},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("%s = %s, want %s", c.name, c.got, c.want)
		}
	}
}

func TestWinComManifestValidation(t *testing.T) {
	module := winTestEnv(t, "MYGOZIP_WINCOM_TEST_MODULE")
	good, err := validateWindowsModule(module)
	if err != nil {
		t.Fatalf("valid module rejected: %v", err)
	}
	if good.originKind != "source-built" && good.originKind != "official-msix" {
		t.Fatalf("unexpected origin kind %q", good.originKind)
	}
	controlDir := filepath.Join(t.TempDir(), "module")
	winTestCopyTree(t, module, controlDir)
	if _, err := validateWindowsModule(controlDir); err != nil {
		t.Fatalf("untouched copy rejected: %v", err)
	}

	mutateManifest := func(t *testing.T, dir string, fn func(m map[string]any)) {
		t.Helper()
		m := winTestReadManifest(t, dir)
		fn(m)
		winTestWriteManifest(t, dir, m)
	}
	originMap := func(m map[string]any) map[string]any {
		return m["origin"].(map[string]any)
	}
	adapterMap := func(m map[string]any) map[string]any {
		return m["adapter"].(map[string]any)
	}

	cases := []struct {
		name   string
		mutate func(t *testing.T, dir string)
	}{
		{"missing manifest", func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, "engine-build.json")); err != nil {
				t.Fatal(err)
			}
		}},
		{"malformed manifest", func(t *testing.T, dir string) {
			if err := os.WriteFile(filepath.Join(dir, "engine-build.json"), []byte("{not-json"), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		{"unknown manifest field", func(t *testing.T, dir string) {
			mutateManifest(t, dir, func(m map[string]any) { m["unexpected"] = true })
		}},
		{"wrong release pin digest", func(t *testing.T, dir string) {
			mutateManifest(t, dir, func(m map[string]any) {
				originMap(m)["manifestSha256"] = strings.Repeat("0", 64)
			})
		}},
		{"adapter claims write op", func(t *testing.T, dir string) {
			mutateManifest(t, dir, func(m map[string]any) {
				adapterMap(m)["writeOps"] = []string{"extract"}
			})
		}},
		{"adapter not read-only", func(t *testing.T, dir string) {
			mutateManifest(t, dir, func(m map[string]any) {
				adapterMap(m)["readOnly"] = false
			})
		}},
		{"adapter implemented ops widened", func(t *testing.T, dir string) {
			mutateManifest(t, dir, func(m map[string]any) {
				adapterMap(m)["implementedOps"] = []string{"init", "capabilities", "inspect", "test", "extract"}
			})
		}},
		{"origin version spoof", func(t *testing.T, dir string) {
			mutateManifest(t, dir, func(m map[string]any) {
				o := originMap(m)
				if good.originKind == "source-built" {
					o["version"] = "7.0.1935.0"
					o["versionSource"] = winPEFileVersionSource
				} else {
					o["version"] = ""
					o["versionSource"] = winNoFileVersionSource
				}
			})
		}},
		{"origin arch swapped", func(t *testing.T, dir string) {
			mutateManifest(t, dir, func(m map[string]any) {
				originMap(m)["arch"] = "arm64"
			})
		}},
		{"origin source hash tampered", func(t *testing.T, dir string) {
			mutateManifest(t, dir, func(m map[string]any) {
				src := originMap(m)["source"].(map[string]any)
				for k := range src {
					src[k] = strings.Repeat("0", 64)
				}
			})
		}},
		{"upstream tag tampered", func(t *testing.T, dir string) {
			mutateManifest(t, dir, func(m map[string]any) {
				m["upstream"].(map[string]any)["tag"] = "7.0.9999.0"
			})
		}},
		{"missing license file", func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, "licenses", "NanaZip-License.md")); err != nil {
				t.Fatal(err)
			}
		}},
		{"license content tampered", func(t *testing.T, dir string) {
			p := filepath.Join(dir, "licenses", "NanaZip-License.md")
			data, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, append(data, '\n'), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		{"origin file hash mismatch in manifest", func(t *testing.T, dir string) {
			mutateManifest(t, dir, func(m map[string]any) {
				files := originMap(m)["files"].([]any)
				files[0].(map[string]any)["sha256"] = strings.Repeat("0", 64)
			})
		}},
		{"origin DLL bytes changed", func(t *testing.T, dir string) {
			p := filepath.Join(dir, "NanaZip.Core.dll")
			f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.Write([]byte{0}); err != nil {
				f.Close()
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "module")
			winTestCopyTree(t, module, dir)
			c.mutate(t, dir)
			if _, err := validateWindowsModule(dir); err == nil {
				t.Fatalf("tampered module was accepted: %s", c.name)
			}
		})
	}
}

func TestWinComReadBackend(t *testing.T) {
	module := winTestEnv(t, "MYGOZIP_WINCOM_TEST_MODULE")
	fixtures := winTestEnv(t, "MYGOZIP_WINCOM_TEST_FIXTURES")
	b := &winComBackend{}
	if err := b.init(module); err != nil {
		t.Fatalf("init: %v", err)
	}
	if got := b.abiVersion(); got != 2 {
		t.Fatalf("abiVersion = %d, want 2", got)
	}
	if winModuleHandle("NanaZip.ZS.Codecs.dll") != 0 || winModuleHandle("K7User.dll") != 0 {
		t.Fatalf("auxiliary module was loaded by the read adapter")
	}
	caps := b.capabilities()
	if len(caps.Formats) != 63 || len(caps.Codecs) != 26 || len(caps.Hashers) != 17 {
		t.Fatalf("live capabilities = %d formats / %d codecs / %d hashers", len(caps.Formats), len(caps.Codecs), len(caps.Hashers))
	}
	var f7z, fzip *formatInfo
	for i := range caps.Formats {
		switch caps.Formats[i].Name {
		case "7z":
			f7z = &caps.Formats[i]
		case "zip":
			fzip = &caps.Formats[i]
		}
	}
	if f7z == nil || fzip == nil || !f7z.CanExtract || !fzip.CanExtract {
		t.Fatalf("7z/zip extraction flags missing from live capabilities")
	}
	// Raw Core capabilities include compiled write flags; the adapter must still
	// fail closed for extract/create (asserted below).
	if !f7z.CanUpdate || !fzip.CanUpdate {
		t.Fatalf("raw Core update flags missing for 7z/zip")
	}
	codecNames := map[string]bool{}
	for _, c := range caps.Codecs {
		codecNames[c.Name] = true
	}
	for _, want := range []string{"LZMA2", "Deflate", "AES256CBC", "7zAES"} {
		if !codecNames[want] {
			t.Errorf("live codecs missing %q", want)
		}
	}
	if winLiveComObjects() != 0 {
		t.Fatalf("COM objects alive after init: %d", winLiveComObjects())
	}

	sample7z := filepath.Join(fixtures, "sample.7z")
	sampleZip := filepath.Join(fixtures, "sample.zip")
	enc7z := filepath.Join(fixtures, "enc.7z")
	encZip := filepath.Join(fixtures, "enc.zip")
	garbage := filepath.Join(fixtures, "garbage.7z")
	password := "win-pass-123"
	wrong := "wrong-pass-456"

	// Plain 7z inspect/test.
	info, err := b.inspect(sample7z, &winTestBridge{})
	if err != nil {
		t.Fatalf("inspect 7z: %v", err)
	}
	if info.Format != "7z" || info.ItemCount != 9 || len(info.Items) != 9 {
		t.Fatalf("7z inspect header = %+v", *info)
	}
	sub := winTestFindItem(t, info.Items, "in/sub")
	if !sub.IsDirectory {
		t.Fatalf("in/sub not a directory")
	}
	hello := winTestFindItem(t, info.Items, "in/hello.txt")
	if hello.IsDirectory || !hello.HasSize || hello.Size != 14 || !hello.HasCRC || hello.CRC != 0x188BA6EE {
		t.Fatalf("in/hello.txt = %+v", hello)
	}
	if hello.Method == "" || !strings.Contains(hello.Method, "LZMA2") || !hello.HasModified {
		t.Fatalf("in/hello.txt method/mtime = %+v", hello)
	}
	st, err := os.Stat(sample7z)
	if err != nil {
		t.Fatalf("stat sample.7z: %v", err)
	}
	if !info.IsSolid || info.PhysicalSize != uint64(st.Size()) {
		t.Fatalf("7z archive props = solid=%v physical=%d file=%d", info.IsSolid, info.PhysicalSize, st.Size())
	}
	if winLiveComObjects() != 0 {
		t.Fatalf("COM objects alive after 7z inspect: %d", winLiveComObjects())
	}
	if _, err := b.inspect(sampleZip, &winTestBridge{}); err != nil {
		t.Fatalf("inspect zip: %v", err)
	}
	if winLiveComObjects() != 0 {
		t.Fatalf("COM objects alive after zip inspect: %d", winLiveComObjects())
	}

	// Test mode: read-only, counts files/folders, never writes.
	br := &winTestBridge{}
	res, err := b.test(sample7z, br)
	if err != nil {
		t.Fatalf("test 7z: %v", err)
	}
	if res.Status != StatusOK || res.FileCount != 6 || res.FolderCount != 3 || res.FailureCount != 0 {
		t.Fatalf("test 7z result = %+v", res)
	}
	if p, prog, _ := br.counts(); p != 0 || prog == 0 {
		t.Fatalf("test 7z bridge prompts=%d progress=%d", p, prog)
	}
	if winLiveComObjects() != 0 {
		t.Fatalf("COM objects alive after 7z test: %d", winLiveComObjects())
	}
	res, err = b.test(sampleZip, &winTestBridge{})
	if err != nil {
		t.Fatalf("test zip: %v", err)
	}
	if res.Status != StatusOK || res.FileCount != 6 || res.FolderCount != 3 {
		t.Fatalf("test zip result = %+v", res)
	}
	if winLiveComObjects() != 0 {
		t.Fatalf("COM objects alive after zip test: %d", winLiveComObjects())
	}

	// Malformed archive: controlled failure, no leak.
	if _, err := b.inspect(garbage, &winTestBridge{}); err == nil {
		t.Fatalf("garbage inspect unexpectedly succeeded")
	} else if oe := winTestOpenError(t, err); oe.Status != StatusNotAnArchive && oe.Status != StatusFailed {
		t.Fatalf("garbage inspect status = %v", oe.Status)
	}
	if _, err := b.test(garbage, &winTestBridge{}); err == nil {
		t.Fatalf("garbage test unexpectedly succeeded")
	}
	if winLiveComObjects() != 0 {
		t.Fatalf("COM objects alive after malformed archive: %d", winLiveComObjects())
	}

	// Encrypted header 7z: Open asks the password through ICryptoGetTextPassword.
	pbr := &winTestBridge{password: password}
	einfo, err := b.inspect(enc7z, pbr)
	if err != nil {
		t.Fatalf("inspect enc.7z: %v", err)
	}
	if p, _, _ := pbr.counts(); p != 1 {
		t.Fatalf("inspect enc.7z prompts = %d, want 1", p)
	}
	if einfo.Format != "7z" || len(einfo.Items) != 9 {
		t.Fatalf("enc.7z header = %+v", *einfo)
	}
	efile := winTestFindItem(t, einfo.Items, "in/hello.txt")
	if !efile.IsEncrypted {
		t.Fatalf("enc.7z in/hello.txt not marked encrypted")
	}
	if edir := winTestFindItem(t, einfo.Items, "in/sub"); edir.IsEncrypted {
		t.Fatalf("enc.7z directory wrongly marked encrypted")
	}
	if winLiveComObjects() != 0 {
		t.Fatalf("COM objects alive after enc.7z inspect: %d", winLiveComObjects())
	}
	pbr = &winTestBridge{password: password}
	res, err = b.test(enc7z, pbr)
	if err != nil {
		t.Fatalf("test enc.7z: %v", err)
	}
	if p, _, _ := pbr.counts(); p != 1 {
		t.Fatalf("test enc.7z prompts = %d, want 1", p)
	}
	if res.Status != StatusOK || res.FileCount != 6 || res.FolderCount != 3 {
		t.Fatalf("test enc.7z result = %+v", res)
	}
	if winLiveComObjects() != 0 {
		t.Fatalf("COM objects alive after enc.7z test: %d", winLiveComObjects())
	}

	// Wrong password: header-encrypted 7z open fails; do not misreport as success.
	wbr := &winTestBridge{password: wrong}
	_, err = b.inspect(enc7z, wbr)
	if err == nil {
		t.Fatalf("enc.7z wrong password unexpectedly opened")
	}
	if oe := winTestOpenError(t, err); oe.Status != StatusWrongPassword {
		t.Fatalf("enc.7z wrong password status = %v", oe.Status)
	}
	if winLiveComObjects() != 0 {
		t.Fatalf("COM objects alive after wrong password: %d", winLiveComObjects())
	}
	// Prompt cancelled: controlled cancellation, no leak.
	cbr := &winTestBridge{cancelPassword: true}
	_, err = b.inspect(enc7z, cbr)
	if err == nil {
		t.Fatalf("cancelled prompt unexpectedly opened")
	}
	if oe := winTestOpenError(t, err); oe.Status != StatusCancelled {
		t.Fatalf("prompt cancel status = %v", oe.Status)
	}
	if winLiveComObjects() != 0 {
		t.Fatalf("COM objects alive after prompt cancel: %d", winLiveComObjects())
	}

	// AES zip: headers are plain, extraction asks for the password.
	zbr := &winTestBridge{password: password}
	zinfo, err := b.inspect(encZip, zbr)
	if err != nil {
		t.Fatalf("inspect enc.zip: %v", err)
	}
	if p, _, _ := zbr.counts(); p != 0 {
		t.Fatalf("inspect enc.zip prompts = %d, want 0", p)
	}
	if zinfo.Format != "zip" || len(zinfo.Items) != 9 {
		t.Fatalf("enc.zip header = %+v", *zinfo)
	}
	if !winTestFindItem(t, zinfo.Items, "in/hello.txt").IsEncrypted {
		t.Fatalf("enc.zip file not marked encrypted")
	}
	if winLiveComObjects() != 0 {
		t.Fatalf("COM objects alive after enc.zip inspect: %d", winLiveComObjects())
	}
	zbr = &winTestBridge{password: password}
	res, err = b.test(encZip, zbr)
	if err != nil {
		t.Fatalf("test enc.zip: %v", err)
	}
	if p, _, _ := zbr.counts(); p != 1 {
		t.Fatalf("test enc.zip prompts = %d, want 1", p)
	}
	if res.Status != StatusOK || res.FileCount != 6 || res.FolderCount != 3 {
		t.Fatalf("test enc.zip result = %+v", res)
	}
	if winLiveComObjects() != 0 {
		t.Fatalf("COM objects alive after enc.zip test: %d", winLiveComObjects())
	}
	// Wrong AES zip password: must not be ok; do not strongly claim wrongPassword vs corrupt.
	zbr = &winTestBridge{password: wrong}
	res, err = b.test(encZip, zbr)
	if err != nil {
		t.Fatalf("test enc.zip wrong password returned error: %v", err)
	}
	if res.Status == StatusOK || res.FailureCount == 0 {
		t.Fatalf("enc.zip wrong password result = %+v", res)
	}
	if res.Status != StatusFailed && res.Status != StatusWrongPassword {
		t.Fatalf("enc.zip wrong password status = %v", res.Status)
	}
	if winLiveComObjects() != 0 {
		t.Fatalf("COM objects alive after zip wrong password: %d", winLiveComObjects())
	}

	// Progress cancellation through the bridge callback.
	pcbr := &winTestBridge{cancelOnFirstProgress: true}
	res, err = b.test(sample7z, pcbr)
	if err != nil {
		t.Fatalf("test with progress cancel returned error: %v", err)
	}
	if res.Status != StatusCancelled {
		t.Fatalf("progress cancel status = %v, want cancelled", res.Status)
	}
	if winLiveComObjects() != 0 {
		t.Fatalf("COM objects alive after progress cancel: %d", winLiveComObjects())
	}

	// Read-only fail-closed: extract/create report unsupported and write nothing.
	temp := t.TempDir()
	dest := filepath.Join(temp, "extract-out")
	ebr := &winTestBridge{}
	if _, err := b.extract(sample7z, dest, ebr); err == nil {
		t.Fatalf("extract unexpectedly succeeded")
	} else if oe := winTestOpenError(t, err); oe.Status != StatusUnsupported {
		t.Fatalf("extract status = %v, want unsupported", oe.Status)
	}
	if _, err := os.Lstat(dest); !os.IsNotExist(err) {
		t.Fatalf("extract created destination: %v", err)
	}
	archiveOut := filepath.Join(temp, "created.7z")
	cres := b.create(CreateOptions{Archive: archiveOut, Format: "7z", Inputs: []string{sample7z}}, ebr)
	if cres.Status != StatusUnsupported {
		t.Fatalf("create status = %v, want unsupported", cres.Status)
	}
	if _, err := os.Lstat(archiveOut); !os.IsNotExist(err) {
		t.Fatalf("create created archive: %v", err)
	}
	if p, _, _ := ebr.counts(); p != 0 {
		t.Fatalf("fail-closed write ops prompted: %d", p)
	}
	if winLiveComObjects() != 0 {
		t.Fatalf("COM objects alive after fail-closed checks: %d", winLiveComObjects())
	}
}
