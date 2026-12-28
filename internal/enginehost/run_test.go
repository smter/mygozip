package enginehost

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mygozip/internal/archive"
	"mygozip/internal/safefs"
)

const publishPassword = `Pub-"Quo\te"-5!`

// publishWorkerPaths locates the private runtime snapshot for the host publish
// tests. It never reuses the verifier snapshots of tasks 69/70/73/78.
func publishWorkerPaths(t *testing.T) (string, string) {
	t.Helper()
	bin := os.Getenv("MYGOZIP_WORKER_BIN")
	if bin == "" {
		bin = filepath.Join(repoRoot(t), "tmp", "host-safe-publish", "runtime", "bin", "engine-worker")
	}
	abs, err := filepath.Abs(bin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(abs); err != nil {
		t.Skipf("publish runtime not built at %s; set MYGOZIP_WORKER_BIN", abs)
	}
	return abs, filepath.Dir(abs)
}

func publishWriteGates() archive.StageGates {
	return archive.StageGates{
		archive.GateRead: true, archive.GateExtractSafe: true, archive.GateCreate: true,
	}
}

func openPublishEngine(t *testing.T, gates archive.StageGates) *Engine {
	t.Helper()
	bin, moduleDir := publishWorkerPaths(t)
	e, err := OpenEngine(shortCtx(t), EngineOptions{WorkerPath: bin, ModuleDir: moduleDir, Gates: gates})
	if err != nil {
		t.Fatalf("OpenEngine: %v", err)
	}
	t.Cleanup(func() { _ = e.Close() })
	return e
}

func openPublishEngineAt(t *testing.T, workerPath, moduleDir string, gates archive.StageGates) *Engine {
	t.Helper()
	e, err := OpenEngine(shortCtx(t), EngineOptions{WorkerPath: workerPath, ModuleDir: moduleDir, Gates: gates})
	if err != nil {
		t.Fatalf("OpenEngine: %v", err)
	}
	t.Cleanup(func() { _ = e.Close() })
	return e
}

type publishFixtures struct {
	root, src, archives, inDir  string
	single7z, onedir7z, multi7z string
	singleZip, multiTar         string
	gzipPath                    string
	leadingTar, pairsTar        string
	enc7z, encZip, encZipCrypto string
	big7z, bigSize              string
	badCRC7z                    string
}

func newPublishFixtures(t *testing.T) *publishFixtures {
	t.Helper()
	root := t.TempDir()
	src := filepath.Join(root, "src")
	archives := filepath.Join(root, "archives")
	for _, dir := range []string{filepath.Join(src, "in", "sub"), filepath.Join(src, "in", "empty_dir"), filepath.Join(src, "other"), archives} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string][]byte{
		filepath.Join(src, "hello.txt"):          []byte("hello mygozip"),
		filepath.Join(src, "in", "a.txt"):        []byte("hello world\n"),
		filepath.Join(src, "in", "empty.txt"):    nil,
		filepath.Join(src, "in", "sub", "b.bin"): bytes.Repeat([]byte("mygozip compressible block\n"), 512),
		filepath.Join(src, "other", "other.txt"): []byte("other-content"),
		filepath.Join(src, "pairs", "a.txt"):     []byte("aaa"),
		filepath.Join(src, "pairs", "b.txt"):     []byte("bbb"),
	}
	for path, data := range files {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fx := &publishFixtures{root: root, src: src, archives: archives, inDir: filepath.Join(src, "in")}
	fx.single7z = publishOracleArchive(t, archives, src, "single.7z", []string{"-m0=LZMA2", "-mx=7"}, "hello.txt")
	fx.onedir7z = publishOracleArchive(t, archives, src, "onedir.7z", []string{"-m0=LZMA2", "-mx=7"}, "in")
	fx.multi7z = publishOracleArchive(t, archives, src, "multi.7z", []string{"-m0=LZMA2", "-mx=7"}, "hello.txt", "in")
	fx.singleZip = publishOracleArchive(t, archives, src, "single.zip", []string{"-tzip", "-mx=5"}, "hello.txt")
	fx.gzipPath = publishOracleArchive(t, archives, src, "single.gz", []string{"-tgzip", "-mx=5"}, "hello.txt")
	fx.multiTar = publishOracleArchive(t, archives, src, "multi.tar", []string{"-ttar"}, "hello.txt", "in")
	fx.leadingTar = filepath.Join(archives, "leading.tar")
	writePlannerTar(t, fx.leadingTar, []plannerTarEntry{
		{name: "./hello.txt", data: "leading hello"},
		{name: "./in", dir: true},
		{name: "./in/sub", dir: true},
		{name: "./in/sub/nested.txt", data: "nested-leading"},
	})
	fx.pairsTar = filepath.Join(archives, "pairs.tar")
	writePlannerTar(t, fx.pairsTar, []plannerTarEntry{{name: "a.txt", data: "aaa"}, {name: "b.txt", data: "bbb"}})
	fx.enc7z = publishOracleArchive(t, archives, src, "enc.7z", []string{"-m0=LZMA2", "-mx=7", "-p" + publishPassword, "-mhe=on"}, "hello.txt")
	fx.encZip = publishOracleArchive(t, archives, src, "enc.zip", []string{"-tzip", "-mem=AES256", "-mx=5", "-p" + publishPassword}, "hello.txt")
	fx.encZipCrypto = publishOracleArchive(t, archives, src, "enc-zc.zip", []string{"-tzip", "-mem=ZipCrypto", "-mx=5", "-p" + publishPassword}, "hello.txt")
	// A stored 7z whose data byte is flipped while its header stays intact:
	// Inspect succeeds, but extraction must fail the per-item CRC and must
	// never publish.
	bigSrc := filepath.Join(root, "crcsrc")
	if err := os.MkdirAll(bigSrc, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bigSrc, "payload.bin"), deterministicBytes("publish-crc", 96*1024), 0o644); err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(archives, "badcrc.7z")
	runOracle(t, bigSrc, "a", "-bso0", "-m0=Copy", "-mx=0", bad, "payload.bin")
	raw, err := os.ReadFile(filepath.Join(bigSrc, "payload.bin"))
	if err != nil {
		t.Fatal(err)
	}
	archiveBytes, err := os.ReadFile(bad)
	if err != nil {
		t.Fatal(err)
	}
	needle := raw[:64]
	idx := bytes.Index(archiveBytes, needle)
	if idx < 0 || idx+len(raw)/4 >= len(archiveBytes) {
		t.Fatalf("stored payload is not locatable in the 7z fixture")
	}
	archiveBytes[idx+len(raw)/4] ^= 0xff
	if err := os.WriteFile(bad, archiveBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	fx.badCRC7z = bad
	fx.big7z = filepath.Join(archives, "big.7z")
	fx.bigSize = "64"
	return fx
}

func publishOracleArchive(t *testing.T, archiveDir, cwd, name string, switches []string, sources ...string) string {
	t.Helper()
	archivePath := filepath.Join(archiveDir, name)
	args := append([]string{"a", "-bso0"}, switches...)
	args = append(args, archivePath)
	args = append(args, sources...)
	cmd := exec.Command(oracle7zz(t), args...)
	if cwd != "" {
		cmd.Dir = cwd
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("oracle fixture %s failed: %v args=%v out=%q", name, err, args, out)
	}
	return archivePath
}

func publishCopy(t *testing.T, src, dst string) {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// publishStageLeftovers fails the test when any private staging directory
// remains under the target after a Run.
func publishAssertNoStaging(t *testing.T, target string) {
	t.Helper()
	entries, err := os.ReadDir(target)
	if err != nil {
		if os.IsNotExist(err) {
			return
		}
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".mygozip-staging-") {
			t.Fatalf("staging directory left behind in %s: %s", target, entry.Name())
		}
	}
}

func publishSnapshot(t *testing.T, root string) map[string]writeTreeEntry {
	t.Helper()
	if _, err := os.Stat(root); err != nil {
		return map[string]writeTreeEntry{}
	}
	return writeSnapshot(t, root)
}

func publishTreeBytes(t *testing.T, root string) int64 {
	t.Helper()
	var total int64
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if d.IsDir() || d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			return ierr
		}
		total += info.Size()
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return total
}

