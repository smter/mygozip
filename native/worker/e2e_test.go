package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func hasFormat(caps *Capabilities, name string) *formatInfo {
	if caps == nil {
		return nil
	}
	for i := range caps.Formats {
		if caps.Formats[i].Name == name {
			return &caps.Formats[i]
		}
	}
	return nil
}

func hasCodec(caps *Capabilities, name string) *codecInfo {
	if caps == nil {
		return nil
	}
	for i := range caps.Codecs {
		if caps.Codecs[i].Name == name {
			return &caps.Codecs[i]
		}
	}
	return nil
}

func hasHasher(caps *Capabilities, name string) *hasherInfo {
	if caps == nil {
		return nil
	}
	for i := range caps.Hashers {
		if caps.Hashers[i].Name == name {
			return &caps.Hashers[i]
		}
	}
	return nil
}

func assertNoSecret(t *testing.T, what string, raw []byte, secret string) {
	t.Helper()
	if bytes.Contains(raw, []byte(secret)) {
		t.Fatalf("%s leaked the password", what)
	}
}

func requireDone(t *testing.T, res finishResult) testMessage {
	t.Helper()
	if res.done.m.Type != "done" {
		t.Fatalf("expected done, got %s: %s", res.done.m.Type, res.done.raw)
	}
	return res.done.m
}

func requireAlive(t *testing.T, w *workerProc, id *uint64) {
	t.Helper()
	*id = *id + 1
	w.send(t, capabilitiesMsg{Type: "capabilities", ID: *id})
	res := w.finish(t, nil)
	done := requireDone(t, res)
	if done.Status != "ok" || done.Capabilities == nil {
		t.Fatalf("worker did not answer capabilities after error: %s", res.done.raw)
	}
}

func TestHandshakeAndCapabilities(t *testing.T) {
	w := startWorker(t)
	ack := handshake(t, w)
	m := ack.m
	if m.Protocol != protocolVersion {
		t.Fatalf("protocol = %d, want %d", m.Protocol, protocolVersion)
	}
	if m.ABIVersion != 2 {
		t.Fatalf("abiVersion = %d, want 2", m.ABIVersion)
	}
	if m.Limits == nil || m.Limits.MaxFrameBytes != maxFrameBytes {
		t.Fatalf("limits = %+v, want maxFrameBytes %d", m.Limits, maxFrameBytes)
	}
	var source sourceManifest
	if err := json.Unmarshal(m.Manifest, &source); err != nil {
		t.Fatalf("manifest JSON: %v", err)
	}
	if source.Upstream.Tag != expectedUpstreamTag || source.Upstream.Commit != expectedUpstreamCommit {
		t.Fatalf("manifest upstream = %+v", source.Upstream)
	}
	if source.Upstream.TagObject != "5a02ab42a74cd9feb9fd25f23f0bf4d8b449447b" {
		t.Fatalf("tag object = %s", source.Upstream.TagObject)
	}
	if len(source.Patches) != 2 {
		t.Fatalf("patches = %d, want 2", len(source.Patches))
	}
	var withBuild struct {
		Build *buildManifest `json:"build"`
	}
	if err := json.Unmarshal(m.Manifest, &withBuild); err != nil {
		t.Fatalf("manifest JSON: %v", err)
	}
	if withBuild.Build == nil {
		t.Fatalf("engine-build.json build manifest is missing")
	}
	if withBuild.Build.ABIVersion != 2 || withBuild.Build.Upstream.Commit != expectedUpstreamCommit {
		t.Fatalf("build manifest = %+v", withBuild.Build)
	}
	if !bytes.Contains(m.Manifest, []byte(`"toolchain"`)) || !bytes.Contains(m.Manifest, []byte(`"artifacts"`)) {
		t.Fatalf("build manifest lacks toolchain/artifacts: %s", m.Manifest)
	}
	caps := m.Capabilities
	if caps == nil {
		t.Fatalf("helloAck lacks capabilities")
	}
	if f := hasFormat(caps, "7z"); f == nil || !f.CanExtract || !f.CanUpdate || !f.External {
		t.Fatalf("7z format capability = %+v, want extract+update+external", f)
	}
	if f := hasFormat(caps, "zip"); f == nil || !f.CanUpdate {
		t.Fatalf("zip format capability = %+v", f)
	}
	if f := hasFormat(caps, "zstd"); f == nil || !f.CanUpdate || !f.CanExtract {
		t.Fatalf("zstd format capability = %+v", f)
	}
	if f := hasFormat(caps, "Rar"); f == nil || !f.CanExtract || f.CanUpdate {
		t.Fatalf("rar format capability = %+v, want read-only", f)
	}
	if c := hasCodec(caps, "LZMA2"); c == nil || !c.CanEncode || !c.CanDecode {
		t.Fatalf("LZMA2 codec capability = %+v", c)
	}
	if c := hasCodec(caps, "Deflate"); c == nil || !c.CanEncode || !c.CanDecode {
		t.Fatalf("Deflate codec capability = %+v", c)
	}
	if c := hasCodec(caps, "ZSTD"); c == nil || !c.CanEncode || !c.CanDecode {
		t.Fatalf("ZSTD codec capability = %+v", c)
	}
	if c := hasCodec(caps, "AES256CBC"); c == nil || !c.CanEncode || !c.CanDecode {
		t.Fatalf("AES256CBC codec capability = %+v", c)
	}
	if h := hasHasher(caps, "CRC32"); h == nil || h.DigestSize != 4 {
		t.Fatalf("CRC32 hasher = %+v", h)
	}
	if h := hasHasher(caps, "SHA256"); h == nil || h.DigestSize != 32 {
		t.Fatalf("SHA256 hasher = %+v", h)
	}

	w.send(t, capabilitiesMsg{Type: "capabilities", ID: 2})
	res := w.finish(t, nil)
	done := requireDone(t, res)
	if done.Status != "ok" || done.Capabilities == nil {
		t.Fatalf("capabilities request failed: %s", res.done.raw)
	}
	if len(done.Capabilities.Formats) != len(caps.Formats) || len(done.Capabilities.Codecs) != len(caps.Codecs) {
		t.Fatalf("capabilities request differs from handshake snapshot")
	}
	if code := w.waitExit(t); code != 0 {
		t.Fatalf("clean exit code = %d; stderr: %s", code, w.stderr.String())
	}
}

