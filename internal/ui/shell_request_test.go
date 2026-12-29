package appui

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"mygozip/internal/archive"
	"mygozip/internal/command"
	"mygozip/internal/integration"
	"mygozip/internal/shellbridge"
)

func newShellHarness(t *testing.T, adapter integration.Adapter, policy trustedPolicyFunc, dir string) (*Controller, *ui.Tester, *uiIntEngine) {
	t.Helper()
	return newShellHarnessWithPlatform(t, adapter, policy, dir, nil)
}

func newShellHarnessWithPlatform(t *testing.T, adapter integration.Adapter, policy trustedPolicyFunc, dir string, plat *uiIntPlatform) (*Controller, *ui.Tester, *uiIntEngine) {
	t.Helper()
	if plat == nil {
		plat = &uiIntPlatform{}
	}
	svc, eng, _ := uiIntServiceWithPlatform(t, plat)
	integ := uiIntFacade(t, adapter, filepath.Join(t.TempDir(), "state"), "1.0.0-test")
	if policy == nil {
		policy = uiIntPolicy(false)
	}
	ctrl, err := New(Options{
		Service:       svc,
		Version:       "1.0.0-test",
		BuildType:     "development",
		Platform:      "macOS",
		OS:            runtime.GOOS,
		Arch:          runtime.GOARCH,
		InitialPaths:  []string{dir},
		Integration:   integ,
		TrustedPolicy: policy,
		PickOpen: func(mygo.OpenDialogOptions) ([]string, error) {
			return nil, errors.New("test: unexpected open dialog")
		},
		PickSave: func(mygo.SaveDialogOptions) (string, error) {
			return "", errors.New("test: unexpected save dialog")
		},
		Quit: func() {},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for i := range ctrl.panes {
		ctrl.panes[i].resetLocation(fsLocation(dir), "")
		ctrl.panes[i].sel.Clear()
	}
	tt := ui.NewTester(ctrl.View(), 1180, 760)
	t.Cleanup(func() {
		tt.Close()
		ctrl.Close()
	})
	waitUI(t, tt, "controller started", func() bool { return ctrl.started })
	return ctrl, tt, eng
}

func shellToken(t *testing.T, surface shellbridge.Surface, req shellbridge.Request) string {
	t.Helper()
	codec, err := shellbridge.NewCodec(surface)
	if err != nil {
		t.Fatalf("NewCodec: %v", err)
	}
	token, err := codec.Encode(req)
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	return token
}

func rawShellToken(payload string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(payload))
}

func writeShellFile(t *testing.T, path string, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatalf("WriteFile(%s): %v", path, err)
	}
}

func shellReq(surface shellbridge.Surface, id string, paths ...string) shellbridge.Request {
	return shellbridge.Request{Version: shellbridge.Version, Surface: surface, Command: id, Paths: paths}
}

func waitShellAlert(t *testing.T, tt *ui.Tester, ctrl *Controller, key string) alertState {
	t.Helper()
	waitUI(t, tt, "alert "+key, func() bool { return ctrl.alert.Peek().Key == key })
	return ctrl.alert.Peek()
}

