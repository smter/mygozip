//go:build windows

package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"

	"mygozip/internal/safefs"
)

func (b *winTestBridge) detail() (prompts, progress int, failure string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.prompts, b.progress, b.lastFailure
}

const winUnicode7zPass = `7z-密碼-🔐-Q"uote\Back`

// winOfficialZipCreationBlocked records the Wine 11 limitation for the
// official assets: K7Base.dll imports KERNEL32 SystemTimeToTzSpecificLocalTimeEx
// and TzSpecificLocalTimeToSystemTimeEx, which this Wine build lacks. Real
// Windows provides them, so the skip is gated by the explicit Wine marker set
// by test-windows-wine.sh; without it the test attempts the real creation.
// MYGOZIP_WINCOM_TEST_WINE_ZIP_PROBE=1 runs the crashing probe on purpose.
func winOfficialZipCreationBlocked(t *testing.T, b *winComBackend, format string) {
	t.Helper()
	if format != "zip" || b.module == nil || b.module.originKind != "official-msix" {
		return
	}
	if os.Getenv("MYGOZIP_WINCOM_TEST_WINE_ZIP_BLOCKED") != "1" {
		return
	}
	if os.Getenv("MYGOZIP_WINCOM_TEST_WINE_ZIP_PROBE") == "1" {
		return
	}
	t.Skip("official x64 ZIP creation is blocked under Wine 11: K7Base.dll imports unimplemented KERNEL32 SystemTimeToTzSpecificLocalTimeEx/TzSpecificLocalTimeToSystemTimeEx; real Windows provides these APIs but is unverified here")
}

func winWriteWork(t *testing.T) string {
	t.Helper()
	if v := os.Getenv("MYGOZIP_WINCOM_TEST_WRITE_WORK"); v != "" {
		if err := os.MkdirAll(v, 0o755); err != nil {
			t.Fatalf("create write work: %v", err)
		}
		return v
	}
	return t.TempDir()
}

func winWriteEntries(t *testing.T, info *ArchiveInfo) ([]approvedEntryMsg, map[uint32]*approvedEntry, []safefs.OutputMappingFile) {
	t.Helper()
	msgs := make([]approvedEntryMsg, 0, len(info.Items))
	maps := make([]safefs.OutputMappingFile, 0, len(info.Items))
	for _, item := range info.Items {
		rel, err := safefs.ParseRelativePath(item.Path)
		if err != nil {
			t.Fatalf("inspect path %q: %v", item.Path, err)
		}
		kind := "file"
		kindConst := safefs.OutputFile
		switch {
		case item.IsDirectory:
			kind, kindConst = "dir", safefs.OutputDir
		case item.SymlinkTarget != "":
			kind, kindConst = "symlink", safefs.OutputSymlink
		}
		msgs = append(msgs, approvedEntryMsg{Index: item.Index, Path: rel.String(), Kind: kind, LinkTarget: item.SymlinkTarget})
		maps = append(maps, safefs.OutputMappingFile{Path: rel, Kind: kindConst, LinkTarget: item.SymlinkTarget, Overwrite: safefs.NoOverwrite()})
	}
	entries, _, err := parseApprovedEntries(msgs)
	if err != nil {
		t.Fatalf("approved entries: %v", err)
	}
	return msgs, entries, maps
}

func winWriteIndices(entries []approvedEntryMsg) []uint32 {
	out := make([]uint32, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Index)
	}
	return out
}

type winTreeEntry struct {
	dir  bool
	data []byte
}

func winReadTree(t *testing.T, root string) map[string]winTreeEntry {
	t.Helper()
	out := make(map[string]winTreeEntry)
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		if info.IsDir() {
			out[rel] = winTreeEntry{dir: true}
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		out[rel] = winTreeEntry{data: data}
		return nil
	})
	if err != nil {
		t.Fatalf("read tree %s: %v", root, err)
	}
	return out
}

func winCompareTrees(t *testing.T, wantRoot, gotRoot string) {
	t.Helper()
	want := winReadTree(t, wantRoot)
	got := winReadTree(t, gotRoot)
	var keys []string
	for k := range want {
		keys = append(keys, k)
	}
	for k := range got {
		if _, ok := want[k]; !ok {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		w, wok := want[k]
		g, gok := got[k]
		if !wok || !gok {
			t.Errorf("tree path %q: want=%v got=%v", k, wok, gok)
			continue
		}
		if w.dir != g.dir {
			t.Errorf("tree path %q: dir want=%v got=%v", k, w.dir, g.dir)
			continue
		}
		if !w.dir && !bytes.Equal(w.data, g.data) {
			t.Errorf("tree path %q: bytes differ", k)
		}
	}
	if t.Failed() {
		t.Fatalf("tree mismatch between %s and %s", wantRoot, gotRoot)
	}
}

func winCommitStage(t *testing.T, root *safefs.Root, stage *safefs.Stage, maps []safefs.OutputMappingFile) {
	t.Helper()
	if _, err := root.Commit(stage, maps); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if _, err := root.Cleanup(stage); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
}

func TestWinComWriteDirectExtract(t *testing.T) {
	module := winTestEnv(t, "MYGOZIP_WINCOM_TEST_MODULE")
	fixtures := winTestEnv(t, "MYGOZIP_WINCOM_TEST_FIXTURES")
	work := winWriteWork(t)
	b := &winComBackend{}
	if err := b.init(module); err != nil {
		t.Fatalf("init: %v", err)
	}
	cases := []struct {
		name string
		pass string
	}{
		{name: "sample.7z"},
		{name: "sample.zip"},
		{name: "enc.7z", pass: "win-pass-123"},
		{name: "enc.zip", pass: "win-pass-123"},
		{name: "enc-unicode.7z", pass: winUnicode7zPass},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			target := filepath.Join(work, "direct-extract-"+tc.name)
			_ = os.RemoveAll(target)
			root, err := safefs.OpenRoot(target, safefs.RootOptions{Create: true})
			if err != nil {
				t.Fatalf("OpenRoot: %v", err)
			}
			defer root.Close()
			stage, err := root.Stage()
			if err != nil {
				t.Fatalf("Stage: %v", err)
			}
			defer root.Cleanup(stage)
			archive := filepath.Join(fixtures, tc.name)
			ibr := &winTestBridge{password: tc.pass}
			info, err := b.inspect(archive, ibr)
			if err != nil {
				t.Fatalf("inspect: %v", err)
			}
			msgs, entries, maps := winWriteEntries(t, info)
			out := newStageOutput(stage, entries)
			ebr := &winTestBridge{password: tc.pass}
			res, err := b.extractApproved(archive, winWriteIndices(msgs), ebr, out)
			if err != nil {
				t.Fatalf("extractApproved: %v", err)
			}
			completed, aborted := out.Finish()
			if res.Status != StatusOK || res.FailureCount != 0 || !completed || aborted {
				_, _, failMsg := ebr.detail()
				t.Fatalf("extractApproved result=%+v completed=%v aborted=%v failure=%q", res, completed, aborted, failMsg)
			}
			if tc.pass != "" {
				if p, _, _ := ebr.detail(); p != 1 {
					t.Fatalf("encrypted extract prompts=%d, want 1", p)
				}
			}
			if winLiveComObjects() != 0 {
				t.Fatalf("COM objects alive after extract: %d", winLiveComObjects())
			}
			winCommitStage(t, root, stage, maps)
			winCompareTrees(t, filepath.Join(fixtures, "in"), filepath.Join(target, "in"))
		})
	}
	if winLiveComObjects() != 0 {
		t.Fatalf("COM objects alive after direct extraction: %d", winLiveComObjects())
	}
}

