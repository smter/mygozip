package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testTimeout   = 30 * time.Second
	testPassword  = "Correct-Horse-9!battery"
	wrongPassword = "wrong-password-123"
	secretMarker  = "s3cr3t-marker-42"
)

type testMessage struct {
	Type         string          `json:"type"`
	ID           uint64          `json:"id"`
	Status       string          `json:"status"`
	Message      string          `json:"message"`
	Code         string          `json:"code"`
	PromptID     uint64          `json:"promptId"`
	Kind         string          `json:"kind"`
	Completed    uint64          `json:"completed"`
	Total        uint64          `json:"total"`
	Path         string          `json:"path"`
	FileCount    *uint64         `json:"fileCount"`
	FolderCount  *uint64         `json:"folderCount"`
	FailureCount *uint64         `json:"failureCount"`
	Archive      *ArchiveInfo    `json:"archive"`
	Capabilities *Capabilities   `json:"capabilities"`
	Protocol     int             `json:"protocol"`
	ABIVersion   uint32          `json:"abiVersion"`
	Manifest     json.RawMessage `json:"manifest"`
	Limits       *limitsMsg      `json:"limits"`
}

type recvMsg struct {
	m   testMessage
	raw []byte
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

type workerProc struct {
	t         *testing.T
	cmd       *exec.Cmd
	stdin     io.WriteCloser
	stderr    *lockedBuffer
	msgs      chan recvMsg
	readDone  chan struct{}
	readErr   error
	waitDone  chan struct{}
	exitErr   error
	closeOnce sync.Once
}

func workerBinary(t *testing.T) string {
	t.Helper()
	if p := os.Getenv("MYGOZIP_WORKER_BIN"); p != "" {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("MYGOZIP_WORKER_BIN=%s: %v", p, err)
		}
		return p
	}
	p := "../../tmp/native-engine-worker/build/darwin-arm64/bin/engine-worker"
	if _, err := os.Stat(p); err != nil {
		t.Skipf("engine-worker not built at %s; run native/scripts/build-macos.sh or set MYGOZIP_WORKER_BIN", p)
	}
	return p
}

func startWorker(t *testing.T, args ...string) *workerProc {
	t.Helper()
	bin := workerBinary(t)
	cmd := exec.Command(bin, args...)
	stderr := &lockedBuffer{}
	cmd.Stderr = stderr
	// No test password is ever placed in the child environment.
	cmd.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin"}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("stdin pipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start worker: %v", err)
	}
	w := &workerProc{
		t:        t,
		cmd:      cmd,
		stdin:    stdin,
		stderr:   stderr,
		msgs:     make(chan recvMsg, 256),
		readDone: make(chan struct{}),
		waitDone: make(chan struct{}),
	}
	go func() {
		r := bufio.NewReaderSize(stdout, 64<<10)
		for {
			payload, err := ReadFrame(r, maxFrameBytes)
			if err != nil {
				w.readErr = err
				close(w.readDone)
				return
			}
			cp := append([]byte(nil), payload...)
			w.msgs <- recvMsg{raw: cp}
		}
	}()
	go func() {
		w.exitErr = cmd.Wait()
		close(w.waitDone)
	}()
	t.Cleanup(func() { w.shutdown() })
	return w
}

func (w *workerProc) send(t *testing.T, v any) {
	t.Helper()
	payload, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	w.sendRaw(t, payload)
}

func (w *workerProc) sendRaw(t *testing.T, payload []byte) {
	t.Helper()
	if err := WriteFrame(w.stdin, payload); err != nil {
		t.Fatalf("write frame: %v", err)
	}
}

func (w *workerProc) sendBytes(t *testing.T, b []byte) {
	t.Helper()
	if _, err := w.stdin.Write(b); err != nil {
		t.Fatalf("write raw: %v", err)
	}
}

func (w *workerProc) next(t *testing.T) recvMsg {
	t.Helper()
	deadline := time.After(testTimeout)
	for {
		select {
		case rm := <-w.msgs:
			if err := json.Unmarshal(rm.raw, &rm.m); err != nil {
				t.Fatalf("worker frame is not JSON: %v: %q", err, rm.raw)
			}
			return rm
		case <-w.readDone:
			select {
			case rm := <-w.msgs:
				if err := json.Unmarshal(rm.raw, &rm.m); err != nil {
					t.Fatalf("worker frame is not JSON: %v: %q", err, rm.raw)
				}
				return rm
			default:
				t.Fatalf("worker output closed (%v); stderr: %s", w.readErr, w.stderr.String())
			}
		case <-deadline:
			t.Fatalf("timed out waiting for worker frame; stderr: %s", w.stderr.String())
		}
	}
}

func (w *workerProc) shutdown() {
	w.closeOnce.Do(func() {
		_ = w.stdin.Close()
		select {
		case <-w.waitDone:
		case <-time.After(2 * time.Second):
			_ = w.cmd.Process.Kill()
			<-w.waitDone
		}
	})
}