func TestShellTokenStrictDecodeRejectsWithoutSideEffects(t *testing.T) {
	dir := t.TempDir()
	adapter := newUIIntAdapter("windows")
	ctrl, tt, eng := newShellHarness(t, adapter, nil, dir)
	good := shellReq(shellbridge.SurfaceWin10Legacy, "archive.open", "C:\\a.zip")
	goodToken := shellToken(t, shellbridge.SurfaceWin10Legacy, good)
	macReq := shellReq(shellbridge.SurfaceMacFinder, "archive.open", "/a.zip")
	macToken := shellToken(t, shellbridge.SurfaceMacFinder, macReq)
	longToken := strings.Repeat("A", shellbridge.MaxTokenASCII+1)
	cases := []struct {
		name   string
		surf   shellbridge.Surface
		token  string
		want   error
		secret string
	}{
		{"wrong surface", shellbridge.SurfaceWin10Legacy, macToken, shellbridge.ErrInvalidSurface, ""},
		{"unsupported surface", shellbridge.Surface("win11"), goodToken, shellbridge.ErrInvalidSurface, ""},
		{"version 2", shellbridge.SurfaceMacFinder, rawShellToken(`{"v":2,"surface":"mac.finder","command":"archive.open","paths":["/a"]}`), shellbridge.ErrUnsupportedVersion, ""},
		{"extra field", shellbridge.SurfaceMacFinder, rawShellToken(`{"v":1,"surface":"mac.finder","command":"archive.open","paths":["/a"],"extra":1}`), shellbridge.ErrUnknownField, ""},
		{"password field", shellbridge.SurfaceMacFinder, rawShellToken(`{"v":1,"surface":"mac.finder","command":"archive.open","paths":["/a"],"password":"TOPSECRET"}`), shellbridge.ErrUnknownField, "TOPSECRET"},
		{"duplicate field", shellbridge.SurfaceMacFinder, rawShellToken(`{"v":1,"v":1,"surface":"mac.finder","command":"archive.open","paths":["/a"]}`), shellbridge.ErrDuplicateField, ""},
		{"unknown command", shellbridge.SurfaceMacFinder, rawShellToken(`{"v":1,"surface":"mac.finder","command":"archive.nope","paths":["/a"]}`), shellbridge.ErrUnknownCommand, ""},
		{"relative path", shellbridge.SurfaceMacFinder, rawShellToken(`{"v":1,"surface":"mac.finder","command":"archive.open","paths":["relative"]}`), shellbridge.ErrInvalidPath, "relative"},
		{"dotdot path", shellbridge.SurfaceMacFinder, rawShellToken(`{"v":1,"surface":"mac.finder","command":"archive.open","paths":["/a/../b"]}`), shellbridge.ErrInvalidPath, "/a/../b"},
		{"bad params", shellbridge.SurfaceMacFinder, rawShellToken(`{"v":1,"surface":"mac.finder","command":"archive.open","paths":["/a"],"params":{"openType":"zip"}}`), shellbridge.ErrInvalidParams, ""},
		{"too large", shellbridge.SurfaceMacFinder, longToken, shellbridge.ErrTokenTooLarge, ""},
		{"empty token", shellbridge.SurfaceMacFinder, "", shellbridge.ErrInvalidToken, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ctrl.HandleShellToken(tc.surf, tc.token)
			if err == nil {
				t.Fatalf("HandleShellToken accepted invalid token")
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
			if tc.token != "" && strings.Contains(err.Error(), tc.token) {
				t.Fatalf("error echoes token: %v", err)
			}
			if tc.secret != "" && strings.Contains(err.Error(), tc.secret) {
				t.Fatalf("error echoes secret value: %v", err)
			}
			if tc.secret != "" && strings.Contains(tc.token, tc.secret) && strings.Contains(err.Error(), tc.secret) {
				t.Fatalf("error echoes secret: %v", err)
			}
		})
	}
	tt.Frame()
	if eng.planCount() != 0 {
		t.Fatalf("invalid tokens planned %d requests", eng.planCount())
	}
	if len(ctrl.tasks.Peek()) != 0 {
		t.Fatalf("invalid tokens queued tasks: %+v", ctrl.tasks.Peek())
	}
	if adapter.mutateCount() != 0 {
		t.Fatalf("invalid tokens mutated system integration")
	}
	if ctrl.alert.Peek().Key != "" {
		t.Fatalf("invalid tokens raised an alert: %+v", ctrl.alert.Peek())
	}
}