func TestWinComWriteDirectCreate(t *testing.T) {
	module := winTestEnv(t, "MYGOZIP_WINCOM_TEST_MODULE")
	fixtures := winTestEnv(t, "MYGOZIP_WINCOM_TEST_FIXTURES")
	work := winWriteWork(t)
	b := &winComBackend{}
	if err := b.init(module); err != nil {
		t.Fatalf("init: %v", err)
	}
	cases := []struct {
		name   string
		format string
		rel    string
		props  []Property
		pass   string
		enc    bool
	}{
		{name: "7z-maximum-x7", format: "7z", rel: "created-7z-max.7z", props: []Property{{Name: "x", Value: "7"}, {Name: "0", Value: "LZMA2"}, {Name: "d", Value: "8388608b"}, {Name: "memuse", Value: "80%"}}},
		{name: "7z-header-aes-x7", format: "7z", rel: "created-7z-header.7z", props: []Property{{Name: "x", Value: "7"}, {Name: "0", Value: "LZMA2"}, {Name: "memuse", Value: "80%"}, {Name: "he", Value: "on"}}, pass: winUnicode7zPass, enc: true},
		{name: "zip-aes256-x5", format: "zip", rel: "created-zip-aes.zip", props: []Property{{Name: "x", Value: "5"}, {Name: "m", Value: "Deflate"}, {Name: "memuse", Value: "80%"}, {Name: "em", Value: "AES256"}}, pass: "winzip-pass-123", enc: true},
		{name: "zip-zipcrypto-x5", format: "zip", rel: "created-zip-zc.zip", props: []Property{{Name: "x", Value: "5"}, {Name: "m", Value: "Deflate"}, {Name: "memuse", Value: "80%"}, {Name: "em", Value: "ZipCrypto"}}, pass: "winzip-pass-123", enc: true},
		{name: "zip-plain-x5", format: "zip", rel: "created-zip-plain.zip", props: []Property{{Name: "x", Value: "5"}, {Name: "m", Value: "Deflate"}, {Name: "memuse", Value: "80%"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			winOfficialZipCreationBlocked(t, b, tc.format)
			target := filepath.Join(work, "direct-create-"+tc.name)
			_ = os.RemoveAll(target)
			root, err := safefs.OpenRoot(target, safefs.RootOptions{Create: true})
			if err != nil {
				t.Fatalf("OpenRoot: %v", err)
			}
			defer root.Close()
			stage, err := root.Stage()
			if err != nil {
				t.Fatalf("Stage: %v", err)
			}
			defer root.Cleanup(stage)
			rel, err := safefs.ParseRelativePath(tc.rel)
			if err != nil {
				t.Fatalf("rel: %v", err)
			}
			out := newStageArchiveOutput(stage, rel)
			opts := CreateOptions{Archive: tc.rel, Format: tc.format, Inputs: []string{filepath.Join(fixtures, "in")}, Props: tc.props}
			if tc.pass != "" {
				pw := tc.pass
				opts.Password = &pw
			}
			br := &winTestBridge{}
			res, err := b.createToStage(tc.rel, opts, br, out)
			if err != nil {
				t.Fatalf("createToStage: %v", err)
			}
			if res.Status != StatusOK || res.FailureCount != 0 || !out.Finish() {
				_, _, failMsg := br.detail()
				t.Fatalf("createToStage result=%+v finished=%v failure=%q", res, out.Finish(), failMsg)
			}
			if winLiveComObjects() != 0 {
				t.Fatalf("COM objects alive after create: %d", winLiveComObjects())
			}
			winCommitStage(t, root, stage, []safefs.OutputMappingFile{{Path: rel, Kind: safefs.OutputFile, Overwrite: safefs.NoOverwrite()}})
			created := filepath.Join(target, tc.rel)
			ibr := &winTestBridge{password: tc.pass}
			info, err := b.inspect(created, ibr)
			if err != nil {
				t.Fatalf("inspect created archive: %v", err)
			}
			if info.Format != tc.format {
				t.Fatalf("created format = %q, want %q", info.Format, tc.format)
			}
			testRes, err := b.test(created, &winTestBridge{password: tc.pass})
			if err != nil || testRes.Status != StatusOK || testRes.FileCount != 6 || testRes.FolderCount != 3 {
				t.Fatalf("test created archive = %+v, %v", testRes, err)
			}
			itemPaths := make([]string, 0, len(info.Items))
			for _, it := range info.Items {
				itemPaths = append(itemPaths, it.Path)
			}
			sort.Strings(itemPaths)
			wantPaths := []string{"in", "in/blob.bin", "in/empty.txt", "in/empty_dir", "in/hello.txt", "in/space name.txt", "in/sub", "in/sub/nested.txt", "in/unicode_中文.txt"}
			if len(itemPaths) != len(wantPaths) {
				t.Fatalf("created item paths = %v", itemPaths)
			}
			for i := range wantPaths {
				if itemPaths[i] != wantPaths[i] {
					t.Fatalf("created item paths = %v", itemPaths)
				}
			}
		})
	}
	if winLiveComObjects() != 0 {
		t.Fatalf("COM objects alive after direct creation: %d", winLiveComObjects())
	}
}

type winProtoWorker struct {
	cmd      *exec.Cmd
	in       io.WriteCloser
	out      *bufio.Reader
	stderr   bytes.Buffer
	rawOut   []byte
	finished bool
}

func winStartWorker(t *testing.T, workerPath, module string, stage *safefs.Stage) (*winProtoWorker, int) {
	t.Helper()
	w := &winProtoWorker{}
	cmd := exec.Command(workerPath, "--module-dir", module)
	cmd.Stderr = &w.stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("stdin pipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	stageFD := 0
	var inherited *os.File
	if stage != nil {
		inherited, err = stage.InheritHandle()
		if err != nil {
			t.Fatalf("stage inherit handle: %v", err)
		}
		h := syscall.Handle(inherited.Fd())
		if h == 0 || h == syscall.InvalidHandle {
			t.Fatalf("invalid inherited stage handle")
		}
		stageFD = int(h)
		cmd.SysProcAttr = &syscall.SysProcAttr{AdditionalInheritedHandles: []syscall.Handle{h}}
	}
	if err := cmd.Start(); err != nil {
		if inherited != nil {
			inherited.Close()
		}
		t.Fatalf("start worker: %v", err)
	}
	if inherited != nil {
		inherited.Close()
	}
	w.cmd = cmd
	w.in = stdin
	w.out = bufio.NewReader(stdout)
	t.Cleanup(w.kill)
	return w, stageFD
}

func (w *winProtoWorker) kill() {
	if w.finished {
		return
	}
	_ = w.in.Close()
	if w.cmd.Process != nil {
		_ = w.cmd.Process.Kill()
	}
	_ = w.cmd.Wait()
	w.finished = true
}

func (w *winProtoWorker) finish(t *testing.T) (int, []byte) {
	t.Helper()
	_ = w.in.Close()
	err := w.cmd.Wait()
	w.finished = true
	if err == nil {
		return 0, w.stderr.Bytes()
	}
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode(), w.stderr.Bytes()
	}
	t.Fatalf("worker wait: %v", err)
	return -1, nil
}

func (w *winProtoWorker) send(v any) error {
	payload, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return WriteFrame(w.in, payload)
}

func (w *winProtoWorker) recv() (map[string]any, error) {
	payload, err := ReadFrame(w.out, maxFrameBytes)
	if err != nil {
		return nil, err
	}
	w.rawOut = append(w.rawOut, payload...)
	var m map[string]any
	if err := json.Unmarshal(payload, &m); err != nil {
		return nil, err
	}
	return m, nil
}

type winProtoOpts struct {
	password       string
	cancelPrompt   bool
	cancelProgress bool
	onProgress     func(completed uint64)
}

type winProtoReply struct {
	frame        map[string]any
	prompts      int
	progresses   int
	itemFailures []string
}

func (w *winProtoWorker) request(v any, opts winProtoOpts) (winProtoReply, error) {
	var reply winProtoReply
	if err := w.send(v); err != nil {
		return reply, err
	}
	cancelSent := false
	for {
		m, err := w.recv()
		if err != nil {
			return reply, err
		}
		switch m["type"] {
		case "prompt":
			reply.prompts++
			if opts.cancelPrompt {
				if err := w.send(map[string]any{"type": "cancel"}); err != nil {
					return reply, err
				}
			} else {
				if opts.password == "" {
					return reply, fmt.Errorf("unexpected prompt without a password")
				}
				if err := w.send(map[string]any{"type": "answer", "promptId": m["promptId"], "value": opts.password}); err != nil {
					return reply, err
				}
			}
		case "progress":
			reply.progresses++
			completed := winMapUint(m, "completed")
			if opts.onProgress != nil {
				opts.onProgress(completed)
			}
			if opts.cancelProgress && !cancelSent {
				cancelSent = true
				if err := w.send(map[string]any{"type": "cancel"}); err != nil {
					return reply, err
				}
			}
		case "itemFailure":
			msg := winMapStr(m, "message")
			reply.itemFailures = append(reply.itemFailures, msg)
		case "done", "error":
			reply.frame = m
			return reply, nil
		}
	}
}

func winMapUint(m map[string]any, key string) uint64 {
	if v, ok := m[key].(float64); ok {
		return uint64(v)
	}
	return 0
}

func winMapStr(m map[string]any, key string) string {
	if v, ok := m[key].(string); ok {
		return v
	}
	return ""
}

func winStartWorkerHello(t *testing.T, workerPath, module string, stage *safefs.Stage) (*winProtoWorker, int) {
	t.Helper()
	w, stageFD := winStartWorker(t, workerPath, module, stage)
	if err := w.send(map[string]any{"type": "hello", "protocol": 1, "client": "wincom-write-test"}); err != nil {
		t.Fatalf("hello send: %v", err)
	}
	ack, err := w.recv()
	if err != nil || ack["type"] != "helloAck" {
		t.Fatalf("helloAck: %v err=%v", ack, err)
	}
	return w, stageFD
}

func winProtoCloseWorker(t *testing.T, w *winProtoWorker, password string) {
	t.Helper()
	rc, stderr := w.finish(t)
	if rc != 0 {
		t.Fatalf("worker exit code %d, stderr=%q", rc, stderr)
	}
	if password != "" {
		if strings.Contains(string(w.rawOut), password) {
			t.Fatalf("password bytes leaked into stdout frames")
		}
		if strings.Contains(string(stderr), password) {
			t.Fatalf("password bytes leaked into worker stderr")
		}
	}
}

func TestWinComWriteProtocolStage(t *testing.T) {
	module := winTestEnv(t, "MYGOZIP_WINCOM_TEST_MODULE")
	workerPath := winTestEnv(t, "MYGOZIP_WINCOM_TEST_WORKER")
	fixtures := winTestEnv(t, "MYGOZIP_WINCOM_TEST_FIXTURES")
	work := winWriteWork(t)
	b := &winComBackend{}
	if err := b.init(module); err != nil {
		t.Fatalf("init: %v", err)
	}
	extractCases := []struct {
		name string
		pass string
	}{
		{"sample.7z", ""},
		{"sample.zip", ""},
		{"enc.7z", "win-pass-123"},
		{"enc.zip", "win-pass-123"},
		{"enc-unicode.7z", winUnicode7zPass},
	}
	for _, ec := range extractCases {
		name, pass := ec.name, ec.pass
		t.Run("extract-"+name, func(t *testing.T) {
			archive := filepath.Join(fixtures, name)
			info, err := b.inspect(archive, &winTestBridge{password: pass})
			if err != nil {
				t.Fatalf("inspect: %v", err)
			}
			msgs, _, maps := winWriteEntries(t, info)
			target := filepath.Join(work, "proto-extract-"+name)
			_ = os.RemoveAll(target)
			root, err := safefs.OpenRoot(target, safefs.RootOptions{Create: true})
			if err != nil {
				t.Fatalf("OpenRoot: %v", err)
			}
			defer root.Close()
			stage, err := root.Stage()
			if err != nil {
				t.Fatalf("Stage: %v", err)
			}
			w, stageFD := winStartWorker(t, workerPath, module, stage)
			if err := w.send(map[string]any{"type": "hello", "protocol": 1, "client": "wincom-write-test"}); err != nil {
				t.Fatalf("hello send: %v", err)
			}
			ack, err := w.recv()
			if err != nil || ack["type"] != "helloAck" {
				t.Fatalf("helloAck: %v err=%v", ack, err)
			}
			req := extractApprovedMsg{
				Type: "extractApproved", ID: 1, Path: archive, StageFD: stageFD,
				StageIdentity: stage.Identity().String(), Entries: msgs,
			}
			reply, err := w.request(req, winProtoOpts{password: pass})
			if err != nil {
				t.Fatalf("request: %v", err)
			}
			if reply.frame["type"] != "done" || reply.frame["status"] != "ok" || len(reply.itemFailures) != 0 {
				t.Fatalf("extract reply = %+v failures=%v", reply.frame, reply.itemFailures)
			}
			if winMapUint(reply.frame, "fileCount") != 6 || winMapUint(reply.frame, "folderCount") != 3 || winMapUint(reply.frame, "failureCount") != 0 {
				t.Fatalf("extract counts = %+v", reply.frame)
			}
			wantPrompts := 0
			if pass != "" {
				wantPrompts = 1
			}
			if reply.prompts != wantPrompts {
				t.Fatalf("extract prompts = %d, want %d", reply.prompts, wantPrompts)
			}
			if _, err := os.Lstat(filepath.Join(target, "in")); !os.IsNotExist(err) {
				t.Fatalf("extracted tree visible before Commit: %v", err)
			}
			winCommitStage(t, root, stage, maps)
			winCompareTrees(t, filepath.Join(fixtures, "in"), filepath.Join(target, "in"))
			winProtoCloseWorker(t, w, pass)
		})
	}
	cases := []struct {
		name   string
		format string
		rel    string
		props  []propertyMsg
		pass   string
	}{
		{name: "7z-maximum-x7", format: "7z", rel: "proto-7z-max.7z", props: []propertyMsg{{Name: "x", Value: "7"}, {Name: "0", Value: "LZMA2"}, {Name: "d", Value: "8388608b"}, {Name: "memuse", Value: "80%"}}},
		{name: "7z-header-aes-x7", format: "7z", rel: "proto-7z-header.7z", props: []propertyMsg{{Name: "x", Value: "7"}, {Name: "0", Value: "LZMA2"}, {Name: "memuse", Value: "80%"}, {Name: "he", Value: "on"}}, pass: winUnicode7zPass},
		{name: "zip-aes256-x5", format: "zip", rel: "proto-zip-aes.zip", props: []propertyMsg{{Name: "x", Value: "5"}, {Name: "m", Value: "Deflate"}, {Name: "memuse", Value: "80%"}, {Name: "em", Value: "AES256"}}, pass: "winzip-pass-123"},
		{name: "zip-zipcrypto-x5", format: "zip", rel: "proto-zip-zc.zip", props: []propertyMsg{{Name: "x", Value: "5"}, {Name: "m", Value: "Deflate"}, {Name: "memuse", Value: "80%"}, {Name: "em", Value: "ZipCrypto"}}, pass: "winzip-pass-123"},
		{name: "zip-plain-x5", format: "zip", rel: "proto-zip-plain.zip", props: []propertyMsg{{Name: "x", Value: "5"}, {Name: "m", Value: "Deflate"}, {Name: "memuse", Value: "80%"}}},
	}
	for _, tc := range cases {
		t.Run("create-"+tc.name, func(t *testing.T) {
			winOfficialZipCreationBlocked(t, b, tc.format)
			target := filepath.Join(work, "proto-create-"+tc.name)
			_ = os.RemoveAll(target)
			root, err := safefs.OpenRoot(target, safefs.RootOptions{Create: true})
			if err != nil {
				t.Fatalf("OpenRoot: %v", err)
			}
			defer root.Close()
			stage, err := root.Stage()
			if err != nil {
				t.Fatalf("Stage: %v", err)
			}
			w, stageFD := winStartWorker(t, workerPath, module, stage)
			if err := w.send(map[string]any{"type": "hello", "protocol": 1, "client": "wincom-write-test"}); err != nil {
				t.Fatalf("hello send: %v", err)
			}
			if ack, err := w.recv(); err != nil || ack["type"] != "helloAck" {
				t.Fatalf("helloAck: %v err=%v", ack, err)
			}
			req := createToStageMsg{
				Type: "createToStage", ID: 2, StageFD: stageFD, StageIdentity: stage.Identity().String(),
				Archive: tc.rel, Format: tc.format, Inputs: []string{filepath.Join(fixtures, "in")},
				Properties: tc.props, NeedsPassword: tc.pass != "",
			}
			reply, err := w.request(req, winProtoOpts{password: tc.pass})
			if err != nil {
				t.Fatalf("request: %v", err)
			}
			if reply.frame["type"] != "done" || reply.frame["status"] != "ok" || len(reply.itemFailures) != 0 {
				t.Fatalf("create reply = %+v failures=%v", reply.frame, reply.itemFailures)
			}
			if winMapUint(reply.frame, "fileCount") != 6 || winMapUint(reply.frame, "folderCount") != 3 || winMapUint(reply.frame, "failureCount") != 0 {
				t.Fatalf("create counts = %+v", reply.frame)
			}
			wantPrompts := 0
			if tc.pass != "" {
				wantPrompts = 1
			}
			if reply.prompts != wantPrompts {
				t.Fatalf("create prompts = %d, want %d", reply.prompts, wantPrompts)
			}
			rel, err := safefs.ParseRelativePath(tc.rel)
			if err != nil {
				t.Fatalf("rel: %v", err)
			}
			if _, err := os.Lstat(filepath.Join(target, tc.rel)); !os.IsNotExist(err) {
				t.Fatalf("staged archive visible before Commit: %v", err)
			}
			winCommitStage(t, root, stage, []safefs.OutputMappingFile{{Path: rel, Kind: safefs.OutputFile, Overwrite: safefs.NoOverwrite()}})
			created := filepath.Join(target, tc.rel)
			info, err := b.inspect(created, &winTestBridge{password: tc.pass})
			if err != nil {
				t.Fatalf("inspect created archive: %v", err)
			}
			if info.Format != tc.format || len(info.Items) != 9 {
				t.Fatalf("created archive header = %+v", info)
			}
			testRes, err := b.test(created, &winTestBridge{password: tc.pass})
			if err != nil || testRes.Status != StatusOK || testRes.FileCount != 6 || testRes.FolderCount != 3 {
				t.Fatalf("test created archive = %+v, %v", testRes, err)
			}
			winProtoCloseWorker(t, w, tc.pass)
		})
	}
	if winLiveComObjects() != 0 {
		t.Fatalf("COM objects alive after protocol test: %d", winLiveComObjects())
	}
}

type winDenyOutput struct {
	called int
}

func (o *winDenyOutput) BeginItem(index uint32, kind OutputKind, linkTarget string) error {
	o.called++
	return fmt.Errorf("output must not be called")
}
func (o *winDenyOutput) WriteItem(data []byte) error {
	o.called++
	return fmt.Errorf("output must not be called")
}
func (o *winDenyOutput) EndItem(index uint32) error {
	o.called++
	return fmt.Errorf("output must not be called")
}
func (o *winDenyOutput) AbortItem(index uint32) { o.called++ }

func TestWinComReadOnlyWritesDenied(t *testing.T) {
	module := winTestEnv(t, "MYGOZIP_WINCOM_TEST_MODULE")
	fixtures := winTestEnv(t, "MYGOZIP_WINCOM_TEST_FIXTURES")
	b := &winComBackend{}
	if err := b.init(module); err != nil {
		t.Fatalf("init: %v", err)
	}
	if b.writeEnabled {
		t.Fatalf("read-only manifest unexpectedly enabled writes")
	}
	sample := filepath.Join(fixtures, "sample.7z")
	out := &winDenyOutput{}
	_, err := b.extractApproved(sample, []uint32{0}, &winTestBridge{}, out)
	if err == nil {
		t.Fatalf("read-only extractApproved unexpectedly succeeded")
	}
	oe := winTestOpenError(t, err)
	if oe.Status != StatusUnsupported {
		t.Fatalf("read-only extractApproved status = %v, want unsupported", oe.Status)
	}
	res, err := b.createToStage("denied.7z", CreateOptions{Archive: "denied.7z", Format: "7z", Inputs: []string{sample}}, &winTestBridge{}, out)
	if err != nil {
		t.Fatalf("read-only createToStage returned error: %v", err)
	}
	if res.Status != StatusUnsupported || res.FailureCount == 0 {
		t.Fatalf("read-only createToStage result = %+v, want unsupported", res)
	}
	if out.called != 0 {
		t.Fatalf("read-only write request called output %d times", out.called)
	}
	if winLiveComObjects() != 0 {
		t.Fatalf("COM objects alive after read-only write denial: %d", winLiveComObjects())
	}
}

func winReadDirLen(t *testing.T, dir string) int {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir %s: %v", dir, err)
	}
	return len(entries)
}