func TestProtocolRejections(t *testing.T) {
	t.Run("protocol mismatch", func(t *testing.T) {
		w := startWorker(t)
		w.send(t, helloMsg{Type: "hello", Protocol: 99})
		rm := w.next(t)
		if rm.m.Type != "error" || rm.m.Code != "protocolMismatch" {
			t.Fatalf("got %s: %s", rm.m.Type, rm.raw)
		}
		if code := w.waitExit(t); code == 0 {
			t.Fatalf("worker exited 0 after protocol mismatch")
		}
	})
	t.Run("first message must be hello", func(t *testing.T) {
		w := startWorker(t)
		w.send(t, capabilitiesMsg{Type: "capabilities", ID: 1})
		rm := w.next(t)
		if rm.m.Type != "error" || rm.m.Code != "badHandshake" {
			t.Fatalf("got %s: %s", rm.m.Type, rm.raw)
		}
		if code := w.waitExit(t); code == 0 {
			t.Fatalf("worker exited 0 after bad handshake")
		}
	})
	t.Run("invalid JSON", func(t *testing.T) {
		w := startWorker(t)
		w.sendBytes(t, encodeFrame(t, []byte(`{not-json`)))
		rm := w.next(t)
		if rm.m.Type != "error" || rm.m.Code != "badFrame" {
			t.Fatalf("got %s: %s", rm.m.Type, rm.raw)
		}
		if code := w.waitExit(t); code == 0 {
			t.Fatalf("worker exited 0 after invalid JSON")
		}
	})
	t.Run("zero length frame", func(t *testing.T) {
		w := startWorker(t)
		w.sendBytes(t, []byte{0, 0, 0, 0})
		rm := w.next(t)
		if rm.m.Type != "error" || rm.m.Code != "frameTooLarge" {
			t.Fatalf("got %s: %s", rm.m.Type, rm.raw)
		}
		if code := w.waitExit(t); code == 0 {
			t.Fatalf("worker exited 0 after zero length frame")
		}
	})
	t.Run("oversized frame header", func(t *testing.T) {
		w := startWorker(t)
		w.sendBytes(t, []byte{0x01, 0x00, 0x00, 0x00})
		rm := w.next(t)
		if rm.m.Type != "error" || rm.m.Code != "frameTooLarge" {
			t.Fatalf("got %s: %s", rm.m.Type, rm.raw)
		}
		if code := w.waitExit(t); code == 0 {
			t.Fatalf("worker exited 0 after oversized frame")
		}
	})
	t.Run("truncated frame", func(t *testing.T) {
		w := startWorker(t)
		w.sendBytes(t, []byte{0, 0, 0, 16, 123, 125})
		_ = w.stdin.Close()
		rm := w.next(t)
		if rm.m.Type != "error" || rm.m.Code != "truncatedFrame" {
			t.Fatalf("got %s: %s", rm.m.Type, rm.raw)
		}
		if code := w.waitExit(t); code == 0 {
			t.Fatalf("worker exited 0 after truncated frame")
		}
	})
	t.Run("password field rejected before parse", func(t *testing.T) {
		w := startWorker(t)
		body := fmt.Sprintf(`{"type":"hello","protocol":1,"password":%q}`, secretMarker)
		w.sendBytes(t, encodeFrame(t, []byte(body)))
		rm := w.next(t)
		if rm.m.Type != "error" || rm.m.Code != "unknownField" {
			t.Fatalf("got %s: %s", rm.m.Type, rm.raw)
		}
		assertNoSecret(t, "error frame", rm.raw, secretMarker)
		if code := w.waitExit(t); code == 0 {
			t.Fatalf("worker exited 0 after unknown field")
		}
		assertNoSecret(t, "stderr", []byte(w.stderr.String()), secretMarker)
	})
	t.Run("password field rejected in request", func(t *testing.T) {
		w := startWorker(t)
		handshake(t, w)
		body := fmt.Sprintf(`{"type":"inspect","id":1,"path":"/tmp/x.7z","password":%q}`, secretMarker)
		w.sendBytes(t, encodeFrame(t, []byte(body)))
		rm := w.next(t)
		if rm.m.Type != "error" || rm.m.Code != "unknownField" {
			t.Fatalf("got %s: %s", rm.m.Type, rm.raw)
		}
		assertNoSecret(t, "error frame", rm.raw, secretMarker)
		if code := w.waitExit(t); code == 0 {
			t.Fatalf("worker exited 0 after password field")
		}
		assertNoSecret(t, "stderr", []byte(w.stderr.String()), secretMarker)
	})
	t.Run("duplicate hello", func(t *testing.T) {
		w := startWorker(t)
		handshake(t, w)
		w.send(t, helloMsg{Type: "hello", Protocol: protocolVersion})
		rm := w.next(t)
		if rm.m.Type != "error" || rm.m.Code != "badHandshake" {
			t.Fatalf("got %s: %s", rm.m.Type, rm.raw)
		}
		if code := w.waitExit(t); code == 0 {
			t.Fatalf("worker exited 0 after duplicate hello")
		}
	})
	t.Run("unexpected answer", func(t *testing.T) {
		w := startWorker(t)
		handshake(t, w)
		w.send(t, answerMsg{Type: "answer", PromptID: 1, Value: strPtr("x")})
		rm := w.next(t)
		if rm.m.Type != "error" || rm.m.Code != "unexpectedAnswer" {
			t.Fatalf("got %s: %s", rm.m.Type, rm.raw)
		}
		if code := w.waitExit(t); code == 0 {
			t.Fatalf("worker exited 0 after unexpected answer")
		}
	})
}