func TestShellLegacyOnlyRequiresTrustedCurrentPolicy(t *testing.T) {
	dir := t.TempDir()
	archivePath := filepath.Join(dir, "a.zip")
	writeShellFile(t, archivePath, "PK-test")
	makeReq := func() shellbridge.Request {
		r := shellReq(shellbridge.SurfaceMacFinder, string(command.IDArchiveOpenWith), archivePath)
		r.Params = &shellbridge.Params{OpenType: "zip"}
		return r
	}
	cases := []struct {
		name   string
		policy trustedPolicyFunc
		key    string
		detail string
	}{
		{"missing policy", uiIntPolicyUnavailable(integration.PolicyReasonNoState), "shell.legacyPolicyUnavailable", "No ownership state exists yet"},
		{"policy read error", func(context.Context) (integration.PolicyView, bool, error) {
			return integration.PolicyView{}, false, errors.New("policy read failed")
		}, "shell.legacyPolicyUnavailable", ""},
		{"legacy extras disabled", uiIntPolicy(false), "shell.legacyPolicyDisabled", ""},
		{"command not in policy", uiIntPolicy(true, integration.DefaultPolicyCommandIDs()...), "shell.legacyPolicyNotAllowed", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			adapter := newUIIntAdapter("windows")
			ctrl, tt, eng := newShellHarness(t, adapter, tc.policy, dir)
			token := shellToken(t, shellbridge.SurfaceMacFinder, makeReq())
			if err := ctrl.HandleShellToken(shellbridge.SurfaceMacFinder, token); err != nil {
				t.Fatalf("HandleShellToken: %v", err)
			}
			a := waitShellAlert(t, tt, ctrl, tc.key)
			if tc.detail != "" && !strings.Contains(a.Detail, tc.detail) {
				t.Fatalf("alert detail = %q, want %q", a.Detail, tc.detail)
			}
			if eng.planCount() != 0 {
				t.Fatalf("denied legacy command planned %d requests", eng.planCount())
			}
			if len(ctrl.tasks.Peek()) != 0 {
				t.Fatalf("denied legacy command queued tasks")
			}
			if adapter.mutateCount() != 0 {
				t.Fatalf("denied legacy command mutated integration")
			}
		})
	}
}

func TestShellPathExplicitHashDoesNotTouchPaneSelection(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "a.txt")
	writeShellFile(t, file, "hello")
	adapter := newUIIntAdapter("windows")
	ctrl, tt, eng := newShellHarness(t, adapter, nil, dir)
	sentinel := "f:" + filepath.Join(dir, "sentinel")
	ctrl.panes[0].sel.Replace(sentinel)
	before := ctrl.panes[0].selectionKeys()
	req := shellReq(shellbridge.SurfaceMacFinder, string(command.IDArchiveHashSHA256), file)
	token := shellToken(t, shellbridge.SurfaceMacFinder, req)
	if err := ctrl.HandleShellToken(shellbridge.SurfaceMacFinder, token); err != nil {
		t.Fatalf("HandleShellToken: %v", err)
	}
	waitUI(t, tt, "hash plan", func() bool { return eng.planCount() == 1 })
	requests := eng.requests()
	if len(requests) != 1 || requests[0].Operation != archive.OperationHash {
		t.Fatalf("plan requests = %+v", requests)
	}
	if len(requests[0].Inputs) != 1 || requests[0].Inputs[0] != file {
		t.Fatalf("plan inputs = %v, want explicit %q", requests[0].Inputs, file)
	}
	if requests[0].Hash == nil || requests[0].Hash.Mode != archive.HashModeDigest {
		t.Fatalf("plan hash = %+v, want digest", requests[0].Hash)
	}
	if len(ctrl.tasks.Peek()) != 0 {
		t.Fatalf("failed plan queued a task")
	}
	after := ctrl.panes[0].selectionKeys()
	if len(after) != 1 || after[0] != sentinel {
		t.Fatalf("pane selection changed: before=%v after=%v", before, after)
	}
	if ctrl.alert.Peek().Key != "err.unknown" {
		t.Fatalf("plan error alert = %+v", ctrl.alert.Peek())
	}
}

func TestShellPathExplicitHashWithNoSelection(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "b.txt")
	writeShellFile(t, file, "hello")
	adapter := newUIIntAdapter("windows")
	ctrl, tt, eng := newShellHarness(t, adapter, nil, dir)
	ctrl.panes[0].sel.Clear()
	req := shellReq(shellbridge.SurfaceMacFinder, string(command.IDArchiveHashSHA1), file)
	token := shellToken(t, shellbridge.SurfaceMacFinder, req)
	if err := ctrl.HandleShellToken(shellbridge.SurfaceMacFinder, token); err != nil {
		t.Fatalf("HandleShellToken: %v", err)
	}
	waitUI(t, tt, "hash plan with empty pane selection", func() bool { return eng.planCount() == 1 })
	if got := ctrl.panes[0].selectionKeys(); len(got) != 0 {
		t.Fatalf("shell request faked a pane selection: %v", got)
	}
	requests := eng.requests()
	if len(requests) != 1 || len(requests[0].Inputs) != 1 || requests[0].Inputs[0] != file {
		t.Fatalf("plan inputs = %+v", requests)
	}
}