func TestWinComWriteCreateRejectsUnsafeSources(t *testing.T) {
	module := winTestEnv(t, "MYGOZIP_WINCOM_TEST_MODULE")
	fixtures := winTestEnv(t, "MYGOZIP_WINCOM_TEST_FIXTURES")
	work := winWriteWork(t)
	b := &winComBackend{}
	if err := b.init(module); err != nil {
		t.Fatalf("init: %v", err)
	}
	sample := filepath.Join(fixtures, "sample.7z")
	// A Unix symlink created on the host is flattened to a regular file by
	// Wine, so create a real Windows symlink through Go's CreateSymbolicLink
	// path to exercise the source scan's symlink/reparse rejection.
	symlinkDir := filepath.Join(work, "create-symlink-source")
	if err := os.RemoveAll(symlinkDir); err != nil {
		t.Fatalf("reset symlink source: %v", err)
	}
	if err := os.MkdirAll(symlinkDir, 0o755); err != nil {
		t.Fatalf("mkdir symlink source: %v", err)
	}
	if err := os.WriteFile(filepath.Join(symlinkDir, "hello.txt"), []byte("hello symlink target\n"), 0o644); err != nil {
		t.Fatalf("write symlink target: %v", err)
	}
	if err := os.Symlink("hello.txt", filepath.Join(symlinkDir, "link.txt")); err != nil {
		t.Fatalf("create source symlink: %v", err)
	}
	if fi, err := os.Lstat(filepath.Join(symlinkDir, "link.txt")); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("source symlink not recognized as a symlink: fi=%v err=%v", fi, err)
	}
	cases := []struct {
		name string
		want Status
		opts CreateOptions
	}{
		{"symlink source", StatusFailed, CreateOptions{Archive: "unsafe.7z", Format: "7z", Inputs: []string{symlinkDir}}},
		{"duplicate input names", StatusFailed, CreateOptions{Archive: "dup.7z", Format: "7z", Inputs: []string{sample, sample}}},
		{"missing input", StatusFailed, CreateOptions{Archive: "missing.7z", Format: "7z", Inputs: []string{filepath.Join(fixtures, "does-not-exist")}}},
		{"empty inputs", StatusFailed, CreateOptions{Archive: "empty.7z", Format: "7z"}},
		{"unsupported format", StatusUnsupported, CreateOptions{Archive: "x.tar", Format: "tar", Inputs: []string{sample}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := &winDenyOutput{}
			br := &winTestBridge{}
			res, err := b.createToStage(tc.opts.Archive, tc.opts, br, out)
			if err != nil {
				t.Fatalf("createToStage error: %v", err)
			}
			if res.Status != tc.want || res.FailureCount == 0 {
				t.Fatalf("createToStage result = %+v, want %v with failure", res, tc.want)
			}
			if out.called != 0 {
				t.Fatalf("rejected create touched staged output %d times", out.called)
			}
			if prompts, _, _ := br.detail(); prompts != 0 {
				t.Fatalf("rejected create prompted %d times", prompts)
			}
		})
	}
	if winLiveComObjects() != 0 {
		t.Fatalf("COM objects alive after rejected creates: %d", winLiveComObjects())
	}
}