func strPtr(s string) *string { return &s }

func TestInspectTestExtractWithOracle(t *testing.T) {
	sampleDir, inDir := makeSampleTree(t)
	cases := []struct {
		name       string
		oracleArgs []string
		format     string
	}{
		{"sample.7z", []string{"a", "-bso0", "-m0=LZMA2", "-mx=7"}, "7z"},
		{"sample.zip", []string{"a", "-bso0", "-m0=Deflate", "-mx=7"}, "zip"},
	}
	w := startLegacyWorker(t)
	handshake(t, w)
	var id uint64
	for _, tc := range cases {
		archive := createOracleSample(t, sampleDir, tc.name, tc.oracleArgs...)
		id++
		w.send(t, inspectMsg{Type: "inspect", ID: id, Path: archive})
		res := w.finish(t, nil)
		done := requireDone(t, res)
		if done.Status != "ok" {
			t.Fatalf("%s inspect: status %s (%s)", tc.name, done.Status, done.Message)
		}
		if done.Archive == nil {
			t.Fatalf("%s inspect: no archive payload", tc.name)
		}
		if res.prompts != 0 {
			t.Fatalf("%s inspect: unexpected prompt", tc.name)
		}
		if done.Archive.Format != tc.format {
			t.Fatalf("%s inspect: format = %q, want %q", tc.name, done.Archive.Format, tc.format)
		}
		if int(done.Archive.ItemCount) != len(done.Archive.Items) || len(done.Archive.Items) != 7 {
			t.Fatalf("%s inspect: itemCount = %d, items = %d, want 7", tc.name, done.Archive.ItemCount, len(done.Archive.Items))
		}
		found := map[string]ArchiveItem{}
		for _, it := range done.Archive.Items {
			found[it.Path] = it
		}
		if it, ok := found["in/hello.txt"]; !ok || it.IsDirectory || !it.HasSize || it.Size != 14 {
			t.Fatalf("%s inspect: in/hello.txt = %+v ok=%v", tc.name, it, ok)
		}
		if it, ok := found["in/sub"]; !ok || !it.IsDirectory {
			t.Fatalf("%s inspect: in/sub = %+v ok=%v", tc.name, it, ok)
		}
		if it, ok := found["in/blob.bin"]; !ok || it.Size != 64*1024 || !it.HasCRC {
			t.Fatalf("%s inspect: in/blob.bin = %+v ok=%v", tc.name, it, ok)
		}

		id++
		w.send(t, testMsg{Type: "test", ID: id, Path: archive})
		res = w.finish(t, nil)
		done = requireDone(t, res)
		if done.Status != "ok" || done.FileCount == nil || *done.FileCount != 5 || done.FolderCount == nil || *done.FolderCount != 2 {
			t.Fatalf("%s test: %s", tc.name, res.done.raw)
		}
		if done.FailureCount == nil || *done.FailureCount != 0 || len(res.failures) != 0 {
			t.Fatalf("%s test: failures=%d events=%d", tc.name, *done.FailureCount, len(res.failures))
		}
		if res.progress == 0 {
			t.Fatalf("%s test: no progress frames", tc.name)
		}

		dest := filepath.Join(t.TempDir(), "out")
		id++
		w.send(t, extractMsg{Type: "extract", ID: id, Path: archive, Destination: dest})
		res = w.finish(t, nil)
		done = requireDone(t, res)
		if done.Status != "ok" || done.FileCount == nil || *done.FileCount != 5 || done.FolderCount == nil || *done.FolderCount != 2 {
			t.Fatalf("%s extract: %s", tc.name, res.done.raw)
		}
		if done.FailureCount == nil || *done.FailureCount != 0 {
			t.Fatalf("%s extract failures: %s", tc.name, res.done.raw)
		}
		if res.progress == 0 {
			t.Fatalf("%s extract: no progress frames", tc.name)
		}
		compareTrees(t, inDir, filepath.Join(dest, "in"))
	}

	// Existing destination is refused; nothing is overwritten.
	existing := filepath.Join(t.TempDir(), "existing")
	if err := os.MkdirAll(existing, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(existing, "keep.txt"), []byte("keep"))
	firstArchive := filepath.Join(sampleDir, "sample.7z")
	id++
	w.send(t, extractMsg{Type: "extract", ID: id, Path: firstArchive, Destination: existing})
	res := w.finish(t, nil)
	if res.done.m.Type != "error" || res.done.m.Code != "destinationExists" {
		t.Fatalf("existing destination: %s", res.done.raw)
	}
	if got, err := os.ReadFile(filepath.Join(existing, "keep.txt")); err != nil || string(got) != "keep" {
		t.Fatalf("existing destination was modified: %q %v", got, err)
	}

	id++
	w.send(t, inspectMsg{Type: "inspect", ID: id, Path: "relative.7z"})
	res = w.finish(t, nil)
	if res.done.m.Type != "error" || res.done.m.Code != "invalidRequest" {
		t.Fatalf("relative path: %s", res.done.raw)
	}
	requireAlive(t, w, &id)
	if code := w.waitExit(t); code != 0 {
		t.Fatalf("clean exit code = %d; stderr: %s", code, w.stderr.String())
	}
}

