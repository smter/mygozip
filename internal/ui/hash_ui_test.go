package appui

import (
	"context"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"hash/crc64"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"mygozip/internal/app"
	"mygozip/internal/archive"
	"mygozip/internal/command"
	"mygozip/internal/enginehost"
	"mygozip/internal/platform"
	"mygozip/internal/task"
)

// hashCommandIDs are the seven hash commands in the one command registry.
var hashCommandIDs = []command.ID{
	command.IDArchiveHashCRC32,
	command.IDArchiveHashCRC64,
	command.IDArchiveHashSHA1,
	command.IDArchiveHashSHA256,
	command.IDArchiveHashAll,
	command.IDArchiveHashSHA256ToFile,
	command.IDArchiveTestChecksum,
}

// hashGates is the production profile plus the independently verified hash
// gate, mirroring main.go verifiedGates.
func hashGates() archive.StageGates {
	g := productionGates()
	g[archive.GateHash] = true
	return g
}

func hashPrivateEnv(t *testing.T) {
	t.Helper()
	t.Setenv("MYGOZIP_USER_DATA_DIR", t.TempDir())
}

func newHashHarness(t *testing.T, initial []string) *testHarness {
	t.Helper()
	hashPrivateEnv(t)
	h := newHarness(t, initial, hashGates(), true, nil)
	disableAutoRefresh(h)
	return h
}

func waitHashTerminal(t *testing.T, h *testHarness, count int) []app.TaskView {
	t.Helper()
	var list []app.TaskView
	h.waitFor(fmt.Sprintf("%d terminal tasks", count), func() bool {
		list = h.tasks()
		if len(list) < count {
			return false
		}
		for _, v := range list {
			if !v.State.IsTerminal() {
				return false
			}
		}
		return true
	})
	return list
}

func hashTaskByID(list []app.TaskView, id string) (app.TaskView, bool) {
	for _, v := range list {
		if v.ID == id {
			return v, true
		}
	}
	return app.TaskView{}, false
}

func loadHashVectors(t *testing.T, input string) map[string]string {
	t.Helper()
	path := filepath.Join("..", "..", "native", "hash", "vectors.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read hash vectors: %v", err)
	}
	var all map[string]map[string]string
	if err := json.Unmarshal(data, &all); err != nil {
		t.Fatalf("decode hash vectors: %v", err)
	}
	vectors, ok := all[input]
	if !ok {
		t.Fatalf("hash vectors lack %q", input)
	}
	return vectors
}

func hashTestRoot(t *testing.T) (root, zipPath string) {
	t.Helper()
	root = t.TempDir()
	writeFile(t, root, "abc.txt", "abc")
	writeFile(t, root, "empty.txt", "")
	writeFile(t, root, "tree/a.txt", "A")
	writeFile(t, root, "tree/sub/b.txt", "BB")
	secretDir := t.TempDir()
	secret := writeFile(t, secretDir, "secret.txt", "SECRET")
	if err := os.Symlink(secret, filepath.Join(root, "tree", "link.txt")); err != nil {
		t.Fatal(err)
	}
	zz := findSevenZip(t)
	stage := t.TempDir()
	writeFile(t, stage, "alpha.txt", "hello alpha\n")
	zipPath = filepath.Join(root, "sample.zip")
	run7z(t, zz, stage, "a", zipPath, "alpha.txt")
	return root, zipPath
}

func revealPaths(p *fakePlatform) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.reveals...)
}

