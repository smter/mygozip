package integrationmac

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mygozip/internal/integration"
)

const (
	testTeamID = "ABCDE12345"
	testGroup  = testTeamID + ".com.mygozip.app.shared"
)

// fakeSystem is a mutable test double for every OS surface the adapter reads
// or mutates. Tests never execute pluginkit, lsregister, defaults, plutil, or
// codesign against the real system.
type fakeSystem struct {
	appBundleID  string
	extBundleID  string
	extPoint     string
	extPrincipal string
	docTypes     []map[string]any

	appSig      SignatureInfo
	appexSig    SignatureInfo
	appSigErr   error
	appexSigErr error

	matches []extensionInstance
	policy  PolicyState

	commands     []Command
	beforeRun    func(*fakeSystem, Command) error
	afterState   func(*fakeSystem, Command)
	skipState    map[CommandKind]bool
	exitAfter    map[CommandKind]int
	errAfter     map[CommandKind]error
	pluginkitRaw *string
	plutilRaw    *string
	plutilExit   int
}

func newFakeSystem() *fakeSystem {
	return &fakeSystem{
		appBundleID:  AppBundleIdentifier,
		extBundleID:  ExtensionBundleIdentifier,
		extPoint:     ExtensionPointIdentifier,
		extPrincipal: ExtensionPrincipalClass,
		docTypes: []map[string]any{{
			"CFBundleTypeName":   "MyGoZip 7z Archive",
			"CFBundleTypeRole":   "Viewer",
			"LSHandlerRank":      "Alternate",
			"LSItemContentTypes": []string{"org.7-zip.7-zip-archive"},
		}},
		appSig: SignatureInfo{
			Identifier:  AppBundleIdentifier,
			TeamID:      testTeamID,
			Authorities: []string{"Developer ID Application: Test (ABCDE12345)"},
			AppGroups:   []string{testGroup},
		},
		appexSig: SignatureInfo{
			Identifier:  ExtensionBundleIdentifier,
			TeamID:      testTeamID,
			Authorities: []string{"Developer ID Application: Test (ABCDE12345)"},
			AppGroups:   []string{testGroup},
			Sandbox:     true,
		},
		matches:   []extensionInstance{{Identifier: ExtensionBundleIdentifier, Version: "0.1.0", Election: electionIgnore}},
		skipState: map[CommandKind]bool{},
		exitAfter: map[CommandKind]int{},
		errAfter:  map[CommandKind]error{},
	}
}

func (s *fakeSystem) infoJSON(path string, appex bool) ([]byte, error) {
	if appex {
		return json.Marshal(map[string]any{
			"CFBundleIdentifier": s.extBundleID,
			"NSExtension": map[string]any{
				"NSExtensionPointIdentifier": s.extPoint,
				"NSExtensionPrincipalClass":  s.extPrincipal,
			},
		})
	}
	return json.Marshal(map[string]any{
		"CFBundleIdentifier":    s.appBundleID,
		"CFBundleDocumentTypes": s.docTypes,
	})
}

func (s *fakeSystem) matchOutput() string {
	if s.pluginkitRaw != nil {
		return *s.pluginkitRaw
	}
	if len(s.matches) == 0 {
		return "  (no matches)\n"
	}
	var b strings.Builder
	for _, inst := range s.matches {
		prefix := "     "
		switch inst.Election {
		case electionUse:
			prefix = "+    "
		case electionIgnore:
			prefix = "-    "
		case electionDebugger:
			prefix = "!    "
		case electionSuperseded:
			prefix = "=    "
		case electionUnknown:
			prefix = "?    "
		case electionHidden:
			prefix = "H    "
		case electionDefault:
			prefix = "     "
		}
		b.WriteString(prefix + inst.Identifier + "(" + inst.Version + ")\t11111111-1111-1111-1111-111111111111\t2026-12-29 00:00:00 +0000\t" + inst.Path + "\n")
	}
	b.WriteString(fmt.Sprintf(" (%d plug-in)\n", len(s.matches)))
	return b.String()
}

func (s *fakeSystem) finish(cmd Command, result CommandResult) (CommandResult, error) {
	if s.afterState != nil {
		s.afterState(s, cmd)
	}
	if err := s.errAfter[cmd.Kind]; err != nil {
		return CommandResult{}, err
	}
	if code := s.exitAfter[cmd.Kind]; code != 0 {
		result.ExitCode = code
		return result, nil
	}
	return result, nil
}