func TestCreateWithOracle(t *testing.T) {
	_, inDir := makeSampleTree(t)
	w := startLegacyWorker(t)
	handshake(t, w)
	var id uint64
	cases := []struct {
		format string
		props  []propertyMsg
		ext    string
	}{
		{"7z", []propertyMsg{{Name: "x", Value: "7"}}, "7z"},
		{"zip", []propertyMsg{{Name: "x", Value: "5"}}, "zip"},
	}
	for _, tc := range cases {
		archive := filepath.Join(t.TempDir(), "created."+tc.ext)
		id++
		w.send(t, createMsg{Type: "create", ID: id, Archive: archive, Format: tc.format, Inputs: []string{inDir}, Properties: tc.props})
		res := w.finish(t, nil)
		done := requireDone(t, res)
		if done.Status != "ok" {
			t.Fatalf("%s create: %s", tc.format, res.done.raw)
		}
		if done.FileCount == nil || *done.FileCount != 5 || done.FolderCount == nil || *done.FolderCount != 2 {
			t.Fatalf("%s create counts: %s", tc.format, res.done.raw)
		}
		if res.progress == 0 {
			t.Fatalf("%s create: no progress frames", tc.format)
		}
		if _, err := os.Stat(archive); err != nil {
			t.Fatalf("%s create: archive missing: %v", tc.format, err)
		}
		runOracle(t, "", "t", archive)
		out := filepath.Join(t.TempDir(), "oracle-out")
		extractWithOracle(t, archive, out, "")
		compareTrees(t, inDir, filepath.Join(out, "in"))
	}

	// Existing archive path is refused and left untouched.
	// Create a real existing archive to guard.
	existingArchive := filepath.Join(filepath.Dir(inDir), "guard.7z")
	runOracle(t, filepath.Dir(inDir), "a", "-bso0", "-m0=LZMA2", existingArchive, "in")
	before := sha256File(t, existingArchive)
	id++
	w.send(t, createMsg{Type: "create", ID: id, Archive: existingArchive, Format: "7z", Inputs: []string{inDir}, Properties: []propertyMsg{{Name: "x", Value: "7"}}})
	res := w.finish(t, nil)
	if res.done.m.Type != "error" || res.done.m.Code != "archiveExists" {
		t.Fatalf("existing archive: %s", res.done.raw)
	}
	if after := sha256File(t, existingArchive); after != before {
		t.Fatalf("existing archive was modified")
	}

	// Unsupported creation format must not claim success and must clean its fresh output.
	badArchive := filepath.Join(t.TempDir(), "bad.rar")
	id++
	w.send(t, createMsg{Type: "create", ID: id, Archive: badArchive, Format: "rar", Inputs: []string{inDir}, Properties: []propertyMsg{{Name: "x", Value: "5"}}})
	res = w.finish(t, nil)
	done := requireDone(t, res)
	if done.Status == "ok" {
		t.Fatalf("rar create reported ok: %s", res.done.raw)
	}
	if len(res.failures) == 0 {
		t.Fatalf("rar create emitted no failure: %s", res.done.raw)
	}
	if _, err := os.Stat(badArchive); !os.IsNotExist(err) {
		t.Fatalf("failed create left output behind: %v", err)
	}
	requireAlive(t, w, &id)

	// Relative inputs are rejected before touching the engine.
	id++
	w.send(t, createMsg{Type: "create", ID: id, Archive: filepath.Join(t.TempDir(), "rel.7z"), Format: "7z", Inputs: []string{"relative"}})
	res = w.finish(t, nil)
	if res.done.m.Type != "error" || res.done.m.Code != "invalidRequest" {
		t.Fatalf("relative input: %s", res.done.raw)
	}
	if code := w.waitExit(t); code != 0 {
		t.Fatalf("clean exit code = %d; stderr: %s", code, w.stderr.String())
	}
}