func TestShellLegacyHashChecksumUsesOverwriteConfirmation(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "data.txt")
	writeShellFile(t, file, "payload")
	adapter := newUIIntAdapter("windows")
	policy := uiIntPolicy(true, append(integration.DefaultPolicyCommandIDs(), string(command.IDArchiveHashSHA256ToFile))...)
	ctrl, tt, eng := newShellHarness(t, adapter, policy, dir)
	eng.planFn = func(context.Context, archive.Request) (archive.OperationPlan, error) {
		return archive.OperationPlan{
			PlanID:     "plan-checksum",
			SnapshotID: eng.caps.SnapshotID,
			Build:      eng.caps.Build,
			Operation:  archive.OperationHash,
			Source:     archive.Source{Inputs: []string{file}, Fingerprint: "fp"},
			Target:     archive.Target{Root: dir, Name: filepath.Base(file) + ".sha256", ExistingIdentity: "existing-id"},
			Overwrite:  archive.OverwriteAsk,
			Hash:       &archive.HashOptions{Mode: archive.HashModeChecksumFile, Algorithms: []archive.HashName{"SHA256"}},
			Warnings:   []archive.Warning{{Code: "targetExists"}},
		}, nil
	}
	req := shellReq(shellbridge.SurfaceMacFinder, string(command.IDArchiveHashSHA256ToFile), file)
	token := shellToken(t, shellbridge.SurfaceMacFinder, req)
	if err := ctrl.HandleShellToken(shellbridge.SurfaceMacFinder, token); err != nil {
		t.Fatalf("HandleShellToken: %v", err)
	}
	waitUI(t, tt, "hash overwrite confirmation", func() bool {
		return ctrl.hashUI != nil && ctrl.hashUI.overwriteOpen.Peek() && ctrl.hashUI.overwriteForm != nil
	})
	if len(ctrl.tasks.Peek()) != 0 {
		t.Fatalf("checksum target confirmation was bypassed and a task was queued")
	}
	form := ctrl.hashUI.overwriteForm
	if len(form.req.Inputs) != 1 || form.req.Inputs[0] != file {
		t.Fatalf("overwrite request inputs = %v, want %q", form.req.Inputs, file)
	}
	if form.req.Hash == nil || form.req.Hash.Mode != archive.HashModeChecksumFile {
		t.Fatalf("overwrite request hash = %+v", form.req.Hash)
	}
	if form.targetIdentity.Peek() != "existing-id" {
		t.Fatalf("target identity = %q", form.targetIdentity.Peek())
	}
	ctrl.hashUI.overwriteOpen.Set(false)
}

func TestShellPathExplicitExtractOpensDialogWithoutAutoExtract(t *testing.T) {
	dir := t.TempDir()
	archivePath := filepath.Join(dir, "b.zip")
	writeShellFile(t, archivePath, "PK-test")
	adapter := newUIIntAdapter("windows")
	ctrl, tt, eng := newShellHarness(t, adapter, nil, dir)
	sentinel := "f:" + filepath.Join(dir, "sentinel")
	ctrl.panes[0].sel.Replace(sentinel)
	req := shellReq(shellbridge.SurfaceMacFinder, string(command.IDArchiveExtract), archivePath)
	token := shellToken(t, shellbridge.SurfaceMacFinder, req)
	if err := ctrl.HandleShellToken(shellbridge.SurfaceMacFinder, token); err != nil {
		t.Fatalf("HandleShellToken: %v", err)
	}
	waitUI(t, tt, "extract dialog", func() bool { return ctrl.extractOpen.Peek() && ctrl.extract != nil })
	if len(ctrl.extract.paths) != 1 || ctrl.extract.paths[0] != archivePath {
		t.Fatalf("extract dialog paths = %v, want explicit %q", ctrl.extract.paths, archivePath)
	}
	if ctrl.extract.sel == nil {
		t.Fatalf("extract dialog has no explicit selection")
	}
	if len(ctrl.tasks.Peek()) != 0 {
		t.Fatalf("extract dialog auto-queued a task")
	}
	if got := ctrl.panes[0].selectionKeys(); len(got) != 1 || got[0] != sentinel {
		t.Fatalf("pane selection changed: %v", got)
	}
	_ = eng
	ctrl.extractOpen.Set(false)
}

