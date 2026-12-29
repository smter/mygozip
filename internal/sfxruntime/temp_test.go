package sfxruntime

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"mygozip/internal/safefs"
)

func makeStaleTempDir(t *testing.T, root, runID string, mutate func(*Marker)) string {
	t.Helper()
	installTestPrivateSecurity(t)
	name := TempPrefix + runID
	id, err := platformCreatePrivateDir(root, name)
	if err != nil {
		t.Fatal(err)
	}
	sid, err := platformCurrentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	m := Marker{
		Schema: MarkerSchema, RunID: runID, DirName: name, DirIdentity: id.String(),
		PID: 424242, ProcessStart: "proc-start", OwnerSID: sid,
		AppVersion: "1.0.0-test", EngineBuildID: "sfx-runtime-sha256:test",
		HostArch: runtime.GOARCH, CreatedAt: time.Now().UTC().Format(time.RFC3339Nano), Generator: MarkerGenerator,
	}
	if mutate != nil {
		mutate(&m)
	}
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, name)
	if _, err := platformWriteFile(path, "marker.json", bytes.NewReader(data), int64(len(data)), sha256Hex(data)); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSweepStaleOnlyRemovesProvableOwnDeadDirs(t *testing.T) {
	installTestPrivateSecurity(t)
	root := t.TempDir()
	sid, err := platformCurrentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	dead := func(pid int, start string) (bool, error) { return start == "alive", nil }
	deadPath := makeStaleTempDir(t, root, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", nil)
	alivePath := makeStaleTempDir(t, root, "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", func(m *Marker) { m.ProcessStart = "alive" })
	ownerPath := makeStaleTempDir(t, root, "cccccccccccccccccccccccccccccccc", func(m *Marker) { m.OwnerSID = "S-1-5-21-0-0-0-9999" })
	identityPath := makeStaleTempDir(t, root, "dddddddddddddddddddddddddddddddd", func(m *Marker) {
		m.DirIdentity = "v1:0000000000000000:00000000000000000000000000000000"
	})
	noMarkerName := TempPrefix + "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	if _, err := platformCreatePrivateDir(root, noMarkerName); err != nil {
		t.Fatal(err)
	}
	invalidName := TempPrefix + "ffffffffffffffffffffffffffffffff"
	invalidPath := filepath.Join(root, invalidName)
	if _, err := platformCreatePrivateDir(root, invalidName); err != nil {
		t.Fatal(err)
	}
	if _, err := platformWriteFile(invalidPath, "marker.json", strings.NewReader("{not json"), 9, sha256Hex([]byte("{not json"))); err != nil {
		t.Fatal(err)
	}
	symlinkName := TempPrefix + "11111111111111111111111111111111"
	symlinkPath := ""
	if err := os.Symlink(t.TempDir(), filepath.Join(root, symlinkName)); err != nil {
		// Creating a symlink may require privileges on Windows; skip that case.
		t.Logf("symlink sweep case skipped: %v", err)
	} else {
		symlinkPath = filepath.Join(root, symlinkName)
	}

	notes := sweepStale(root, sid, "", dead, "en")
	if _, err := os.Stat(deadPath); !os.IsNotExist(err) {
		t.Fatalf("dead own dir not removed: %v", err)
	}
	keep := []string{alivePath, ownerPath, identityPath, filepath.Join(root, noMarkerName), invalidPath}
	if symlinkPath != "" {
		keep = append(keep, symlinkPath)
	}
	for _, p := range keep {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("unprovable dir %s was removed: %v", p, err)
		}
	}
	joined := strings.Join(notes, "\n")
	if !strings.Contains(joined, "Cleaned 1") {
		t.Fatalf("notes missing cleaned count: %s", joined)
	}
	for _, want := range []string{"process still alive", "owner mismatch", "directory identity mismatch", "no valid marker", "invalid marker"} {
		if !strings.Contains(joined, want) {
			t.Errorf("notes missing %q: %s", want, joined)
		}
	}
}

func TestSweepStaleSkipsCurrentRun(t *testing.T) {
	root := t.TempDir()
	sid, _ := platformCurrentUserSID()
	runID := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	path := makeStaleTempDir(t, root, runID, nil)
	notes := sweepStale(root, sid, TempPrefix+runID, func(int, string) (bool, error) { return false, nil }, "en")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("current run dir was swept: %v", err)
	}
	if len(notes) != 0 {
		t.Fatalf("notes = %v, want none", notes)
	}
}