func (w *workerProc) waitExit(t *testing.T) int {
	t.Helper()
	_ = w.stdin.Close()
	select {
	case <-w.waitDone:
	case <-time.After(testTimeout):
		_ = w.cmd.Process.Kill()
		<-w.waitDone
		t.Fatalf("worker did not exit; stderr: %s", w.stderr.String())
	}
	if w.exitErr == nil {
		return 0
	}
	if ee, ok := w.exitErr.(*exec.ExitError); ok {
		return ee.ExitCode()
	}
	t.Fatalf("wait: %v", w.exitErr)
	return -1
}

func handshake(t *testing.T, w *workerProc) recvMsg {
	t.Helper()
	w.send(t, helloMsg{Type: "hello", Protocol: protocolVersion, Client: "native-worker-e2e", AppVersion: "test"})
	rm := w.next(t)
	if rm.m.Type != "helloAck" {
		t.Fatalf("expected helloAck, got %s: %s", rm.m.Type, rm.raw)
	}
	return rm
}

type promptAnswer func(prompt testMessage) *string

func answerPassword(pw string) promptAnswer {
	return func(testMessage) *string { return &pw }
}

type finishResult struct {
	done     recvMsg
	progress int
	prompts  int
	failures []recvMsg
	raws     [][]byte
}

func (w *workerProc) finish(t *testing.T, answer promptAnswer) finishResult {
	t.Helper()
	res := finishResult{}
	for {
		rm := w.next(t)
		res.raws = append(res.raws, rm.raw)
		switch rm.m.Type {
		case "progress":
			res.progress++
		case "prompt":
			res.prompts++
			var value *string
			if answer != nil {
				value = answer(rm.m)
			}
			w.send(t, answerMsg{Type: "answer", PromptID: rm.m.PromptID, Value: value})
		case "itemFailure":
			res.failures = append(res.failures, rm)
		case "done", "error":
			res.done = rm
			return res
		default:
			t.Fatalf("unexpected worker frame type %q: %s", rm.m.Type, rm.raw)
		}
	}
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

func runOracle(t *testing.T, workdir string, args ...string) string {
	t.Helper()
	cmd := exec.Command(oracle7zz(t), args...)
	if workdir != "" {
		cmd.Dir = workdir
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("oracle %v failed: %v: %s", args, err, out)
	}
	return string(out)
}

func deterministicBytes(seed string, n int) []byte {
	out := make([]byte, 0, n)
	for i := 0; len(out) < n; i++ {
		sum := sha256.Sum256([]byte(fmt.Sprintf("%s-%d", seed, i)))
		out = append(out, sum[:]...)
	}
	return out[:n]
}

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// makeSampleTree creates <tmp>/sample/in with text, unicode, nested, empty
// and binary files. It returns the sample directory and the input directory.
func makeSampleTree(t *testing.T) (string, string) {
	t.Helper()
	base := t.TempDir()
	sampleDir := filepath.Join(base, "sample")
	inDir := filepath.Join(sampleDir, "in")
	writeFile(t, filepath.Join(inDir, "hello.txt"), []byte("hello mygozip\n"))
	writeFile(t, filepath.Join(inDir, "unicode.txt"), []byte("中文内容 line 2\n"))
	writeFile(t, filepath.Join(inDir, "sub", "nested.txt"), []byte("nested file with more text\n"))
	writeFile(t, filepath.Join(inDir, "empty.txt"), nil)
	writeFile(t, filepath.Join(inDir, "blob.bin"), deterministicBytes("blob", 64*1024))
	return sampleDir, inDir
}

func sha256File(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func fileHashes(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		out[filepath.ToSlash(rel)] = sha256File(t, path)
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	return out
}

func compareTrees(t *testing.T, wantRoot, gotRoot string) {
	t.Helper()
	want := fileHashes(t, wantRoot)
	got := fileHashes(t, gotRoot)
	if len(want) == 0 {
		t.Fatalf("no files under %s", wantRoot)
	}
	var problems []string
	for rel, sum := range want {
		if got[rel] != sum {
			problems = append(problems, fmt.Sprintf("%s: want %s got %s", rel, sum, got[rel]))
		}
	}
	for rel := range got {
		if _, ok := want[rel]; !ok {
			problems = append(problems, "extra file "+rel)
		}
	}
	sort.Strings(problems)
	if len(problems) > 0 {
		t.Fatalf("tree mismatch %s vs %s:\n%s", wantRoot, gotRoot, strings.Join(problems, "\n"))
	}
}

func extractWithOracle(t *testing.T, archive, outDir string, password string) {
	t.Helper()
	args := []string{"x", "-y", "-o" + outDir}
	if password != "" {
		args = append(args, "-p"+password)
	}
	args = append(args, archive)
	runOracle(t, "", args...)
}

func createOracleSample(t *testing.T, sampleDir, name string, args ...string) string {
	t.Helper()
	archive := filepath.Join(sampleDir, name)
	full := append([]string{}, args...)
	full = append(full, archive, "in")
	runOracle(t, sampleDir, full...)
	return archive
}
