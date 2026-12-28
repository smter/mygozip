package integrationmac

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// storeRunner is a fake fixed-command runner for the production defaults
// store. It never executes defaults or plutil; it maintains an in-memory key
// map and records every command.
type storeRunner struct {
	data       map[string]string
	commands   []Command
	plutilExit int
	plutilRaw  string
	errOn      map[CommandKind]error
}

func (r *storeRunner) Run(ctx context.Context, cmd Command) (CommandResult, error) {
	if err := ctx.Err(); err != nil {
		return CommandResult{}, err
	}
	if err := validateFixedCommand(cmd); err != nil {
		return CommandResult{}, err
	}
	r.commands = append(r.commands, cmd)
	if err := r.errOn[cmd.Kind]; err != nil {
		return CommandResult{}, err
	}
	switch cmd.Kind {
	case CmdPlutilJSON:
		if r.plutilExit != 0 {
			return CommandResult{ExitCode: r.plutilExit}, nil
		}
		if r.plutilRaw != "" {
			return CommandResult{Stdout: []byte(r.plutilRaw)}, nil
		}
		data, err := json.Marshal(r.data)
		if err != nil {
			return CommandResult{}, err
		}
		return CommandResult{Stdout: data}, nil
	case CmdDefaultsWrite:
		if r.data == nil {
			r.data = map[string]string{}
		}
		r.data[cmd.Args[2]] = cmd.Args[4]
		return CommandResult{}, nil
	case CmdDefaultsDelete:
		delete(r.data, cmd.Args[2])
		return CommandResult{}, nil
	default:
		return CommandResult{}, errors.New("storeRunner: unexpected command")
	}
}

func newStoreFixture(t *testing.T) (home, container, plist string) {
	t.Helper()
	home = canonicalTempDir(t)
	container = filepath.Join(home, "Library", "Group Containers", testGroup, "Library", "Preferences")
	if err := os.MkdirAll(container, 0o755); err != nil {
		t.Fatalf("mkdir container: %v", err)
	}
	plist = filepath.Join(container, testGroup+".plist")
	if err := os.WriteFile(plist, []byte("placeholder"), 0o600); err != nil {
		t.Fatalf("write plist placeholder: %v", err)
	}
	return home, container, plist
}

func TestDefaultsPolicyStoreUsesFullGroupContainerPath(t *testing.T) {
	ctx := context.Background()
	home, _, plist := newStoreFixture(t)
	runner := &storeRunner{data: map[string]string{}}
	store := newDefaultsPolicyStore(runner, home)
	state, err := store.ReadPolicy(ctx, testGroup)
	if err != nil || state.PolicyPresent || state.MarkerPresent {
		t.Fatalf("initial read = %+v %v", state, err)
	}
	runner.commands = nil
	policy := `{"v":1,"manifestVersion":"m","language":"en","legacyExtras":false,"commandIDs":["archive.open"]}`
	if err := store.WritePolicy(ctx, testGroup, policy); err != nil {
		t.Fatalf("WritePolicy: %v", err)
	}
	if len(runner.commands) != 2 {
		t.Fatalf("write commands = %v, want marker then policy", runner.commands)
	}
	if runner.commands[0].Kind != CmdDefaultsWrite || runner.commands[0].Args[2] != SelfMarkerDefaultsKey || runner.commands[0].Args[4] != SelfMarkerValue {
		t.Fatalf("first write = %+v, want self marker", runner.commands[0])
	}
	if runner.commands[1].Kind != CmdDefaultsWrite || runner.commands[1].Args[2] != PolicyDefaultsKey || runner.commands[1].Args[4] != policy {
		t.Fatalf("second write = %+v, want policy", runner.commands[1])
	}
	for _, cmd := range runner.commands {
		if cmd.Args[1] != plist {
			t.Fatalf("defaults target = %q, want %q", cmd.Args[1], plist)
		}
		if !strings.Contains(cmd.Args[1], "/Library/Group Containers/") || strings.HasPrefix(cmd.Args[1], filepath.Join(home, "Library", "Preferences")+"/") {
			t.Fatalf("defaults target is not the group container path: %q", cmd.Args[1])
		}
	}
	state, err = store.ReadPolicy(ctx, testGroup)
	if err != nil || !state.PolicyPresent || state.Policy != policy || !state.MarkerPresent || state.Marker != SelfMarkerValue {
		t.Fatalf("read after write = %+v %v", state, err)
	}
	runner.commands = nil
	if err := store.DeletePolicy(ctx, testGroup); err != nil {
		t.Fatalf("DeletePolicy: %v", err)
	}
	if len(runner.commands) != 2 || runner.commands[0].Args[2] != PolicyDefaultsKey || runner.commands[1].Args[2] != SelfMarkerDefaultsKey {
		t.Fatalf("delete commands = %+v, want policy then marker", runner.commands)
	}
	state, err = store.ReadPolicy(ctx, testGroup)
	if err != nil || state.PolicyPresent || state.MarkerPresent {
		t.Fatalf("read after delete = %+v %v", state, err)
	}
}