func TestPasswordFlows(t *testing.T) {
	sampleDir, inDir := makeSampleTree(t)
	enc7z := createOracleSample(t, sampleDir, "enc.7z", "a", "-bso0", "-m0=LZMA2", "-mx=7", "-p"+testPassword, "-mhe=on")
	encZip := createOracleSample(t, sampleDir, "enc.zip", "a", "-bso0", "-tzip", "-mem=AES256", "-mx=5", "-p"+testPassword)
	w := startLegacyWorker(t)
	handshake(t, w)
	var id uint64

	for _, tc := range []struct{ name, archive string }{
		{"enc.7z", enc7z},
		{"enc.zip", encZip},
	} {
		id++
		w.send(t, inspectMsg{Type: "inspect", ID: id, Path: tc.archive})
		res := w.finish(t, answerPassword(testPassword))
		done := requireDone(t, res)
		if done.Status != "ok" || done.Archive == nil {
			t.Fatalf("%s inspect with password: %s", tc.name, res.done.raw)
		}
		if len(done.Archive.Items) != 7 {
			t.Fatalf("%s inspect items = %d", tc.name, len(done.Archive.Items))
		}
		for _, raw := range res.raws {
			assertNoSecret(t, tc.name+" inspect frames", raw, testPassword)
		}

		id++
		w.send(t, testMsg{Type: "test", ID: id, Path: tc.archive})
		res = w.finish(t, answerPassword(testPassword))
		done = requireDone(t, res)
		if done.Status != "ok" || done.FileCount == nil || *done.FileCount != 5 {
			t.Fatalf("%s test with password: %s", tc.name, res.done.raw)
		}
		if res.prompts != 1 {
			t.Fatalf("%s test prompts = %d, want 1", tc.name, res.prompts)
		}
		for _, raw := range res.raws {
			assertNoSecret(t, tc.name+" test frames", raw, testPassword)
		}

		dest := filepath.Join(t.TempDir(), "out")
		id++
		w.send(t, extractMsg{Type: "extract", ID: id, Path: tc.archive, Destination: dest})
		res = w.finish(t, answerPassword(testPassword))
		done = requireDone(t, res)
		if done.Status != "ok" || done.FileCount == nil || *done.FileCount != 5 {
			t.Fatalf("%s extract with password: %s", tc.name, res.done.raw)
		}
		if res.prompts != 1 {
			t.Fatalf("%s extract prompts = %d, want 1", tc.name, res.prompts)
		}
		for _, raw := range res.raws {
			assertNoSecret(t, tc.name+" extract frames", raw, testPassword)
		}
		compareTrees(t, inDir, filepath.Join(dest, "in"))

		// A wrong answer fails without crashing and a later correct answer works.
		id++
		w.send(t, testMsg{Type: "test", ID: id, Path: tc.archive})
		res = w.finish(t, answerPassword(wrongPassword))
		done = requireDone(t, res)
		if done.Status == "ok" {
			t.Fatalf("%s accepted the wrong password: %s", tc.name, res.done.raw)
		}
		if res.prompts != 1 {
			t.Fatalf("%s wrong-password prompts = %d, want 1", tc.name, res.prompts)
		}
		for _, raw := range res.raws {
			assertNoSecret(t, tc.name+" wrong-password frames", raw, wrongPassword)
		}
		id++
		w.send(t, testMsg{Type: "test", ID: id, Path: tc.archive})
		res = w.finish(t, answerPassword(testPassword))
		done = requireDone(t, res)
		if done.Status != "ok" {
			t.Fatalf("%s test after wrong password: %s", tc.name, res.done.raw)
		}
	}

	// Create an encrypted 7z with header encryption through an answer frame.
	created := filepath.Join(t.TempDir(), "created-enc.7z")
	id++
	w.send(t, createMsg{Type: "create", ID: id, Archive: created, Format: "7z", Inputs: []string{inDir},
		Properties: []propertyMsg{{Name: "x", Value: "7"}, {Name: "0", Value: "LZMA2"}, {Name: "he", Value: "on"}}, NeedsPassword: true})
	res := w.finish(t, answerPassword(testPassword))
	done := requireDone(t, res)
	if done.Status != "ok" {
		t.Fatalf("encrypted create: %s", res.done.raw)
	}
	if res.prompts != 1 {
		t.Fatalf("encrypted create prompts = %d, want 1", res.prompts)
	}
	for _, raw := range res.raws {
		assertNoSecret(t, "encrypted create frames", raw, testPassword)
	}
	runOracle(t, "", "t", "-p"+testPassword, created)
	out := filepath.Join(t.TempDir(), "oracle-out")
	extractWithOracle(t, created, out, testPassword)
	compareTrees(t, inDir, filepath.Join(out, "in"))

	// Cancelling the password prompt cancels creation and leaves no archive.
	cancelled := filepath.Join(t.TempDir(), "cancel-enc.7z")
	id++
	w.send(t, createMsg{Type: "create", ID: id, Archive: cancelled, Format: "7z", Inputs: []string{inDir},
		Properties: []propertyMsg{{Name: "x", Value: "7"}}, NeedsPassword: true})
	res = w.finish(t, func(testMessage) *string { return nil })
	done = requireDone(t, res)
	if done.Status != "cancelled" {
		t.Fatalf("cancelled create: %s", res.done.raw)
	}
	if _, err := os.Stat(cancelled); !os.IsNotExist(err) {
		t.Fatalf("cancelled create left output behind: %v", err)
	}
	requireAlive(t, w, &id)
	if code := w.waitExit(t); code != 0 {
		t.Fatalf("clean exit code = %d; stderr: %s", code, w.stderr.String())
	}
	stderr := w.stderr.String()
	for _, secret := range []string{testPassword, wrongPassword} {
		if strings.Contains(stderr, secret) {
			t.Fatalf("stderr leaked a password")
		}
	}
}