func publishTreeLeaves(root string, snapshot map[string]writeTreeEntry) []string {
	var out []string
	for rel, entry := range snapshot {
		if entry.Kind == "file" || entry.Kind == "symlink" {
			out = append(out, filepath.Join(root, filepath.FromSlash(rel)))
		}
	}
	sort.Strings(out)
	return out
}

func publishSameStrings(t *testing.T, label string, got, want []string) {
	t.Helper()
	g := append([]string(nil), got...)
	w := append([]string(nil), want...)
	sort.Strings(g)
	sort.Strings(w)
	if strings.Join(g, "\n") != strings.Join(w, "\n") {
		t.Fatalf("%s = %v, want %v", label, g, w)
	}
}

func publishOracleTree(t *testing.T, archivePath, password string) string {
	t.Helper()
	out := t.TempDir()
	writeOracleExtract(t, archivePath, out, password)
	return out
}

func publishRef(t *testing.T, path string) archive.ArchiveRef {
	t.Helper()
	ref, err := archive.NewArchiveRef(path)
	if err != nil {
		t.Fatalf("NewArchiveRef(%s): %v", path, err)
	}
	return ref
}

// publishCopyTree copies a small runtime build tree into a private temp dir.
func publishCopyTree(t *testing.T, src, dst string) error {
	t.Helper()
	return filepath.WalkDir(src, func(p string, d os.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		rel, rerr := filepath.Rel(src, p)
		if rerr != nil {
			return rerr
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		info, ierr := d.Info()
		if ierr != nil {
			return ierr
		}
		data, rerr := os.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		return os.WriteFile(target, data, info.Mode().Perm())
	})
}

func publishFileDigest(t *testing.T, path string) (string, int64) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), int64(len(data))
}

