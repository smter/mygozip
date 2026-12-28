package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestStateDirectoryPermissionsAndTightening(t *testing.T) {
	ctx := context.Background()
	parent := t.TempDir()
	stateDir := filepath.Join(parent, "state")
	a := newFakeAdapter()
	m, err := New(a, Options{StateDir: stateDir, AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stateDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("New touched state directory: %v", err)
	}
	plan := mustPlan(t, m, fullDesired())
	if _, err := os.Stat(stateDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Plan created state directory: %v", err)
	}
	// A pre-existing caller directory with looser mode is readable for
	// Inspect/Plan, left untouched until a mutating Apply restricts it.
	if err := os.Mkdir(stateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(stateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	state, err := m.Inspect(ctx)
	if err != nil {
		t.Fatalf("Inspect with loose existing dir: %v", err)
	}
	if state.Enabled {
		t.Fatalf("initial state active: %+v", state)
	}
	plan2 := mustPlan(t, m, fullDesired())
	if plan2.Digest != plan.Digest {
		t.Fatalf("plan digest changed by mere state directory creation: %s vs %s", plan2.Digest, plan.Digest)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(stateDir)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o755 {
			t.Fatalf("read-only operations changed directory mode to %o", info.Mode().Perm())
		}
	}
	mustApply(t, m, plan)
	if runtime.GOOS != "windows" {
		dirInfo, err := os.Stat(stateDir)
		if err != nil {
			t.Fatal(err)
		}
		if dirInfo.Mode().Perm() != 0o700 {
			t.Fatalf("Apply did not restrict state dir to 0700: %o", dirInfo.Mode().Perm())
		}
		fileInfo, err := os.Stat(filepath.Join(stateDir, stateFileName))
		if err != nil {
			t.Fatal(err)
		}
		if fileInfo.Mode().Perm() != 0o600 {
			t.Fatalf("state file mode = %o, want 0600", fileInfo.Mode().Perm())
		}
		lockInfo, err := os.Stat(filepath.Join(stateDir, lockFileName))
		if err != nil {
			t.Fatal(err)
		}
		if lockInfo.Mode().Perm() != 0o600 {
			t.Fatalf("lock file mode = %o, want 0600", lockInfo.Mode().Perm())
		}
	}
}

func TestStateUnsafeLinksModesAndSize(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink and POSIX permission checks are exercised on Unix; Windows is compile-checked separately")
	}
	ctx := context.Background()
	stateDir := t.TempDir()
	a := newFakeAdapter()
	m, err := New(a, Options{StateDir: stateDir, AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	mustApply(t, m, mustPlan(t, m, fullDesired()))
	statePath := filepath.Join(stateDir, stateFileName)
	lockPath := filepath.Join(stateDir, lockFileName)
	backupPath := statePath + ".bak"
	lockBackup := lockPath + ".bak"
	good, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	noop := mustPlan(t, m, fullDesired())

	restoreState := func() {
		t.Helper()
		os.RemoveAll(statePath)
		if err := os.WriteFile(statePath, good, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(statePath, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// 1. State file is a symlink: read, plan, cleanup plan and apply must all
	// reject without following it.
	if err := os.Rename(statePath, backupPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(backupPath, statePath); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Inspect(ctx); !errors.Is(err, ErrStateUnsafe) {
		t.Fatalf("Inspect symlink state error = %v, want ErrStateUnsafe", err)
	}
	if _, err := m.Plan(ctx, fullDesired()); !errors.Is(err, ErrStateUnsafe) {
		t.Fatalf("Plan symlink state error = %v, want ErrStateUnsafe", err)
	}
	if _, err := m.PlanCleanup(ctx); !errors.Is(err, ErrStateUnsafe) {
		t.Fatalf("PlanCleanup symlink state error = %v, want ErrStateUnsafe", err)
	}
	_, _, _, before := a.counts()
	if _, err := m.Apply(ctx, noop, confirmFor(noop)); !errors.Is(err, ErrStateUnsafe) {
		t.Fatalf("Apply symlink state error = %v, want ErrStateUnsafe", err)
	}
	_, _, _, after := a.counts()
	if after != before {
		t.Fatal("Apply through symlink state performed mutations")
	}
	if err := os.Remove(statePath); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(backupPath, statePath); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Inspect(ctx); err != nil {
		t.Fatalf("Inspect after restoring state: %v", err)
	}

	// 2. State path is a directory.
	if err := os.Rename(statePath, backupPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(statePath, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Inspect(ctx); !errors.Is(err, ErrStateUnsafe) {
		t.Fatalf("Inspect directory state error = %v, want ErrStateUnsafe", err)
	}
	if err := os.Remove(statePath); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(backupPath, statePath); err != nil {
		t.Fatal(err)
	}

	// 3. Loose state file permissions.
	if err := os.Chmod(statePath, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Inspect(ctx); !errors.Is(err, ErrStateInsecure) {
		t.Fatalf("Inspect 0644 state error = %v, want ErrStateInsecure", err)
	}
	if _, err := m.Plan(ctx, fullDesired()); !errors.Is(err, ErrStateInsecure) {
		t.Fatalf("Plan 0644 state error = %v, want ErrStateInsecure", err)
	}
	_, _, _, before = a.counts()
	if _, err := m.Apply(ctx, noop, confirmFor(noop)); !errors.Is(err, ErrStateInsecure) {
		t.Fatalf("Apply 0644 state error = %v, want ErrStateInsecure", err)
	}
	_, _, _, after = a.counts()
	if after != before {
		t.Fatal("Apply with loose state performed mutations")
	}
	if err := os.Chmod(statePath, 0o600); err != nil {
		t.Fatal(err)
	}

	// 4. Oversized state document.
	oversized := bytes.Repeat([]byte(" "), MaxStateBytes+1)
	if err := os.WriteFile(statePath, oversized, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(statePath, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Inspect(ctx); !errors.Is(err, ErrStateTooLarge) {
		t.Fatalf("Inspect oversized state error = %v, want ErrStateTooLarge", err)
	}
	if _, err := m.Plan(ctx, fullDesired()); !errors.Is(err, ErrStateTooLarge) {
		t.Fatalf("Plan oversized state error = %v, want ErrStateTooLarge", err)
	}
	restoreState()

	// 5. State directory itself is a symlink.
	linkParent := t.TempDir()
	realDir := filepath.Join(t.TempDir(), "real")
	if err := os.Mkdir(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(linkParent, "state-link")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}
	lm, err := New(a, Options{StateDir: linkDir, AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lm.Inspect(ctx); !errors.Is(err, ErrStateUnsafe) {
		t.Fatalf("Inspect symlink state dir error = %v, want ErrStateUnsafe", err)
	}
	if _, err := lm.Plan(ctx, fullDesired()); !errors.Is(err, ErrStateUnsafe) {
		t.Fatalf("Plan symlink state dir error = %v, want ErrStateUnsafe", err)
	}

	// 6. Lock path is a symlink: Plan can read state but Apply must refuse to
	// follow the lock link and must not mutate.
	if err := os.Rename(lockPath, lockBackup); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(lockBackup, lockPath); err != nil {
		t.Fatal(err)
	}
	noop2 := mustPlan(t, m, fullDesired())
	_, _, _, before = a.counts()
	if _, err := m.Apply(ctx, noop2, confirmFor(noop2)); !errors.Is(err, ErrStateUnsafe) {
		t.Fatalf("Apply symlink lock error = %v, want ErrStateUnsafe", err)
	}
	_, _, _, after = a.counts()
	if after != before {
		t.Fatal("Apply through symlink lock performed mutations")
	}
	if err := os.Remove(lockPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(lockBackup, lockPath); err != nil {
		t.Fatal(err)
	}
	mustApply(t, m, mustPlan(t, m, fullDesired()))
}

func baseOwnedStateForParse() ownedState {
	item := Item{Component: ComponentOpenWith, ID: "id-1", Value: "value-1"}
	return ownedState{
		Schema:          stateSchemaVersion,
		Platform:        "testos",
		AppVersion:      "1.0.0",
		ManifestVersion: "manifest-1",
		Desired: Desired{
			OpenWith:    true,
			ContextMenu: false,
			CommandIDs:  []string{"archive.open", "archive.test"},
			Language:    LanguageEnglish,
		},
		Entries: []ownedEntry{{
			Component:   item.Component,
			ID:          item.ID,
			Fingerprint: itemFingerprint(item),
		}},
		LastPlanDigest: "sha256:" + strings.Repeat("a", 64),
	}
}

func editStateMap(t *testing.T, base []byte, fn func(map[string]any)) []byte {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(base, &m); err != nil {
		t.Fatalf("unmarshal baseline state: %v", err)
	}
	fn(m)
	out, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("marshal edited state: %v", err)
	}
	return out
}

func TestStateParsingStrict(t *testing.T) {
	base := baseOwnedStateForParse()
	baseJSON, err := marshalOwnedState(base)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := parseOwnedState(baseJSON)
	if err != nil {
		t.Fatalf("parse baseline: %v", err)
	}
	if parsed.Schema != base.Schema || parsed.Platform != base.Platform || parsed.AppVersion != base.AppVersion ||
		parsed.ManifestVersion != base.ManifestVersion || parsed.LastPlanDigest != base.LastPlanDigest ||
		!desiredEqual(parsed.Desired, base.Desired) || len(parsed.Entries) != 1 || parsed.Entries[0] != base.Entries[0] {
		t.Fatalf("parsed baseline = %+v", parsed)
	}
	if _, err := parseOwnedState(append(append([]byte(nil), baseJSON...), '\n', ' ', '\t')); err != nil {
		t.Fatalf("trailing whitespace rejected: %v", err)
	}

	corruptCases := []struct {
		name string
		data []byte
		want error
	}{
		{"empty", nil, ErrStateCorrupt},
		{"not object", []byte("[]"), ErrStateCorrupt},
		{"null", []byte("null"), ErrStateCorrupt},
		{"not utf8", append([]byte("{"), 0xff), ErrStateCorrupt},
		{"trailing object", append(append([]byte(nil), baseJSON...), []byte("{}")...), ErrStateCorrupt},
		{"duplicate schema", []byte(strings.Replace(string(baseJSON), "\"schema\":1", "\"schema\":1,\"schema\":1", 1)), ErrStateCorrupt},
		{"unknown top field", editStateMap(t, baseJSON, func(m map[string]any) { m["extra"] = 1 }), ErrStateCorrupt},
		{"unknown desired field", editStateMap(t, baseJSON, func(m map[string]any) {
			m["desired"].(map[string]any)["password"] = "TOPSECRET"
		}), ErrStateCorrupt},
		{"unknown entry field", editStateMap(t, baseJSON, func(m map[string]any) {
			entries := m["entries"].([]any)
			entries[0].(map[string]any)["extra"] = true
		}), ErrStateCorrupt},
		{"missing schema", editStateMap(t, baseJSON, func(m map[string]any) { delete(m, "schema") }), ErrStateCorrupt},
		{"missing platform", editStateMap(t, baseJSON, func(m map[string]any) { delete(m, "platform") }), ErrStateCorrupt},
		{"missing appVersion", editStateMap(t, baseJSON, func(m map[string]any) { delete(m, "appVersion") }), ErrStateCorrupt},
		{"missing manifestVersion", editStateMap(t, baseJSON, func(m map[string]any) { delete(m, "manifestVersion") }), ErrStateCorrupt},
		{"missing desired", editStateMap(t, baseJSON, func(m map[string]any) { delete(m, "desired") }), ErrStateCorrupt},
		{"missing entries", editStateMap(t, baseJSON, func(m map[string]any) { delete(m, "entries") }), ErrStateCorrupt},
		{"schema two", editStateMap(t, baseJSON, func(m map[string]any) { m["schema"] = 2 }), ErrStateCorrupt},
		{"schema zero", editStateMap(t, baseJSON, func(m map[string]any) { m["schema"] = 0 }), ErrStateCorrupt},
		{"schema float", []byte(strings.Replace(string(baseJSON), "\"schema\":1", "\"schema\":1.5", 1)), ErrStateCorrupt},
		{"schema string", []byte(strings.Replace(string(baseJSON), "\"schema\":1", "\"schema\":\"1\"", 1)), ErrStateCorrupt},
		{"schema null", []byte(strings.Replace(string(baseJSON), "\"schema\":1", "\"schema\":null", 1)), ErrStateCorrupt},
		{"platform empty", editStateMap(t, baseJSON, func(m map[string]any) { m["platform"] = "" }), ErrStateCorrupt},
		{"platform too long", editStateMap(t, baseJSON, func(m map[string]any) { m["platform"] = strings.Repeat("p", 65) }), ErrStateCorrupt},
		{"platform control", editStateMap(t, baseJSON, func(m map[string]any) { m["platform"] = "bad\nplat" }), ErrStateCorrupt},
		{"appVersion nul", editStateMap(t, baseJSON, func(m map[string]any) { m["appVersion"] = "1\x00" }), ErrStateCorrupt},
		{"manifestVersion nul", editStateMap(t, baseJSON, func(m map[string]any) { m["manifestVersion"] = "m\x00" }), ErrStateCorrupt},
		{"lastPlanDigest bogus", editStateMap(t, baseJSON, func(m map[string]any) { m["lastPlanDigest"] = "bogus" }), ErrStateCorrupt},
		{"lastPlanDigest empty", editStateMap(t, baseJSON, func(m map[string]any) { m["lastPlanDigest"] = "" }), ErrStateCorrupt},
		{"lastPlanDigest null", editStateMap(t, baseJSON, func(m map[string]any) { m["lastPlanDigest"] = nil }), ErrStateCorrupt},
		{"lastPlanDigest number", editStateMap(t, baseJSON, func(m map[string]any) { m["lastPlanDigest"] = 3 }), ErrStateCorrupt},
		{"desired null", editStateMap(t, baseJSON, func(m map[string]any) { m["desired"] = nil }), ErrStateCorrupt},
		{"desired openWith missing", editStateMap(t, baseJSON, func(m map[string]any) { delete(m["desired"].(map[string]any), "openWith") }), ErrStateCorrupt},
		{"desired contextMenu missing", editStateMap(t, baseJSON, func(m map[string]any) { delete(m["desired"].(map[string]any), "contextMenu") }), ErrStateCorrupt},
		{"desired openWith null", editStateMap(t, baseJSON, func(m map[string]any) { m["desired"].(map[string]any)["openWith"] = nil }), ErrStateCorrupt},
		{"commandIDs null", editStateMap(t, baseJSON, func(m map[string]any) { m["desired"].(map[string]any)["commandIDs"] = nil }), ErrStateCorrupt},
		{"commandIDs string", editStateMap(t, baseJSON, func(m map[string]any) { m["desired"].(map[string]any)["commandIDs"] = "archive.open" }), ErrStateCorrupt},
		{"commandIDs number item", editStateMap(t, baseJSON, func(m map[string]any) { m["desired"].(map[string]any)["commandIDs"] = []any{"archive.open", 1} }), ErrStateCorrupt},
		{"commandIDs duplicate", editStateMap(t, baseJSON, func(m map[string]any) {
			m["desired"].(map[string]any)["commandIDs"] = []any{"archive.open", "archive.open"}
		}), ErrStateCorrupt},
		{"commandIDs too many", editStateMap(t, baseJSON, func(m map[string]any) {
			ids := make([]any, 65)
			for i := range ids {
				ids[i] = "id" + string(rune('a'+i%26)) + string(rune('a'+(i/26)%26))
			}
			m["desired"].(map[string]any)["commandIDs"] = ids
		}), ErrStateCorrupt},
		{"commandID invalid", editStateMap(t, baseJSON, func(m map[string]any) {
			m["desired"].(map[string]any)["commandIDs"] = []any{"bad\nid"}
		}), ErrStateCorrupt},
		{"legacyExtras null", editStateMap(t, baseJSON, func(m map[string]any) { m["desired"].(map[string]any)["legacyExtras"] = nil }), ErrStateCorrupt},
		{"legacyExtras string", editStateMap(t, baseJSON, func(m map[string]any) { m["desired"].(map[string]any)["legacyExtras"] = "true" }), ErrStateCorrupt},
		{"language null", editStateMap(t, baseJSON, func(m map[string]any) { m["desired"].(map[string]any)["language"] = nil }), ErrStateCorrupt},
		{"language number", editStateMap(t, baseJSON, func(m map[string]any) { m["desired"].(map[string]any)["language"] = 3 }), ErrStateCorrupt},
		{"language too long", editStateMap(t, baseJSON, func(m map[string]any) { m["desired"].(map[string]any)["language"] = strings.Repeat("l", 65) }), ErrStateCorrupt},
		{"entries null", editStateMap(t, baseJSON, func(m map[string]any) { m["entries"] = nil }), ErrStateCorrupt},
		{"entries string", editStateMap(t, baseJSON, func(m map[string]any) { m["entries"] = "x" }), ErrStateCorrupt},
		{"entry null", editStateMap(t, baseJSON, func(m map[string]any) { m["entries"] = []any{nil} }), ErrStateCorrupt},
		{"entry missing component", editStateMap(t, baseJSON, func(m map[string]any) {
			delete(m["entries"].([]any)[0].(map[string]any), "component")
		}), ErrStateCorrupt},
		{"entry missing id", editStateMap(t, baseJSON, func(m map[string]any) {
			delete(m["entries"].([]any)[0].(map[string]any), "id")
		}), ErrStateCorrupt},
		{"entry missing fingerprint", editStateMap(t, baseJSON, func(m map[string]any) {
			delete(m["entries"].([]any)[0].(map[string]any), "fingerprint")
		}), ErrStateCorrupt},
		{"entry bad component", editStateMap(t, baseJSON, func(m map[string]any) {
			m["entries"].([]any)[0].(map[string]any)["component"] = "bogus"
		}), ErrStateCorrupt},
		{"entry empty id", editStateMap(t, baseJSON, func(m map[string]any) {
			m["entries"].([]any)[0].(map[string]any)["id"] = ""
		}), ErrStateCorrupt},
		{"entry id control", editStateMap(t, baseJSON, func(m map[string]any) {
			m["entries"].([]any)[0].(map[string]any)["id"] = "bad\nid"
		}), ErrStateCorrupt},
		{"entry bad fingerprint", editStateMap(t, baseJSON, func(m map[string]any) {
			m["entries"].([]any)[0].(map[string]any)["fingerprint"] = "sha256:xyz"
		}), ErrStateCorrupt},
		{"entry duplicate", editStateMap(t, baseJSON, func(m map[string]any) {
			entries := m["entries"].([]any)
			dup := map[string]any{}
			for k, v := range entries[0].(map[string]any) {
				dup[k] = v
			}
			m["entries"] = append(entries, dup)
		}), ErrStateCorrupt},
		{"oversized", bytes.Repeat([]byte(" "), MaxStateBytes+1), ErrStateTooLarge},
	}
	for _, tc := range corruptCases {
		_, err := parseOwnedState(tc.data)
		if !errors.Is(err, tc.want) {
			t.Fatalf("%s: error = %v, want %v", tc.name, err, tc.want)
		}
		if err != nil && strings.Contains(err.Error(), "TOPSECRET") {
			t.Fatalf("%s: error leaks user value: %v", tc.name, err)
		}
	}

	// Stored command IDs are not revalidated against the current shell
	// allowlist: an ownership log written by an older build must remain
	// readable so cleanup is never blocked by allowlist evolution.
	evolved := editStateMap(t, baseJSON, func(m map[string]any) {
		m["desired"].(map[string]any)["commandIDs"] = []any{"archive.removed.command"}
	})
	if _, err := parseOwnedState(evolved); err != nil {
		t.Fatalf("stored command from older allowlist rejected: %v", err)
	}
}
