//go:build windows

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func winFullTestCaps() Capabilities {
	return Capabilities{
		Formats: []formatInfo{{Name: "7z", Extensions: []string{"7z"}, CanExtract: true, CanUpdate: true}},
		Codecs:  []codecInfo{{Name: "LZMA2", NumStreams: 1, CanEncode: true, CanDecode: true}},
		Hashers: []hasherInfo{{Name: "CRC32", DigestSize: 4}},
	}
}

func winFullHash(t *testing.T, path string) (string, int64) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", filepath.Base(path), err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), int64(len(data))
}

type winFullFixture struct {
	root       string
	dir        string
	workerPath string
	manifest   map[string]any
}

// winFullAddFields adds a complete full-manifest group to m. workerPath is the
// executable whose artifact key must be present; dir is the module directory.
func winFullAddFields(t *testing.T, m map[string]any, dir, workerPath string, caps Capabilities) {
	t.Helper()
	var sm struct {
		Patches []winBuildPatch `json:"patches"`
	}
	if err := json.Unmarshal(sourceManifestJSON, &sm); err != nil {
		t.Fatalf("embedded source manifest: %v", err)
	}
	if len(sm.Patches) == 0 {
		t.Fatal("embedded source manifest has no patches")
	}
	m["source"] = map[string]any{
		"preparedTreeCommit": winUpstreamCommit,
		"fileCount":          4202,
		"patchOverallSha256": winExpectedPatchOverallSHA256,
		"mileMobilityCommit": winExpectedMileMobilityCommit,
	}
	m["patches"] = sm.Patches
	moduleBase := filepath.Base(dir)
	buildRoot := filepath.Dir(dir)
	workerAbs, err := filepath.Abs(workerPath)
	if err != nil {
		t.Fatalf("worker abs: %v", err)
	}
	workerRel, err := filepath.Rel(buildRoot, workerAbs)
	if err != nil {
		t.Fatalf("worker rel: %v", err)
	}
	artifacts := map[string]any{}
	workerSum, workerBytes := winFullHash(t, workerAbs)
	artifacts[filepath.ToSlash(workerRel)] = map[string]any{"sha256": workerSum, "bytes": workerBytes}
	origin := m["origin"].(map[string]any)
	for _, raw := range origin["files"].([]any) {
		f := raw.(map[string]any)
		artifacts[moduleBase+"/"+f["name"].(string)] = map[string]any{"sha256": f["sha256"], "bytes": f["bytes"]}
	}
	licenses := m["licenses"].(map[string]any)
	for _, raw := range licenses {
		l := raw.(map[string]any)
		artifacts[moduleBase+"/"+l["path"].(string)] = map[string]any{"sha256": l["sha256"], "bytes": l["bytes"]}
	}
	m["artifacts"] = artifacts
	m["capabilities"] = caps
}

func winFullBuildFixture(t *testing.T, caps Capabilities) winFullFixture {
	t.Helper()
	base := winTestEnv(t, "MYGOZIP_WINCOM_TEST_MODULE")
	root := t.TempDir()
	dir := filepath.Join(root, "runtime")
	winTestCopyTree(t, base, dir)
	workerPath := filepath.Join(dir, "engine-worker.exe")
	if err := os.WriteFile(workerPath, []byte("wincom-full-test-worker\n"), 0o755); err != nil {
		t.Fatalf("write synthetic worker: %v", err)
	}
	m := winTestReadManifest(t, dir)
	winFullAddFields(t, m, dir, workerPath, caps)
	winTestWriteManifest(t, dir, m)
	// Re-read so mutation tests operate on the same JSON-decoded shapes
	// ([]any / map[string]any) that a manifest on disk produces.
	m = winTestReadManifest(t, dir)
	return winFullFixture{root: root, dir: dir, workerPath: workerPath, manifest: m}
}

func winFullWriteRaw(t *testing.T, dir string, data []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "engine-build.json"), data, 0o644); err != nil {
		t.Fatalf("write raw engine-build.json: %v", err)
	}
}

func winFullMarshal(t *testing.T, m map[string]any) []byte {
	t.Helper()
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	return data
}