func TestWinComWriteProtocolCancelRetryKill(t *testing.T) {
	module := winTestEnv(t, "MYGOZIP_WINCOM_TEST_MODULE")
	workerPath := winTestEnv(t, "MYGOZIP_WINCOM_TEST_WORKER")
	fixtures := winTestEnv(t, "MYGOZIP_WINCOM_TEST_FIXTURES")
	work := winWriteWork(t)
	b := &winComBackend{}
	if err := b.init(module); err != nil {
		t.Fatalf("init: %v", err)
	}
	cancelSrc := filepath.Join(fixtures, "cancel-src", "in")
	cancelCopy := filepath.Join(fixtures, "cancel-copy.7z")
	if st, err := os.Stat(cancelSrc); err != nil || !st.IsDir() {
		t.Fatalf("missing cancel source tree fixture: %v", err)
	}
	if st, err := os.Stat(cancelCopy); err != nil || st.IsDir() {
		t.Fatalf("missing cancel copy archive fixture: %v", err)
	}

	t.Run("create-cancel-retry", func(t *testing.T) {
		target := filepath.Join(work, "cancel-create-target")
		_ = os.RemoveAll(target)
		root, err := safefs.OpenRoot(target, safefs.RootOptions{Create: true})
		if err != nil {
			t.Fatalf("OpenRoot: %v", err)
		}
		defer root.Close()
		stage, err := root.Stage()
		if err != nil {
			t.Fatalf("Stage: %v", err)
		}
		w, stageFD := winStartWorkerHello(t, workerPath, module, stage)
		req := createToStageMsg{
			Type: "createToStage", ID: 11, StageFD: stageFD, StageIdentity: stage.Identity().String(),
			Archive: "cancel-big.7z", Format: "7z", Inputs: []string{cancelSrc},
			Properties: []propertyMsg{{Name: "x", Value: "7"}, {Name: "0", Value: "LZMA2"}},
		}
		reply, err := w.request(req, winProtoOpts{cancelProgress: true})
		if err != nil {
			t.Fatalf("cancel create request: %v", err)
		}
		if reply.frame["status"] != "cancelled" {
			t.Fatalf("cancel create status = %v (frame=%+v)", reply.frame["status"], reply.frame)
		}
		if _, err := os.Lstat(filepath.Join(target, "cancel-big.7z")); !os.IsNotExist(err) {
			t.Fatalf("cancelled create published an archive: %v", err)
		}
		retry := createToStageMsg{
			Type: "createToStage", ID: 12, StageFD: stageFD, StageIdentity: stage.Identity().String(),
			Archive: "retry-after-cancel.7z", Format: "7z", Inputs: []string{filepath.Join(fixtures, "in")},
			Properties: []propertyMsg{{Name: "x", Value: "7"}, {Name: "0", Value: "LZMA2"}},
		}
		reply, err = w.request(retry, winProtoOpts{})
		if err != nil || reply.frame["status"] != "ok" || len(reply.itemFailures) != 0 {
			t.Fatalf("retry create failed: reply=%+v err=%v failures=%v", reply.frame, err, reply.itemFailures)
		}
		rel, err := safefs.ParseRelativePath("retry-after-cancel.7z")
		if err != nil {
			t.Fatalf("rel: %v", err)
		}
		winCommitStage(t, root, stage, []safefs.OutputMappingFile{{Path: rel, Kind: safefs.OutputFile, Overwrite: safefs.NoOverwrite()}})
		created := filepath.Join(target, "retry-after-cancel.7z")
		if info, err := b.inspect(created, &winTestBridge{}); err != nil || info.Format != "7z" || len(info.Items) != 9 {
			t.Fatalf("retry-created archive = %+v, %v", info, err)
		}
		winProtoCloseWorker(t, w, "")
	})

	t.Run("extract-cancel-retry", func(t *testing.T) {
		target := filepath.Join(work, "cancel-extract-target")
		_ = os.RemoveAll(target)
		root, err := safefs.OpenRoot(target, safefs.RootOptions{Create: true})
		if err != nil {
			t.Fatalf("OpenRoot: %v", err)
		}
		defer root.Close()
		stage, err := root.Stage()
		if err != nil {
			t.Fatalf("Stage: %v", err)
		}
		w, stageFD := winStartWorkerHello(t, workerPath, module, stage)
		info, err := b.inspect(cancelCopy, &winTestBridge{})
		if err != nil {
			t.Fatalf("inspect cancel archive: %v", err)
		}
		msgs, _, _ := winWriteEntries(t, info)
		req := extractApprovedMsg{
			Type: "extractApproved", ID: 21, Path: cancelCopy, StageFD: stageFD,
			StageIdentity: stage.Identity().String(), Entries: msgs,
		}
		reply, err := w.request(req, winProtoOpts{cancelProgress: true})
		if err != nil {
			t.Fatalf("cancel extract request: %v", err)
		}
		if reply.frame["status"] != "cancelled" {
			t.Fatalf("cancel extract status = %v (frame=%+v)", reply.frame["status"], reply.frame)
		}
		if _, err := os.Lstat(filepath.Join(target, "in")); !os.IsNotExist(err) {
			t.Fatalf("cancelled extract published a tree: %v", err)
		}
		smallInfo, err := b.inspect(filepath.Join(fixtures, "sample.7z"), &winTestBridge{})
		if err != nil {
			t.Fatalf("inspect sample.7z: %v", err)
		}
		smallMsgs, _, smallMaps := winWriteEntries(t, smallInfo)
		retry := extractApprovedMsg{
			Type: "extractApproved", ID: 22, Path: filepath.Join(fixtures, "sample.7z"), StageFD: stageFD,
			StageIdentity: stage.Identity().String(), Entries: smallMsgs,
		}
		reply, err = w.request(retry, winProtoOpts{})
		if err != nil || reply.frame["status"] != "ok" || len(reply.itemFailures) != 0 {
			t.Fatalf("retry extract failed: reply=%+v err=%v failures=%v", reply.frame, err, reply.itemFailures)
		}
		winCommitStage(t, root, stage, smallMaps)
		winCompareTrees(t, filepath.Join(fixtures, "in"), filepath.Join(target, "in"))
		winProtoCloseWorker(t, w, "")
	})

	t.Run("create-kill-cleanup", func(t *testing.T) {
		target := filepath.Join(work, "kill-create-target")
		_ = os.RemoveAll(target)
		root, err := safefs.OpenRoot(target, safefs.RootOptions{Create: true})
		if err != nil {
			t.Fatalf("OpenRoot: %v", err)
		}
		defer root.Close()
		stage, err := root.Stage()
		if err != nil {
			t.Fatalf("Stage: %v", err)
		}
		w, stageFD := winStartWorkerHello(t, workerPath, module, stage)
		killed := false
		req := createToStageMsg{
			Type: "createToStage", ID: 31, StageFD: stageFD, StageIdentity: stage.Identity().String(),
			Archive: "killed.7z", Format: "7z", Inputs: []string{cancelSrc},
			Properties: []propertyMsg{{Name: "x", Value: "7"}, {Name: "0", Value: "LZMA2"}},
		}
		_, _ = w.request(req, winProtoOpts{onProgress: func(uint64) {
			if !killed {
				killed = true
				if w.cmd.Process != nil {
					_ = w.cmd.Process.Kill()
				}
			}
		}})
		if !killed {
			t.Fatalf("create kill test never observed progress before completion")
		}
		w.kill()
		if _, err := os.Lstat(filepath.Join(target, "killed.7z")); !os.IsNotExist(err) {
			t.Fatalf("killed create published an archive: %v", err)
		}
		if _, err := root.Cleanup(stage); err != nil {
			t.Fatalf("Cleanup after create kill: %v", err)
		}
		if n := winReadDirLen(t, target); n != 0 {
			t.Fatalf("target not empty after cleanup: %d entries", n)
		}
	})

	t.Run("extract-kill-cleanup", func(t *testing.T) {
		target := filepath.Join(work, "kill-extract-target")
		_ = os.RemoveAll(target)
		root, err := safefs.OpenRoot(target, safefs.RootOptions{Create: true})
		if err != nil {
			t.Fatalf("OpenRoot: %v", err)
		}
		defer root.Close()
		stage, err := root.Stage()
		if err != nil {
			t.Fatalf("Stage: %v", err)
		}
		w, stageFD := winStartWorkerHello(t, workerPath, module, stage)
		info, err := b.inspect(cancelCopy, &winTestBridge{})
		if err != nil {
			t.Fatalf("inspect cancel archive: %v", err)
		}
		msgs, _, _ := winWriteEntries(t, info)
		killed := false
		req := extractApprovedMsg{
			Type: "extractApproved", ID: 32, Path: cancelCopy, StageFD: stageFD,
			StageIdentity: stage.Identity().String(), Entries: msgs,
		}
		_, _ = w.request(req, winProtoOpts{onProgress: func(uint64) {
			if !killed {
				killed = true
				if w.cmd.Process != nil {
					_ = w.cmd.Process.Kill()
				}
			}
		}})
		if !killed {
			t.Fatalf("extract kill test never observed progress before completion")
		}
		w.kill()
		if _, err := os.Lstat(filepath.Join(target, "in")); !os.IsNotExist(err) {
			t.Fatalf("killed extract published a tree: %v", err)
		}
		if _, err := root.Cleanup(stage); err != nil {
			t.Fatalf("Cleanup after extract kill: %v", err)
		}
		if n := winReadDirLen(t, target); n != 0 {
			t.Fatalf("target not empty after extract kill cleanup: %d entries", n)
		}
	})

	if winLiveComObjects() != 0 {
		t.Fatalf("COM objects alive after cancel/kill test: %d", winLiveComObjects())
	}
}

