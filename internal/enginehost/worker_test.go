package enginehost

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mygozip/internal/archive"
)

const fakeMarker = "s3cr3t-FRAME-77"

func TestMain(m *testing.M) {
	for i := 1; i < len(os.Args); i++ {
		if os.Args[i] == "--module-dir" && i+1 < len(os.Args) {
			os.Exit(fakeWorkerMain(os.Args[i+1]))
		}
	}
	os.Exit(m.Run())
}

type fakeScenario struct {
	Mode         string           `json:"mode"`
	Manifest     json.RawMessage  `json:"manifest"`
	Capabilities *RawCapabilities `json:"capabilities"`
	Protocol     int              `json:"protocol"`
	ABIVersion   uint32           `json:"abiVersion"`
	Limits       *Limits          `json:"limits"`
	Archive      *archiveWire     `json:"archive"`
	Progress     int              `json:"progress"`
	Files        int              `json:"files"`
	Folders      int              `json:"folders"`
	Failures     int              `json:"failures"`
	Stderr       string           `json:"stderr"`
	ExitCode     int              `json:"exitCode"`
	Variant      string           `json:"variant"`
	Paged        *pagedScenario   `json:"paged"`
	TouchSource  bool             `json:"touchSource"`
	CapsReply    *RawCapabilities `json:"capsReply"`
	Status       string           `json:"status"`
	Message      string           `json:"message"`
}

type fakeReq struct {
	Type     string  `json:"type"`
	ID       uint64  `json:"id"`
	Path     string  `json:"path"`
	Value    *string `json:"value"`
	PromptID uint64  `json:"promptId"`
}

func fakeReadReq(br *bufio.Reader) (fakeReq, bool) {
	payload, err := readFrame(br, MaxFrameBytes)
	if err != nil {
		return fakeReq{}, false
	}
	var r fakeReq
	if json.Unmarshal(payload, &r) != nil {
		return fakeReq{}, false
	}
	return r, true
}

func fakeWrite(v any) bool {
	b, err := json.Marshal(v)
	if err != nil {
		return false
	}
	return writeFrame(os.Stdout, b, MaxFrameBytes) == nil
}

func fakeWriteRaw(b []byte) {
	_, _ = os.Stdout.Write(b)
}

func fakeOK(code int) int {
	if code == 0 {
		return 7
	}
	return code
}

func fakeAck(sc *fakeScenario) map[string]any {
	return map[string]any{
		"type":         "helloAck",
		"protocol":     sc.Protocol,
		"abiVersion":   sc.ABIVersion,
		"manifest":     sc.Manifest,
		"capabilities": sc.Capabilities,
		"limits":       sc.Limits,
	}
}

func fakeWorkerMain(moduleDir string) int {
	raw, err := os.ReadFile(filepath.Join(moduleDir, "scenario.json"))
	if err != nil {
		return 2
	}
	var sc fakeScenario
	if err := json.Unmarshal(raw, &sc); err != nil {
		return 2
	}
	switch sc.Mode {
	case "exit-early":
		fmt.Fprint(os.Stderr, sc.Stderr)
		return fakeOK(sc.ExitCode)
	case "silent":
		time.Sleep(30 * time.Second)
		return 0
	}
	br := bufio.NewReaderSize(os.Stdin, 64<<10)
	hello, ok := fakeReadReq(br)
	if !ok || hello.Type != "hello" {
		return 2
	}
	if !fakeWrite(fakeAck(&sc)) {
		return 2
	}
	switch sc.Mode {
	case "handshake-only":
		for {
			if _, ok := fakeReadReq(br); !ok {
				return 0
			}
		}
	case "serve":
		return fakeServe(br, &sc)
	case "paged":
		return fakePagedServe(br, &sc)
	case "malformed":
		return fakeMalformed(br, &sc)
	case "hang":
		time.Sleep(30 * time.Second)
		return 0
	case "prompt-status":
		req, ok := fakeReadReq(br)
		if !ok {
			return 2
		}
		if !fakeWrite(map[string]any{"type": "prompt", "id": req.ID, "promptId": 1, "kind": "password", "message": "password required"}) {
			return 2
		}
		if _, ok := fakeReadReq(br); !ok {
			return 2
		}
		done := map[string]any{"type": "done", "id": req.ID, "status": statusOrOK(sc.Status)}
		if sc.Message != "" {
			done["message"] = sc.Message
		}
		fakeWrite(done)
		return 0
	case "prompt-crash":
		req, ok := fakeReadReq(br)
		if !ok {
			return 2
		}
		if !fakeWrite(map[string]any{"type": "prompt", "id": req.ID, "promptId": 1, "kind": "password", "message": "password required"}) {
			return 2
		}
		ans, ok := fakeReadReq(br)
		if !ok {
			return 2
		}
		value := ""
		if ans.Value != nil {
			value = *ans.Value
		}
		fmt.Fprintf(os.Stderr, "panic after password: %s\n", value)
		return 3
	case "exit-on-request":
		_, _ = fakeReadReq(br)
		fmt.Fprint(os.Stderr, sc.Stderr)
		return fakeOK(sc.ExitCode)
	}
	return 0
}

func fakeServe(br *bufio.Reader, sc *fakeScenario) int {
	for {
		req, ok := fakeReadReq(br)
		if !ok {
			return 0
		}
		switch req.Type {
		case "capabilities":
			reply := sc.Capabilities
			if sc.CapsReply != nil {
				reply = sc.CapsReply
			}
			if !fakeWrite(map[string]any{"type": "done", "id": req.ID, "status": "ok", "capabilities": reply}) {
				return 2
			}
		case "inspect":
			if sc.TouchSource && req.Path != "" {
				if f, err := os.OpenFile(req.Path, os.O_APPEND|os.O_WRONLY, 0); err == nil {
					_, _ = f.Write([]byte("changed"))
					_ = f.Close()
				}
			}
			done := map[string]any{"type": "done", "id": req.ID, "status": statusOrOK(sc.Status)}
			if sc.Message != "" {
				done["message"] = sc.Message
			}
			if sc.Status == "" || sc.Status == "ok" {
				done["archive"] = sc.Archive
			}
			if !fakeWrite(done) {
				return 2
			}
		case "test":
			for i := 0; i < sc.Progress; i++ {
				if !fakeWrite(map[string]any{"type": "progress", "id": req.ID, "completed": i + 1, "total": sc.Progress, "path": "p"}) {
					return 2
				}
			}
			done := map[string]any{"type": "done", "id": req.ID, "status": statusOrOK(sc.Status)}
			if sc.Message != "" {
				done["message"] = sc.Message
			}
			if sc.Status == "" || sc.Status == "ok" {
				done["fileCount"], done["folderCount"], done["failureCount"] = sc.Files, sc.Folders, sc.Failures
			}
			if !fakeWrite(done) {
				return 2
			}
		default:
			if !fakeWrite(map[string]any{"type": "error", "id": req.ID, "code": "invalidRequest", "message": "unsupported request"}) {
				return 2
			}
		}
	}
}