func TestWinComFullManifestValidation(t *testing.T) {
	caps := winFullTestCaps()
	fx := winFullBuildFixture(t, caps)
	mod, err := validateWindowsModuleAt(fx.dir, fx.workerPath)
	if err != nil {
		t.Fatalf("valid full manifest rejected: %v", err)
	}
	if !mod.fullManifest || mod.declaredCaps == nil {
		t.Fatalf("full manifest was not recorded: full=%v declared=%v", mod.fullManifest, mod.declaredCaps != nil)
	}
	if !reflect.DeepEqual(*mod.declaredCaps, caps) {
		t.Fatal("declared capabilities changed during validation")
	}
	// A padded document exactly at the size bound is still valid; one byte over
	// is rejected. This mirrors the strict SFX manifest bound.
	raw := winFullMarshal(t, fx.manifest)
	if len(raw) > winEngineBuildMaxBytes {
		t.Fatalf("fixture is already %d bytes", len(raw))
	}
	exact := append(append([]byte(nil), raw...), bytes.Repeat([]byte(" "), winEngineBuildMaxBytes-len(raw))...)
	winFullWriteRaw(t, fx.dir, exact)
	if _, err := validateWindowsModuleAt(fx.dir, fx.workerPath); err != nil {
		t.Fatalf("exact-size full manifest rejected: %v", err)
	}
	over := append(append([]byte(nil), exact...), ' ')
	winFullWriteRaw(t, fx.dir, over)
	if _, err := validateWindowsModuleAt(fx.dir, fx.workerPath); err == nil {
		t.Fatal("oversized full manifest accepted")
	}
	winTestWriteManifest(t, fx.dir, fx.manifest)

	// Legacy basic manifest (all four full fields absent) remains accepted.
	legacy := winFullBuildFixture(t, caps)
	for _, key := range []string{"source", "patches", "artifacts", "capabilities"} {
		delete(legacy.manifest, key)
	}
	winTestWriteManifest(t, legacy.dir, legacy.manifest)
	basic, err := validateWindowsModule(legacy.dir)
	if err != nil {
		t.Fatalf("legacy basic manifest rejected: %v", err)
	}
	if basic.fullManifest || basic.declaredCaps != nil {
		t.Fatal("legacy basic manifest was treated as full")
	}

	mutateCases := []struct {
		name   string
		mutate func(t *testing.T, f winFullFixture)
	}{
		{"missing source", func(t *testing.T, f winFullFixture) { delete(f.manifest, "source") }},
		{"missing patches", func(t *testing.T, f winFullFixture) { delete(f.manifest, "patches") }},
		{"missing artifacts", func(t *testing.T, f winFullFixture) { delete(f.manifest, "artifacts") }},
		{"missing capabilities", func(t *testing.T, f winFullFixture) { delete(f.manifest, "capabilities") }},
		{"only source present", func(t *testing.T, f winFullFixture) {
			for _, k := range []string{"patches", "artifacts", "capabilities"} {
				delete(f.manifest, k)
			}
		}},
		{"null source", func(t *testing.T, f winFullFixture) { f.manifest["source"] = nil }},
		{"null patches", func(t *testing.T, f winFullFixture) { f.manifest["patches"] = nil }},
		{"null artifacts", func(t *testing.T, f winFullFixture) { f.manifest["artifacts"] = nil }},
		{"null capabilities", func(t *testing.T, f winFullFixture) { f.manifest["capabilities"] = nil }},
		{"empty patches", func(t *testing.T, f winFullFixture) { f.manifest["patches"] = []any{} }},
		{"empty artifacts", func(t *testing.T, f winFullFixture) { f.manifest["artifacts"] = map[string]any{} }},
		{"empty capabilities", func(t *testing.T, f winFullFixture) { f.manifest["capabilities"] = map[string]any{} }},
		{"unknown top-level field", func(t *testing.T, f winFullFixture) { f.manifest["unexpected"] = true }},
		{"unknown source field", func(t *testing.T, f winFullFixture) {
			f.manifest["source"].(map[string]any)["unexpected"] = true
		}},
		{"unknown patch field", func(t *testing.T, f winFullFixture) {
			f.manifest["patches"].([]any)[0].(map[string]any)["unexpected"] = true
		}},
		{"unknown artifact field", func(t *testing.T, f winFullFixture) {
			for _, raw := range f.manifest["artifacts"].(map[string]any) {
				raw.(map[string]any)["unexpected"] = true
				break
			}
		}},
		{"unknown capability field", func(t *testing.T, f winFullFixture) {
			f.manifest["capabilities"].(map[string]any)["unexpected"] = true
		}},
		{"unknown format field", func(t *testing.T, f winFullFixture) {
			caps := f.manifest["capabilities"].(map[string]any)
			caps["formats"].([]any)[0].(map[string]any)["unexpected"] = true
		}},
		{"source prepared commit wrong", func(t *testing.T, f winFullFixture) {
			f.manifest["source"].(map[string]any)["preparedTreeCommit"] = strings.Repeat("0", 40)
		}},
		{"source mile commit wrong", func(t *testing.T, f winFullFixture) {
			f.manifest["source"].(map[string]any)["mileMobilityCommit"] = strings.Repeat("0", 40)
		}},
		{"source patch overall wrong", func(t *testing.T, f winFullFixture) {
			f.manifest["source"].(map[string]any)["patchOverallSha256"] = strings.Repeat("0", 64)
		}},
		{"source patch overall uppercase", func(t *testing.T, f winFullFixture) {
			f.manifest["source"].(map[string]any)["patchOverallSha256"] = strings.ToUpper(winExpectedPatchOverallSHA256)
		}},
		{"source fileCount zero", func(t *testing.T, f winFullFixture) {
			f.manifest["source"].(map[string]any)["fileCount"] = 0
		}},
		{"source fileCount negative", func(t *testing.T, f winFullFixture) {
			f.manifest["source"].(map[string]any)["fileCount"] = -1
		}},
		{"patch missing", func(t *testing.T, f winFullFixture) {
			p := f.manifest["patches"].([]any)
			f.manifest["patches"] = p[:1]
		}},
		{"patch extra", func(t *testing.T, f winFullFixture) {
			p := f.manifest["patches"].([]any)
			f.manifest["patches"] = append(p, map[string]any{"file": "patches/extra.patch", "sha256": strings.Repeat("0", 64)})
		}},
		{"patch order swapped", func(t *testing.T, f winFullFixture) {
			p := f.manifest["patches"].([]any)
			if len(p) < 2 {
				t.Fatal("fixture needs two patches")
			}
			p[0], p[1] = p[1], p[0]
		}},
		{"patch hash wrong", func(t *testing.T, f winFullFixture) {
			f.manifest["patches"].([]any)[0].(map[string]any)["sha256"] = strings.Repeat("0", 64)
		}},
		{"patch file wrong", func(t *testing.T, f winFullFixture) {
			f.manifest["patches"].([]any)[0].(map[string]any)["file"] = "patches/other.patch"
		}},
		{"capabilities empty formats", func(t *testing.T, f winFullFixture) {
			f.manifest["capabilities"].(map[string]any)["formats"] = []any{}
		}},
		{"capabilities duplicate format", func(t *testing.T, f winFullFixture) {
			caps := f.manifest["capabilities"].(map[string]any)
			formats := caps["formats"].([]any)
			caps["formats"] = append(formats, formats[0])
		}},
		{"capabilities duplicate codec", func(t *testing.T, f winFullFixture) {
			caps := f.manifest["capabilities"].(map[string]any)
			codecs := caps["codecs"].([]any)
			caps["codecs"] = append(codecs, codecs[0])
		}},
		{"capabilities duplicate hasher", func(t *testing.T, f winFullFixture) {
			caps := f.manifest["capabilities"].(map[string]any)
			hashers := caps["hashers"].([]any)
			caps["hashers"] = append(hashers, hashers[0])
		}},
		{"capabilities empty format name", func(t *testing.T, f winFullFixture) {
			f.manifest["capabilities"].(map[string]any)["formats"].([]any)[0].(map[string]any)["name"] = ""
		}},
		{"capabilities empty extension", func(t *testing.T, f winFullFixture) {
			f.manifest["capabilities"].(map[string]any)["formats"].([]any)[0].(map[string]any)["extensions"] = []any{""}
		}},
		{"artifact missing worker", func(t *testing.T, f winFullFixture) {
			arts := f.manifest["artifacts"].(map[string]any)
			for key := range arts {
				if strings.HasSuffix(key, "engine-worker.exe") {
					delete(arts, key)
					return
				}
			}
			t.Fatal("worker artifact not found")
		}},
		{"artifact missing core", func(t *testing.T, f winFullFixture) {
			arts := f.manifest["artifacts"].(map[string]any)
			for key := range arts {
				if strings.HasSuffix(key, "NanaZip.Core.dll") {
					delete(arts, key)
					return
				}
			}
			t.Fatal("core artifact not found")
		}},
		{"artifact missing license", func(t *testing.T, f winFullFixture) {
			arts := f.manifest["artifacts"].(map[string]any)
			for key := range arts {
				if strings.Contains(key, "/licenses/") {
					delete(arts, key)
					return
				}
			}
			t.Fatal("license artifact not found")
		}},
		{"artifact extra", func(t *testing.T, f winFullFixture) {
			f.manifest["artifacts"].(map[string]any)["runtime/extra.bin"] = map[string]any{"sha256": strings.Repeat("0", 64), "bytes": 1}
		}},
		{"artifact worker hash wrong", func(t *testing.T, f winFullFixture) {
			arts := f.manifest["artifacts"].(map[string]any)
			for key, raw := range arts {
				if strings.HasSuffix(key, "engine-worker.exe") {
					raw.(map[string]any)["sha256"] = strings.Repeat("0", 64)
					return
				}
			}
			t.Fatal("worker artifact not found")
		}},
		{"artifact worker bytes wrong", func(t *testing.T, f winFullFixture) {
			arts := f.manifest["artifacts"].(map[string]any)
			for key, raw := range arts {
				if strings.HasSuffix(key, "engine-worker.exe") {
					raw.(map[string]any)["bytes"] = 1
					return
				}
			}
			t.Fatal("worker artifact not found")
		}},
		{"artifact core hash wrong", func(t *testing.T, f winFullFixture) {
			arts := f.manifest["artifacts"].(map[string]any)
			for key, raw := range arts {
				if strings.HasSuffix(key, "NanaZip.Core.dll") {
					raw.(map[string]any)["sha256"] = strings.Repeat("0", 64)
					return
				}
			}
			t.Fatal("core artifact not found")
		}},
		{"artifact key traversal", func(t *testing.T, f winFullFixture) {
			arts := f.manifest["artifacts"].(map[string]any)
			for key, raw := range arts {
				if strings.HasSuffix(key, "engine-worker.exe") {
					delete(arts, key)
					arts["runtime/../runtime/engine-worker.exe"] = raw
					return
				}
			}
			t.Fatal("worker artifact not found")
		}},
		{"artifact key dot segment", func(t *testing.T, f winFullFixture) {
			arts := f.manifest["artifacts"].(map[string]any)
			for key, raw := range arts {
				if strings.HasSuffix(key, "engine-worker.exe") {
					delete(arts, key)
					arts["runtime/./engine-worker.exe"] = raw
					return
				}
			}
			t.Fatal("worker artifact not found")
		}},
		{"artifact key backslash", func(t *testing.T, f winFullFixture) {
			arts := f.manifest["artifacts"].(map[string]any)
			for key, raw := range arts {
				if strings.HasSuffix(key, "engine-worker.exe") {
					delete(arts, key)
					arts["runtime\\engine-worker.exe"] = raw
					return
				}
			}
			t.Fatal("worker artifact not found")
		}},
		{"artifact key absolute", func(t *testing.T, f winFullFixture) {
			arts := f.manifest["artifacts"].(map[string]any)
			for key, raw := range arts {
				if strings.HasSuffix(key, "engine-worker.exe") {
					delete(arts, key)
					arts["C:/runtime/engine-worker.exe"] = raw
					return
				}
			}
			t.Fatal("worker artifact not found")
		}},
		{"artifact key case alias", func(t *testing.T, f winFullFixture) {
			arts := f.manifest["artifacts"].(map[string]any)
			for key, raw := range arts {
				if strings.HasSuffix(key, "NanaZip.Core.dll") {
					delete(arts, key)
					arts[strings.Replace(key, "NanaZip.Core.dll", "NANAZIP.CORE.DLL", 1)] = raw
					return
				}
			}
			t.Fatal("core artifact not found")
		}},
		{"artifact key trailing space", func(t *testing.T, f winFullFixture) {
			arts := f.manifest["artifacts"].(map[string]any)
			for key, raw := range arts {
				if strings.HasSuffix(key, "NanaZip.Core.dll") {
					delete(arts, key)
					arts[key+" "] = raw
					return
				}
			}
			t.Fatal("core artifact not found")
		}},
	}
	for _, c := range mutateCases {
		t.Run(c.name, func(t *testing.T) {
			f := winFullBuildFixture(t, caps)
			c.mutate(t, f)
			winTestWriteManifest(t, f.dir, f.manifest)
			if _, err := validateWindowsModuleAt(f.dir, f.workerPath); err == nil {
				t.Fatalf("tampered full manifest was accepted: %s", c.name)
			}
		})
	}

	rawCases := []struct {
		name   string
		mutate func(t *testing.T, f winFullFixture) []byte
	}{
		{"duplicate top-level key", func(t *testing.T, f winFullFixture) []byte {
			raw := winFullMarshal(t, f.manifest)
			return append([]byte("{\"schema\":1,"), raw[1:]...)
		}},
		{"duplicate nested key", func(t *testing.T, f winFullFixture) []byte {
			raw := winFullMarshal(t, f.manifest)
			old := []byte("\"formats\":[{")
			if !bytes.Contains(raw, old) {
				t.Fatal("format marker not found")
			}
			return bytes.Replace(raw, old, []byte("\"formats\":[{\"name\":\"7z\","), 1)
		}},
		{"invalid utf8", func(t *testing.T, f winFullFixture) []byte {
			raw := winFullMarshal(t, f.manifest)
			return bytes.Replace(raw, []byte("\"7z\""), []byte{'"', '7', 0xff, '"'}, 1)
		}},
		{"trailing data", func(t *testing.T, f winFullFixture) []byte {
			raw := winFullMarshal(t, f.manifest)
			return append(raw, []byte(" trailing")...)
		}},
	}
	for _, c := range rawCases {
		t.Run(c.name, func(t *testing.T) {
			f := winFullBuildFixture(t, caps)
			winFullWriteRaw(t, f.dir, c.mutate(t, f))
			if _, err := validateWindowsModuleAt(f.dir, f.workerPath); err == nil {
				t.Fatalf("raw tampered manifest was accepted: %s", c.name)
			}
		})
	}

	t.Run("worker outside build root", func(t *testing.T) {
		f := winFullBuildFixture(t, caps)
		outside := filepath.Join(t.TempDir(), "engine-worker.exe")
		if err := os.WriteFile(outside, []byte("outside\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := validateWindowsModuleAt(f.dir, outside); err == nil {
			t.Fatal("worker outside the module build root was accepted")
		}
	})
}

func TestWinComFullManifestSourceConstantMatchesPatches(t *testing.T) {
	root := winFullFindRepoRoot()
	if root == "" {
		t.Skip("repository root not found; run from the repository checkout")
	}
	var sm struct {
		Dependency struct {
			Commit string `json:"commit"`
		} `json:"dependency"`
		Patches []struct {
			File   string `json:"file"`
			SHA256 string `json:"sha256"`
		} `json:"patches"`
	}
	if err := json.Unmarshal(sourceManifestJSON, &sm); err != nil {
		t.Fatalf("embedded source manifest: %v", err)
	}
	if sm.Dependency.Commit != winExpectedMileMobilityCommit {
		t.Fatalf("dependency commit = %q, want %q", sm.Dependency.Commit, winExpectedMileMobilityCommit)
	}
	var all bytes.Buffer
	for _, p := range sm.Patches {
		data, err := os.ReadFile(filepath.Join(root, "native", filepath.FromSlash(p.File)))
		if err != nil {
			t.Fatalf("read patch %s: %v", p.File, err)
		}
		sum := sha256.Sum256(data)
		if got := hex.EncodeToString(sum[:]); got != p.SHA256 {
			t.Fatalf("patch %s sha256 = %s, manifest says %s", p.File, got, p.SHA256)
		}
		all.Write(data)
	}
	sum := sha256.Sum256(all.Bytes())
	if got := hex.EncodeToString(sum[:]); got != winExpectedPatchOverallSHA256 {
		t.Fatalf("patchOverallSha256 = %s, want %s", got, winExpectedPatchOverallSHA256)
	}
}

func winFullFindRepoRoot() string {
	starts := []string{}
	if wd, err := os.Getwd(); err == nil {
		starts = append(starts, wd)
	}
	if exe, err := os.Executable(); err == nil {
		starts = append(starts, filepath.Dir(exe))
	}
	for _, start := range starts {
		dir := start
		for i := 0; i < 10; i++ {
			if _, err := os.Stat(filepath.Join(dir, "native", "worker", "manifest_source.json")); err == nil {
				return dir
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
	}
	return ""
}

func TestWinComFullArtifactKeySafety(t *testing.T) {
	valid := []string{
		"runtime/engine-worker.exe",
		"runtime/NanaZip.Core.dll",
		"runtime/licenses/NanaZip-License.md",
		"a/b/c",
	}
	for _, key := range valid {
		if !winSafeArtifactKey(key) {
			t.Errorf("safe key %q rejected", key)
		}
	}
	invalid := []string{
		"",
		"runtime/../x",
		"../runtime/x",
		"/runtime/x",
		"C:/runtime/x",
		"runtime\\x",
		"runtime//x",
		"runtime/./x",
		"runtime/x/",
		"runtime/x.",
		"runtime/x ",
		" runtime/x",
		"runtime/x\ny",
		"runtime/NUL",
		"runtime/CON.txt",
		"runtime/COM¹",
		"runtime/LPT².txt",
		"runtime/CONIN$",
		"runtime/CONOUT$",
		"runtime/x:stream",
		"runtime/..",
		"runtime/.",
		"runtime/x*",
		"runtime/x?",
	}
	for _, key := range invalid {
		if winSafeArtifactKey(key) {
			t.Errorf("unsafe key %q accepted", key)
		}
	}
}

func TestWinComFullLiveCapabilitiesComparison(t *testing.T) {
	declared := winFullTestCaps()
	mod := &winModule{declaredCaps: &declared}
	if err := mod.verifyLiveCapabilities(declared); err != nil {
		t.Fatalf("matching live capabilities rejected: %v", err)
	}
	extra := winFullTestCaps()
	extra.Formats = append(extra.Formats, formatInfo{Name: "zip", Extensions: []string{"zip"}, CanExtract: true})
	if err := mod.verifyLiveCapabilities(extra); err == nil {
		t.Fatal("extra live format accepted")
	}
	noCodecs := winFullTestCaps()
	noCodecs.Codecs = nil
	if err := mod.verifyLiveCapabilities(noCodecs); err == nil {
		t.Fatal("nil live codecs accepted against non-nil declared codecs")
	}
	basic := &winModule{}
	if err := basic.verifyLiveCapabilities(Capabilities{}); err != nil {
		t.Fatalf("basic manifest should not compare live capabilities: %v", err)
	}
}

func winFullLiveCaps(t *testing.T, mod *winModule) Capabilities {
	t.Helper()
	if err := winCoInitializeEx(); err != nil {
		t.Fatalf("CoInitializeEx: %v", err)
	}
	core, err := winLoadPrivateCore(mod)
	if err != nil {
		t.Fatalf("load private core: %v", err)
	}
	defer winFreeLibrary(core)
	exports, err := winResolveCoreExports(core)
	if err != nil {
		t.Fatalf("resolve core exports: %v", err)
	}
	formats, err := winEnumerateFormats(exports)
	if err != nil {
		t.Fatalf("enumerate formats: %v", err)
	}
	caps, err := winEnumerateCapabilities(exports, formats)
	if err != nil {
		t.Fatalf("enumerate capabilities: %v", err)
	}
	return caps
}

// TestWinComFullInitCapabilitiesGate exercises the real Windows Core load and
// the post-load capabilities gate. It is deliberately self-contained so it can
// be run alone (go test -run TestWinComFullInitCapabilitiesGate) without relying
// on other tests having loaded or unloaded the Core.
func TestWinComFullInitCapabilitiesGate(t *testing.T) {
	base := winTestEnv(t, "MYGOZIP_WINCOM_TEST_MODULE")
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	exeAbs, err := filepath.Abs(exe)
	if err != nil {
		t.Fatalf("exe abs: %v", err)
	}
	dir, err := os.MkdirTemp(filepath.Dir(exeAbs), "runtime-full-")
	if err != nil {
		t.Fatalf("create module dir beside test exe: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	winTestCopyTree(t, base, dir)

	before := winModuleHandle("NanaZip.Core.dll")
	m := winTestReadManifest(t, dir)
	winFullAddFields(t, m, dir, exeAbs, winFullTestCaps())
	winTestWriteManifest(t, dir, m)

	bad := &winComBackend{}
	if err := bad.init(dir); err == nil {
		t.Fatal("full manifest with wrong declared capabilities initialized")
	}
	if before == 0 && winModuleHandle("NanaZip.Core.dll") != 0 {
		t.Fatal("failed capabilities gate left the Core DLL loaded")
	}

	// Learn the live capabilities from the real Core, then declare them exactly
	// and initialize through the same production path.
	mod, err := validateWindowsModuleAt(dir, exeAbs)
	if err != nil {
		t.Fatalf("validate full fixture: %v", err)
	}
	live := winFullLiveCaps(t, mod)
	if len(live.Formats) == 0 {
		t.Fatal("live capabilities have no formats")
	}
	m = winTestReadManifest(t, dir)
	m["capabilities"] = live
	winTestWriteManifest(t, dir, m)

	good := &winComBackend{}
	if err := good.init(dir); err != nil {
		t.Fatalf("full manifest with live capabilities rejected: %v", err)
	}
	if got := good.capabilities(); !reflect.DeepEqual(got, live) {
		t.Fatal("initialized capabilities differ from the live snapshot")
	}
}