// TestHashCommandsUseGateAndLiveHashers proves the UI takes availability from
// the command gate and the live runtime hashers, not from a hardcoded 17/47
// table, and that the catalog star expands to exactly the live algorithms.
func TestHashCommandsUseGateAndLiveHashers(t *testing.T) {
	hashPrivateEnv(t)
	root := t.TempDir()
	writeFile(t, root, "data.txt", "abc")

	// Gate off: a real worker must not make hash commands available or queue
	// anything.
	off := newHarness(t, []string{root}, productionGates(), true, nil)
	disableAutoRefresh(off)
	off.waitText("data.txt")
	selectActiveRows(t, off, "data.txt")
	for _, id := range hashCommandIDs {
		inv, err := off.ctrl.resolveFileUIAware(off.ctrl.activePane(), id, command.Params{}, off.ctrl.baseOptions())
		if err != nil {
			t.Fatalf("resolve %s: %v", id, err)
		}
		if !inv.Present || inv.Availability.Available {
			t.Errorf("%s without GateHash: present=%v availability=%+v; want present and unavailable", id, inv.Present, inv.Availability)
		}
	}
	off.ctrl.perform(command.IDArchiveHashSHA256, command.Params{})
	off.waitFor("unavailable alert", func() bool { return off.ctrl.alert.Peek().Key == "reason.unavailable" })
	if got := len(off.tasks()); got != 0 {
		t.Errorf("gate-off hash command queued %d tasks", got)
	}
	off.assertUIOK()

	// Gate on: availability follows the live runtime snapshot.
	h := newHashHarness(t, []string{root})
	h.waitText("data.txt")
	caps := h.svc.Capabilities()
	if len(caps.Hashers) == 0 {
		t.Fatal("real worker with GateHash exposes no executable hashers")
	}
	selectActiveRows(t, h, "data.txt")
	menu := flattenMenu("", h.ctrl.menuSpec())
	seen := 0
	for _, e := range menu {
		if !isHashCommand(command.ID(e.ID)) {
			continue
		}
		seen++
		if !e.Enabled {
			t.Errorf("hash menu %s disabled with live hashers: %q", e.ID, e.Label)
		}
	}
	if seen != len(hashCommandIDs) {
		t.Errorf("menu has %d hash entries, want %d", seen, len(hashCommandIDs))
	}

	// "All (*)" exposes exactly the live runtime hashers, in runtime order, and
	// its values match independent hashlib/7zz vectors (or stdlib MD5).
	h.ctrl.perform(command.IDArchiveHashAll, command.Params{})
	list := waitHashTerminal(t, h, 1)
	v := list[len(list)-1]
	if v.CommandID != command.IDArchiveHashAll || v.State != task.Completed || v.Result == nil || len(v.Result.Hashes) != 1 {
		t.Fatalf("All (*) task = %+v", v)
	}
	digests := v.Result.Hashes[0].Digests
	if len(digests) != len(caps.Hashers) {
		t.Fatalf("All (*) produced %d digests, live runtime has %d hashers", len(digests), len(caps.Hashers))
	}
	vectors := loadHashVectors(t, "abc")
	md5Sum := md5.Sum([]byte("abc"))
	md5Hex := hex.EncodeToString(md5Sum[:])
	for i, d := range digests {
		if d.Algorithm != caps.Hashers[i].Name {
			t.Errorf("digest %d algorithm = %q, live runtime order = %q", i, d.Algorithm, caps.Hashers[i].Name)
		}
		if want, ok := vectors[d.Algorithm]; ok {
			if d.Hex != want {
				t.Errorf("%s(abc) = %s, want vector %s", d.Algorithm, d.Hex, want)
			}
			continue
		}
		if strings.EqualFold(d.Algorithm, "MD5") {
			if d.Hex != md5Hex {
				t.Errorf("MD5(abc) = %s, want %s", d.Hex, md5Hex)
			}
			continue
		}
		if len(d.Hex) != int(d.DigestSize)*2 {
			t.Errorf("%s digest hex length %d, want %d", d.Algorithm, len(d.Hex), int(d.DigestSize)*2)
		}
	}
	h.waitText("Weak checksums")
	h.assertUIOK()
}