func TestMalformedArchivesDoNotCrashWorker(t *testing.T) {
	sampleDir, _ := makeSampleTree(t)
	valid := createOracleSample(t, sampleDir, "valid.7z", "a", "-bso0", "-m0=LZMA2", "-mx=7")
	validBytes, err := os.ReadFile(valid)
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string][]byte{
		"garbage.7z":   deterministicBytes("garbage", 4096),
		"truncated.7z": validBytes[:min(len(validBytes), 48)],
		"empty.7z":     nil,
	}
	corrupt := append([]byte(nil), validBytes...)
	for i := len(corrupt) / 2; i < len(corrupt)/2+64 && i < len(corrupt); i++ {
		corrupt[i] ^= 0xa5
	}
	cases["corrupt.7z"] = corrupt
	w := startLegacyWorker(t)
	handshake(t, w)
	var id uint64
	for name, data := range cases {
		path := filepath.Join(t.TempDir(), name)
		writeFile(t, path, data)
		for _, op := range []string{"inspect", "test", "extract"} {
			id++
			switch op {
			case "inspect":
				w.send(t, inspectMsg{Type: "inspect", ID: id, Path: path})
			case "test":
				w.send(t, testMsg{Type: "test", ID: id, Path: path})
			case "extract":
				w.send(t, extractMsg{Type: "extract", ID: id, Path: path, Destination: filepath.Join(t.TempDir(), "out")})
			}
			res := w.finish(t, nil)
			if res.done.m.Type != "done" {
				t.Fatalf("%s %s: protocol error %s", name, op, res.done.raw)
			}
			if res.done.m.Status == "ok" && !(name == "corrupt.7z" && op == "inspect") {
				t.Fatalf("%s %s reported ok", name, op)
			}
			requireAlive(t, w, &id)
		}
	}
	// The valid archive still works after all malformed inputs.
	id++
	w.send(t, inspectMsg{Type: "inspect", ID: id, Path: valid})
	res := w.finish(t, nil)
	done := requireDone(t, res)
	if done.Status != "ok" || done.Archive == nil || done.Archive.Format != "7z" {
		t.Fatalf("valid archive after malformed inputs: %s", res.done.raw)
	}
	if code := w.waitExit(t); code != 0 {
		t.Fatalf("clean exit code = %d; stderr: %s", code, w.stderr.String())
	}
}