func TestDefaultsPolicyStoreMissingSymlinkAndUnsafeContainer(t *testing.T) {
	ctx := context.Background()
	// Container missing: read is absent, write refuses and runs nothing.
	home := canonicalTempDir(t)
	runner := &storeRunner{data: map[string]string{}}
	store := newDefaultsPolicyStore(runner, home)
	state, err := store.ReadPolicy(ctx, testGroup)
	if err != nil || state.PolicyPresent {
		t.Fatalf("missing container read = %+v %v", state, err)
	}
	err = store.WritePolicy(ctx, testGroup, "{}")
	if !errors.Is(err, ErrAppGroup) {
		t.Fatalf("missing container write error = %v, want ErrAppGroup", err)
	}
	if len(runner.commands) != 0 {
		t.Fatalf("missing container write ran commands: %v", runner.commands)
	}
	// Container dirs exist but plist does not: write is allowed, read absent.
	container := filepath.Join(home, "Library", "Group Containers", testGroup, "Library", "Preferences")
	if err := os.MkdirAll(container, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	store = newDefaultsPolicyStore(&storeRunner{data: map[string]string{}}, home)
	state, err = store.ReadPolicy(ctx, testGroup)
	if err != nil || state.PolicyPresent {
		t.Fatalf("absent plist read = %+v %v", state, err)
	}
	if err := store.WritePolicy(ctx, testGroup, "{}"); err != nil {
		t.Fatalf("write without plist: %v", err)
	}
	// Symlinked preferences plist is refused for read and write.
	plist := filepath.Join(container, testGroup+".plist")
	target := filepath.Join(home, "real.plist")
	if err := os.WriteFile(target, []byte("x"), 0o600); err != nil {
		t.Fatalf("write target: %v", err)
	}
	if err := os.Symlink(target, plist); err != nil {
		t.Fatalf("symlink plist: %v", err)
	}
	symRunner := &storeRunner{data: map[string]string{}}
	symStore := newDefaultsPolicyStore(symRunner, home)
	if _, err := symStore.ReadPolicy(ctx, testGroup); !errors.Is(err, ErrAppGroup) {
		t.Fatalf("symlink plist read error = %v, want ErrAppGroup", err)
	}
	if err := symStore.WritePolicy(ctx, testGroup, "{}"); !errors.Is(err, ErrAppGroup) {
		t.Fatalf("symlink plist write error = %v, want ErrAppGroup", err)
	}
	if len(symRunner.commands) != 0 {
		t.Fatalf("symlink plist ran commands: %v", symRunner.commands)
	}
	os.Remove(plist)
	// Symlinked group container directory is refused.
	alt := filepath.Join(home, "alt-container")
	if err := os.MkdirAll(filepath.Join(alt, "Library", "Preferences"), 0o755); err != nil {
		t.Fatalf("mkdir alt: %v", err)
	}
	groupDir := filepath.Join(home, "Library", "Group Containers", testGroup)
	if err := os.RemoveAll(groupDir); err != nil {
		t.Fatalf("remove group dir: %v", err)
	}
	if err := os.Symlink(alt, groupDir); err != nil {
		t.Fatalf("symlink group dir: %v", err)
	}
	symStore = newDefaultsPolicyStore(&storeRunner{data: map[string]string{}}, home)
	if _, err := symStore.ReadPolicy(ctx, testGroup); !errors.Is(err, ErrAppGroup) {
		t.Fatalf("symlink container read error = %v, want ErrAppGroup", err)
	}
}

func TestDefaultsPolicyStoreRejectsMalformedPreferences(t *testing.T) {
	ctx := context.Background()
	bad := []string{
		"not json",
		`[]`,
		`{"policy":42}`,
		`{"policy":"x","mygozip.integration.self":7}`,
		`{"policy":"x"} trailing`,
	}
	for i, raw := range bad {
		home, _, _ := newStoreFixture(t)
		runner := &storeRunner{data: map[string]string{}, plutilRaw: raw}
		store := newDefaultsPolicyStore(runner, home)
		if _, err := store.ReadPolicy(ctx, testGroup); !errors.Is(err, ErrPolicyState) {
			t.Fatalf("bad preferences %d error = %v, want ErrPolicyState", i, err)
		}
	}
	// Unknown extra keys are ignored; our two keys are still read.
	home, _, _ := newStoreFixture(t)
	runner := &storeRunner{data: map[string]string{}, plutilRaw: `{"other":true,"policy":"p","mygozip.integration.self":"com.mygozip.app"}`}
	store := newDefaultsPolicyStore(runner, home)
	state, err := store.ReadPolicy(ctx, testGroup)
	if err != nil || state.Policy != "p" || state.Marker != SelfMarkerValue {
		t.Fatalf("extra-key read = %+v %v", state, err)
	}
	// Non-zero plutil exit is a policy-state error, not an absent policy.
	home2, _, _ := newStoreFixture(t)
	runner2 := &storeRunner{data: map[string]string{}, plutilExit: 1}
	if _, err := newDefaultsPolicyStore(runner2, home2).ReadPolicy(ctx, testGroup); !errors.Is(err, ErrPolicyState) {
		t.Fatalf("plutil failure error = %v, want ErrPolicyState", err)
	}
}

func TestContainerPreferencesPathRejectsUnsafeValues(t *testing.T) {
	home := canonicalTempDir(t)
	for _, group := range []string{"", "../x", "a/b", "a b", ".hidden", ".."} {
		if _, err := containerPreferencesPath(home, group); err == nil {
			t.Fatalf("unsafe group %q accepted", group)
		}
	}
	path, err := containerPreferencesPath(home, testGroup)
	if err != nil {
		t.Fatalf("valid group: %v", err)
	}
	if path != filepath.Join(home, "Library", "Group Containers", testGroup, "Library", "Preferences", testGroup+".plist") {
		t.Fatalf("path = %q", path)
	}
}

// codesignRunner is a fake fixed-command runner for the codesign reader.
type codesignRunner struct {
	results  map[CommandKind]CommandResult
	errs     map[CommandKind]error
	commands []Command
}

func (r *codesignRunner) Run(ctx context.Context, cmd Command) (CommandResult, error) {
	if err := ctx.Err(); err != nil {
		return CommandResult{}, err
	}
	if err := validateFixedCommand(cmd); err != nil {
		return CommandResult{}, err
	}
	r.commands = append(r.commands, cmd)
	if err := r.errs[cmd.Kind]; err != nil {
		return CommandResult{}, err
	}
	return r.results[cmd.Kind], nil
}

const trustedDisplay = "Executable=/Applications/MyGoZip.app/Contents/MacOS/MyGoZip\n" +
	"Identifier=com.mygozip.app\n" +
	"CodeDirectory v=20400 size=470 flags=0x10000(runtime) hashes=4+7 location=embedded\n" +
	"Signature size=4710\n" +
	"Authority=Developer ID Application: MyGoZip Test (ABCDE12345)\n" +
	"Authority=Developer ID Certification Authority\n" +
	"TeamIdentifier=ABCDE12345\n"

const adhocDisplay = "Executable=/x/MyGoZipFinder.appex/Contents/MacOS/MyGoZipFinder\n" +
	"Identifier=com.mygozip.app.finder\n" +
	"CodeDirectory v=20400 size=847 flags=0x2(adhoc) hashes=16+7 location=embedded\n" +
	"Signature=adhoc\n" +
	"TeamIdentifier=not set\n"

const entitlementsXML = `<?xml version="1.0" encoding="UTF-8"?><!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "https://www.apple.com/DTDs/PropertyList-1.0.dtd"><plist version="1.0"><dict><key>com.apple.security.app-sandbox</key><true/><key>com.apple.security.application-groups</key><array><string>ABCDE12345.com.mygozip.app.shared</string></array><key>com.apple.security.files.user-selected.read-only</key><true/></dict></plist>`

func TestCodesignReaderParsesTrustedAdhocAndEntitlements(t *testing.T) {
	ctx := context.Background()
	bundle := filepath.Join(canonicalTempDir(t), "MyGoZip.app")
	runner := &codesignRunner{results: map[CommandKind]CommandResult{
		CmdCodesignVerify:       {ExitCode: 0},
		CmdCodesignDisplay:      {Stderr: []byte(trustedDisplay)},
		CmdCodesignEntitlements: {Stdout: []byte(entitlementsXML)},
	}}
	reader := newCodesignReader(runner)
	info, err := reader.Read(ctx, bundle)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if info.Identifier != AppBundleIdentifier || info.TeamID != testTeamID || info.AdHoc {
		t.Fatalf("info = %+v", info)
	}
	if len(info.Authorities) != 2 || !hasDeveloperIDAuthority(info.Authorities) {
		t.Fatalf("authorities = %+v", info.Authorities)
	}
	if !info.Sandbox || len(info.AppGroups) != 1 || info.AppGroups[0] != testGroup {
		t.Fatalf("entitlements = %+v", info)
	}
	// Fixed command shapes.
	if len(runner.commands) != 3 {
		t.Fatalf("commands = %+v", runner.commands)
	}
	if runner.commands[0].Kind != CmdCodesignVerify || strings.Join(runner.commands[0].Args, "|") != "--verify|--strict|"+bundle {
		t.Fatalf("verify command = %+v", runner.commands[0])
	}
	if runner.commands[1].Kind != CmdCodesignDisplay || strings.Join(runner.commands[1].Args, "|") != "-dv|--verbose=4|"+bundle {
		t.Fatalf("display command = %+v", runner.commands[1])
	}
	if runner.commands[2].Kind != CmdCodesignEntitlements || strings.Join(runner.commands[2].Args, "|") != "-d|--entitlements|-|--xml|"+bundle {
		t.Fatalf("entitlements command = %+v", runner.commands[2])
	}
	// Ad-hoc output: no Team, adhoc flag parsed.
	runner.results[CmdCodesignDisplay] = CommandResult{Stderr: []byte(adhocDisplay)}
	info, err = reader.Read(ctx, bundle)
	if err != nil {
		t.Fatalf("adhoc Read: %v", err)
	}
	if !info.AdHoc || info.TeamID != "" {
		t.Fatalf("adhoc info = %+v", info)
	}
	// No signature entitlements: empty stdout means none.
	runner.results[CmdCodesignEntitlements] = CommandResult{}
	info, err = reader.Read(ctx, bundle)
	if err != nil || info.AppGroups != nil || info.Sandbox {
		t.Fatalf("empty entitlements = %+v %v", info, err)
	}
}

func TestCodesignReaderRejectsUntrustedOrMalformed(t *testing.T) {
	ctx := context.Background()
	bundle := filepath.Join(canonicalTempDir(t), "MyGoZip.app")
	base := func() *codesignRunner {
		return &codesignRunner{results: map[CommandKind]CommandResult{
			CmdCodesignVerify:       {ExitCode: 0},
			CmdCodesignDisplay:      {Stderr: []byte(trustedDisplay)},
			CmdCodesignEntitlements: {Stdout: []byte(entitlementsXML)},
		}}
	}
	r := base()
	r.results[CmdCodesignVerify] = CommandResult{ExitCode: 1}
	if _, err := newCodesignReader(r).Read(ctx, bundle); err == nil {
		t.Fatalf("failed verification accepted")
	}
	r = base()
	r.results[CmdCodesignDisplay] = CommandResult{Stderr: []byte("Identifier=com.mygozip.app\nTeamIdentifier=ABCDE12345\n")}
	if _, err := newCodesignReader(r).Read(ctx, bundle); err != nil {
		t.Fatalf("minimal display rejected: %v", err)
	}
	r = base()
	r.results[CmdCodesignDisplay] = CommandResult{Stderr: []byte("Identifier=com.mygozip.app\n")}
	if _, err := newCodesignReader(r).Read(ctx, bundle); !errors.Is(err, ErrMalformedResult) {
		t.Fatalf("missing team error = %v, want ErrMalformedResult", err)
	}
	r = base()
	r.results[CmdCodesignDisplay] = CommandResult{Stderr: []byte("Identifier=com.mygozip.app\nTeamIdentifier=ABCDE12345\nTeamIdentifier=ZZZZZZZZZZ\n")}
	if _, err := newCodesignReader(r).Read(ctx, bundle); !errors.Is(err, ErrMalformedResult) {
		t.Fatalf("conflicting team error = %v, want ErrMalformedResult", err)
	}
	r = base()
	r.results[CmdCodesignEntitlements] = CommandResult{Stdout: []byte("<plist><dict><key>a</key></dict></plist>")}
	if _, err := newCodesignReader(r).Read(ctx, bundle); !errors.Is(err, ErrMalformedResult) {
		t.Fatalf("malformed entitlements error = %v, want ErrMalformedResult", err)
	}
	r = base()
	r.results[CmdCodesignEntitlements] = CommandResult{Stdout: []byte(`<plist><dict><key>com.apple.security.application-groups</key><string>nope</string></dict></plist>`)}
	if _, err := newCodesignReader(r).Read(ctx, bundle); !errors.Is(err, ErrMalformedResult) {
		t.Fatalf("wrong-type entitlement error = %v, want ErrMalformedResult", err)
	}
	r = base()
	r.results[CmdCodesignEntitlements] = CommandResult{Stdout: []byte(`<plist><dict><key>a</key><string>1</string><key>a</key><string>2</string></dict></plist>`)}
	if _, err := newCodesignReader(r).Read(ctx, bundle); !errors.Is(err, ErrMalformedResult) {
		t.Fatalf("duplicate entitlement key error = %v, want ErrMalformedResult", err)
	}
	r = base()
	r.errs = map[CommandKind]error{CmdCodesignDisplay: errors.New("runner down")}
	if _, err := newCodesignReader(r).Read(ctx, bundle); !errors.Is(err, ErrFixedCommand) {
		t.Fatalf("runner error = %v, want ErrFixedCommand", err)
	}
	r = base()
	r.results[CmdCodesignDisplay] = CommandResult{Stdout: []byte(trustedDisplay)}
	if _, err := newCodesignReader(r).Read(ctx, bundle); err != nil {
		t.Fatalf("stdout display rejected: %v", err)
	}
}

func TestInfoPlistJSONRejectsMalformed(t *testing.T) {
	for i, raw := range []string{"", "{", `{"CFBundleIdentifier":42}`, `{"CFBundleIdentifier":"x"} trailing`} {
		if _, err := parseInfoPlistJSON([]byte(raw)); err == nil {
			t.Fatalf("malformed Info.plist JSON %d accepted", i)
		}
	}
	plist, err := parseInfoPlistJSON([]byte(`{"CFBundleIdentifier":"com.mygozip.app","CFBundleDocumentTypes":[{"CFBundleTypeRole":"Viewer","LSHandlerRank":"Alternate","LSItemContentTypes":["public.zip-archive"]}]}`))
	if err != nil || plist.BundleIdentifier != AppBundleIdentifier || len(plist.DocumentTypes) != 1 {
		t.Fatalf("valid Info.plist JSON = %+v %v", plist, err)
	}
}
