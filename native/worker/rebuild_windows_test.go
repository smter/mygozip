//go:build windows

package main

import (
	"os"
	"path/filepath"
	"testing"

	"mygozip/internal/safefs"
)

const winRebuildTestPass = "win-pass-123"
const winRebuildTestNewPass = "NewPass-2"
const winRebuildTestMixPass = "MixPass-1"

type winRebuildEnv struct {
	t       *testing.T
	w       *winProtoWorker
	stageFD int
	target  string
	root    *safefs.Root
	stage   *safefs.Stage
	nextID  uint64
}

func newWinRebuildEnv(t *testing.T, module, workerPath, work string) *winRebuildEnv {
	t.Helper()
	target, err := os.MkdirTemp(work, "rebuild-")
	if err != nil {
		t.Fatalf("mkdirtemp: %v", err)
	}
	root, err := safefs.OpenRoot(target, safefs.RootOptions{Create: true})
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	stage, err := root.Stage()
	if err != nil {
		root.Close()
		t.Fatalf("Stage: %v", err)
	}
	w, fd := winStartWorkerHello(t, workerPath, module, stage)
	t.Cleanup(func() {
		_, _ = root.Cleanup(stage)
		_ = root.Close()
	})
	return &winRebuildEnv{t: t, w: w, stageFD: fd, target: target, root: root, stage: stage}
}

func (e *winRebuildEnv) request(msg map[string]any, answers []string, cancelPrompts bool) (map[string]any, int, error) {
	e.nextID++
	msg["id"] = e.nextID
	if err := e.w.send(msg); err != nil {
		return nil, 0, err
	}
	i := 0
	prompts := 0
	for {
		m, err := e.w.recv()
		if err != nil {
			return nil, prompts, err
		}
		switch m["type"] {
		case "prompt":
			prompts++
			if cancelPrompts || i >= len(answers) {
				if err := e.w.send(map[string]any{"type": "cancel"}); err != nil {
					return nil, prompts, err
				}
			} else {
				if err := e.w.send(map[string]any{"type": "answer", "promptId": m["promptId"], "value": answers[i]}); err != nil {
					return nil, prompts, err
				}
				i++
			}
		case "done", "error":
			return m, prompts, nil
		}
	}
}

func winRebuildFingerprint(t *testing.T, path string) map[string]any {
	t.Helper()
	fp := updateTestFingerprint(t, path)
	return map[string]any{"size": fp.Size, "mTimeNano": fp.MTimeNano, "headerSha256": fp.HeaderSHA256}
}

type winRebuildOpts struct {
	mode        string
	answers     []string
	needsSource bool
	deletes     []uint32
	renames     []map[string]any
	copies      []map[string]any
	limits      map[string]any
}

func (e *winRebuildEnv) rebuild(archive, rel, source, format string, opts winRebuildOpts) (map[string]any, int, error) {
	mode := opts.mode
	if mode == "" {
		mode = "keep"
	}
	msg := map[string]any{
		"type": "rebuildToStage", "stageFd": e.stageFD,
		"stageIdentity": e.stage.Identity().String(),
		"archive":       rel, "source": source, "format": format, "passwordMode": mode,
		"sourceFingerprint": winRebuildFingerprint(e.t, source),
	}
	if opts.needsSource || len(opts.answers) > 0 {
		msg["needsSourcePassword"] = true
	}
	if len(opts.deletes) > 0 {
		msg["deleteIndices"] = opts.deletes
	}
	if len(opts.renames) > 0 {
		msg["renames"] = opts.renames
	}
	if len(opts.copies) > 0 {
		msg["copies"] = opts.copies
	}
	if opts.limits != nil {
		msg["limits"] = opts.limits
	}
	return e.request(msg, opts.answers, false)
}

func (e *winRebuildEnv) commit(rel string) string {
	e.t.Helper()
	rp, err := safefs.ParseRelativePath(rel)
	if err != nil {
		e.t.Fatalf("ParseRelativePath(%q): %v", rel, err)
	}
	if _, err := e.root.Commit(e.stage, []safefs.OutputMappingFile{{Path: rp, Kind: safefs.OutputFile, Overwrite: safefs.NoOverwrite()}}); err != nil {
		e.t.Fatalf("Commit(%q): %v", rel, err)
	}
	return filepath.Join(e.target, filepath.FromSlash(rel))
}

func (e *winRebuildEnv) inspect(path, password string) (map[string]any, int, error) {
	var answers []string
	if password != "" {
		answers = []string{password}
	}
	return e.request(map[string]any{"type": "inspect", "path": path}, answers, false)
}

func (e *winRebuildEnv) testArchive(path, password string, cancelPrompts bool) (map[string]any, int, error) {
	var answers []string
	if password != "" {
		answers = []string{password}
	}
	return e.request(map[string]any{"type": "test", "path": path}, answers, cancelPrompts)
}