type fakeRunner struct{ sys *fakeSystem }

func (r *fakeRunner) Run(ctx context.Context, cmd Command) (CommandResult, error) {
	if err := ctx.Err(); err != nil {
		return CommandResult{}, err
	}
	if err := validateFixedCommand(cmd); err != nil {
		return CommandResult{}, err
	}
	s := r.sys
	s.commands = append(s.commands, cmd)
	if s.beforeRun != nil {
		if err := s.beforeRun(s, cmd); err != nil {
			return CommandResult{}, err
		}
	}
	switch cmd.Kind {
	case CmdPlutilJSON:
		if s.plutilExit != 0 {
			return CommandResult{ExitCode: s.plutilExit}, nil
		}
		if s.plutilRaw != nil {
			return s.finish(cmd, CommandResult{Stdout: []byte(*s.plutilRaw)})
		}
		path := cmd.Args[4]
		appex := strings.HasSuffix(path, ExtensionRelativePath+"/Contents/Info.plist")
		data, err := s.infoJSON(path, appex)
		if err != nil {
			return CommandResult{}, err
		}
		return s.finish(cmd, CommandResult{Stdout: data})
	case CmdPluginkitMatch:
		return s.finish(cmd, CommandResult{Stdout: []byte(s.matchOutput())})
	case CmdPluginkitElectUse, CmdPluginkitElectIgnore:
		if !s.skipState[cmd.Kind] {
			for i := range s.matches {
				if s.matches[i].Identifier != ExtensionBundleIdentifier {
					continue
				}
				if cmd.Kind == CmdPluginkitElectUse {
					s.matches[i].Election = electionUse
				} else {
					s.matches[i].Election = electionIgnore
				}
			}
		}
		return s.finish(cmd, CommandResult{})
	case CmdPluginkitRemove:
		if !s.skipState[cmd.Kind] {
			target := cmd.Args[1]
			kept := make([]extensionInstance, 0, len(s.matches))
			for _, m := range s.matches {
				if m.Path != target {
					kept = append(kept, m)
				}
			}
			s.matches = kept
		}
		return s.finish(cmd, CommandResult{})
	case CmdLSRegisterUnregister:
		return s.finish(cmd, CommandResult{})
	default:
		return CommandResult{}, fmt.Errorf("fake runner: unhandled %s", cmd.Kind)
	}
}

type fakeSignatureReader struct{ sys *fakeSystem }

func (r *fakeSignatureReader) Read(ctx context.Context, bundlePath string) (SignatureInfo, error) {
	if err := ctx.Err(); err != nil {
		return SignatureInfo{}, err
	}
	s := r.sys
	if strings.HasSuffix(bundlePath, ".appex") {
		if s.appexSigErr != nil {
			return SignatureInfo{}, s.appexSigErr
		}
		return s.appexSig, nil
	}
	if s.appSigErr != nil {
		return SignatureInfo{}, s.appSigErr
	}
	return s.appSig, nil
}

type fakeStore struct {
	sys           *fakeSystem
	appGroup      string
	readErr       error
	readFailAfter int
	reads         int
	writeErr      error
	writeStill    bool
	writeErrAt    int
	deleteErr     error
	deleteStill   bool
	writes        []string
	deletes       int
}

func (s *fakeStore) ReadPolicy(ctx context.Context, appGroup string) (PolicyState, error) {
	if err := ctx.Err(); err != nil {
		return PolicyState{}, err
	}
	if appGroup != s.appGroup {
		return PolicyState{}, fmt.Errorf("fake store: unexpected app group")
	}
	s.reads++
	if s.readErr != nil {
		return PolicyState{}, s.readErr
	}
	if s.readFailAfter > 0 && s.reads > s.readFailAfter {
		return PolicyState{}, errors.New("fake store: read failed")
	}
	return s.sys.policy, nil
}

func (s *fakeStore) WritePolicy(ctx context.Context, appGroup, value string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if appGroup != s.appGroup {
		return fmt.Errorf("fake store: unexpected app group")
	}
	s.writes = append(s.writes, value)
	fail := s.writeErr != nil && (s.writeErrAt == 0 || len(s.writes) == s.writeErrAt)
	if fail && !s.writeStill {
		return s.writeErr
	}
	s.sys.policy = PolicyState{Policy: value, PolicyPresent: true, Marker: SelfMarkerValue, MarkerPresent: true}
	if fail {
		return s.writeErr
	}
	return nil
}