func TestShellPathExplicitCreateKeepsOverwriteGuard(t *testing.T) {
	t.Run("existing target keeps dialog", func(t *testing.T) {
		dir := t.TempDir()
		input := filepath.Join(dir, "c.txt")
		writeShellFile(t, input, "data")
		writeShellFile(t, filepath.Join(dir, "c.7z"), "existing")
		adapter := newUIIntAdapter("windows")
		ctrl, tt, eng := newShellHarness(t, adapter, nil, dir)
		sentinel := "f:" + filepath.Join(dir, "sentinel")
		ctrl.panes[0].sel.Replace(sentinel)
		req := shellReq(shellbridge.SurfaceMacFinder, string(command.IDArchiveCreate7z), input)
		token := shellToken(t, shellbridge.SurfaceMacFinder, req)
		if err := ctrl.HandleShellToken(shellbridge.SurfaceMacFinder, token); err != nil {
			t.Fatalf("HandleShellToken: %v", err)
		}
		waitUI(t, tt, "create dialog", func() bool { return ctrl.createOpen.Peek() && ctrl.create != nil })
		if len(ctrl.create.inputs) != 1 || ctrl.create.inputs[0] != input {
			t.Fatalf("create inputs = %v, want explicit %q", ctrl.create.inputs, input)
		}
		if !ctrl.create.existing.Peek() {
			t.Fatalf("existing target was not detected")
		}
		if eng.planCount() != 0 {
			t.Fatalf("existing target was submitted without confirmation")
		}
		if len(ctrl.tasks.Peek()) != 0 {
			t.Fatalf("existing target queued a task")
		}
		if got := ctrl.panes[0].selectionKeys(); len(got) != 1 || got[0] != sentinel {
			t.Fatalf("pane selection changed: %v", got)
		}
		ctrl.createOpen.Set(false)
	})
	t.Run("new target still plans explicit inputs", func(t *testing.T) {
		dir := t.TempDir()
		input := filepath.Join(dir, "d.txt")
		writeShellFile(t, input, "data")
		adapter := newUIIntAdapter("windows")
		ctrl, tt, eng := newShellHarness(t, adapter, nil, dir)
		req := shellReq(shellbridge.SurfaceMacFinder, string(command.IDArchiveCreate7z), input)
		token := shellToken(t, shellbridge.SurfaceMacFinder, req)
		if err := ctrl.HandleShellToken(shellbridge.SurfaceMacFinder, token); err != nil {
			t.Fatalf("HandleShellToken: %v", err)
		}
		waitUI(t, tt, "create plan", func() bool { return eng.planCount() == 1 })
		r := eng.requests()[0]
		if len(r.Inputs) != 1 || r.Inputs[0] != input {
			t.Fatalf("create plan inputs = %v, want explicit %q", r.Inputs, input)
		}
		if len(ctrl.tasks.Peek()) != 0 {
			t.Fatalf("failed create plan queued a task")
		}
	})
}

func TestShellPathExplicitTestUsesPlan(t *testing.T) {
	dir := t.TempDir()
	archivePath := filepath.Join(dir, "e.zip")
	writeShellFile(t, archivePath, "PK-test")
	adapter := newUIIntAdapter("windows")
	ctrl, tt, eng := newShellHarness(t, adapter, nil, dir)
	sentinel := "f:" + filepath.Join(dir, "sentinel")
	ctrl.panes[0].sel.Replace(sentinel)
	req := shellReq(shellbridge.SurfaceMacFinder, string(command.IDArchiveTest), archivePath)
	token := shellToken(t, shellbridge.SurfaceMacFinder, req)
	if err := ctrl.HandleShellToken(shellbridge.SurfaceMacFinder, token); err != nil {
		t.Fatalf("HandleShellToken: %v", err)
	}
	waitUI(t, tt, "test plan", func() bool { return eng.planCount() == 1 })
	r := eng.requests()[0]
	if r.Operation != archive.OperationTest || r.Archive == nil || r.Archive.Path != archivePath {
		t.Fatalf("test plan request = %+v", r)
	}
	if len(ctrl.tasks.Peek()) != 0 {
		t.Fatalf("failed test plan queued a task")
	}
	if got := ctrl.panes[0].selectionKeys(); len(got) != 1 || got[0] != sentinel {
		t.Fatalf("pane selection changed: %v", got)
	}
}