func TestWinComWriteProtocolRejects(t *testing.T) {
	module := winTestEnv(t, "MYGOZIP_WINCOM_TEST_MODULE")
	workerPath := winTestEnv(t, "MYGOZIP_WINCOM_TEST_WORKER")
	fixtures := winTestEnv(t, "MYGOZIP_WINCOM_TEST_FIXTURES")
	work := winWriteWork(t)
	b := &winComBackend{}
	if err := b.init(module); err != nil {
		t.Fatalf("init: %v", err)
	}
	sample := filepath.Join(fixtures, "sample.7z")
	info, err := b.inspect(sample, &winTestBridge{})
	if err != nil {
		t.Fatalf("inspect sample.7z: %v", err)
	}
	msgs, _, maps := winWriteEntries(t, info)
	if len(msgs) == 0 {
		t.Fatalf("sample archive has no entries")
	}
	target := filepath.Join(work, "reject-target")
	_ = os.RemoveAll(target)
	root, err := safefs.OpenRoot(target, safefs.RootOptions{Create: true})
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	defer root.Close()
	stage, err := root.Stage()
	if err != nil {
		t.Fatalf("Stage: %v", err)
	}
	w, stageFD := winStartWorkerHello(t, workerPath, module, stage)
	identity := stage.Identity().String()
	id := uint64(100)
	nextID := func() uint64 { id++; return id }
	requestError := func(entries []approvedEntryMsg, fd int, ident, code string) {
		t.Helper()
		req := extractApprovedMsg{Type: "extractApproved", ID: nextID(), Path: sample, StageFD: fd, StageIdentity: ident, Entries: entries}
		reply, err := w.request(req, winProtoOpts{})
		if err != nil {
			t.Fatalf("request error case %s: %v", code, err)
		}
		if reply.frame["type"] != "error" || reply.frame["code"] != code {
			t.Fatalf("request error case want %s, got frame=%+v", code, reply.frame)
		}
		if len(reply.itemFailures) != 0 {
			t.Fatalf("request error case %s emitted item failures %v", code, reply.itemFailures)
		}
	}
	first := msgs[0]
	requestError([]approvedEntryMsg{first, first}, stageFD, identity, "invalidApprovedMap")
	requestError([]approvedEntryMsg{
		{Index: first.Index, Path: first.Path, Kind: first.Kind},
		{Index: first.Index + 1, Path: first.Path, Kind: first.Kind},
	}, stageFD, identity, "invalidApprovedMap")
	requestError([]approvedEntryMsg{{Index: 0, Path: "../escape.txt", Kind: "file"}}, stageFD, identity, "invalidApprovedMap")
	requestError([]approvedEntryMsg{{Index: first.Index, Path: first.Path, Kind: "hardlink"}}, stageFD, identity, "invalidApprovedMap")
	requestError([]approvedEntryMsg{{Index: first.Index, Path: first.Path, Kind: "file", LinkTarget: "not-allowed"}}, stageFD, identity, "invalidApprovedMap")
	requestError([]approvedEntryMsg{{Index: 0, Path: "in/unsafe-link", Kind: "symlink", LinkTarget: "../../outside"}}, stageFD, identity, "invalidApprovedMap")
	requestError([]approvedEntryMsg{{Index: 0, Path: "in/abs-link", Kind: "symlink", LinkTarget: "/abs/target"}}, stageFD, identity, "invalidApprovedMap")
	requestError(msgs, stageFD, "v1:0000000000000001:00000000000000000000000000000001", "stageUnavailable")
	requestError(msgs, 0, identity, "invalidRequest")
	requestError(msgs, 123456789, identity, "stageUnavailable")

	// Out-of-range and kind mismatch reach the native callback and must fail
	// without staging anything.
	outRange := extractApprovedMsg{Type: "extractApproved", ID: nextID(), Path: sample, StageFD: stageFD, StageIdentity: identity,
		Entries: []approvedEntryMsg{{Index: 9999, Path: "in/out-of-range.txt", Kind: "file"}}}
	reply, err := w.request(outRange, winProtoOpts{})
	if err != nil {
		t.Fatalf("out-of-range request: %v", err)
	}
	if reply.frame["type"] != "done" || reply.frame["status"] == "ok" || len(reply.itemFailures) == 0 {
		t.Fatalf("out-of-range reply = %+v failures=%v", reply.frame, reply.itemFailures)
	}
	helloItem := winTestFindItem(t, info.Items, "in/hello.txt")
	mismatch := extractApprovedMsg{Type: "extractApproved", ID: nextID(), Path: sample, StageFD: stageFD, StageIdentity: identity,
		Entries: []approvedEntryMsg{{Index: helloItem.Index, Path: "in/hello.txt", Kind: "dir"}}}
	reply, err = w.request(mismatch, winProtoOpts{})
	if err != nil {
		t.Fatalf("kind mismatch request: %v", err)
	}
	if reply.frame["type"] != "done" || reply.frame["status"] == "ok" || len(reply.itemFailures) == 0 {
		t.Fatalf("kind mismatch reply = %+v failures=%v", reply.frame, reply.itemFailures)
	}

	// Windows SafeFS denies symlink creation: a valid approved symlink target
	// must fail closed and never create a link or write outside the stage.
	symTar := filepath.Join(fixtures, "symlink.tar")
	symInfo, err := b.inspect(symTar, &winTestBridge{})
	if err != nil {
		t.Fatalf("inspect symlink.tar: %v", err)
	}
	var linkItem *ArchiveItem
	for i := range symInfo.Items {
		if symInfo.Items[i].SymlinkTarget != "" {
			linkItem = &symInfo.Items[i]
			break
		}
	}
	if linkItem == nil {
		t.Fatalf("symlink.tar did not expose a symlink item: %+v", symInfo.Items)
	}
	wrongTarget := extractApprovedMsg{Type: "extractApproved", ID: nextID(), Path: symTar, StageFD: stageFD, StageIdentity: identity,
		Entries: []approvedEntryMsg{{Index: linkItem.Index, Path: linkItem.Path, Kind: "symlink", LinkTarget: "different.txt"}}}
	reply, err = w.request(wrongTarget, winProtoOpts{})
	if err != nil {
		t.Fatalf("symlink target mismatch request: %v", err)
	}
	if reply.frame["type"] != "done" || reply.frame["status"] == "ok" || len(reply.itemFailures) == 0 {
		t.Fatalf("symlink target mismatch reply = %+v failures=%v", reply.frame, reply.itemFailures)
	}
	deniedLink := extractApprovedMsg{Type: "extractApproved", ID: nextID(), Path: symTar, StageFD: stageFD, StageIdentity: identity,
		Entries: []approvedEntryMsg{{Index: linkItem.Index, Path: linkItem.Path, Kind: "symlink", LinkTarget: linkItem.SymlinkTarget}}}
	reply, err = w.request(deniedLink, winProtoOpts{})
	if err != nil {
		t.Fatalf("symlink deny request: %v", err)
	}
	if reply.frame["type"] != "done" || reply.frame["status"] == "ok" || len(reply.itemFailures) == 0 {
		t.Fatalf("symlink deny reply = %+v failures=%v", reply.frame, reply.itemFailures)
	}
	if _, err := os.Lstat(filepath.Join(target, linkItem.Path)); !os.IsNotExist(err) {
		t.Fatalf("denied symlink appeared in target: %v", err)
	}

	// The worker and stage remain usable; a valid extraction commits the exact
	// approved tree, proving the rejections above staged nothing unexpected.
	valid := extractApprovedMsg{Type: "extractApproved", ID: nextID(), Path: sample, StageFD: stageFD, StageIdentity: identity, Entries: msgs}
	reply, err = w.request(valid, winProtoOpts{})
	if err != nil || reply.frame["status"] != "ok" || len(reply.itemFailures) != 0 {
		t.Fatalf("valid extraction after rejections failed: reply=%+v err=%v failures=%v", reply.frame, err, reply.itemFailures)
	}
	winCommitStage(t, root, stage, maps)
	winCompareTrees(t, filepath.Join(fixtures, "in"), filepath.Join(target, "in"))
	winProtoCloseWorker(t, w, "")
	if winLiveComObjects() != 0 {
		t.Fatalf("COM objects alive after rejection test: %d", winLiveComObjects())
	}
}