func (s *fakeStore) DeletePolicy(ctx context.Context, appGroup string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if appGroup != s.appGroup {
		return fmt.Errorf("fake store: unexpected app group")
	}
	s.deletes++
	if s.deleteErr != nil && !s.deleteStill {
		return s.deleteErr
	}
	s.sys.policy = PolicyState{}
	return s.deleteErr
}

type fixture struct {
	t        *testing.T
	root     string
	home     string
	bundle   string
	appex    string
	stateDir string
	manifest []byte
	sys      *fakeSystem
	runner   *fakeRunner
	sigs     *fakeSignatureReader
	store    *fakeStore
	adapter  *Adapter
}

func canonicalTempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", dir, err)
	}
	return resolved
}

func readGeneratedManifest(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(ManifestSourceDocument)))
	if err != nil {
		t.Fatalf("read generated manifest: %v", err)
	}
	return data
}

func writeFixtureBundle(t *testing.T, root string) (bundle, appex string) {
	t.Helper()
	bundle = filepath.Join(root, "MyGoZip.app")
	appex = filepath.Join(bundle, filepath.FromSlash(ExtensionRelativePath))
	for _, dir := range []string{filepath.Join(bundle, "Contents"), filepath.Join(appex, "Contents")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	for _, plist := range []string{filepath.Join(bundle, "Contents", "Info.plist"), filepath.Join(appex, "Contents", "Info.plist")} {
		if err := os.WriteFile(plist, []byte("fixture-info-plist"), 0o644); err != nil {
			t.Fatalf("write %s: %v", plist, err)
		}
	}
	return bundle, appex
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	root := canonicalTempDir(t)
	home := filepath.Join(root, "home")
	container := filepath.Join(home, "Library", "Group Containers", testGroup, "Library", "Preferences")
	if err := os.MkdirAll(container, 0o755); err != nil {
		t.Fatalf("mkdir container: %v", err)
	}
	bundle, appex := writeFixtureBundle(t, root)
	sys := newFakeSystem()
	sys.matches[0].Path = appex
	manifest := readGeneratedManifest(t)
	f := &fixture{
		t:        t,
		root:     root,
		home:     home,
		bundle:   bundle,
		appex:    appex,
		stateDir: filepath.Join(root, "state"),
		manifest: manifest,
		sys:      sys,
	}
	f.runner = &fakeRunner{sys: sys}
	f.sigs = &fakeSignatureReader{sys: sys}
	f.store = &fakeStore{sys: sys, appGroup: testGroup}
	f.adapter = f.newAdapter(t, f.bundle, f.manifest)
	return f
}

func (f *fixture) newAdapter(t *testing.T, bundlePath string, manifest []byte) *Adapter {
	t.Helper()
	adapter, err := New(Config{
		BundlePath:     bundlePath,
		AppGroup:       testGroup,
		ExpectedTeamID: testTeamID,
		Manifest:       manifest,
	}, Deps{Runner: f.runner, Signatures: f.sigs, Store: f.store, HomeDir: f.home})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return adapter
}

func (f *fixture) manager(t *testing.T) *integration.Manager {
	t.Helper()
	m, err := integration.New(f.adapter, integration.Options{StateDir: f.stateDir, AppVersion: "1.0.0"})
	if err != nil {
		t.Fatalf("integration.New: %v", err)
	}
	return m
}

func (f *fixture) commandKinds() []CommandKind {
	kinds := make([]CommandKind, 0, len(f.sys.commands))
	for _, cmd := range f.sys.commands {
		kinds = append(kinds, cmd.Kind)
	}
	return kinds
}

func (f *fixture) resetCommands() {
	f.sys.commands = nil
}

func countKind(kinds []CommandKind, want CommandKind) int {
	count := 0
	for _, kind := range kinds {
		if kind == want {
			count++
		}
	}
	return count
}

func confirmFor(t *testing.T, plan integration.Plan) integration.Confirmation {
	t.Helper()
	return integration.Confirmation{Explicit: true, PlanDigest: plan.Digest}
}

func containsReason(reasons []integration.Reason, code string) bool {
	for _, r := range reasons {
		if r.Code == code {
			return true
		}
	}
	return false
}