func fakeMalformed(br *bufio.Reader, sc *fakeScenario) int {
	req, ok := fakeReadReq(br)
	if !ok {
		return 2
	}
	id := req.ID
	var raw []byte
	switch sc.Variant {
	case "zero-length":
		raw = []byte{0, 0, 0, 0}
	case "oversized":
		raw = []byte{0x00, 0x80, 0x00, 0x01}
	case "truncated":
		hdr := make([]byte, 4)
		binary.BigEndian.PutUint32(hdr, 100)
		raw = append(hdr, []byte("short")...)
	case "bad-json":
		raw = []byte("{\"type\":\"" + fakeMarker + "\"")
	case "unknown-type":
		raw = rawFrame([]byte("{\"type\":\"" + fakeMarker + "\"}"))
	case "trailing":
		raw = append(rawFrame([]byte(fmt.Sprintf("{\"type\":\"done\",\"id\":%d,\"status\":\"ok\"}", id))), []byte("{\"x\":\""+fakeMarker+"\"}")...)
	case "unknown-field":
		raw = rawFrame([]byte(fmt.Sprintf("{\"type\":\"done\",\"id\":%d,\"status\":\"ok\",\"%s\":\"%s\"}", id, fakeMarker, fakeMarker)))
	case "bad-field":
		raw = rawFrame([]byte(fmt.Sprintf("{\"type\":\"done\",\"id\":\"%s\",\"status\":\"ok\"}", fakeMarker)))
	case "bad-status":
		raw = rawFrame([]byte(fmt.Sprintf("{\"type\":\"done\",\"id\":%d,\"status\":\"weird-%s\"}", id, fakeMarker)))
	case "wrong-id":
		raw = rawFrame([]byte(fmt.Sprintf("{\"type\":\"done\",\"id\":%d,\"status\":\"ok\"}", id+1000)))
	case "hello-again":
		raw = rawFrame(mustJSON(fakeAck(sc)))
	case "items-frame":
		raw = rawFrame([]byte(fmt.Sprintf("{\"type\":\"items\",\"id\":%d,\"seq\":1,\"items\":[],\"last\":true,\"x\":\"%s\"}", id, fakeMarker)))
	case "prompt-unexpected", "prompt-kind":
		kind := "password"
		if sc.Variant == "prompt-kind" {
			kind = "other"
		}
		raw = rawFrame([]byte(fmt.Sprintf("{\"type\":\"prompt\",\"id\":%d,\"promptId\":1,\"kind\":\"%s\",\"message\":\"%s\"}", id, kind, fakeMarker)))
	default:
		raw = rawFrame([]byte(fmt.Sprintf("{\"type\":\"done\",\"id\":%d,\"status\":\"ok\"}", id)))
	}
	fakeWriteRaw(raw)
	time.Sleep(150 * time.Millisecond)
	return 2
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func statusOrOK(s string) string {
	if s == "" {
		return "ok"
	}
	return s
}

type fakeSetup struct {
	root, binDir, moduleDir, workerPath, corePath string
	ackManifest                                   map[string]any
	diskBuild                                     map[string]any
	ackCaps                                       *RawCapabilities
	ackProtocol                                   int
	ackABI                                        uint32
	ackLimits                                     *Limits
	scenario                                      fakeScenario
	removeCore                                    bool
	omitManifest                                  bool
}

func fileDigest(t *testing.T, path string) (string, int64) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), int64(len(data))
}