// publishCustomRuntime copies the runtime build tree into a private temp dir,
// moves the real engine-worker aside, installs a wrapper at bin/engine-worker
// and updates only the copied build manifest's worker artifact hash to the
// wrapper. The handshake still verifies a real pinned runtime (Core + source
// provenance); the wrapper can inject a kill or a staged-output tamper.
func publishCustomRuntime(t *testing.T, body func(realWorker string) string) (workerPath, moduleDir string) {
	t.Helper()
	_, module := publishWorkerPaths(t)
	root := t.TempDir()
	if err := publishCopyTree(t, filepath.Dir(module), root); err != nil {
		t.Fatalf("copy runtime: %v", err)
	}
	binDir := filepath.Join(root, filepath.Base(module))
	realCopy := filepath.Join(root, "real-engine-worker")
	if err := os.Rename(filepath.Join(binDir, "engine-worker"), realCopy); err != nil {
		t.Fatalf("move real worker: %v", err)
	}
	workerPath = filepath.Join(binDir, "engine-worker")
	if err := os.WriteFile(workerPath, []byte(body(realCopy)), 0o755); err != nil {
		t.Fatalf("write wrapper worker: %v", err)
	}
	sum, size := publishFileDigest(t, workerPath)
	manifestPath := filepath.Join(binDir, "engine-build.json")
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("read copied manifest: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("decode copied manifest: %v", err)
	}
	arts, ok := m["artifacts"].(map[string]any)
	if !ok {
		t.Fatal("copied manifest has no artifacts map")
	}
	rel, err := filepath.Rel(root, workerPath)
	if err != nil {
		t.Fatal(err)
	}
	arts[filepath.ToSlash(rel)] = map[string]any{"sha256": sum, "bytes": size}
	updated, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestPath, updated, 0o644); err != nil {
		t.Fatalf("write copied manifest: %v", err)
	}
	return workerPath, binDir
}