func TestWinComWriteProtocolParserNoEcho(t *testing.T) {
	module := winTestEnv(t, "MYGOZIP_WINCOM_TEST_MODULE")
	workerPath := winTestEnv(t, "MYGOZIP_WINCOM_TEST_WORKER")
	fixtures := winTestEnv(t, "MYGOZIP_WINCOM_TEST_FIXTURES")
	const marker = "NoEcho-Secret-Marker-9f3a"
	cases := []struct {
		name string
		req  map[string]any
	}{
		{"extractApproved password field", map[string]any{"type": "extractApproved", "id": 77, "path": filepath.Join(fixtures, "sample.7z"), "password": marker}},
		{"createToStage destination field", map[string]any{"type": "createToStage", "id": 78, "destination": marker}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w, _ := winStartWorkerHello(t, workerPath, module, nil)
			reply, err := w.request(tc.req, winProtoOpts{})
			if err != nil {
				t.Fatalf("parser request: %v", err)
			}
			if reply.frame["type"] != "error" || reply.frame["code"] != "unknownField" {
				t.Fatalf("parser reply = %+v, want unknownField", reply.frame)
			}
			if strings.Contains(winMapStr(reply.frame, "message"), marker) {
				t.Fatalf("error message echoed unknown field value")
			}
			rc, stderr := w.finish(t)
			if rc != 2 {
				t.Fatalf("fatal parser exit code = %d, want 2", rc)
			}
			if strings.Contains(string(w.rawOut), marker) {
				t.Fatalf("unknown field value leaked into stdout frames")
			}
			if strings.Contains(string(stderr), marker) {
				t.Fatalf("unknown field value leaked into stderr")
			}
		})
	}
}