func newFakeSetup(t *testing.T, mode string) *fakeSetup {
	t.Helper()
	root := t.TempDir()
	binDir := filepath.Join(root, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	workerPath := filepath.Join(binDir, "engine-worker")
	if err := os.Symlink(exe, workerPath); err != nil {
		t.Fatal(err)
	}
	corePath := filepath.Join(binDir, "NanaZip.Core.so")
	if err := os.WriteFile(corePath, []byte("fake-core-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	workerHash, workerBytes := fileDigest(t, workerPath)
	coreHash, coreBytes := fileDigest(t, corePath)
	caps := &RawCapabilities{
		Formats: []RawFormat{{Name: "7z", Extensions: []string{"7z"}, CanExtract: true, CanUpdate: true}},
		Codecs:  []RawCodec{{Name: "LZMA2", NumStreams: 1, CanEncode: true, CanDecode: true}},
		Hashers: []RawHasher{{Name: "CRC32", DigestSize: 4}},
	}
	upstream := map[string]any{
		"repository": "https://example.invalid/NanaZip.git",
		"tag":        "7.0.1935.0",
		"tagObject":  strings.Repeat("5", 40),
		"commit":     strings.Repeat("b", 40),
		"version":    "7.0.1935.0",
	}
	build := map[string]any{
		"schema":          1,
		"builtAt":         "2026-12-28T00:00:00Z",
		"protocolVersion": 1,
		"abiVersion":      2,
		"platform":        map[string]any{"os": runtime.GOOS, "arch": runtime.GOARCH},
		"upstream":        upstream,
		"source": map[string]any{
			"preparedTreeCommit": strings.Repeat("b", 40),
			"fileCount":          1,
			"patchOverallSha256": strings.Repeat("c", 64),
			"mileMobilityCommit": strings.Repeat("e", 40),
		},
		"patches":   []any{map[string]any{"file": "patches/0001.patch", "sha256": strings.Repeat("d", 64)}},
		"toolchain": map[string]any{"go": "test"},
		"flags":     map[string]any{"target": "test"},
		"artifacts": map[string]any{
			"bin/engine-worker":   map[string]any{"sha256": workerHash, "bytes": workerBytes},
			"bin/NanaZip.Core.so": map[string]any{"sha256": coreHash, "bytes": coreBytes},
		},
		"licenses":     map[string]any{},
		"capabilities": caps,
		"scopeNotes":   []string{"fixture"},
	}
	manifest := map[string]any{
		"name":            "mygozip-engine-worker",
		"protocolVersion": 1,
		"abiVersion":      2,
		"upstream":        upstream,
		"patches":         []any{map[string]any{"file": "patches/0001.patch", "sha256": strings.Repeat("d", 64), "origin": "test"}},
		"scopeNotes":      []string{"fixture"},
		"build":           build,
	}
	return &fakeSetup{
		root: root, binDir: binDir, moduleDir: binDir, workerPath: workerPath, corePath: corePath,
		ackManifest: manifest, diskBuild: build, ackCaps: caps, ackProtocol: 1, ackABI: 2,
		ackLimits: &Limits{MaxFrameBytes: MaxFrameBytes}, scenario: fakeScenario{Mode: mode},
	}
}

func cloneMap(t *testing.T, m map[string]any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func (f *fakeSetup) mutateBothBuilds(t *testing.T, fn func(build map[string]any)) {
	t.Helper()
	ack := cloneMap(t, f.ackManifest)
	build := ack["build"].(map[string]any)
	fn(build)
	f.ackManifest = ack
	f.diskBuild = cloneMap(t, build)
}

func (f *fakeSetup) start(t *testing.T) *Client {
	t.Helper()
	if !f.omitManifest {
		raw, err := json.MarshalIndent(f.diskBuild, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.moduleDir, "engine-build.json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if f.removeCore {
		_ = os.Remove(f.corePath)
	}
	f.scenario.Manifest = mustJSON(f.ackManifest)
	f.scenario.Capabilities = f.ackCaps
	f.scenario.Protocol = f.ackProtocol
	f.scenario.ABIVersion = f.ackABI
	f.scenario.Limits = f.ackLimits
	if err := os.WriteFile(filepath.Join(f.moduleDir, "scenario.json"), mustJSON(f.scenario), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := Start(f.workerPath, f.moduleDir)
	if err != nil {
		t.Fatalf("start fake worker: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func errObject(t *testing.T, err error) *Error {
	t.Helper()
	var ee *Error
	if !errors.As(err, &ee) {
		t.Fatalf("error is not *enginehost.Error: %v (%T)", err, err)
	}
	return ee
}

func requireCode(t *testing.T, err error, want ErrorCode) *Error {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error %s, got nil", want)
	}
	ee := errObject(t, err)
	if ee.Code != want {
		t.Fatalf("error code = %s, want %s (%v)", ee.Code, want, err)
	}
	return ee
}

func shortCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

type promptFunc func(ctx context.Context, p Prompt) (Secret, error)

func (f promptFunc) Password(ctx context.Context, p Prompt) (Secret, error) { return f(ctx, p) }

func deterministicBytes(seed string, n int) []byte {
	out := make([]byte, 0, n)
	for i := 0; len(out) < n; i++ {
		sum := sha256.Sum256([]byte(fmt.Sprintf("%s-%d", seed, i)))
		out = append(out, sum[:]...)
	}
	return out[:n]
}

func writeSampleTree(t *testing.T) (root, inDir string) {
	t.Helper()
	root = t.TempDir()
	inDir = filepath.Join(root, "in")
	files := map[string][]byte{
		"hello.txt":      []byte("hello mygozip\n"),
		"中文笔记.txt":       []byte("中文内容 line 2\n"),
		"sub/nested.txt": []byte("nested file with more text\n"),
		"empty.txt":      nil,
		"blob.bin":       deterministicBytes("blob", 64*1024),
	}
	for name, data := range files {
		full := filepath.Join(inDir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root, inDir
}

func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func realWorkerPaths(t *testing.T) (string, string) {
	t.Helper()
	bin := os.Getenv("MYGOZIP_WORKER_BIN")
	if bin == "" {
		bin = filepath.Join(repoRoot(t), "tmp", "native-engine-worker", "build", "darwin-arm64", "bin", "engine-worker")
	}
	abs, err := filepath.Abs(bin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(abs); err != nil {
		t.Skipf("real engine-worker not built at %s; run native/scripts/build-macos.sh or set MYGOZIP_WORKER_BIN", abs)
	}
	return abs, filepath.Dir(abs)
}

func oracle7zz(t *testing.T) string {
	t.Helper()
	p := os.Getenv("MYGOZIP_ORACLE_7ZZ")
	if p == "" {
		p = "/opt/homebrew/bin/7zz"
	}
	if _, err := os.Stat(p); err != nil {
		t.Skipf("oracle 7zz not found at %s; set MYGOZIP_ORACLE_7ZZ", p)
	}
	return p
}

func runOracle(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command(oracle7zz(t), args...)
	if dir != "" {
		cmd.Dir = dir
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("oracle failed: %v\n%s", err, out)
	}
}

func makeOracleArchive(t *testing.T, root, archiveName string, args ...string) string {
	t.Helper()
	archive := filepath.Join(root, archiveName)
	full := append([]string{}, args...)
	full = append(full, archive, "in")
	runOracle(t, root, full...)
	return archive
}

func TestManifestIntegrityRejections(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(t *testing.T, f *fakeSetup)
		want   ErrorCode
	}{
		{"protocol mismatch", func(t *testing.T, f *fakeSetup) { f.ackProtocol = 2 }, CodeEngineProtocol},
		{"abi mismatch", func(t *testing.T, f *fakeSetup) { f.ackABI = 3 }, CodeEngineProtocol},
		{"limits mismatch", func(t *testing.T, f *fakeSetup) { f.ackLimits = &Limits{MaxFrameBytes: 1024} }, CodeEngineProtocol},
		{"capabilities mismatch", func(t *testing.T, f *fakeSetup) {
			caps := *f.ackCaps
			caps.Codecs = nil
			f.ackCaps = &caps
		}, CodeEngineProtocol},
		{"upstream mismatch", func(t *testing.T, f *fakeSetup) {
			m := cloneMap(t, f.ackManifest)
			up := m["upstream"].(map[string]any)
			up["commit"] = strings.Repeat("a", 40)
			f.ackManifest = m
		}, CodeEngineProtocol},
		{"disk build mismatch", func(t *testing.T, f *fakeSetup) {
			f.diskBuild = cloneMap(t, f.diskBuild)
			f.diskBuild["builtAt"] = "2026-12-29T00:00:00Z"
		}, CodeEngineProtocol},
		{"missing manifest", func(t *testing.T, f *fakeSetup) { f.omitManifest = true }, CodeEngineUnavailable},
		{"missing core", func(t *testing.T, f *fakeSetup) { f.removeCore = true }, CodeEngineUnavailable},
		{"worker artifact mismatch", func(t *testing.T, f *fakeSetup) {
			f.mutateBothBuilds(t, func(build map[string]any) {
				arts := build["artifacts"].(map[string]any)
				arts["bin/engine-worker"] = map[string]any{"sha256": strings.Repeat("0", 64), "bytes": 1}
			})
		}, CodeEngineUnavailable},
		{"platform mismatch", func(t *testing.T, f *fakeSetup) {
			f.mutateBothBuilds(t, func(build map[string]any) {
				build["platform"] = map[string]any{"os": "plan9", "arch": "mips"}
			})
		}, CodeEngineProtocol},
		{"build schema mismatch", func(t *testing.T, f *fakeSetup) {
			f.mutateBothBuilds(t, func(build map[string]any) { build["schema"] = 2 })
		}, CodeEngineProtocol},
		{"patch mismatch", func(t *testing.T, f *fakeSetup) {
			f.mutateBothBuilds(t, func(build map[string]any) {
				build["patches"] = []any{map[string]any{"file": "patches/0001.patch", "sha256": strings.Repeat("f", 64)}}
			})
		}, CodeEngineProtocol},
		{"missing core artifact", func(t *testing.T, f *fakeSetup) {
			f.mutateBothBuilds(t, func(build map[string]any) {
				delete(build["artifacts"].(map[string]any), "bin/NanaZip.Core.so")
			})
		}, CodeEngineUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeSetup(t, "handshake-only")
			tc.mutate(t, f)
			c := f.start(t)
			_, err := c.Hello(shortCtx(t))
			if err == nil {
				t.Fatalf("Hello accepted an invalid handshake")
			}
			requireCode(t, err, tc.want)
			if strings.Contains(err.Error(), fakeMarker) {
				t.Fatalf("handshake error echoed fixture marker: %v", err)
			}
		})
	}
}

func TestFakeInspectMappingAndProgressCoalescing(t *testing.T) {
	f := newFakeSetup(t, "serve")
	f.scenario.Archive = &archiveWire{
		Format: "Rar", Method: "LZMA2", PhysicalSize: 99, HeadersSize: 7, BlockCount: 2, ItemCount: 2, IsSolid: true,
		Items: []archiveItemWire{
			{Index: 0, Path: "dir", IsDirectory: true, HasSize: true},
			{Index: 1, Path: "dir/file.txt", Method: "LZMA2", Size: 12, PackedSize: 5, IsEncrypted: true, SymlinkTarget: "target", HasSize: true, HasPackedSize: true},
		},
	}
	f.scenario.Progress = 400
	f.scenario.Files = 1
	f.scenario.Folders = 2
	f.scenario.Failures = 0
	c := f.start(t)
	ctx := shortCtx(t)
	if _, err := c.Hello(ctx); err != nil {
		t.Fatalf("handshake: %v", err)
	}
	srcPath := filepath.Join(t.TempDir(), "sample.bin")
	if err := os.WriteFile(srcPath, []byte("fixture"), 0o644); err != nil {
		t.Fatal(err)
	}
	src, err := NewFileSource(srcPath)
	if err != nil {
		t.Fatalf("NewFileSource: %v", err)
	}
	listing, err := c.InspectIndexed(ctx, src, "")
	if err != nil {
		t.Fatalf("InspectIndexed: %v", err)
	}
	if listing.Format != archive.FormatRar || listing.Meta.RawFormat != "Rar" || listing.Meta.Method != "LZMA2" {
		t.Fatalf("format/meta = %+v", listing)
	}
	if listing.Meta.PhysicalSize != 99 || listing.Meta.HeadersSize != 7 || listing.Meta.BlockCount != 2 || listing.Meta.ItemCount != 2 || !listing.Meta.IsSolid {
		t.Fatalf("meta = %+v", listing.Meta)
	}
	if len(listing.Items) != 2 || listing.Items[0].Index != 0 || !listing.Items[0].Entry.Directory || listing.Items[1].Index != 1 {
		t.Fatalf("items = %+v", listing.Items)
	}
	got := listing.Items[1].Entry
	if got.Path != "dir/file.txt" || got.Size != 12 || got.PackedSize != 5 || got.Encrypted != true || got.Method != archive.Codec("LZMA2") || got.LinkTarget != "target" {
		t.Fatalf("mapped entry = %+v", got)
	}

	var calls atomic.Int32
	start := time.Now()
	res, err := c.Test(ctx, src, func(Progress) {
		calls.Add(1)
		time.Sleep(15 * time.Millisecond)
	})
	if err != nil {
		t.Fatalf("Test: %v", err)
	}
	if res.Files != 1 || res.Folders != 2 || res.Failures != 0 || len(res.ItemFailures) != 0 {
		t.Fatalf("TestResult = %+v", res)
	}
	if calls.Load() == 0 {
		t.Fatalf("no progress callback was delivered")
	}
	if calls.Load() >= 100 {
		t.Fatalf("progress was not coalesced: %d callbacks for 400 frames", calls.Load())
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("slow progress consumer blocked the operation: %v", elapsed)
	}
}

func TestSourceIntegrity(t *testing.T) {
	ctx := shortCtx(t)
	root := t.TempDir()
	file := filepath.Join(root, "source.bin")
	if err := os.WriteFile(file, []byte("original"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := NewFileSource("relative.bin"); err == nil {
		t.Fatalf("relative path accepted")
	} else {
		requireCode(t, err, CodeInvalidRequest)
	}
	if _, err := NewFileSource(filepath.Join(root, "missing.bin")); err == nil {
		t.Fatalf("missing source accepted")
	} else {
		requireCode(t, err, CodeSourceUnavailable)
	}
	if _, err := NewFileSource(root); err == nil {
		t.Fatalf("directory source accepted")
	} else {
		requireCode(t, err, CodeInvalidRequest)
	}
	src, err := NewFileSource(file)
	if err != nil {
		t.Fatalf("NewFileSource: %v", err)
	}
	if src.Path() != file {
		t.Fatalf("Path() = %q", src.Path())
	}
	// Replaced before the request even reaches the worker.
	if err := os.WriteFile(file, []byte("changed before request"), 0o644); err != nil {
		t.Fatal(err)
	}
	f := newFakeSetup(t, "serve")
	f.scenario.Archive = &archiveWire{Format: "7z"}
	c := f.start(t)
	if _, err := c.Hello(ctx); err != nil {
		t.Fatalf("handshake: %v", err)
	}
	if _, err := c.InspectIndexed(ctx, src, ""); err == nil {
		t.Fatalf("changed source was accepted")
	} else {
		requireCode(t, err, CodeSourceChanged)
	}
	// Changed while the worker was reading it.
	f2 := newFakeSetup(t, "serve")
	f2.scenario.TouchSource = true
	f2.scenario.Archive = &archiveWire{Format: "7z"}
	c2 := f2.start(t)
	if _, err := c2.Hello(ctx); err != nil {
		t.Fatalf("handshake: %v", err)
	}
	fresh, err := NewFileSource(file)
	if err != nil {
		t.Fatalf("NewFileSource: %v", err)
	}
	if _, err := c2.InspectIndexed(ctx, fresh, ""); err == nil {
		t.Fatalf("source changed during inspect was accepted")
	} else {
		requireCode(t, err, CodeSourceChanged)
	}
}

func TestReadyAndClosedErrors(t *testing.T) {
	ctx := shortCtx(t)
	root := t.TempDir()
	srcPath := filepath.Join(root, "a.bin")
	if err := os.WriteFile(srcPath, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	src, err := NewFileSource(srcPath)
	if err != nil {
		t.Fatal(err)
	}
	f := newFakeSetup(t, "serve")
	c := f.start(t)
	if _, err := c.CapabilitiesRaw(ctx); err == nil {
		t.Fatalf("CapabilitiesRaw before Hello accepted")
	} else {
		requireCode(t, err, CodeNotReady)
	}
	if _, err := c.InspectIndexed(ctx, src, ""); err == nil {
		t.Fatalf("InspectIndexed before Hello accepted")
	} else {
		requireCode(t, err, CodeNotReady)
	}
	if _, err := c.Test(ctx, src, nil); err == nil {
		t.Fatalf("Test before Hello accepted")
	} else {
		requireCode(t, err, CodeNotReady)
	}
	if _, err := c.Hello(ctx); err != nil {
		t.Fatalf("Hello: %v", err)
	}
	if _, err := c.Hello(ctx); err != nil {
		t.Fatalf("second Hello: %v", err)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := c.CapabilitiesRaw(ctx); err == nil {
		t.Fatalf("CapabilitiesRaw after Close accepted")
	} else {
		requireCode(t, err, CodeClosed)
	}
	if _, err := c.Hello(ctx); err == nil {
		t.Fatalf("Hello after Close accepted")
	} else {
		requireCode(t, err, CodeClosed)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

func TestCapabilitiesReplyMustMatchHandshake(t *testing.T) {
	f := newFakeSetup(t, "serve")
	reply := *f.ackCaps
	reply.Codecs = nil
	f.scenario.CapsReply = &reply
	c := f.start(t)
	ctx := shortCtx(t)
	if _, err := c.Hello(ctx); err != nil {
		t.Fatalf("Hello: %v", err)
	}
	_, err := c.CapabilitiesRaw(ctx)
	requireCode(t, err, CodeEngineProtocol)
}

func TestMalformedWorkerFramesAreControlled(t *testing.T) {
	cases := []struct {
		variant         string
		useCapabilities bool
	}{
		{"zero-length", false},
		{"oversized", false},
		{"truncated", false},
		{"bad-json", false},
		{"unknown-type", false},
		{"trailing", false},
		{"unknown-field", false},
		{"bad-field", false},
		{"bad-status", false},
		{"wrong-id", false},
		{"hello-again", false},
		{"items-frame", false},
		{"prompt-unexpected", true},
		{"prompt-kind", false},
	}
	for _, tc := range cases {
		t.Run(tc.variant, func(t *testing.T) {
			f := newFakeSetup(t, "malformed")
			f.scenario.Variant = tc.variant
			c := f.start(t)
			ctx := shortCtx(t)
			if _, err := c.Hello(ctx); err != nil {
				t.Fatalf("fixture handshake failed: %v", err)
			}
			srcPath := filepath.Join(t.TempDir(), "src.bin")
			if err := os.WriteFile(srcPath, []byte("fixture"), 0o644); err != nil {
				t.Fatal(err)
			}
			src, err := NewFileSource(srcPath)
			if err != nil {
				t.Fatal(err)
			}
			var callErr error
			if tc.useCapabilities {
				_, callErr = c.CapabilitiesRaw(ctx)
			} else {
				_, callErr = c.InspectIndexed(ctx, src, "")
			}
			requireCode(t, callErr, CodeEngineProtocol)
			if strings.Contains(callErr.Error(), fakeMarker) {
				t.Fatalf("protocol error echoed rejected frame value: %v", callErr)
			}
			if _, err := c.CapabilitiesRaw(ctx); err == nil {
				t.Fatalf("client remained usable after a protocol violation")
			}
		})
	}
}

func TestCancelGraceKill(t *testing.T) {
	f := newFakeSetup(t, "hang")
	c := f.start(t)
	c.cancelGrace = 80 * time.Millisecond
	ctx := shortCtx(t)
	if _, err := c.Hello(ctx); err != nil {
		t.Fatalf("handshake: %v", err)
	}
	srcPath := filepath.Join(t.TempDir(), "src.bin")
	if err := os.WriteFile(srcPath, []byte("fixture"), 0o644); err != nil {
		t.Fatal(err)
	}
	src, err := NewFileSource(srcPath)
	if err != nil {
		t.Fatal(err)
	}
	cctx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		_, err := c.InspectIndexed(cctx, src, "")
		done <- err
	}()
	time.Sleep(100 * time.Millisecond)
	cancel()
	var callErr error
	select {
	case callErr = <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("cancelled call did not return")
	}
	ee := requireCode(t, callErr, CodeCancelled)
	if !ee.Killed {
		t.Fatalf("grace kill was not reported: %+v", ee)
	}
	select {
	case <-c.waitDone:
	default:
		t.Fatalf("worker was not reaped after grace kill")
	}
}

func TestRequestTimeoutKillsAfterGrace(t *testing.T) {
	f := newFakeSetup(t, "hang")
	c := f.start(t)
	c.cancelGrace = 80 * time.Millisecond
	if _, err := c.Hello(shortCtx(t)); err != nil {
		t.Fatalf("handshake: %v", err)
	}
	srcPath := filepath.Join(t.TempDir(), "src.bin")
	if err := os.WriteFile(srcPath, []byte("fixture"), 0o644); err != nil {
		t.Fatal(err)
	}
	src, err := NewFileSource(srcPath)
	if err != nil {
		t.Fatal(err)
	}
	deadlineCtx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err = c.InspectIndexed(deadlineCtx, src, "")
	ee := requireCode(t, err, CodeTimeout)
	if !ee.Killed {
		t.Fatalf("timeout kill was not reported: %+v", ee)
	}
	select {
	case <-c.waitDone:
	default:
		t.Fatalf("worker was not reaped after timeout")
	}
}

func TestHandshakeTimeoutKillsWorker(t *testing.T) {
	f := newFakeSetup(t, "silent")
	c := f.start(t)
	c.cancelGrace = 80 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err := c.Hello(ctx)
	ee := requireCode(t, err, CodeTimeout)
	if !ee.Killed {
		t.Fatalf("handshake timeout kill was not reported: %+v", ee)
	}
	select {
	case <-c.waitDone:
	default:
		t.Fatalf("worker was not reaped after handshake timeout")
	}
}

func TestWorkerStderrSanitization(t *testing.T) {
	t.Run("startup stderr is safe before any secret", func(t *testing.T) {
		f := newFakeSetup(t, "exit-early")
		f.scenario.Stderr = "startup exploded: missing thing\n"
		f.scenario.ExitCode = 7
		c := f.start(t)
		_, err := c.Hello(shortCtx(t))
		ee := requireCode(t, err, CodeEngineUnavailable)
		if ee.ExitCode != 7 {
			t.Fatalf("exit code = %d, want 7", ee.ExitCode)
		}
		if !strings.Contains(ee.Message, "startup exploded") {
			t.Fatalf("safe startup stderr is missing: %q", ee.Message)
		}
	})
	t.Run("crash stderr is omitted after a secret", func(t *testing.T) {
		f := newFakeSetup(t, "prompt-crash")
		c := f.start(t)
		ctx := shortCtx(t)
		if _, err := c.Hello(ctx); err != nil {
			t.Fatalf("handshake: %v", err)
		}
		secret := "s3cr3t-PROMPT-PASSWORD-42"
		srcPath := filepath.Join(t.TempDir(), "src.bin")
		if err := os.WriteFile(srcPath, []byte("fixture"), 0o644); err != nil {
			t.Fatal(err)
		}
		src, err := NewFileSource(srcPath)
		if err != nil {
			t.Fatal(err)
		}
		pctx := WithPrompter(ctx, promptFunc(func(ctx context.Context, p Prompt) (Secret, error) {
			if p.Kind != "password" {
				t.Errorf("prompt kind = %q", p.Kind)
			}
			return NewSecret([]byte(secret)), nil
		}))
		_, err = c.Test(pctx, src, nil)
		ee := requireCode(t, err, CodeEngineCrashed)
		if ee.ExitCode != 3 {
			t.Fatalf("exit code = %d, want 3", ee.ExitCode)
		}
		if !strings.Contains(ee.Message, "credentials were sent") {
			t.Fatalf("sanitized error does not explain the omitted stderr: %q", ee.Message)
		}
		for _, text := range []string{err.Error(), c.stderr.Text()} {
			if strings.Contains(text, secret) {
				t.Fatalf("secret leaked after a password was sent: %q", text)
			}
		}
	})
	t.Run("crash stderr is included when no secret was sent", func(t *testing.T) {
		f := newFakeSetup(t, "exit-on-request")
		f.scenario.Stderr = "worker exploded: io failure\n"
		f.scenario.ExitCode = 9
		c := f.start(t)
		ctx := shortCtx(t)
		if _, err := c.Hello(ctx); err != nil {
			t.Fatalf("handshake: %v", err)
		}
		srcPath := filepath.Join(t.TempDir(), "src.bin")
		if err := os.WriteFile(srcPath, []byte("fixture"), 0o644); err != nil {
			t.Fatal(err)
		}
		src, err := NewFileSource(srcPath)
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.InspectIndexed(ctx, src, "")
		ee := requireCode(t, err, CodeEngineCrashed)
		if ee.ExitCode != 9 {
			t.Fatalf("exit code = %d, want 9", ee.ExitCode)
		}
		if !strings.Contains(ee.Message, "worker exploded") {
			t.Fatalf("safe crash stderr is missing: %q", ee.Message)
		}
	})
}

func passwordPrompter(pw string, counter *atomic.Int32) promptFunc {
	return func(ctx context.Context, p Prompt) (Secret, error) {
		if counter != nil {
			counter.Add(1)
		}
		if p.Kind != "password" || p.Message == "" {
			return Secret{}, errors.New("invalid password prompt")
		}
		return NewSecret([]byte(pw)), nil
	}
}

func TestRealWorkerHandshakeInspectTest(t *testing.T) {
	bin, moduleDir := realWorkerPaths(t)
	oracle7zz(t)
	root, _ := writeSampleTree(t)
	seven := makeOracleArchive(t, root, "sample.7z", "a", "-bso0", "-m0=LZMA2", "-mx=7")
	zip := makeOracleArchive(t, root, "sample.zip", "a", "-bso0", "-tzip", "-mx=5")
	c, err := Start(bin, moduleDir)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	ctx := shortCtx(t)
	manifest, err := c.Hello(ctx)
	if err != nil {
		t.Fatalf("Hello: %v", err)
	}
	if manifest.Protocol != ProtocolVersion || manifest.ABIVersion != SupportedABIVersion {
		t.Fatalf("protocol/abi = %d/%d", manifest.Protocol, manifest.ABIVersion)
	}
	if manifest.Upstream.Tag != "7.0.1935.0" || manifest.Upstream.Commit != "b41904d1c7d5ea8401af91b107f8f6c9411d3df5" {
		t.Fatalf("upstream provenance = %+v", manifest.Upstream)
	}
	if len(manifest.Artifacts) == 0 || len(manifest.Capabilities.Formats) == 0 || manifest.Platform.OS != runtime.GOOS || manifest.Platform.Arch != runtime.GOARCH {
		t.Fatalf("manifest is incomplete: %+v", manifest)
	}
	caps, err := c.CapabilitiesRaw(ctx)
	if err != nil {
		t.Fatalf("CapabilitiesRaw: %v", err)
	}
	if !reflect.DeepEqual(caps, manifest.Capabilities) {
		t.Fatalf("CapabilitiesRaw differs from the verified handshake snapshot")
	}
	formatNames := map[string]bool{}
	for _, f := range caps.Formats {
		formatNames[f.Name] = true
	}
	for _, name := range []string{"7z", "zip", "Rar"} {
		if !formatNames[name] {
			t.Fatalf("live formats do not include %q", name)
		}
	}
	codecNames := map[string]bool{}
	for _, codec := range caps.Codecs {
		codecNames[codec.Name] = true
	}
	for _, name := range []string{"LZMA2", "Deflate", "AES256CBC"} {
		if !codecNames[name] {
			t.Fatalf("live codecs do not include %q", name)
		}
	}
	hasherNames := map[string]bool{}
	for _, h := range caps.Hashers {
		hasherNames[h.Name] = true
	}
	for _, name := range []string{"CRC32", "SHA256"} {
		if !hasherNames[name] {
			t.Fatalf("live hashers do not include %q", name)
		}
	}
	expectedSizes := map[string]int64{
		"in/hello.txt":      int64(len("hello mygozip\n")),
		"in/中文笔记.txt":       int64(len("中文内容 line 2\n")),
		"in/sub/nested.txt": int64(len("nested file with more text\n")),
		"in/empty.txt":      0,
		"in/blob.bin":       64 * 1024,
	}
	for _, tc := range []struct {
		path   string
		format archive.Format
	}{
		{seven, archive.Format7z},
		{zip, archive.FormatZip},
	} {
		src, err := NewFileSource(tc.path)
		if err != nil {
			t.Fatalf("NewFileSource: %v", err)
		}
		listing, err := c.InspectIndexed(ctx, src, "")
		if err != nil {
			t.Fatalf("%s inspect: %v", filepath.Base(tc.path), err)
		}
		if listing.Format != tc.format || listing.Meta.RawFormat != string(tc.format) {
			t.Fatalf("%s format = %q raw %q", filepath.Base(tc.path), listing.Format, listing.Meta.RawFormat)
		}
		if listing.Meta.ItemCount != 7 || len(listing.Items) != 7 {
			t.Fatalf("%s itemCount=%d items=%d, want 7", filepath.Base(tc.path), listing.Meta.ItemCount, len(listing.Items))
		}
		dirs := map[string]bool{}
		files := map[string]int64{}
		for i, item := range listing.Items {
			if item.Index != uint32(i) {
				t.Fatalf("%s item %d has index %d", filepath.Base(tc.path), i, item.Index)
			}
			if item.Entry.Directory {
				dirs[item.Entry.Path] = true
				continue
			}
			files[item.Entry.Path] = item.Entry.Size
		}
		if !dirs["in"] || !dirs["in/sub"] || len(dirs) != 2 {
			t.Fatalf("%s directories = %v", filepath.Base(tc.path), dirs)
		}
		if !reflect.DeepEqual(files, expectedSizes) {
			t.Fatalf("%s files = %v, want %v", filepath.Base(tc.path), files, expectedSizes)
		}
		var progress atomic.Int32
		res, err := c.Test(ctx, src, func(Progress) { progress.Add(1) })
		if err != nil {
			t.Fatalf("%s test: %v", filepath.Base(tc.path), err)
		}
		if res.Files != 5 || res.Folders != 2 || res.Failures != 0 || len(res.ItemFailures) != 0 {
			t.Fatalf("%s TestResult = %+v", filepath.Base(tc.path), res)
		}
		if progress.Load() == 0 {
			t.Fatalf("%s test delivered no progress", filepath.Base(tc.path))
		}
		_, err = c.InspectIndexed(ctx, src, archive.FormatRar)
		requireCode(t, err, CodeUnsupported)
		if _, err := c.CapabilitiesRaw(ctx); err != nil {
			t.Fatalf("worker was not usable after rejected hint: %v", err)
		}
	}
	if err := c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := c.CapabilitiesRaw(ctx); err == nil {
		t.Fatalf("CapabilitiesRaw after Close accepted")
	} else {
		requireCode(t, err, CodeClosed)
	}
}

func TestRealWorkerEncryptedPrompt(t *testing.T) {
	bin, moduleDir := realWorkerPaths(t)
	oracle7zz(t)
	root, _ := writeSampleTree(t)
	// 7-Zip on macOS rejects non-ASCII Zip passwords, so the Unicode password
	// covers the header-encrypted 7z and the ASCII quote/backslash password
	// covers AES-256 Zip; both exercise JSON answer escaping.
	password7z := "密碼-\"Quo\\te\"-#7"
	passwordZip := "Zip-\"Quo\\te\"-#7"
	enc7z := makeOracleArchive(t, root, "enc.7z", "a", "-bso0", "-m0=LZMA2", "-mx=7", "-p"+password7z, "-mhe=on")
	encZip := makeOracleArchive(t, root, "enc.zip", "a", "-bso0", "-tzip", "-mem=AES256", "-mx=5", "-p"+passwordZip)
	c, err := Start(bin, moduleDir)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	ctx := shortCtx(t)
	if _, err := c.Hello(ctx); err != nil {
		t.Fatalf("Hello: %v", err)
	}
	type encCase struct {
		name, path, password string
	}
	cases := []encCase{{"enc.7z", enc7z, password7z}, {"enc.zip", encZip, passwordZip}}
	var prompts atomic.Int32
	type capturedPassword struct {
		backing []byte
		secret  Secret
	}
	var captured []capturedPassword
	recordPrompter := func(pw string) promptFunc {
		return func(ctx context.Context, p Prompt) (Secret, error) {
			prompts.Add(1)
			if p.Kind != "password" || p.Message == "" {
				return Secret{}, errors.New("invalid password prompt")
			}
			secret := NewSecret([]byte(pw))
			captured = append(captured, capturedPassword{backing: secret.box.read(), secret: secret})
			return secret, nil
		}
	}
	for _, tc := range cases {
		src, err := NewFileSource(tc.path)
		if err != nil {
			t.Fatalf("NewFileSource: %v", err)
		}
		pctx := WithPrompter(ctx, recordPrompter(tc.password))
		listing, err := c.InspectIndexed(pctx, src, "")
		if err != nil {
			t.Fatalf("%s inspect with password: %v", tc.name, err)
		}
		if len(listing.Items) != 7 {
			t.Fatalf("%s inspect items = %d", tc.name, len(listing.Items))
		}
		res, err := c.Test(pctx, src, nil)
		if err != nil {
			t.Fatalf("%s test with password: %v", tc.name, err)
		}
		if res.Files != 5 || res.Folders != 2 || res.Failures != 0 {
			t.Fatalf("%s TestResult = %+v", tc.name, res)
		}
	}
	if len(captured) == 0 {
		t.Fatalf("no password secrets were captured")
	}
	for i, got := range captured {
		if left := got.secret.box.read(); left != nil {
			t.Fatalf("captured secret %d still exposes %d bytes after the answer", i, len(left))
		}
		for j, b := range got.backing {
			if b != 0 {
				t.Fatalf("captured secret %d backing byte %d survived the answer", i, j)
			}
		}
	}
	t.Logf("captured %d password secrets; shared backing bytes are wiped", len(captured))
	// 7z header encryption prompts for inspect and test; Zip AES leaves names
	// readable, so inspect needs no password while test prompts once.
	if got := prompts.Load(); got < 3 || got > 4 {
		t.Fatalf("correct-password prompts = %d, want 3 or 4", got)
	}
	wrongPassword := "wrong-password-MARKER-7"
	for _, tc := range cases {
		src, err := NewFileSource(tc.path)
		if err != nil {
			t.Fatalf("NewFileSource: %v", err)
		}
		wctx := WithPrompter(ctx, passwordPrompter(wrongPassword, nil))
		_, err = c.Test(wctx, src, nil)
		if err == nil {
			t.Fatalf("%s accepted the wrong password", tc.name)
		}
		ee := errObject(t, err)
		switch ee.RawStatus {
		case RawWrongPassword:
			if ee.Code != CodeWrongPassword {
				t.Fatalf("%s explicit wrongPassword mapped to %s", tc.name, ee.Code)
			}
		case RawFailed:
			if ee.Code != CodeWrongPasswordUnknown {
				t.Fatalf("%s ambiguous failed mapped to %s, want WrongPasswordUnknown", tc.name, ee.Code)
			}
		default:
			t.Fatalf("%s wrong password raw status = %q code = %s", tc.name, ee.RawStatus, ee.Code)
		}
		if strings.Contains(err.Error(), wrongPassword) || strings.Contains(err.Error(), tc.password) {
			t.Fatalf("%s wrong-password error leaked a secret: %v", tc.name, err)
		}
	}
	// A wrong password does not kill the worker; the correct one still works.
	for _, tc := range cases {
		src, err := NewFileSource(tc.path)
		if err != nil {
			t.Fatalf("NewFileSource: %v", err)
		}
		if _, err := c.Test(WithPrompter(ctx, passwordPrompter(tc.password, nil)), src, nil); err != nil {
			t.Fatalf("%s test after wrong password: %v", tc.name, err)
		}
	}
	// No prompter is a stable host error, not an automatic empty password.
	src, err := NewFileSource(enc7z)
	if err != nil {
		t.Fatalf("NewFileSource: %v", err)
	}
	if _, err := c.Test(ctx, src, nil); err == nil {
		t.Fatalf("encrypted archive tested without a prompter")
	} else {
		requireCode(t, err, CodePasswordRequired)
	}
	if _, err := c.CapabilitiesRaw(ctx); err != nil {
		t.Fatalf("worker was not usable after a cancelled prompt: %v", err)
	}
	// Cancelling the context while the prompter waits must cancel the worker
	// request without killing the worker.
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	entered := make(chan struct{})
	var once sync.Once
	blocking := WithPrompter(cctx, promptFunc(func(pctx context.Context, p Prompt) (Secret, error) {
		once.Do(func() { close(entered) })
		<-pctx.Done()
		return Secret{}, pctx.Err()
	}))
	done := make(chan error, 1)
	go func() {
		_, err := c.Test(blocking, src, nil)
		done <- err
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatalf("blocking prompter was not called")
	}
	cancel()
	select {
	case err := <-done:
		requireCode(t, err, CodeCancelled)
	case <-time.After(5 * time.Second):
		t.Fatalf("Test did not return after cancelling the prompt")
	}
	if _, err := c.CapabilitiesRaw(ctx); err != nil {
		t.Fatalf("worker was not usable after prompt cancellation: %v", err)
	}
	for _, secret := range []string{password7z, passwordZip, wrongPassword} {
		if text := c.stderr.Text(); strings.Contains(text, secret) {
			t.Fatalf("worker stderr contains a password")
		}
	}
}

func TestRealWorkerKilledWhileIdle(t *testing.T) {
	bin, moduleDir := realWorkerPaths(t)
	c, err := Start(bin, moduleDir)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	ctx := shortCtx(t)
	if _, err := c.Hello(ctx); err != nil {
		t.Fatalf("Hello: %v", err)
	}
	if err := c.cmd.Process.Kill(); err != nil {
		t.Fatalf("kill worker: %v", err)
	}
	if _, err := c.CapabilitiesRaw(ctx); err == nil {
		t.Fatalf("CapabilitiesRaw succeeded after the worker was killed")
	} else {
		requireCode(t, err, CodeEngineCrashed)
	}
	// The host survives and a fresh worker still handshakes.
	c2, err := Start(bin, moduleDir)
	if err != nil {
		t.Fatalf("Start after kill: %v", err)
	}
	t.Cleanup(func() { _ = c2.Close() })
	if _, err := c2.Hello(ctx); err != nil {
		t.Fatalf("Hello after kill: %v", err)
	}
}

func TestRealWorkerCancelDuringTest(t *testing.T) {
	bin, moduleDir := realWorkerPaths(t)
	oracle7zz(t)
	root := t.TempDir()
	bigDir := filepath.Join(root, "big")
	if err := os.MkdirAll(bigDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 800; i++ {
		name := filepath.Join(bigDir, fmt.Sprintf("part-%04d.bin", i))
		if err := os.WriteFile(name, deterministicBytes(fmt.Sprintf("part-%04d", i), 1024), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	big := filepath.Join(root, "big.7z")
	runOracle(t, root, "a", "-bso0", "-m0=Copy", big, "big")
	c, err := Start(bin, moduleDir)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	ctx := shortCtx(t)
	if _, err := c.Hello(ctx); err != nil {
		t.Fatalf("Hello: %v", err)
	}
	src, err := NewFileSource(big)
	if err != nil {
		t.Fatalf("NewFileSource: %v", err)
	}
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var once sync.Once
	res, err := c.Test(cctx, src, func(Progress) { once.Do(cancel) })
	if err == nil {
		t.Fatalf("Test completed after cancel in progress callback: %+v", res)
	}
	requireCode(t, err, CodeCancelled)
	if _, err := c.CapabilitiesRaw(ctx); err != nil {
		t.Fatalf("worker was not usable after cancel: %v", err)
	}
}

func TestRawStatusClassification(t *testing.T) {
	cases := []struct {
		status string
		want   ErrorCode
		raw    RawStatus
	}{
		{"unsupported", CodeUnsupported, RawUnsupported},
		{"notAnArchive", CodeNotAnArchive, RawNotAnArchive},
		{"failed", CodeCorrupt, RawFailed},
		{"io", CodeIO, RawIO},
		{"outOfMemory", CodeOutOfMemory, RawOutOfMemory},
		{"cancelled", CodeCancelled, RawCancelled},
		{"wrongPassword", CodeWrongPassword, RawWrongPassword},
	}
	for _, tc := range cases {
		t.Run(tc.status, func(t *testing.T) {
			f := newFakeSetup(t, "serve")
			f.scenario.Status = tc.status
			f.scenario.Message = "safe detail for " + tc.status
			c := f.start(t)
			ctx := shortCtx(t)
			if _, err := c.Hello(ctx); err != nil {
				t.Fatalf("Hello: %v", err)
			}
			srcPath := filepath.Join(t.TempDir(), "src.bin")
			if err := os.WriteFile(srcPath, []byte("fixture"), 0o644); err != nil {
				t.Fatal(err)
			}
			src, err := NewFileSource(srcPath)
			if err != nil {
				t.Fatal(err)
			}
			for _, call := range []struct {
				name string
				run  func() error
			}{
				{"inspect", func() error { _, err := c.InspectIndexed(ctx, src, ""); return err }},
				{"test", func() error { _, err := c.Test(ctx, src, nil); return err }},
			} {
				err := call.run()
				ee := requireCode(t, err, tc.want)
				if ee.RawStatus != tc.raw {
					t.Fatalf("%s raw status = %q, want %q", call.name, ee.RawStatus, tc.raw)
				}
				if !strings.Contains(ee.Message, "safe detail for "+tc.status) {
					t.Fatalf("%s safe worker message was dropped: %q", call.name, ee.Message)
				}
			}
		})
	}
}

func TestAmbiguousPasswordFailureIsNotAsserted(t *testing.T) {
	for _, tc := range []struct {
		status string
		want   ErrorCode
	}{
		{"failed", CodeWrongPasswordUnknown},
		{"wrongPassword", CodeWrongPassword},
	} {
		t.Run(tc.status, func(t *testing.T) {
			f := newFakeSetup(t, "prompt-status")
			f.scenario.Status = tc.status
			f.scenario.Message = "worker detail must not be echoed"
			c := f.start(t)
			ctx := shortCtx(t)
			if _, err := c.Hello(ctx); err != nil {
				t.Fatalf("Hello: %v", err)
			}
			srcPath := filepath.Join(t.TempDir(), "src.bin")
			if err := os.WriteFile(srcPath, []byte("fixture"), 0o644); err != nil {
				t.Fatal(err)
			}
			src, err := NewFileSource(srcPath)
			if err != nil {
				t.Fatal(err)
			}
			pctx := WithPrompter(ctx, passwordPrompter("answer-secret-1", nil))
			_, err = c.InspectIndexed(pctx, src, "")
			ee := requireCode(t, err, tc.want)
			if ee.RawStatus != RawStatus(tc.status) {
				t.Fatalf("raw status = %q, want %q", ee.RawStatus, tc.status)
			}
			if strings.Contains(err.Error(), "worker detail must not be echoed") {
				t.Fatalf("worker text was echoed after a password was sent: %v", err)
			}
			if tc.want == CodeWrongPasswordUnknown && !strings.Contains(ee.Message, "cannot be distinguished") {
				t.Fatalf("ambiguous password message is not explicit: %q", ee.Message)
			}
		})
	}
}