// publishTamperWorker builds a Python proxy around the real worker. It forwards
// the framed protocol unchanged, except that before forwarding a successful
// extractApproved/createToStage done frame it flips one byte of the staged
// output under target. This injects a corrupted staging outcome after the
// worker's own success claim, proving the host verification refuses it.
func publishTamperWorker(t *testing.T, target, op string) (workerPath, moduleDir string) {
	t.Helper()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is required for the tamper proxy fixture")
	}
	code := strings.Join([]string{
		"import sys, os, json, struct, subprocess, glob, threading",
		"REAL = __REAL__",
		"TARGET = __TARGET__",
		"MODE = __MODE__",
		"child = subprocess.Popen([REAL] + sys.argv[1:], stdin=subprocess.PIPE, stdout=subprocess.PIPE, pass_fds=(3,))",
		"last_kind = {'v': ''}",
		"def read_frame(stream):",
		"    hdr = stream.read(4)",
		"    if len(hdr) < 4:",
		"        return None",
		"    n = struct.unpack('>I', hdr)[0]",
		"    data = stream.read(n)",
		"    if len(data) < n:",
		"        return None",
		"    return data",
		"def corrupt():",
		"    stages = sorted(glob.glob(os.path.join(TARGET, '.mygozip-staging-*')))",
		"    for stage in stages:",
		"        files = []",
		"        for root, _dirs, names in os.walk(stage):",
		"            for name in names:",
		"                p = os.path.join(root, name)",
		"                if os.path.isfile(p) and not os.path.islink(p):",
		"                    files.append(p)",
		"        files.sort()",
		"        if not files:",
		"            continue",
		"        with open(files[0], 'r+b') as f:",
		"            f.seek(0, os.SEEK_END)",
		"            size = f.tell()",
		"            if size <= 0:",
		"                continue",
		"            f.seek(size // 2)",
		"            b = f.read(1)",
		"            f.seek(size // 2)",
		"            f.write(bytes([b[0] ^ 0xff]))",
		"        return",
		"def pump_in():",
		"    while True:",
		"        data = read_frame(sys.stdin.buffer)",
		"        if data is None:",
		"            break",
		"        try:",
		"            last_kind['v'] = json.loads(data.decode('utf-8')).get('type', '')",
		"        except Exception:",
		"            pass",
		"        child.stdin.write(struct.pack('>I', len(data)) + data)",
		"        child.stdin.flush()",
		"    try:",
		"        child.stdin.close()",
		"    except Exception:",
		"        pass",
		"t = threading.Thread(target=pump_in, daemon=True)",
		"t.start()",
		"want = 'createToStage' if MODE == 'create' else 'extractApproved'",
		"while True:",
		"    data = read_frame(child.stdout)",
		"    if data is None:",
		"        break",
		"    if last_kind['v'] == want:",
		"        try:",
		"            msg = json.loads(data.decode('utf-8'))",
		"            if msg.get('type') == 'done' and msg.get('status') == 'ok':",
		"                corrupt()",
		"        except Exception:",
		"            pass",
		"    sys.stdout.buffer.write(struct.pack('>I', len(data)) + data)",
		"    sys.stdout.buffer.flush()",
		"rc = child.wait()",
		"sys.exit(rc)",
		"",
	}, "\n")
	code = strings.Replace(code, "__REAL__", strconv.Quote("REALPLACEHOLDER"), 1)
	code = strings.Replace(code, "__TARGET__", strconv.Quote(target), 1)
	code = strings.Replace(code, "__MODE__", strconv.Quote(op), 1)
	return publishCustomRuntime(t, func(realWorker string) string {
		return "#!" + python + "\n" + strings.Replace(code, strconv.Quote("REALPLACEHOLDER"), strconv.Quote(realWorker), 1)
	})
}

// publishPIDWorker builds a tiny wrapper that records its own PID and execs the
// real worker; the recorded PID is the real worker process and can be killed
// mid-operation from an OnEvent callback.
func publishPIDWorker(t *testing.T) (workerPath, moduleDir, pidFile string) {
	t.Helper()
	pidFile = filepath.Join(t.TempDir(), "worker.pids")
	workerPath, moduleDir = publishCustomRuntime(t, func(realWorker string) string {
		return "#!/bin/sh\necho $$ >> " + strconv.Quote(pidFile) + "\nexec " + strconv.Quote(realWorker) + " \"$@\"\n"
	})
	return workerPath, moduleDir, pidFile
}

func readLastPID(t *testing.T, pidFile string) (int, bool) {
	t.Helper()
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		return 0, false
	}
	lines := strings.Fields(string(raw))
	if len(lines) == 0 {
		return 0, false
	}
	pid, perr := strconv.Atoi(lines[len(lines)-1])
	if perr != nil {
		return 0, false
	}
	return pid, true
}

func killPID(pid int) {
	if pid <= 0 {
		return
	}
	if proc, err := os.FindProcess(pid); err == nil {
		_ = proc.Kill()
	}
}

// publishWriteBig creates a 64 MiB stored 7z archive under dir containing
// in/big.bin so extraction/creation progress fires while cancellation or a
// kill is still possible.
func publishBigArchive(t *testing.T, dir string) (archivePath, inDir string) {
	t.Helper()
	root := filepath.Join(dir, "bigsrc")
	inDir = filepath.Join(root, "in")
	if err := os.MkdirAll(inDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inDir, "big.bin"), deterministicBytes("publish-big", 64<<20), 0o644); err != nil {
		t.Fatal(err)
	}
	archivePath = filepath.Join(dir, "big.7z")
	runOracle(t, root, "a", "-bso0", "-m0=Copy", "-mx=0", archivePath, "in")
	return archivePath, inDir
}

func publishBigInput(t *testing.T, dir string) string {
	t.Helper()
	in := filepath.Join(dir, "bigin")
	if err := os.MkdirAll(in, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(in, "big.bin"), deterministicBytes("publish-big-input", 64<<20), 0o644); err != nil {
		t.Fatal(err)
	}
	return in
}

var (
	_ = context.Background
	_ = errors.New
	_ = fmt.Sprintf
	_ = sha256.New
	_ = hex.EncodeToString
	_ = sync.Once{}
	_ = atomic.Int32{}
	_ = time.Second
	_ = safefs.NoOverwrite
)