func TestWinComWriteManifestValidation(t *testing.T) {
	module := winTestEnv(t, "MYGOZIP_WINCOM_TEST_MODULE")
	good, err := validateWindowsModule(module)
	if err != nil {
		t.Fatalf("valid write module rejected: %v", err)
	}
	if !good.writeEnabled {
		t.Fatalf("write module did not enable writes")
	}
	baseOps := []string{"init", "capabilities", "inspect", "test"}
	mutate := func(t *testing.T, dir string, fn func(adapter map[string]any)) {
		t.Helper()
		m := winTestReadManifest(t, dir)
		fn(m["adapter"].(map[string]any))
		winTestWriteManifest(t, dir, m)
	}
	reject := []struct {
		name string
		fn   func(adapter map[string]any)
	}{
		{"readOnly true with writeOps", func(a map[string]any) { a["readOnly"] = true }},
		{"readOnly false with empty writeOps", func(a map[string]any) { a["writeOps"] = []string{} }},
		{"illegal write op", func(a map[string]any) { a["writeOps"] = []string{"extract"} }},
		{"partial write ops", func(a map[string]any) { a["writeOps"] = []string{"extractApproved"} }},
		{"extra write op", func(a map[string]any) { a["writeOps"] = []string{"extractApproved", "createToStage", "extract"} }},
		{"duplicate write op", func(a map[string]any) { a["writeOps"] = []string{"extractApproved", "extractApproved"} }},
		{"implementedOps missing write op", func(a map[string]any) {
			a["implementedOps"] = []string{"init", "capabilities", "inspect", "test", "extractApproved"}
		}},
		{"implementedOps widened", func(a map[string]any) {
			a["implementedOps"] = []string{"init", "capabilities", "inspect", "test", "extractApproved", "createToStage", "extract"}
		}},
		{"implementedOps base only", func(a map[string]any) { a["implementedOps"] = baseOps }},
	}
	for _, tc := range reject {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "module")
			winTestCopyTree(t, module, dir)
			mutate(t, dir, tc.fn)
			if _, err := validateWindowsModule(dir); err == nil {
				t.Fatalf("tampered write manifest accepted: %s", tc.name)
			}
		})
	}
	t.Run("legacy read-only profile accepted", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "module")
		winTestCopyTree(t, module, dir)
		mutate(t, dir, func(a map[string]any) {
			a["readOnly"] = true
			a["writeOps"] = []string{}
			a["implementedOps"] = baseOps
		})
		mod, err := validateWindowsModule(dir)
		if err != nil {
			t.Fatalf("legacy read-only profile rejected: %v", err)
		}
		if mod.writeEnabled {
			t.Fatalf("legacy read-only profile enabled writes")
		}
	})
}