// TestHashDigestFilesFoldersAndRawArchiveBytesReal covers files, multiple
// files, recursive folders with a symlink, raw archive bytes, the terminal
// digest display, copy/view actions and the weak-checksum security note.
func TestHashDigestFilesFoldersAndRawArchiveBytesReal(t *testing.T) {
	root, zipPath := hashTestRoot(t)
	h := newHashHarness(t, []string{root})
	h.waitText("abc.txt")

	// SHA-256 of one file: value, terminal summary, results dialog, copy actions.
	selectActiveRows(t, h, "abc.txt")
	h.ctrl.perform(command.IDArchiveHashSHA256, command.Params{})
	list := waitHashTerminal(t, h, 1)
	v := list[0]
	wantSum := sha256.Sum256([]byte("abc"))
	wantHex := hex.EncodeToString(wantSum[:])
	if v.CommandID != command.IDArchiveHashSHA256 || v.State != task.Completed || v.Result == nil {
		t.Fatalf("SHA-256 task = %+v", v)
	}
	if len(v.Result.Hashes) != 1 || v.Result.Hashes[0].Path != filepath.Join(root, "abc.txt") || v.Result.Hashes[0].Size != 3 {
		t.Fatalf("SHA-256 hashes = %+v", v.Result.Hashes)
	}
	got := v.Result.Hashes[0].Digests
	if len(got) != 1 || got[0].Algorithm != "SHA256" || got[0].Hex != wantHex {
		t.Fatalf("SHA-256 digest = %+v, want SHA256 %s", got, wantHex)
	}
	if len(v.Result.Artifacts) != 0 || len(v.Result.Failures) != 0 {
		t.Errorf("digest artifacts/failures = %v/%v, want none", v.Result.Artifacts, v.Result.Failures)
	}
	h.waitText(wantHex)
	if h.tt.HasText("Weak checksums") {
		t.Errorf("SHA-256-only result shows the weak-checksum warning")
	}
	h.click("Copy results")
	if clip := h.tt.Clipboard(); !strings.Contains(clip, wantHex) || !strings.Contains(clip, filepath.Join(root, "abc.txt")) {
		t.Errorf("Copy results clipboard = %q", clip)
	}
	h.click("View results")
	h.waitText("Hash and checksum results")
	h.waitText(wantHex)
	h.click("Copy all")
	if clip := h.tt.Clipboard(); !strings.Contains(clip, "SHA256: "+wantHex) {
		t.Errorf("Copy all clipboard = %q", clip)
	}
	h.click("Close")
	h.waitFor("results dialog closed", func() bool { return !h.ctrl.hashState().resultsOpen.Peek() })

	// Mutating one returned snapshot must not change UI state or history.
	tampered := h.tasks()[0]
	tampered.Result.Hashes[0].Digests[0].Hex = "00"
	if again := h.tasks()[0].Result.Hashes[0].Digests[0].Hex; again != wantHex {
		t.Errorf("task snapshot aliases history: digest = %q, want %q", again, wantHex)
	}
	h.tt.Frame()
	if !h.tt.HasText(wantHex) {
		t.Errorf("task row lost the real digest after a snapshot mutation")
	}

	// CRC-32, CRC-64 and SHA-1 emit stdlib values and the weak-checksum note.
	selectActiveRows(t, h, "abc.txt")
	h.ctrl.perform(command.IDArchiveHashCRC32, command.Params{})
	list = waitHashTerminal(t, h, 2)
	v = list[len(list)-1]
	crc := fmt.Sprintf("%08X", crc32.ChecksumIEEE([]byte("abc")))
	if v.CommandID != command.IDArchiveHashCRC32 || v.State != task.Completed || len(v.Result.Hashes) != 1 || len(v.Result.Hashes[0].Digests) != 1 || v.Result.Hashes[0].Digests[0].Hex != crc {
		t.Fatalf("CRC-32 task = %+v, want %s", v, crc)
	}
	h.waitText("Weak checksums")
	h.waitText(crc)

	selectActiveRows(t, h, "abc.txt")
	h.ctrl.perform(command.IDArchiveHashCRC64, command.Params{})
	list = waitHashTerminal(t, h, 3)
	v = list[len(list)-1]
	crc64Hex := fmt.Sprintf("%016X", crc64.Checksum([]byte("abc"), crc64.MakeTable(crc64.ECMA)))
	if len(v.Result.Hashes[0].Digests) != 1 || v.Result.Hashes[0].Digests[0].Hex != crc64Hex {
		t.Fatalf("CRC-64 task = %+v, want %s", v, crc64Hex)
	}

	selectActiveRows(t, h, "abc.txt")
	h.ctrl.perform(command.IDArchiveHashSHA1, command.Params{})
	list = waitHashTerminal(t, h, 4)
	v = list[len(list)-1]
	sha1Sum := sha1.Sum([]byte("abc"))
	if len(v.Result.Hashes[0].Digests) != 1 || v.Result.Hashes[0].Digests[0].Hex != hex.EncodeToString(sha1Sum[:]) {
		t.Fatalf("SHA-1 task = %+v", v)
	}

	// Multiple files in one digest request.
	selectActiveRows(t, h, "abc.txt", "empty.txt")
	h.ctrl.perform(command.IDArchiveHashSHA256, command.Params{})
	list = waitHashTerminal(t, h, 5)
	v = list[len(list)-1]
	if v.State != task.Completed || v.Result == nil || len(v.Result.Hashes) != 2 {
		t.Fatalf("multi-file task = %+v", v)
	}
	byPath := map[string]string{}
	for _, f := range v.Result.Hashes {
		if len(f.Digests) == 1 {
			byPath[f.Path] = f.Digests[0].Hex
		}
	}
	emptySum := sha256.Sum256(nil)
	if byPath[filepath.Join(root, "abc.txt")] != wantHex || byPath[filepath.Join(root, "empty.txt")] != hex.EncodeToString(emptySum[:]) {
		t.Errorf("multi-file digests = %v", byPath)
	}
	h.waitText("1 more")

	// Recursive folder: regular files are hashed, the symlink is reported as a
	// failure and its target outside the tree is never read.
	selectActiveRows(t, h, "tree")
	h.ctrl.perform(command.IDArchiveHashSHA256, command.Params{})
	list = waitHashTerminal(t, h, 6)
	v = list[len(list)-1]
	if v.State != task.CompletedWithFailures || v.Result == nil || len(v.Result.Hashes) != 2 || len(v.Result.Failures) != 1 {
		t.Fatalf("recursive task = %+v", v)
	}
	wantA := sha256.Sum256([]byte("A"))
	wantBB := sha256.Sum256([]byte("BB"))
	for _, f := range v.Result.Hashes {
		rel, err := filepath.Rel(root, f.Path)
		if err != nil {
			t.Fatal(err)
		}
		switch rel {
		case filepath.Join("tree", "a.txt"):
			if f.Digests[0].Hex != hex.EncodeToString(wantA[:]) {
				t.Errorf("tree/a.txt digest = %s", f.Digests[0].Hex)
			}
		case filepath.Join("tree", "sub", "b.txt"):
			if f.Digests[0].Hex != hex.EncodeToString(wantBB[:]) {
				t.Errorf("tree/sub/b.txt digest = %s", f.Digests[0].Hex)
			}
		default:
			t.Errorf("unexpected hashed file %s (symlink target must not be hashed)", f.Path)
		}
	}
	if !strings.HasSuffix(v.Result.Failures[0].Path, "link.txt") {
		t.Errorf("recursive failure = %+v, want link.txt", v.Result.Failures)
	}
	h.ctrl.openHashResults(v.ID)
	h.tt.Frame()
	h.waitText("Failures")
	h.waitText("link.txt")
	h.click("Close")
	h.waitFor("recursive results closed", func() bool { return !h.ctrl.hashState().resultsOpen.Peek() })

	// Raw archive bytes from a filesystem selection: the whole archive file is
	// hashed, never an archive entry, and the archive is not opened or changed.
	zipBytes, err := os.ReadFile(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	selectActiveRows(t, h, "sample.zip")
	h.ctrl.perform(command.IDArchiveHashSHA256, command.Params{})
	list = waitHashTerminal(t, h, 7)
	v = list[len(list)-1]
	zipSum := sha256.Sum256(zipBytes)
	if v.State != task.Completed || v.Result == nil || len(v.Result.Hashes) != 1 || v.Result.Hashes[0].Path != zipPath || v.Result.Hashes[0].Digests[0].Hex != hex.EncodeToString(zipSum[:]) {
		t.Fatalf("raw archive bytes task = %+v", v)
	}
	if v.Result.Hashes[0].Digests[0].Hex == hex.EncodeToString(wantA[:]) {
		t.Errorf("archive bytes digest equals an entry digest")
	}
	if info, err := os.Stat(zipPath); err != nil || info.Size() != int64(len(zipBytes)) {
		t.Errorf("archive changed after raw-byte hashing: %v size=%d", err, len(zipBytes))
	}
	h.assertUIOK()
}

// TestHashChecksumGenerateAskReplaceVerifyReal covers generated checksum
// artifacts, the Ask/Replace overwrite confirmation, honest failure over a
// non-regular target, verification OK/mismatch/missing results and copy/view.
func TestHashChecksumGenerateAskReplaceVerifyReal(t *testing.T) {
	hashPrivateEnv(t)
	root := t.TempDir()
	data := writeFile(t, root, "data.txt", "hello")
	plain := writeFile(t, root, "plain.txt", "plain")
	if err := os.MkdirAll(filepath.Join(root, "plain.txt.sha256"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "plain.txt.sha256", "keep.bin"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	h := newHashHarness(t, []string{root})
	h.waitText("data.txt")

	// Generate data.txt.sha256 through the catalog command.
	selectActiveRows(t, h, "data.txt")
	h.ctrl.perform(command.IDArchiveHashSHA256ToFile, command.Params{})
	list := waitHashTerminal(t, h, 1)
	v := list[0]
	target := filepath.Join(root, "data.txt.sha256")
	sum := sha256.Sum256([]byte("hello"))
	want := hex.EncodeToString(sum[:]) + "  data.txt\n"
	if v.CommandID != command.IDArchiveHashSHA256ToFile || v.State != task.Completed || v.Result == nil || len(v.Result.Artifacts) != 1 || v.Result.Artifacts[0] != target {
		t.Fatalf("checksum task = %+v", v)
	}
	if got := readText(t, target); got != want {
		t.Errorf("generated checksum = %q, want %q", got, want)
	}
	if got := readText(t, data); got != "hello" {
		t.Errorf("source changed: %q", got)
	}
	if len(v.Result.Hashes) != 1 || v.Result.Hashes[0].Digests[0].Hex != hex.EncodeToString(sum[:]) {
		t.Errorf("checksum task hashes = %+v", v.Result.Hashes)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".mygozip-staging") {
			t.Errorf("staging remnant %s remained", e.Name())
		}
	}
	// The artifact is visible and Reveal acts on that ordinary artifact.
	h.waitText("data.txt.sha256")
	h.click("Reveal in folder")
	h.waitFor("artifact revealed", func() bool {
		for _, p := range revealPaths(h.plat) {
			if p == target {
				return true
			}
		}
		return false
	})

	// Ask: an existing checksum file must be confirmed; Cancel submits nothing
	// and leaves the target and source untouched.
	if err := os.WriteFile(data, []byte("hello2"), 0o644); err != nil {
		t.Fatal(err)
	}
	h.ctrl.perform(command.IDArchiveHashSHA256ToFile, command.Params{})
	h.waitText("Checksum file already exists")
	if len(h.tasks()) != 1 {
		t.Errorf("Ask dialog queued a task before confirmation: %d", len(h.tasks()))
	}
	if got := readText(t, target); got != want {
		t.Errorf("checksum changed before replacement was confirmed: %q", got)
	}
	h.click("Cancel")
	h.waitFor("overwrite dialog cancelled", func() bool { return !h.ctrl.hashState().overwriteOpen.Peek() })
	h.tt.Frame()
	if len(h.tasks()) != 1 || readText(t, target) != want || readText(t, data) != "hello2" {
		t.Errorf("Cancel did not leave everything unchanged")
	}

	// Replace: the confirmed checksum is atomically updated to the new source.
	h.ctrl.perform(command.IDArchiveHashSHA256ToFile, command.Params{})
	h.waitText("Checksum file already exists")
	h.waitText("data.txt.sha256")
	h.click("Replace")
	list = waitHashTerminal(t, h, 2)
	v = list[len(list)-1]
	sum2 := sha256.Sum256([]byte("hello2"))
	want2 := hex.EncodeToString(sum2[:]) + "  data.txt\n"
	if v.State != task.Completed || v.Result == nil || len(v.Result.Artifacts) != 1 || v.Result.Artifacts[0] != target {
		t.Fatalf("replace task = %+v", v)
	}
	if got := readText(t, target); got != want2 {
		t.Errorf("replaced checksum = %q, want %q", got, want2)
	}
	if got := readText(t, data); got != "hello2" {
		t.Errorf("source after replace = %q", got)
	}

	// A directory named like the checksum target is never replaced: the
	// confirmation disables Replace (no task) and both source and directory
	// stay intact.
	selectActiveRows(t, h, "plain.txt")
	beforeDir := len(h.tasks())
	h.ctrl.perform(command.IDArchiveHashSHA256ToFile, command.Params{})
	h.waitText("Checksum file already exists")
	h.waitText("not a regular file")
	if st := h.ctrl.hashState(); st == nil || st.overwriteForm == nil || st.overwriteForm.targetIdentity.Peek() != "" {
		t.Errorf("directory target should have no replaceable identity pin: st=%+v", st)
	}
	if got := len(h.tasks()); got != beforeDir {
		t.Errorf("disabled Replace queued a task: %d, want %d", got, beforeDir)
	}
	if got := readText(t, filepath.Join(root, "plain.txt.sha256", "keep.bin")); got != "keep" {
		t.Errorf("non-regular target directory was modified: %q", got)
	}
	if got := readText(t, plain); got != "plain" {
		t.Errorf("plain source changed: %q", got)
	}
	h.click("Cancel")
	h.waitFor("directory target dialog cancelled", func() bool { return !h.ctrl.hashState().overwriteOpen.Peek() })

	// Verify the generated checksum file through checksumTest.
	h.ctrl.refresh(h.ctrl.activePane())
	h.waitText("data.txt.sha256")
	selectActiveRows(t, h, "data.txt.sha256")
	h.ctrl.perform(command.IDArchiveTestChecksum, command.Params{})
	list = waitHashTerminal(t, h, 3)
	v = list[len(list)-1]
	if v.State != task.Completed || v.Result == nil || v.Result.Checksum == nil {
		t.Fatalf("verify task = %+v", v)
	}
	ck := v.Result.Checksum
	if ck.File != target || ck.OK != 1 || ck.Mismatch != 0 || len(ck.Entries) != 1 || ck.Entries[0].Path != "data.txt" || ck.Entries[0].Algorithm != "SHA256" || ck.Entries[0].Status != archive.ChecksumOK {
		t.Fatalf("verify report = %+v", ck)
	}
	h.waitText("OK 1")
	h.ctrl.openHashResults(v.ID)
	h.tt.Frame()
	h.waitText("Hash and checksum results")
	h.waitText("data.txt")
	h.click("Copy all")
	if clip := h.tt.Clipboard(); !strings.Contains(clip, "OK 1") || !strings.Contains(clip, hex.EncodeToString(sum2[:])) {
		t.Errorf("verify Copy all clipboard = %q", clip)
	}
	h.click("Close")
	h.waitFor("verify results closed", func() bool { return !h.ctrl.hashState().resultsOpen.Peek() })

	// A mixed checksum file: OK, mismatch and missing entries are reported
	// separately with failures; nothing is written or deleted.
	bad := writeFile(t, root, "bad.txt", "bad")
	mixed := fmt.Sprintf("%s  data.txt\n%s  bad.txt\n%s  missing.txt\n", hex.EncodeToString(sum2[:]), strings.Repeat("0", 64), strings.Repeat("1", 64))
	writeFile(t, root, "mixed.sha256", mixed)
	h.ctrl.refresh(h.ctrl.activePane())
	h.waitText("mixed.sha256")
	selectActiveRows(t, h, "mixed.sha256")
	h.ctrl.perform(command.IDArchiveTestChecksum, command.Params{})
	list = waitHashTerminal(t, h, 4)
	v = list[len(list)-1]
	if v.State != task.CompletedWithFailures || v.Result == nil || v.Result.Checksum == nil {
		t.Fatalf("mixed verify task = %+v", v)
	}
	ck = v.Result.Checksum
	if ck.OK != 1 || ck.Mismatch != 1 || ck.Missing != 1 || len(ck.Entries) != 3 || len(v.Result.Failures) != 2 {
		t.Fatalf("mixed report = %+v failures=%+v", ck, v.Result.Failures)
	}
	statuses := map[string]archive.ChecksumStatus{}
	for _, e := range ck.Entries {
		statuses[e.Path] = e.Status
	}
	if statuses["data.txt"] != archive.ChecksumOK || statuses["bad.txt"] != archive.ChecksumMismatch || statuses["missing.txt"] != archive.ChecksumMissing {
		t.Errorf("mixed entry statuses = %v", statuses)
	}
	h.waitText("Mismatch 1")
	h.waitText("Missing 1")
	h.waitText("Failures 2")
	h.ctrl.openHashResults(v.ID)
	h.tt.Frame()
	h.waitText("Mismatch")
	h.waitText("Missing")
	h.waitText("missing.txt")
	h.click("Copy all")
	clip := h.tt.Clipboard()
	for _, wantPart := range []string{"Mismatch", "Missing", "bad.txt", "missing.txt", "Failures", strings.Repeat("0", 64)} {
		if !strings.Contains(clip, wantPart) {
			t.Errorf("mixed Copy all clipboard lacks %q: %q", wantPart, clip)
		}
	}
	h.click("Close")
	h.waitFor("mixed results closed", func() bool { return !h.ctrl.hashState().resultsOpen.Peek() })
	if readText(t, data) != "hello2" || readText(t, bad) != "bad" || readText(t, filepath.Join(root, "mixed.sha256")) != mixed {
		t.Errorf("verification modified a source or checksum file")
	}
	if _, err := os.Stat(filepath.Join(root, "missing.txt")); !os.IsNotExist(err) {
		t.Errorf("verification created missing.txt: %v", err)
	}

	// An ordinary text file selected for Checksum: Test is rejected in Plan;
	// no task is queued and the alert names the failure.
	note := writeFile(t, root, "note.txt", "not a checksum file\n")
	h.ctrl.refresh(h.ctrl.activePane())
	h.waitText("note.txt")
	selectActiveRows(t, h, "note.txt")
	h.ctrl.clearAlert()
	h.ctrl.perform(command.IDArchiveTestChecksum, command.Params{})
	h.waitFor("unsupported checksum alert", func() bool { return h.ctrl.alert.Peek().Key != "" })
	if got := len(h.tasks()); got != 4 {
		t.Errorf("invalid checksum file queued a task: %d tasks", got)
	}
	if readText(t, note) != "not a checksum file\n" {
		t.Errorf("note.txt was modified")
	}
	h.assertUIOK()
}

// TestHashArchiveEntriesDisabledRawBytesAndNoPasswordPromptReal proves hash
// commands are disabled on archive virtual entries with an explicit reason and
// never pass entry paths as filesystem inputs; hashing raw archive bytes from
// the filesystem pane neither opens the archive nor asks for a password.
func TestHashArchiveEntriesDisabledRawBytesAndNoPasswordPromptReal(t *testing.T) {
	hashPrivateEnv(t)
	_, zipPath, encPath, _ := makeArchiveFixtures(t)
	archiveDir := filepath.Dir(zipPath)
	beforeZip, err := os.ReadFile(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	beforeEnc, err := os.ReadFile(encPath)
	if err != nil {
		t.Fatal(err)
	}

	// Archive view: the menu stays present, disabled, and says entries are not
	// hashable yet. The handler and direct start both refuse without a task.
	h := newHashHarness(t, []string{zipPath})
	h.waitText("alpha.txt")
	p := h.ctrl.activePane()
	if p.snapPeek().Loc.kind != locArchive {
		t.Fatalf("pane is not in an archive session: %+v", p.snapPeek().Loc)
	}
	menu := flattenMenu("", h.ctrl.menuSpec())
	found := 0
	for _, e := range menu {
		if !isHashCommand(command.ID(e.ID)) {
			continue
		}
		found++
		if e.Enabled {
			t.Errorf("archive-entry hash menu %s is enabled", e.ID)
		}
		if !strings.Contains(e.Label, "Archive entries are not hashable yet") {
			t.Errorf("archive-entry hash menu %s label = %q, want explicit archive-entry reason", e.ID, e.Label)
		}
	}
	if found != len(hashCommandIDs) {
		t.Errorf("archive-view menu has %d hash entries, want %d", found, len(hashCommandIDs))
	}
	h.ctrl.perform(command.IDArchiveHashSHA256, command.Params{})
	h.waitFor("archive guard alert", func() bool { return h.ctrl.alert.Peek().Key == "reason.stageDeferred" })
	if !h.tt.HasText("Archive entries are not filesystem paths") {
		t.Errorf("archive guard alert lacks explanation; texts=%q", h.tt.Texts())
	}
	if len(h.tasks()) != 0 {
		t.Errorf("archive-entry hash queued %d tasks", len(h.tasks()))
	}
	h.ctrl.clearAlert()
	h.ctrl.startHashOperation(p, command.IDArchiveHashSHA256, archive.HashSHA256)
	h.waitFor("direct archive guard", func() bool { return h.ctrl.alert.Peek().Key == "reason.stageDeferred" })
	if len(h.tasks()) != 0 {
		t.Errorf("direct archive-entry hash queued %d tasks", len(h.tasks()))
	}
	if got, err := os.ReadFile(zipPath); err != nil || string(got) != string(beforeZip) {
		t.Errorf("archive bytes changed after rejected entry hash: %v", err)
	}
	h.assertUIOK()

	// Filesystem view: selecting the archive files hashes their raw bytes.
	h2 := newHashHarness(t, []string{archiveDir})
	h2.waitText("plain.zip")
	selectActiveRows(t, h2, "plain.zip")
	h2.ctrl.perform(command.IDArchiveHashSHA256, command.Params{})
	list := waitHashTerminal(t, h2, 1)
	v := list[0]
	zipSum := sha256.Sum256(beforeZip)
	if v.State != task.Completed || v.Result == nil || len(v.Result.Hashes) != 1 || v.Result.Hashes[0].Path != zipPath || v.Result.Hashes[0].Digests[0].Hex != hex.EncodeToString(zipSum[:]) {
		t.Fatalf("raw zip bytes task = %+v", v)
	}
	// An encrypted archive selected on the filesystem is hashed as opaque bytes;
	// no password prompt appears and no password is remembered or required.
	selectActiveRows(t, h2, "encrypted.7z")
	h2.ctrl.perform(command.IDArchiveHashSHA256, command.Params{})
	list = waitHashTerminal(t, h2, 2)
	v = list[len(list)-1]
	encSum := sha256.Sum256(beforeEnc)
	if v.State != task.Completed || v.Result == nil || len(v.Result.Hashes) != 1 || v.Result.Hashes[0].Path != encPath || v.Result.Hashes[0].Digests[0].Hex != hex.EncodeToString(encSum[:]) {
		t.Fatalf("raw encrypted archive task = %+v", v)
	}
	if h2.ctrl.passwordOpen.Peek() || h2.ctrl.password != nil {
		t.Errorf("hashing raw archive bytes opened a password prompt")
	}
	if got, err := os.ReadFile(zipPath); err != nil || string(got) != string(beforeZip) {
		t.Errorf("plain.zip changed after raw-byte hash: %v", err)
	}
	if got, err := os.ReadFile(encPath); err != nil || string(got) != string(beforeEnc) {
		t.Errorf("encrypted.7z changed after raw-byte hash: %v", err)
	}
	h2.assertUIOK()
}

// holdTrashPlatform holds the real file-operation trash task on a channel so a
// hash request submitted on the same directory stays queued deterministically.
type holdTrashPlatform struct {
	mu       sync.Mutex
	bucket   string
	release  chan struct{}
	started  chan struct{}
	startOne sync.Once
	trashed  []string
	reveals  []string
}

func (p *holdTrashPlatform) Share(files []platform.ShareFile, title string) error { return nil }

func (p *holdTrashPlatform) Reveal(path string) error {
	p.mu.Lock()
	p.reveals = append(p.reveals, path)
	p.mu.Unlock()
	return nil
}

func (p *holdTrashPlatform) OpenExternal(path string) error { return nil }

func (p *holdTrashPlatform) Trash(path string) error {
	p.startOne.Do(func() { close(p.started) })
	<-p.release
	if err := os.Rename(path, filepath.Join(p.bucket, filepath.Base(path))); err != nil {
		return err
	}
	p.mu.Lock()
	p.trashed = append(p.trashed, path)
	p.mu.Unlock()
	return nil
}

func newHashHarnessWithPlatform(t *testing.T, initial []string, gates archive.StageGates, plat app.Platform) *testHarness {
	t.Helper()
	hashPrivateEnv(t)
	worker, moduleDir := locateTestWorker(t)
	ctx := context.Background()
	eng, err := enginehost.OpenEngine(ctx, enginehost.EngineOptions{WorkerPath: worker, ModuleDir: moduleDir, Gates: gates})
	if err != nil {
		t.Fatalf("OpenEngine(%s): %v", worker, err)
	}
	svc, err := app.New(ctx, app.Options{Engine: eng, Platform: plat, Gates: gates, PlatformName: archive.PlatformMacOS})
	if err != nil {
		_ = eng.Close()
		t.Fatalf("app.New: %v", err)
	}
	opts := Options{
		Service: svc, Version: "0.1.0-test", BuildType: "development", Platform: "macOS",
		OS: runtime.GOOS, Arch: runtime.GOARCH, InitialPaths: initial,
		PickOpen: func(mygo.OpenDialogOptions) ([]string, error) {
			return nil, errors.New("test: native open dialog must not be called")
		},
		PickSave: func(mygo.SaveDialogOptions) (string, error) {
			return "", errors.New("test: native save dialog must not be called")
		},
		Quit: func() {},
	}
	ctrl, err := New(opts)
	if err != nil {
		_ = svc.Close()
		_ = eng.Close()
		t.Fatalf("New: %v", err)
	}
	if len(initial) > 0 {
		if info, err := os.Stat(initial[0]); err == nil && info.IsDir() {
			ctrl.panes[1].resetLocation(fsLocation(initial[0]), "")
		}
	}
	t.Cleanup(func() {
		ctrl.Close()
		_ = svc.Close()
		_ = eng.Close()
	})
	h := &testHarness{t: t, ctrl: ctrl, svc: svc, eng: eng, tt: ui.NewTester(ctrl.View(), 1180, 760)}
	disableAutoRefresh(h)
	return h
}

// TestHashCancelProgressAndQueuedLockReal keeps a real trash task holding the
// directory lock, queues a real hash behind it, cancels the hash from the
// shared task path, and proves the cancelled request never produces a result.
func TestHashCancelProgressAndQueuedLockReal(t *testing.T) {
	hashPrivateEnv(t)
	root := t.TempDir()
	locked := filepath.Join(root, "locked")
	writeFile(t, locked, "victim.txt", "victim")
	writeFile(t, locked, "target.txt", "TARGET")
	bucket := t.TempDir()
	plat := &holdTrashPlatform{bucket: bucket, release: make(chan struct{}), started: make(chan struct{})}
	gates := hashGates()
	gates[archive.GateFileOps] = true
	h := newHashHarnessWithPlatform(t, []string{root}, gates, plat)
	h.waitText("locked")

	h.ctrl.navigateFS(h.ctrl.activePane(), locked)
	h.waitText("victim.txt")
	h.waitText("target.txt")
	selectActiveRows(t, h, "victim.txt")
	h.ctrl.perform(command.IDFileDelete, command.Params{})
	h.waitFor("delete confirmation", func() bool { return h.ctrl.fileOpState().deleteOpen.Peek() })
	h.click("Move to Trash")
	h.waitFor("trash task started", func() bool {
		select {
		case <-plat.started:
			return true
		default:
			return false
		}
	})

	// A hash request on the same directory waits behind the trash task lock.
	selectActiveRows(t, h, "target.txt")
	h.ctrl.perform(command.IDArchiveHashSHA256, command.Params{})
	var hashID string
	h.waitFor("hash queued behind the held directory", func() bool {
		for _, v := range h.tasks() {
			if v.CommandID == command.IDArchiveHashSHA256 && v.State == task.Queued {
				hashID = v.ID
				return true
			}
		}
		return false
	})
	h.waitText("Queued")
	if h.tt.HasText("Cancel") == false {
		t.Errorf("queued hash task lacks a Cancel action")
	}

	// Cancel the hash task through the same handler the task-center Cancel uses.
	h.ctrl.cancelTask(hashID)
	h.waitFor("hash cancelled", func() bool {
		v, ok := hashTaskByID(h.tasks(), hashID)
		return ok && v.State == task.Cancelled
	})
	if v, _ := hashTaskByID(h.tasks(), hashID); v.Result != nil {
		t.Errorf("cancelled queued hash has a result: %+v", v.Result)
	}
	for _, v := range h.tasks() {
		if v.ID != hashID && v.State.IsTerminal() {
			t.Errorf("trash task finished while the platform trash is still held: %+v", v)
		}
	}

	// Releasing the trash task lets it finish; the cancelled hash stays
	// cancelled with no digest and a new hash request succeeds afterwards.
	close(plat.release)
	h.waitFor("trash task done", func() bool {
		for _, v := range h.tasks() {
			if v.ID != hashID && v.State.IsTerminal() {
				return true
			}
		}
		return false
	})
	cancelled, _ := hashTaskByID(h.tasks(), hashID)
	if cancelled.State != task.Cancelled || cancelled.Result != nil {
		t.Errorf("cancelled hash after trash release = %+v", cancelled)
	}
	if _, err := os.Stat(filepath.Join(bucket, "victim.txt")); err != nil {
		t.Errorf("trash bucket lacks victim.txt: %v", err)
	}
	if got := readText(t, filepath.Join(locked, "target.txt")); got != "TARGET" {
		t.Errorf("target.txt changed: %q", got)
	}
	selectActiveRows(t, h, "target.txt")
	h.ctrl.perform(command.IDArchiveHashSHA256, command.Params{})
	list := waitHashTerminal(t, h, 3)
	var fresh app.TaskView
	for _, v := range list {
		if v.CommandID == command.IDArchiveHashSHA256 && v.ID != hashID {
			fresh = v
		}
	}
	want := sha256.Sum256([]byte("TARGET"))
	if fresh.State != task.Completed || fresh.Result == nil || len(fresh.Result.Hashes) != 1 || fresh.Result.Hashes[0].Digests[0].Hex != hex.EncodeToString(want[:]) {
		t.Fatalf("hash after release = %+v", fresh)
	}

	// Synthetic render check for a running hash task: the shared task center
	// shows the coalesced byte progress and the Cancel action. (Real progress
	// delivery is verified by the app-layer tests; this checks the UI binding.)
	h.ctrl.tasks.Set([]app.TaskView{{
		ID: "hash-synthetic", CommandID: command.IDArchiveHashAll, State: task.Running,
		Progress: app.Progress{Total: 1000, Done: 250},
	}})
	h.tt.Frame()
	h.waitText("25%")
	h.waitText("250 / 1000")
	h.waitText("Cancel")
	h.ctrl.tasks.Set(nil)
	h.tt.Frame()
	h.assertUIOK()
}