func TestPasswordPromptCancel(t *testing.T) {
	sampleDir, _ := makeSampleTree(t)
	enc := createOracleSample(t, sampleDir, "enc.7z", "a", "-bso0", "-m0=LZMA2", "-mx=7", "-p"+testPassword, "-mhe=on")
	w := startWorker(t)
	handshake(t, w)
	w.send(t, inspectMsg{Type: "inspect", ID: 1, Path: enc})
	var prompt testMessage
	for {
		rm := w.next(t)
		if rm.m.Type == "prompt" {
			prompt = rm.m
			break
		}
		if rm.m.Type == "done" || rm.m.Type == "error" {
			t.Fatalf("expected a prompt, got %s", rm.raw)
		}
	}
	if prompt.Kind != "password" || prompt.PromptID == 0 {
		t.Fatalf("bad prompt: %+v", prompt)
	}
	w.send(t, cancelMsg{Type: "cancel"})
	for {
		rm := w.next(t)
		if rm.m.Type == "done" {
			if rm.m.Status != "cancelled" {
				t.Fatalf("prompt cancel status = %q", rm.m.Status)
			}
			break
		}
		if rm.m.Type == "error" {
			t.Fatalf("prompt cancel error: %s", rm.raw)
		}
	}
	var id uint64 = 2
	requireAlive(t, w, &id)
	if code := w.waitExit(t); code != 0 {
		t.Fatalf("clean exit code = %d; stderr: %s", code, w.stderr.String())
	}
}