func TestValidateMarker(t *testing.T) {
	sid := "S-1-5-21-test"
	var id safefs.FileIdentity
	id.Volume = 7
	id.ID[0] = 1
	base := Marker{
		Schema: MarkerSchema, RunID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", DirName: TempPrefix + "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		DirIdentity: id.String(), PID: 1, ProcessStart: "x", OwnerSID: sid,
		AppVersion: "1.0.0", EngineBuildID: "sfx-runtime-sha256:x", HostArch: runtime.GOARCH,
		CreatedAt: time.Now().UTC().Format(time.RFC3339Nano), Generator: MarkerGenerator,
	}
	if err := validateMarker(base, base.DirName, id, sid); err != nil {
		t.Fatalf("valid marker rejected: %v", err)
	}
	cases := []struct {
		name   string
		mutate func(*Marker)
	}{
		{"schema", func(m *Marker) { m.Schema = 2 }},
		{"generator", func(m *Marker) { m.Generator = "other" }},
		{"runid", func(m *Marker) { m.RunID = "not-hex" }},
		{"dirname", func(m *Marker) { m.DirName = TempPrefix + "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" }},
		{"identity", func(m *Marker) { m.DirIdentity = "v1:0000000000000000:00000000000000000000000000000000" }},
		{"pid", func(m *Marker) { m.PID = 0 }},
		{"owner", func(m *Marker) { m.OwnerSID = "other" }},
		{"appversion", func(m *Marker) { m.AppVersion = "" }},
		{"arch", func(m *Marker) { m.HostArch = "mips" }},
		{"timestamp", func(m *Marker) { m.CreatedAt = "yesterday" }},
	}
	for _, c := range cases {
		m := base
		c.mutate(&m)
		if err := validateMarker(m, base.DirName, id, sid); err == nil {
			t.Errorf("%s: invalid marker accepted", c.name)
		}
	}
}

func TestTempCleanupIdentitySwapLeavesReplacement(t *testing.T) {
	installTestPrivateSecurity(t)
	sfx := buildTestSFX(t, nil)
	self, err := openSelf(sfx.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer self.Close()
	rt, err := verifyEmbedded(sfx.Embedded, self.manifest)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	sid, _ := platformCurrentUserSID()
	procStart, _ := platformProcessStart(os.Getpid())
	ts, err := createTempSession(root, self, rt, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", time.Now(), os.Getpid(), procStart, sid, "en")
	if err != nil {
		t.Fatal(err)
	}
	moved := ts.path + "-moved"
	if err := os.Rename(ts.path, moved); err != nil {
		t.Fatal(err)
	}
	if _, err := platformCreatePrivateDir(root, ts.name); err != nil {
		t.Fatal(err)
	}
	warnings := ts.cleanup()
	if len(warnings) == 0 {
		t.Fatal("identity swap cleanup reported success")
	}
	if _, err := os.Stat(ts.path); err != nil {
		t.Fatalf("replacement dir was removed: %v", err)
	}
	if _, err := os.Stat(moved); err != nil {
		t.Fatalf("moved original dir was removed: %v", err)
	}
}

func TestTempCleanupRemovesOwnDir(t *testing.T) {
	installTestPrivateSecurity(t)
	sfx := buildTestSFX(t, nil)
	self, err := openSelf(sfx.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer self.Close()
	rt, err := verifyEmbedded(sfx.Embedded, self.manifest)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	sid, _ := platformCurrentUserSID()
	procStart, _ := platformProcessStart(os.Getpid())
	ts, err := createTempSession(root, self, rt, "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", time.Now(), os.Getpid(), procStart, sid, "en")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ts.writeStream("payload.7z", bytes.NewReader(sfx.Payload), int64(len(sfx.Payload)), testHash(sfx.Payload)); err != nil {
		t.Fatal(err)
	}
	if warnings := ts.cleanup(); len(warnings) != 0 {
		t.Fatalf("cleanup warnings: %v", warnings)
	}
	if _, err := os.Stat(ts.path); !os.IsNotExist(err) {
		t.Fatalf("own temp dir still exists: %v", err)
	}
}

func TestRunSweepsStaleOwnDir(t *testing.T) {
	installTestPrivateSecurity(t)
	sfx := buildTestSFX(t, nil)
	target := t.TempDir()
	tempRoot := t.TempDir()
	stale := makeStaleTempDir(t, tempRoot, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", nil)
	ui := &fakeUI{targets: []string{target}}
	eng := newFakeEngine()
	opts := Options{
		SelfPath: sfx.Path, Embedded: sfx.Embedded, UI: ui, TempRoot: tempRoot, Language: "en",
		ProcessAlive: func(int, string) (bool, error) { return false, nil },
		OpenEngine: func(ctx context.Context, worker, module string) (Engine, error) {
			return eng, nil
		},
	}
	res, err := Run(context.Background(), opts)
	if err != nil || res.Status != StatusCompleted {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale own dir not swept: %v", err)
	}
	if !strings.Contains(strings.Join(res.Notes, "\n"), "Cleaned 1") {
		t.Fatalf("notes = %v", res.Notes)
	}
}

func TestSingletonKeyStableAndDistinct(t *testing.T) {
	sfx1 := buildTestSFX(t, nil)
	sfx2 := buildTestSFX(t, func(b *testSFXBuilder) {
		b.payload = append([]byte{0x37, 0x7a, 0xbc, 0xaf, 0x27, 0x1c}, []byte("different")...)
	})
	s1, err := openSelf(sfx1.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer s1.Close()
	s2, err := openSelf(sfx2.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if singletonKey(s1) != singletonKey(s1) {
		t.Fatal("singleton key not stable")
	}
	if singletonKey(s1) == singletonKey(s2) {
		t.Fatal("singleton key ignores the payload")
	}
}