func winRebuildItems(r map[string]any) []map[string]any {
	arch, _ := r["archive"].(map[string]any)
	if arch == nil {
		return nil
	}
	raw, _ := arch["items"].([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, it := range raw {
		if m, ok := it.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func winRebuildItemIndex(t *testing.T, r map[string]any, path string) uint32 {
	t.Helper()
	for _, it := range winRebuildItems(r) {
		if it["path"] == path {
			return uint32(winMapUint(it, "index"))
		}
	}
	t.Fatalf("archive item %q not found", path)
	return 0
}

func winRebuildExpectOK(t *testing.T, frame map[string]any, mode, cipher string, items, copies, prompts, wantPrompts int) {
	t.Helper()
	if frame["type"] != "done" || frame["status"] != "ok" {
		t.Fatalf("rebuild did not succeed: %v", frame)
	}
	if prompts != wantPrompts {
		t.Fatalf("prompts = %d, want %d", prompts, wantPrompts)
	}
	rec, _ := frame["rebuildReceipt"].(map[string]any)
	if rec == nil {
		t.Fatalf("missing rebuildReceipt: %v", frame)
	}
	if rec["passwordMode"] != mode || rec["cipher"] != cipher {
		t.Fatalf("receipt mode/cipher = %v/%v, want %s/%s", rec["passwordMode"], rec["cipher"], mode, cipher)
	}
	if int(winMapUint(rec, "outputItemCount")) != items || int(winMapUint(rec, "copyCount")) != copies {
		t.Fatalf("receipt item/copy count = %v/%v, want %d/%d", rec["outputItemCount"], rec["copyCount"], items, copies)
	}
}

func winRebuildRequireTestOK(t *testing.T, e *winRebuildEnv, path, password string) {
	t.Helper()
	r, _, err := e.testArchive(path, password, false)
	if err != nil || r["status"] != "ok" {
		t.Fatalf("worker test %s failed: %v err=%v", filepath.Base(path), r, err)
	}
}

func winRebuildRequireNeedsPassword(t *testing.T, e *winRebuildEnv, path string) {
	t.Helper()
	r, _, err := e.testArchive(path, "", true)
	if err != nil {
		t.Fatalf("worker test without password errored: %v", err)
	}
	if r["type"] == "done" && r["status"] == "ok" {
		t.Fatalf("worker test without password unexpectedly succeeded: %v", r)
	}
}

func winRebuildEncryptedCounts(r map[string]any) (enc, plain, zeroPlain int) {
	for _, it := range winRebuildItems(r) {
		if d, _ := it["isDirectory"].(bool); d {
			continue
		}
		if b, _ := it["isEncrypted"].(bool); b {
			enc++
		} else {
			plain++
			if winMapUint(it, "size") == 0 {
				zeroPlain++
			}
		}
	}
	return
}

// winRebuildCreateClean7z creates a header-encrypted 7z archive with only
// non-empty files (7z leaves zero-length entries unencrypted, which makes a
// mixed archive).
func winRebuildCreateClean7z(t *testing.T, work, fixtures, module, workerPath, password string) string {
	t.Helper()
	inputDir, err := os.MkdirTemp(work, "clean7z-")
	if err != nil {
		t.Fatalf("mkdirtemp input: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(inputDir, "sub"), 0o755); err != nil {
		t.Fatalf("mkdir input: %v", err)
	}
	for _, rel := range []string{"hello.txt", "blob.bin", "sub/nested.txt"} {
		data, err := os.ReadFile(filepath.Join(fixtures, "in", filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("read fixture %s: %v", rel, err)
		}
		if err := os.WriteFile(filepath.Join(inputDir, filepath.FromSlash(rel)), data, 0o644); err != nil {
			t.Fatalf("write input %s: %v", rel, err)
		}
	}
	e := newWinRebuildEnv(t, module, workerPath, work)
	msg := map[string]any{
		"type": "createToStage", "stageFd": e.stageFD,
		"stageIdentity": e.stage.Identity().String(),
		"archive":       "clean-enc.7z", "format": "7z",
		"inputs":        []string{inputDir},
		"properties":    []map[string]any{{"name": "x", "value": "7"}, {"name": "he", "value": "on"}},
		"needsPassword": true,
	}
	frame, prompts, err := e.request(msg, []string{password}, false)
	if err != nil || frame["type"] != "done" || frame["status"] != "ok" {
		t.Fatalf("create clean encrypted 7z: %v prompts=%d err=%v", frame, prompts, err)
	}
	if prompts != 1 {
		t.Fatalf("create prompts = %d, want 1", prompts)
	}
	return e.commit("clean-enc.7z")
}

// winRebuildCreateMixed copies the plain sample fixture and adds one
// encrypted file through updateToStage, producing a mixed-encryption archive
// with plain old items.
func winRebuildCreateMixed(t *testing.T, work, fixtures, module, workerPath, format string) string {
	t.Helper()
	srcName := "sample.7z"
	if format == "zip" {
		srcName = "sample.zip"
	}
	data, err := os.ReadFile(filepath.Join(fixtures, srcName))
	if err != nil {
		t.Fatalf("read %s: %v", srcName, err)
	}
	srcPath := filepath.Join(work, "mixsrc."+format)
	if err := os.WriteFile(srcPath, data, 0o644); err != nil {
		t.Fatalf("write mix source: %v", err)
	}
	inputDir, err := os.MkdirTemp(work, "mixinput-")
	if err != nil {
		t.Fatalf("mkdirtemp input: %v", err)
	}
	inputPath := filepath.Join(inputDir, "mixed-new.txt")
	if err := os.WriteFile(inputPath, []byte("mixed new encrypted item\n"), 0o644); err != nil {
		t.Fatalf("write mixed input: %v", err)
	}
	e := newWinRebuildEnv(t, module, workerPath, work)
	msg := map[string]any{
		"type": "updateToStage", "stageFd": e.stageFD,
		"stageIdentity": e.stage.Identity().String(),
		"archive":       "mixed-src." + format, "source": srcPath, "format": format,
		"updateMode":        "updateAndAdd",
		"inputs":            []map[string]any{{"source": inputPath, "path": "mixed-new.txt"}},
		"needsNewPassword":  true,
		"sourceFingerprint": winRebuildFingerprint(t, srcPath),
	}
	if format == "zip" {
		msg["properties"] = []map[string]any{{"name": "em", "value": "AES256"}}
	}
	frame, prompts, err := e.request(msg, []string{winRebuildTestMixPass}, false)
	if err != nil || frame["type"] != "done" || frame["status"] != "ok" {
		t.Fatalf("create mixed %s via updateToStage: %v prompts=%d err=%v", format, frame, prompts, err)
	}
	if prompts != 1 {
		t.Fatalf("update prompts = %d, want 1", prompts)
	}
	out := e.commit("mixed-src." + format)
	ir, _, err := e.inspect(out, "")
	if err != nil || ir["status"] != "ok" {
		t.Fatalf("inspect mixed %s: %v err=%v", format, ir, err)
	}
	enc, plain, _ := winRebuildEncryptedCounts(ir)
	if enc == 0 || plain == 0 {
		t.Fatalf("mixed %s fixture is not mixed: encrypted=%d plain=%d", format, enc, plain)
	}
	return out
}

func TestWinComWriteRebuildPlainAndRaw(t *testing.T) {
	module := winTestEnv(t, "MYGOZIP_WINCOM_TEST_MODULE")
	workerPath := winTestEnv(t, "MYGOZIP_WINCOM_TEST_WORKER")
	fixtures := winTestEnv(t, "MYGOZIP_WINCOM_TEST_FIXTURES")
	work := winWriteWork(t)

	t.Run("sample-7z-keep", func(t *testing.T) {
		e := newWinRebuildEnv(t, module, workerPath, work)
		src := filepath.Join(fixtures, "sample.7z")
		before := sha256File(t, src)
		frame, prompts, err := e.rebuild(src, "sample-out.7z", src, "7z", winRebuildOpts{})
		if err != nil {
			t.Fatalf("rebuild: %v", err)
		}
		winRebuildExpectOK(t, frame, "keep", "plain", 9, 0, prompts, 0)
		out := e.commit("sample-out.7z")
		winRebuildRequireTestOK(t, e, out, "")
		ir, _, err := e.inspect(out, "")
		if err != nil || ir["status"] != "ok" || len(winRebuildItems(ir)) != 9 {
			t.Fatalf("inspect rebuilt 7z: %v err=%v", ir, err)
		}
		updateSourceUnchanged(t, src, before)
	})

	t.Run("sample-zip-keep", func(t *testing.T) {
		e := newWinRebuildEnv(t, module, workerPath, work)
		src := filepath.Join(fixtures, "sample.zip")
		before := sha256File(t, src)
		frame, prompts, err := e.rebuild(src, "sample-out.zip", src, "zip", winRebuildOpts{})
		if err != nil {
			t.Fatalf("rebuild: %v", err)
		}
		winRebuildExpectOK(t, frame, "keep", "plain", 9, 0, prompts, 0)
		out := e.commit("sample-out.zip")
		winRebuildRequireTestOK(t, e, out, "")
		updateSourceUnchanged(t, src, before)
	})

	t.Run("copy-rename-delete", func(t *testing.T) {
		e := newWinRebuildEnv(t, module, workerPath, work)
		src := filepath.Join(fixtures, "sample.7z")
		ir, _, err := e.inspect(src, "")
		if err != nil || ir["status"] != "ok" {
			t.Fatalf("inspect source: %v err=%v", ir, err)
		}
		helloIdx := winRebuildItemIndex(t, ir, "in/hello.txt")
		blobIdx := winRebuildItemIndex(t, ir, "in/blob.bin")
		emptyIdx := winRebuildItemIndex(t, ir, "in/empty.txt")
		frame, prompts, err := e.rebuild(src, "copy.7z", src, "7z", winRebuildOpts{
			deletes: []uint32{emptyIdx},
			renames: []map[string]any{{"index": helloIdx, "path": "hello-renamed.txt"}},
			copies:  []map[string]any{{"sourceIndex": blobIdx, "path": "blob-copy.bin"}},
		})
		if err != nil {
			t.Fatalf("rebuild: %v", err)
		}
		winRebuildExpectOK(t, frame, "keep", "plain", 9, 1, prompts, 0)
		out := e.commit("copy.7z")
		winRebuildRequireTestOK(t, e, out, "")
		or, _, err := e.inspect(out, "")
		if err != nil || or["status"] != "ok" {
			t.Fatalf("inspect copy: %v err=%v", or, err)
		}
		paths := map[string]bool{}
		for _, it := range winRebuildItems(or) {
			if s, ok := it["path"].(string); ok {
				paths[s] = true
			}
		}
		for _, want := range []string{"hello-renamed.txt", "blob-copy.bin", "in/blob.bin"} {
			if !paths[want] {
				t.Fatalf("rebuilt archive missing %q", want)
			}
		}
		if paths["in/hello.txt"] || paths["in/empty.txt"] {
			t.Fatalf("old renamed/deleted paths remain: %v", paths)
		}
	})

	t.Run("raw-decode-sample-zip", func(t *testing.T) {
		e := newWinRebuildEnv(t, module, workerPath, work)
		src := filepath.Join(fixtures, "sample.zip")
		ir, _, err := e.inspect(src, "")
		if err != nil || ir["status"] != "ok" {
			t.Fatalf("inspect source: %v err=%v", ir, err)
		}
		helloIdx := winRebuildItemIndex(t, ir, "in/hello.txt")
		unicodeIdx := winRebuildItemIndex(t, ir, "in/unicode_中文.txt")
		msg := map[string]any{
			"type": "rawEntryDecode", "stageFd": e.stageFD,
			"stageIdentity": e.stage.Identity().String(),
			"source":        src, "format": "zip",
			"entries": []map[string]any{
				{"index": helloIdx, "path": "raw-hello.bin"},
				{"index": unicodeIdx, "path": "raw-unicode.bin"},
			},
			"sourceFingerprint": winRebuildFingerprint(t, src),
		}
		frame, prompts, err := e.request(msg, nil, false)
		if err != nil || frame["type"] != "done" || frame["status"] != "ok" {
			t.Fatalf("raw decode failed: %v err=%v", frame, err)
		}
		if prompts != 0 {
			t.Fatalf("raw prompts = %d", prompts)
		}
		if _, has := frame["rebuildReceipt"]; has {
			t.Fatalf("raw frame must not carry a receipt: %v", frame)
		}
		var maps []safefs.OutputMappingFile
		for _, name := range []string{"raw-hello.bin", "raw-unicode.bin"} {
			rp, _ := safefs.ParseRelativePath(name)
			maps = append(maps, safefs.OutputMappingFile{Path: rp, Kind: safefs.OutputFile, Overwrite: safefs.NoOverwrite()})
		}
		if _, err := e.root.Commit(e.stage, maps); err != nil {
			t.Fatalf("commit raw: %v", err)
		}
		wantHello, err := os.ReadFile(filepath.Join(fixtures, "in", "hello.txt"))
		if err != nil {
			t.Fatalf("read fixture hello.txt: %v", err)
		}
		got, err := os.ReadFile(filepath.Join(e.target, "raw-hello.bin"))
		if err != nil || string(got) != string(wantHello) {
			t.Fatalf("raw-hello.bin = %q, %v; want %q", got, err, wantHello)
		}
		gotU, err := os.ReadFile(filepath.Join(e.target, "raw-unicode.bin"))
		if err != nil || string(gotU) != "中文内容 line 2\n" {
			t.Fatalf("raw-unicode.bin = %q, %v", gotU, err)
		}
	})

	t.Run("quota-and-reuse", func(t *testing.T) {
		e := newWinRebuildEnv(t, module, workerPath, work)
		src := filepath.Join(fixtures, "sample.7z")
		frame, _, err := e.rebuild(src, "quota.7z", src, "7z", winRebuildOpts{limits: map[string]any{"totalBytes": 32}})
		if err != nil {
			t.Fatalf("rebuild: %v", err)
		}
		if frame["type"] != "error" || frame["code"] != "quotaExceeded" {
			t.Fatalf("expected quotaExceeded, got %v", frame)
		}
		entries, err := e.stage.Entries(t.Context())
		if err != nil {
			t.Fatalf("stage entries: %v", err)
		}
		if len(entries) != 0 {
			t.Fatalf("stage not empty after quota failure: %v", entries)
		}
		frame, prompts, err := e.rebuild(src, "quota.7z", src, "7z", winRebuildOpts{})
		if err != nil {
			t.Fatalf("retry rebuild: %v", err)
		}
		winRebuildExpectOK(t, frame, "keep", "plain", 9, 0, prompts, 0)
		out := e.commit("quota.7z")
		winRebuildRequireTestOK(t, e, out, "")
	})

	t.Run("delete-all-empty-output", func(t *testing.T) {
		for _, format := range []string{"7z", "zip"} {
			e := newWinRebuildEnv(t, module, workerPath, work)
			src := filepath.Join(fixtures, "sample."+format)
			ir, _, err := e.inspect(src, "")
			if err != nil || ir["status"] != "ok" {
				t.Fatalf("inspect %s: %v err=%v", format, ir, err)
			}
			var dels []uint32
			for _, it := range winRebuildItems(ir) {
				dels = append(dels, uint32(winMapUint(it, "index")))
			}
			rel := "zero." + format
			frame, prompts, err := e.rebuild(src, rel, src, format, winRebuildOpts{deletes: dels})
			if err != nil {
				t.Fatalf("rebuild %s delete-all: %v", format, err)
			}
			winRebuildExpectOK(t, frame, "keep", "plain", 0, 0, prompts, 0)
			out := e.commit(rel)
			winRebuildRequireTestOK(t, e, out, "")
			nr, _, err := e.inspect(out, "")
			if err != nil || nr["status"] != "ok" || len(winRebuildItems(nr)) != 0 {
				t.Fatalf("inspect zero-item %s: %v err=%v", format, nr, err)
			}
		}
	})

	t.Run("feature-manifest", func(t *testing.T) {
		w, _ := winStartWorker(t, workerPath, module, nil)
		if err := w.send(map[string]any{"type": "hello", "protocol": 1, "client": "rebuild-test"}); err != nil {
			t.Fatalf("hello: %v", err)
		}
		ack, err := w.recv()
		if err != nil || ack["type"] != "helloAck" {
			t.Fatalf("helloAck: %v err=%v", ack, err)
		}
		manifest, _ := ack["manifest"].(map[string]any)
		feats, _ := manifest["protocolFeatures"].([]any)
		hasRaw, hasRebuild := false, false
		for _, f := range feats {
			switch f {
			case rawEntryDecodeFeature:
				hasRaw = true
			case rebuildToStageFeature:
				hasRebuild = true
			}
		}
		if !hasRaw || !hasRebuild {
			t.Fatalf("manifest protocolFeatures = %v, want rawEntryDecode and rebuildToStage", feats)
		}
		if rc, stderr := w.finish(t); rc != 0 {
			t.Fatalf("worker exit %d: %s", rc, stderr)
		}
	})
}

func TestWinComWriteRebuildEncrypted(t *testing.T) {
	module := winTestEnv(t, "MYGOZIP_WINCOM_TEST_MODULE")
	workerPath := winTestEnv(t, "MYGOZIP_WINCOM_TEST_WORKER")
	fixtures := winTestEnv(t, "MYGOZIP_WINCOM_TEST_FIXTURES")
	work := winWriteWork(t)
	encZip := filepath.Join(fixtures, "enc.zip")
	clean7z := winRebuildCreateClean7z(t, work, fixtures, module, workerPath, winRebuildTestPass)

	t.Run("7z-header-keep", func(t *testing.T) {
		e := newWinRebuildEnv(t, module, workerPath, work)
		before := sha256File(t, clean7z)
		frame, prompts, err := e.rebuild(clean7z, "clean-keep.7z", clean7z, "7z", winRebuildOpts{needsSource: true, answers: []string{winRebuildTestPass}})
		if err != nil {
			t.Fatalf("rebuild: %v", err)
		}
		winRebuildExpectOK(t, frame, "keep", "7zAES", 5, 0, prompts, 1)
		out := e.commit("clean-keep.7z")
		winRebuildRequireTestOK(t, e, out, winRebuildTestPass)
		winRebuildRequireNeedsPassword(t, e, out)
		ir, prompts, err := e.inspect(out, winRebuildTestPass)
		if err != nil || ir["status"] != "ok" || prompts != 1 {
			t.Fatalf("inspect encrypted output: %v prompts=%d err=%v", ir, prompts, err)
		}
		if enc, plain, _ := winRebuildEncryptedCounts(ir); enc != 3 || plain != 0 {
			t.Fatalf("encrypted/plain files = %d/%d, want 3/0", enc, plain)
		}
		updateSourceUnchanged(t, clean7z, before)
	})

	t.Run("7z-header-none", func(t *testing.T) {
		e := newWinRebuildEnv(t, module, workerPath, work)
		frame, prompts, err := e.rebuild(clean7z, "clean-none.7z", clean7z, "7z", winRebuildOpts{mode: "none", needsSource: true, answers: []string{winRebuildTestPass}})
		if err != nil {
			t.Fatalf("rebuild: %v", err)
		}
		winRebuildExpectOK(t, frame, "none", "plain", 5, 0, prompts, 1)
		out := e.commit("clean-none.7z")
		winRebuildRequireTestOK(t, e, out, "")
		ir, _, err := e.inspect(out, "")
		if err != nil || ir["status"] != "ok" {
			t.Fatalf("inspect plain output: %v err=%v", ir, err)
		}
		if enc, _, _ := winRebuildEncryptedCounts(ir); enc != 0 {
			t.Fatalf("encrypted files after mode none = %d, want 0", enc)
		}
	})

	t.Run("7z-header-set", func(t *testing.T) {
		e := newWinRebuildEnv(t, module, workerPath, work)
		frame, prompts, err := e.rebuild(clean7z, "clean-set.7z", clean7z, "7z", winRebuildOpts{mode: "set", needsSource: true, answers: []string{winRebuildTestPass, winRebuildTestNewPass}})
		if err != nil {
			t.Fatalf("rebuild: %v", err)
		}
		winRebuildExpectOK(t, frame, "set", "7zAES", 5, 0, prompts, 2)
		out := e.commit("clean-set.7z")
		winRebuildRequireTestOK(t, e, out, winRebuildTestNewPass)
		winRebuildRequireNeedsPassword(t, e, out)
		wr, _, err := e.testArchive(out, winRebuildTestPass, true)
		if err != nil {
			t.Fatalf("test old password: %v", err)
		}
		if wr["status"] == "ok" {
			t.Fatalf("old password still opens rebuilt 7z: %v", wr)
		}
	})

	t.Run("zip-aes-keep", func(t *testing.T) {
		e := newWinRebuildEnv(t, module, workerPath, work)
		frame, prompts, err := e.rebuild(encZip, "enczip-keep.zip", encZip, "zip", winRebuildOpts{answers: []string{winRebuildTestPass}})
		if err != nil {
			t.Fatalf("rebuild: %v", err)
		}
		winRebuildExpectOK(t, frame, "keep", "AES256", 9, 0, prompts, 1)
		out := e.commit("enczip-keep.zip")
		winRebuildRequireTestOK(t, e, out, winRebuildTestPass)
		winRebuildRequireNeedsPassword(t, e, out)
		ir, _, err := e.inspect(out, winRebuildTestPass)
		if err != nil || ir["status"] != "ok" {
			t.Fatalf("inspect rebuilt AES zip: %v err=%v", ir, err)
		}
		if enc, plain, _ := winRebuildEncryptedCounts(ir); enc != 6 || plain != 0 {
			t.Fatalf("encrypted/plain files = %d/%d, want 6/0", enc, plain)
		}
	})

	t.Run("zip-aes-none", func(t *testing.T) {
		e := newWinRebuildEnv(t, module, workerPath, work)
		frame, prompts, err := e.rebuild(encZip, "enczip-none.zip", encZip, "zip", winRebuildOpts{mode: "none", answers: []string{winRebuildTestPass}})
		if err != nil {
			t.Fatalf("rebuild: %v", err)
		}
		winRebuildExpectOK(t, frame, "none", "plain", 9, 0, prompts, 1)
		out := e.commit("enczip-none.zip")
		winRebuildRequireTestOK(t, e, out, "")
		ir, _, err := e.inspect(out, "")
		if err != nil || ir["status"] != "ok" {
			t.Fatalf("inspect plain zip: %v err=%v", ir, err)
		}
		if enc, _, _ := winRebuildEncryptedCounts(ir); enc != 0 {
			t.Fatalf("encrypted files after mode none = %d, want 0", enc)
		}
	})

	t.Run("zip-aes-set", func(t *testing.T) {
		e := newWinRebuildEnv(t, module, workerPath, work)
		frame, prompts, err := e.rebuild(encZip, "enczip-set.zip", encZip, "zip", winRebuildOpts{mode: "set", answers: []string{winRebuildTestPass, winRebuildTestNewPass}})
		if err != nil {
			t.Fatalf("rebuild: %v", err)
		}
		winRebuildExpectOK(t, frame, "set", "AES256", 9, 0, prompts, 2)
		out := e.commit("enczip-set.zip")
		winRebuildRequireTestOK(t, e, out, winRebuildTestNewPass)
		winRebuildRequireNeedsPassword(t, e, out)
		wr, _, err := e.testArchive(out, winRebuildTestPass, true)
		if err != nil {
			t.Fatalf("test old password: %v", err)
		}
		if wr["status"] == "ok" {
			t.Fatalf("old password still opens rebuilt AES zip: %v", wr)
		}
	})

	t.Run("raw-aes-zip", func(t *testing.T) {
		e := newWinRebuildEnv(t, module, workerPath, work)
		ir, prompts, err := e.inspect(encZip, winRebuildTestPass)
		if err != nil || ir["status"] != "ok" || prompts != 0 {
			t.Fatalf("inspect enc.zip: %v prompts=%d err=%v", ir, prompts, err)
		}
		helloIdx := winRebuildItemIndex(t, ir, "in/hello.txt")
		msg := map[string]any{
			"type": "rawEntryDecode", "stageFd": e.stageFD,
			"stageIdentity": e.stage.Identity().String(),
			"source":        encZip, "format": "zip", "needsSourcePassword": true,
			"entries":           []map[string]any{{"index": helloIdx, "path": "raw-enc.bin"}},
			"sourceFingerprint": winRebuildFingerprint(t, encZip),
		}
		frame, prompts, err := e.request(msg, []string{winRebuildTestPass}, false)
		if err != nil || frame["type"] != "done" || frame["status"] != "ok" || prompts != 1 {
			t.Fatalf("raw encrypted decode: %v prompts=%d err=%v", frame, prompts, err)
		}
		rp, _ := safefs.ParseRelativePath("raw-enc.bin")
		if _, err := e.root.Commit(e.stage, []safefs.OutputMappingFile{{Path: rp, Kind: safefs.OutputFile, Overwrite: safefs.NoOverwrite()}}); err != nil {
			t.Fatalf("commit raw: %v", err)
		}
		want, _ := os.ReadFile(filepath.Join(fixtures, "in", "hello.txt"))
		got, err := os.ReadFile(filepath.Join(e.target, "raw-enc.bin"))
		if err != nil || string(got) != string(want) {
			t.Fatalf("raw-enc.bin = %q, %v; want %q", got, err, want)
		}
	})

	t.Run("wrong-source-password", func(t *testing.T) {
		e := newWinRebuildEnv(t, module, workerPath, work)
		frame, prompts, err := e.rebuild(encZip, "wrong.zip", encZip, "zip", winRebuildOpts{needsSource: true, answers: []string{"wrong-password"}})
		if err != nil {
			t.Fatalf("rebuild: %v", err)
		}
		if frame["type"] != "done" || frame["status"] != "wrongPassword" {
			t.Fatalf("wrong password mismatch: %v prompts=%d", frame, prompts)
		}
		entries, err := e.stage.Entries(t.Context())
		if err != nil || len(entries) != 0 {
			t.Fatalf("stage not empty after wrong password: %v, %v", entries, err)
		}
	})
}

func TestWinComWriteRebuildMixedModes(t *testing.T) {
	module := winTestEnv(t, "MYGOZIP_WINCOM_TEST_MODULE")
	workerPath := winTestEnv(t, "MYGOZIP_WINCOM_TEST_WORKER")
	fixtures := winTestEnv(t, "MYGOZIP_WINCOM_TEST_FIXTURES")
	work := winWriteWork(t)

	t.Run("7z", func(t *testing.T) {
		mixed := winRebuildCreateMixed(t, work, fixtures, module, workerPath, "7z")
		t.Run("keep-rejected", func(t *testing.T) {
			e := newWinRebuildEnv(t, module, workerPath, work)
			frame, prompts, err := e.rebuild(mixed, "mixed-keep.7z", mixed, "7z", winRebuildOpts{})
			if err != nil {
				t.Fatalf("rebuild: %v", err)
			}
			if frame["type"] != "error" || frame["code"] != "unsupported" {
				t.Fatalf("expected unsupported, got %v prompts=%d", frame, prompts)
			}
			if prompts != 0 {
				t.Fatalf("prompts = %d, want 0", prompts)
			}
			entries, err := e.stage.Entries(t.Context())
			if err != nil || len(entries) != 0 {
				t.Fatalf("stage after mixed keep rejection = %v, %v", entries, err)
			}
		})
		t.Run("none", func(t *testing.T) {
			e := newWinRebuildEnv(t, module, workerPath, work)
			frame, prompts, err := e.rebuild(mixed, "mixed-none.7z", mixed, "7z", winRebuildOpts{mode: "none", answers: []string{winRebuildTestMixPass}})
			if err != nil {
				t.Fatalf("rebuild: %v", err)
			}
			winRebuildExpectOK(t, frame, "none", "plain", 10, 0, prompts, 1)
			out := e.commit("mixed-none.7z")
			winRebuildRequireTestOK(t, e, out, "")
			ir, _, err := e.inspect(out, "")
			if err != nil || ir["status"] != "ok" {
				t.Fatalf("inspect plain output: %v err=%v", ir, err)
			}
			if enc, _, _ := winRebuildEncryptedCounts(ir); enc != 0 {
				t.Fatalf("encrypted files after mode none = %d, want 0", enc)
			}
		})
		t.Run("set-and-keep-after-set", func(t *testing.T) {
			e := newWinRebuildEnv(t, module, workerPath, work)
			frame, prompts, err := e.rebuild(mixed, "mixed-set.7z", mixed, "7z", winRebuildOpts{mode: "set", answers: []string{winRebuildTestMixPass, winRebuildTestNewPass}})
			if err != nil {
				t.Fatalf("rebuild: %v", err)
			}
			winRebuildExpectOK(t, frame, "set", "7zAES", 10, 0, prompts, 2)
			out := e.commit("mixed-set.7z")
			winRebuildRequireTestOK(t, e, out, winRebuildTestNewPass)
			winRebuildRequireNeedsPassword(t, e, out)
			ir, _, err := e.inspect(out, winRebuildTestNewPass)
			if err != nil || ir["status"] != "ok" {
				t.Fatalf("inspect set output: %v err=%v", ir, err)
			}
			enc, plain, zeroPlain := winRebuildEncryptedCounts(ir)
			// 7z leaves the zero-length item unencrypted; every non-empty
			// payload must be encrypted (6 encrypted + 1 plain empty).
			if enc != 6 || plain != 1 || zeroPlain != 1 {
				t.Fatalf("after mode set: encrypted=%d plain=%d zeroPlain=%d, want 6/1/1", enc, plain, zeroPlain)
			}
			// Because empty 7z entries are inherently plain, keep must accept
			// this archive and preserve the remaining encrypted payloads.
			e2 := newWinRebuildEnv(t, module, workerPath, work)
			frame, prompts, err = e2.rebuild(out, "mixed-keep-after-set.7z", out, "7z", winRebuildOpts{needsSource: true, answers: []string{winRebuildTestNewPass}})
			if err != nil {
				t.Fatalf("keep after set: %v", err)
			}
			winRebuildExpectOK(t, frame, "keep", "7zAES", 10, 0, prompts, 1)
			out2 := e2.commit("mixed-keep-after-set.7z")
			winRebuildRequireTestOK(t, e2, out2, winRebuildTestNewPass)
			winRebuildRequireNeedsPassword(t, e2, out2)
		})
	})

	t.Run("zip", func(t *testing.T) {
		mixed := winRebuildCreateMixed(t, work, fixtures, module, workerPath, "zip")
		t.Run("keep-rejected", func(t *testing.T) {
			e := newWinRebuildEnv(t, module, workerPath, work)
			frame, prompts, err := e.rebuild(mixed, "mixed-keep.zip", mixed, "zip", winRebuildOpts{})
			if err != nil {
				t.Fatalf("rebuild: %v", err)
			}
			if frame["type"] != "error" || frame["code"] != "unsupported" {
				t.Fatalf("expected unsupported, got %v", frame)
			}
			if prompts != 0 {
				t.Fatalf("prompts = %d, want 0", prompts)
			}
			entries, err := e.stage.Entries(t.Context())
			if err != nil || len(entries) != 0 {
				t.Fatalf("stage after mixed keep rejection = %v, %v", entries, err)
			}
		})
		t.Run("none", func(t *testing.T) {
			e := newWinRebuildEnv(t, module, workerPath, work)
			frame, prompts, err := e.rebuild(mixed, "mixed-none.zip", mixed, "zip", winRebuildOpts{mode: "none", answers: []string{winRebuildTestMixPass}})
			if err != nil {
				t.Fatalf("rebuild: %v", err)
			}
			winRebuildExpectOK(t, frame, "none", "plain", 10, 0, prompts, 1)
			out := e.commit("mixed-none.zip")
			winRebuildRequireTestOK(t, e, out, "")
			ir, _, err := e.inspect(out, "")
			if err != nil || ir["status"] != "ok" {
				t.Fatalf("inspect plain output: %v err=%v", ir, err)
			}
			if enc, _, _ := winRebuildEncryptedCounts(ir); enc != 0 {
				t.Fatalf("encrypted files after mode none = %d, want 0", enc)
			}
		})
		t.Run("set", func(t *testing.T) {
			e := newWinRebuildEnv(t, module, workerPath, work)
			frame, prompts, err := e.rebuild(mixed, "mixed-set.zip", mixed, "zip", winRebuildOpts{mode: "set", answers: []string{winRebuildTestMixPass, winRebuildTestNewPass}})
			if err != nil {
				t.Fatalf("rebuild: %v", err)
			}
			winRebuildExpectOK(t, frame, "set", "AES256", 10, 0, prompts, 2)
			out := e.commit("mixed-set.zip")
			winRebuildRequireTestOK(t, e, out, winRebuildTestNewPass)
			winRebuildRequireNeedsPassword(t, e, out)
			ir, _, err := e.inspect(out, winRebuildTestNewPass)
			if err != nil || ir["status"] != "ok" {
				t.Fatalf("inspect encrypted output: %v err=%v", ir, err)
			}
			if enc, plain, _ := winRebuildEncryptedCounts(ir); enc != 7 || plain != 0 {
				t.Fatalf("after mode set: encrypted=%d plain=%d, want 7/0", enc, plain)
			}
		})
	})
}