func TestCancelRunningOperations(t *testing.T) {
	// Many entries give the engine multiple progress checkpoints; the first
	// progress frame triggers Cancel while the operation still has files to do.
	bigRoot := t.TempDir()
	bigDir := filepath.Join(bigRoot, "big")
	for i := 0; i < 800; i++ {
		writeFile(t, filepath.Join(bigDir, fmt.Sprintf("part-%04d.bin", i)), deterministicBytes(fmt.Sprintf("part-%04d", i), 1024))
	}
	runOracle(t, bigRoot, "a", "-bso0", "-m0=Copy", filepath.Join(bigRoot, "big.7z"), "big")
	bigArchive := filepath.Join(bigRoot, "big.7z")
	w := startLegacyWorker(t)
	handshake(t, w)
	var id uint64

	runCancelOp := func(t *testing.T, sendReq func(*uint64) any, expectArchive string) {
		t.Helper()
		id++
		w.send(t, sendReq(&id))
		cancelled := false
		for {
			rm := w.next(t)
			if rm.m.Type == "progress" && !cancelled {
				w.send(t, cancelMsg{Type: "cancel"})
				cancelled = true
			}
			if rm.m.Type == "error" {
				t.Fatalf("cancel op protocol error: %s", rm.raw)
			}
			if rm.m.Type == "done" {
				if !cancelled {
					t.Fatalf("operation finished before a progress frame could be cancelled: %s", rm.raw)
				}
				if rm.m.Status != "cancelled" {
					t.Fatalf("cancel status = %q (%s), want cancelled", rm.m.Status, rm.raw)
				}
				if expectArchive != "" {
					if _, err := os.Stat(expectArchive); !os.IsNotExist(err) {
						t.Fatalf("cancelled create left output behind: %v", err)
					}
				}
				return
			}
		}
	}

	dest := filepath.Join(t.TempDir(), "out")
	runCancelOp(t, func(id *uint64) any {
		return extractMsg{Type: "extract", ID: *id, Path: bigArchive, Destination: dest}
	}, "")
	requireAlive(t, w, &id)

	// Compression of a large compressible file takes long enough that cancel
	// arrives during the run; cancel is sent on the first progress frame.
	cancelInRoot := t.TempDir()
	cancelIn := filepath.Join(cancelInRoot, "cancel-in")
	pattern := []byte("mygozip cancel create pattern 0123456789\n")
	writeFile(t, filepath.Join(cancelIn, "big.txt"), bytes.Repeat(pattern, (64<<20)/len(pattern)))
	cancelArchive := filepath.Join(t.TempDir(), "cancel-create.7z")
	runCancelOp(t, func(id *uint64) any {
		return createMsg{Type: "create", ID: *id, Archive: cancelArchive, Format: "7z", Inputs: []string{cancelIn},
			Properties: []propertyMsg{{Name: "x", Value: "7"}, {Name: "0", Value: "LZMA2"}}}
	}, cancelArchive)
	requireAlive(t, w, &id)
	if code := w.waitExit(t); code != 0 {
		t.Fatalf("clean exit code = %d; stderr: %s", code, w.stderr.String())
	}
}

func TestIdleShutdown(t *testing.T) {
	// The worker must exit cleanly on stdin EOF even while idle.
	w := startWorker(t)
	handshake(t, w)
	start := time.Now()
	if code := w.waitExit(t); code != 0 {
		t.Fatalf("idle EOF exit code = %d; stderr: %s", code, w.stderr.String())
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("idle shutdown took too long")
	}
}