func TestShellTokenQueuedBeforeStart(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "queued.txt")
	writeShellFile(t, file, "hello")
	adapter := newUIIntAdapter("windows")
	svc, eng := uiIntService(t)
	integ := uiIntFacade(t, adapter, filepath.Join(t.TempDir(), "state"), "1.0.0-test")
	ctrl, err := New(Options{
		Service:       svc,
		Version:       "1.0.0-test",
		BuildType:     "development",
		Platform:      "macOS",
		OS:            runtime.GOOS,
		Arch:          runtime.GOARCH,
		InitialPaths:  []string{dir},
		Integration:   integ,
		TrustedPolicy: uiIntPolicy(false),
		PickOpen: func(mygo.OpenDialogOptions) ([]string, error) {
			return nil, errors.New("test: unexpected open dialog")
		},
		PickSave: func(mygo.SaveDialogOptions) (string, error) {
			return "", errors.New("test: unexpected save dialog")
		},
		Quit: func() {},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for i := range ctrl.panes {
		ctrl.panes[i].resetLocation(fsLocation(dir), "")
		ctrl.panes[i].sel.Clear()
	}
	req := shellReq(shellbridge.SurfaceMacFinder, string(command.IDArchiveHashSHA256), file)
	token := shellToken(t, shellbridge.SurfaceMacFinder, req)
	if err := ctrl.HandleShellToken(shellbridge.SurfaceMacFinder, token); err != nil {
		t.Fatalf("HandleShellToken before start: %v", err)
	}
	if len(ctrl.pendingShell) != 1 {
		t.Fatalf("pendingShell = %d, want 1", len(ctrl.pendingShell))
	}
	if eng.planCount() != 0 {
		t.Fatalf("queued shell request ran before the UI started")
	}
	tt := ui.NewTester(ctrl.View(), 1180, 760)
	t.Cleanup(func() {
		tt.Close()
		ctrl.Close()
	})
	waitUI(t, tt, "queued shell plan", func() bool { return ctrl.started && eng.planCount() == 1 })
	r := eng.requests()[0]
	if len(r.Inputs) != 1 || r.Inputs[0] != file {
		t.Fatalf("queued request inputs = %v, want %q", r.Inputs, file)
	}
}

func TestShellOpenWithAllowedNeverRunsExternalProgram(t *testing.T) {
	dir := t.TempDir()
	archivePath := filepath.Join(dir, "f.zip")
	writeShellFile(t, archivePath, "PK-test")
	adapter := newUIIntAdapter("windows")
	policy := uiIntPolicy(true, append(integration.DefaultPolicyCommandIDs(), string(command.IDArchiveOpenWith))...)
	plat := &uiIntPlatform{}
	ctrl, tt, _ := newShellHarnessWithPlatform(t, adapter, policy, dir, plat)
	req := shellReq(shellbridge.SurfaceMacFinder, string(command.IDArchiveOpenWith), archivePath)
	req.Params = &shellbridge.Params{OpenType: "zip"}
	token := shellToken(t, shellbridge.SurfaceMacFinder, req)
	if err := ctrl.HandleShellToken(shellbridge.SurfaceMacFinder, token); err != nil {
		t.Fatalf("HandleShellToken: %v", err)
	}
	waitUI(t, tt, "openWith reaches the archive loader", func() bool {
		return ctrl.alert.Peek().Key == "err.unknown"
	})
	// The fake platform records OpenExternal calls; opening an archive must never
	// launch an external program for the user's payload.
	plat.mu.Lock()
	openExts := append([]string(nil), plat.openExts...)
	shares := plat.shares
	plat.mu.Unlock()
	if len(openExts) != 0 {
		t.Fatalf("openWith launched an external program: %v", openExts)
	}
	if shares != 0 {
		t.Fatalf("openWith unexpectedly shared a file")
	}
	// The alert, if any, must not be the legacy policy denial.
	if strings.Contains(ctrl.alert.Peek().Key, "legacyPolicy") {
		t.Fatalf("allowed openWith was denied by policy: %+v", ctrl.alert.Peek())
	}
}

func TestShellLegacyOnlyWithRealGetterMissingStateRefused(t *testing.T) {
	dir := t.TempDir()
	archivePath := filepath.Join(dir, "g.zip")
	writeShellFile(t, archivePath, "PK-test")
	adapter := newUIIntAdapter("windows")
	ctrl, tt, eng := newShellHarness(t, adapter, uiIntPolicy(true), dir)
	// Use the real app facade getter; no ownership state was applied, so the
	// getter must return bool=false and the legacy-only command must fail closed.
	ctrl.opts.TrustedPolicy = nil
	req := shellReq(shellbridge.SurfaceMacFinder, string(command.IDArchiveOpenWith), archivePath)
	req.Params = &shellbridge.Params{OpenType: "zip"}
	token := shellToken(t, shellbridge.SurfaceMacFinder, req)
	if err := ctrl.HandleShellToken(shellbridge.SurfaceMacFinder, token); err != nil {
		t.Fatalf("HandleShellToken: %v", err)
	}
	a := waitShellAlert(t, tt, ctrl, "shell.legacyPolicyUnavailable")
	if !strings.Contains(a.Detail, "No ownership state exists yet") {
		t.Fatalf("real getter missing-state reason = %q", a.Detail)
	}
	if eng.planCount() != 0 {
		t.Fatalf("legacy-only command planned with no trusted policy")
	}
}

func TestShellNonNFCTokenRejectedWithoutSideEffects(t *testing.T) {
	nfdMac := "/tmp/cafe\u0301"
	nfdWin := "C:\\tmp\\cafe\u0301"
	cases := []struct {
		name    string
		surface shellbridge.Surface
		path    string
	}{
		{"mac.finder", shellbridge.SurfaceMacFinder, nfdMac},
		{"win10.legacy", shellbridge.SurfaceWin10Legacy, nfdWin},
		{"win11.modern", shellbridge.SurfaceWin11Modern, nfdWin},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			adapter := newUIIntAdapter("windows")
			ctrl, tt, eng := newShellHarness(t, adapter, nil, dir)
			sentinel := "f:" + filepath.Join(dir, "sentinel")
			ctrl.panes[0].sel.Replace(sentinel)
			locBefore := ctrl.panes[0].snapPeek().Loc.key()
			activeBefore := ctrl.active.Peek()
			req := shellReq(tc.surface, string(command.IDArchiveOpen), tc.path)
			payload, err := json.Marshal(req)
			if err != nil {
				t.Fatal(err)
			}
			token := rawShellToken(string(payload))
			err = ctrl.HandleShellToken(tc.surface, token)
			if err == nil {
				t.Fatalf("HandleShellToken accepted a non-NFC token")
			}
			if !errors.Is(err, shellbridge.ErrInvalidPath) {
				t.Fatalf("error = %v, want ErrInvalidPath", err)
			}
			if !errors.Is(err, shellbridge.ErrNonNFCPath) {
				t.Fatalf("error = %v, want ErrNonNFCPath", err)
			}
			if strings.Contains(err.Error(), tc.path) || strings.Contains(err.Error(), token) {
				t.Fatalf("error echoes rejected path or token: %v", err)
			}
			tt.Frame()
			if eng.planCount() != 0 {
				t.Fatalf("non-NFC token planned %d requests", eng.planCount())
			}
			if len(ctrl.tasks.Peek()) != 0 {
				t.Fatalf("non-NFC token queued tasks: %+v", ctrl.tasks.Peek())
			}
			if adapter.mutateCount() != 0 {
				t.Fatalf("non-NFC token mutated system integration")
			}
			if ctrl.alert.Peek().Key != "" {
				t.Fatalf("non-NFC token raised an alert: %+v", ctrl.alert.Peek())
			}
			if got := ctrl.panes[0].snapPeek().Loc.key(); got != locBefore {
				t.Fatalf("pane location changed: before=%q after=%q", locBefore, got)
			}
			if got := ctrl.active.Peek(); got != activeBefore {
				t.Fatalf("active pane changed: before=%d after=%d", activeBefore, got)
			}
			if got := ctrl.panes[0].selectionKeys(); len(got) != 1 || got[0] != sentinel {
				t.Fatalf("pane selection changed: %v", got)
			}
			if len(ctrl.pendingShell) != 0 {
				t.Fatalf("non-NFC token was queued: %d", len(ctrl.pendingShell))
			}
		})
	}
}
