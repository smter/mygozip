package integrationmac

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"mygozip/internal/integration"
)

func TestManifestVersionIsRecomputedFromGeneratedBytes(t *testing.T) {
	manifest := readGeneratedManifest(t)
	version, err := parseGeneratedManifest(manifest)
	if err != nil {
		t.Fatalf("parseGeneratedManifest: %v", err)
	}
	if !manifestVersionPattern.MatchString(version) {
		t.Fatalf("manifest version %q is not sha256:<64 hex>", version)
	}
	// Independent recomputation from the raw wrapper bytes.
	var wrapper struct {
		ManifestVersion string          `json:"manifestVersion"`
		Payload         json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal(manifest, &wrapper); err != nil {
		t.Fatalf("unmarshal wrapper: %v", err)
	}
	sum := sha256.Sum256(wrapper.Payload)
	want := "sha256:" + hex.EncodeToString(sum[:])
	if version != want || wrapper.ManifestVersion != want {
		t.Fatalf("version=%q wrapper=%q recomputed=%q", version, wrapper.ManifestVersion, want)
	}
	// The generated Swift table and associations file carry the same version.
	for _, name := range []string{"ShellCommands.generated.swift", "associations.json"} {
		data, err := os.ReadFile(filepath.Join("..", "..", "native", "shell", "generated", name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if !strings.Contains(string(data), version) {
			t.Fatalf("%s does not contain the generated manifest version", name)
		}
	}
}

func TestManifestRejectsTamperedOrMissingBytes(t *testing.T) {
	manifest := readGeneratedManifest(t)
	if _, err := parseGeneratedManifest(nil); !errors.Is(err, ErrManifest) {
		t.Fatalf("nil manifest error = %v", err)
	}
	var wrapper struct {
		Schema          string          `json:"schema"`
		V               int             `json:"v"`
		ManifestVersion string          `json:"manifestVersion"`
		Payload         json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal(manifest, &wrapper); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	// Wrong wrapper version literal.
	tampered := strings.Replace(string(manifest), wrapper.ManifestVersion, "sha256:"+strings.Repeat("0", 64), 1)
	if _, err := parseGeneratedManifest([]byte(tampered)); !errors.Is(err, ErrManifest) {
		t.Fatalf("tampered version error = %v, want ErrManifest", err)
	}
	// Payload byte changed without changing the wrapper version.
	payloadChanged := strings.Replace(string(wrapper.Payload), "Open and test", "Open and test!", 1)
	if payloadChanged == string(wrapper.Payload) {
		t.Fatalf("test precondition: label text not found in payload")
	}
	wrongPayload := "{\"schema\":\"mygozip.shell-manifest\",\"v\":1,\"manifestVersion\":\"" + wrapper.ManifestVersion + "\",\"payload\":" + payloadChanged + "}"
	if _, err := parseGeneratedManifest([]byte(wrongPayload)); !errors.Is(err, ErrManifest) {
		t.Fatalf("changed payload error = %v, want ErrManifest", err)
	}
	// A future metadata change with a recomputed version is accepted, so no
	// stale literal in this package can pin the old version.
	sum := sha256.Sum256([]byte(payloadChanged))
	newVersion := "sha256:" + hex.EncodeToString(sum[:])
	future := "{\"schema\":\"mygozip.shell-manifest\",\"v\":1,\"manifestVersion\":\"" + newVersion + "\",\"payload\":" + payloadChanged + "}"
	got, err := parseGeneratedManifest([]byte(future))
	if err != nil || got != newVersion {
		t.Fatalf("future manifest: got %q err %v, want %q", got, err, newVersion)
	}
	f := newFixture(t)
	adapter := f.newAdapter(t, f.bundle, []byte(future))
	info, err := adapter.Info(context.Background())
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	if info.ManifestVersion != newVersion {
		t.Fatalf("Info.ManifestVersion = %q, want recomputed %q", info.ManifestVersion, newVersion)
	}
	if _, err := New(Config{BundlePath: f.bundle, AppGroup: testGroup, ExpectedTeamID: testTeamID, Manifest: []byte("{\"schema\":\"mygozip.shell-manifest\",\"v\":2,\"manifestVersion\":\"" + newVersion + "\",\"payload\":" + payloadChanged + "}")}, Deps{Runner: f.runner, Signatures: f.sigs, Store: f.store, HomeDir: f.home}); !errors.Is(err, ErrManifest) {
		t.Fatalf("unsupported wrapper version error = %v, want ErrManifest", err)
	}
}

func TestInfoReportsComponentsAndHonestNotes(t *testing.T) {
	f := newFixture(t)
	info, err := f.adapter.Info(context.Background())
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	if info.Platform != Platform {
		t.Fatalf("Platform = %q", info.Platform)
	}
	wantVersion, _ := parseGeneratedManifest(f.manifest)
	if info.ManifestVersion != wantVersion {
		t.Fatalf("ManifestVersion = %q, want %q", info.ManifestVersion, wantVersion)
	}
	ow := info.OpenWith
	if !ow.Supported || !ow.ReadOnly || !ow.Present || ow.Mode != ModeOpenWithStaticAlternate {
		t.Fatalf("OpenWith info = %+v", ow)
	}
	if !containsReason(ow.Notes, ReasonStaticOpenWith) || !containsReason(ow.Notes, ReasonDefaultHandlerUntouched) {
		t.Fatalf("OpenWith notes = %+v", ow.Notes)
	}
	cm := info.ContextMenu
	if !cm.Supported || cm.Blocked != nil || cm.Mode != ModeFinderSync {
		t.Fatalf("ContextMenu info = %+v", cm)
	}
	for _, code := range []string{ReasonFinderSyncLoadingUnknown, ReasonFinderSyncFileProviderLimit, ReasonCleanupExplicitEntry, ReasonNoFullDiskAccess, ReasonPolicyVisibilityUnverified, ReasonMacOSVersionUnverified} {
		if !containsReason(cm.Notes, code) {
			t.Fatalf("ContextMenu notes missing %s: %+v", code, cm.Notes)
		}
	}
	if containsReason(ow.Notes, ReasonUnsupportedPlatform) || containsReason(cm.Notes, ReasonUnsupportedPlatform) {
		t.Fatalf("darwin fixture reported unsupported")
	}
}

func TestInfoBlockedReasonsAndCompileSuppressed(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(f *fixture)
		want   string
	}{
		{"missing expected team", func(f *fixture) { f.adapter.cfg.ExpectedTeamID = "" }, ReasonTrustedSigningMissing},
		{"adhoc appex", func(f *fixture) { f.sys.appexSig.AdHoc = true }, ReasonTrustedSigningMissing},
		{"team mismatch", func(f *fixture) { f.sys.appSig.TeamID = "ZZZZZZZZZZ" }, ReasonTrustedSigningMissing},
		{"no developer id authority", func(f *fixture) { f.sys.appexSig.Authorities = []string{"Apple Development: Test"} }, ReasonTrustedSigningMissing},
		{"signature reader error", func(f *fixture) { f.sys.appSigErr = errors.New("no signature") }, ReasonTrustedSigningMissing},
		{"missing app group", func(f *fixture) { f.adapter.cfg.AppGroup = "" }, ReasonAppGroupMissing},
		{"group dot style app group", func(f *fixture) { f.adapter.cfg.AppGroup = "group.com.mygozip.app" }, ReasonAppGroupFormat},
		{"fixture app group", func(f *fixture) { f.adapter.cfg.AppGroup = "group.com.mygozip.app.fixture-unverified" }, ReasonAppGroupFormat},
		{"placeholder app group", func(f *fixture) { f.adapter.cfg.AppGroup = testTeamID + ".placeholder" }, ReasonAppGroupFormat},
		{"wrong team prefix", func(f *fixture) { f.adapter.cfg.AppGroup = "ZZZZZZZZZZ.com.mygozip.app" }, ReasonAppGroupFormat},
		{"appex missing group entitlement", func(f *fixture) { f.sys.appexSig.AppGroups = nil }, ReasonAppGroupUnauthorized},
		{"app missing group entitlement", func(f *fixture) { f.sys.appSig.AppGroups = nil }, ReasonAppGroupUnauthorized},
		{"appex not sandboxed", func(f *fixture) { f.sys.appexSig.Sandbox = false }, ReasonAppGroupUnauthorized},
		{"app group container missing", func(f *fixture) { _ = os.RemoveAll(filepath.Join(f.home, "Library", "Group Containers", testGroup)) }, ReasonAppGroupContainerMissing},
		{"app group container symlink", func(f *fixture) {
			groupDir := filepath.Join(f.home, "Library", "Group Containers", testGroup)
			alt := filepath.Join(f.root, "alt-container")
			_ = os.MkdirAll(filepath.Join(alt, "Library", "Preferences"), 0o755)
			_ = os.RemoveAll(groupDir)
			_ = os.Symlink(alt, groupDir)
		}, ReasonAppGroupContainerUnsafe},
		{"appex missing", func(f *fixture) { _ = os.RemoveAll(f.appex) }, ReasonAppexInvalid},
		{"appex wrong identifier", func(f *fixture) { f.sys.extBundleID = "com.mygozip.app.other" }, ReasonAppexInvalid},
		{"finder sync extension point wrong", func(f *fixture) { f.sys.extPoint = "com.apple.share-services" }, ReasonFinderSyncSDKUnavailable},
		{"finder sync principal wrong", func(f *fixture) { f.sys.extPrincipal = "Other.Extension" }, ReasonFinderSyncSDKUnavailable},
		{"foreign app bundle identifier", func(f *fixture) { f.sys.appBundleID = "com.other.app" }, ReasonSelfBundleUnsafe},
		{"no pluginkit matches", func(f *fixture) { f.sys.matches = nil }, ReasonExtensionNotRegistered},
		{"foreign registered path", func(f *fixture) {
			f.sys.matches[0].Path = "/Applications/Other.app/Contents/PlugIns/MyGoZipFinder.appex"
		}, ReasonExtensionIdentityConflict},
		{"duplicate registered matches", func(f *fixture) { f.sys.matches = append(f.sys.matches, f.sys.matches[0]) }, ReasonExtensionIdentityConflict},
		{"malformed pluginkit output", func(f *fixture) { raw := "garbage\n"; f.sys.pluginkitRaw = &raw }, ReasonObservationFailed},
		{"plutil info failure", func(f *fixture) { f.sys.plutilExit = 1 }, ReasonSelfBundleUnsafe},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			tc.mutate(f)
			info, err := f.adapter.Info(context.Background())
			if err != nil {
				t.Fatalf("Info: %v", err)
			}
			if info.ContextMenu.Blocked == nil {
				t.Fatalf("ContextMenu.Blocked = nil, want %s", tc.want)
			}
			if info.ContextMenu.Blocked.Code != tc.want {
				t.Fatalf("Blocked.Code = %q, want %q (%s)", info.ContextMenu.Blocked.Code, tc.want, info.ContextMenu.Blocked.Message)
			}
			if info.ContextMenu.Blocked.Message == "" {
				t.Fatalf("Blocked.Message is empty")
			}
			if !info.ContextMenu.Supported {
				t.Fatalf("blocked component must stay supported")
			}
			items, err := f.adapter.Compile(context.Background(), integration.Desired{ContextMenu: true})
			if err != nil {
				t.Fatalf("Compile: %v", err)
			}
			if len(items) != 0 {
				t.Fatalf("Compile returned %d items while blocked", len(items))
			}
		})
	}
}

func TestInfoRejectsSymlinkedBundleAndInfoPlist(t *testing.T) {
	t.Run("symlinked info plist", func(t *testing.T) {
		f := newFixture(t)
		plist := filepath.Join(f.bundle, "Contents", "Info.plist")
		real := filepath.Join(f.root, "real-info.plist")
		if err := os.Rename(plist, real); err != nil {
			t.Fatalf("rename: %v", err)
		}
		if err := os.Symlink(real, plist); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		info, err := f.adapter.Info(context.Background())
		if err != nil {
			t.Fatalf("Info: %v", err)
		}
		if info.ContextMenu.Blocked == nil || info.ContextMenu.Blocked.Code != ReasonSelfBundleUnsafe {
			t.Fatalf("Blocked = %+v, want selfBundleUnsafe", info.ContextMenu.Blocked)
		}
		if info.OpenWith.Present {
			t.Fatalf("OpenWith.Present = true for a symlinked Info.plist")
		}
	})
	t.Run("symlinked bundle path", func(t *testing.T) {
		f := newFixture(t)
		link := filepath.Join(f.root, "Symlink.app")
		if err := os.Symlink(f.bundle, link); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		adapter := f.newAdapter(t, link, f.manifest)
		info, err := adapter.Info(context.Background())
		if err != nil {
			t.Fatalf("Info: %v", err)
		}
		if info.ContextMenu.Blocked == nil || info.ContextMenu.Blocked.Code != ReasonSelfBundleUnsafe {
			t.Fatalf("Blocked = %+v, want selfBundleUnsafe", info.ContextMenu.Blocked)
		}
	})
	t.Run("non clean bundle path rejected by New", func(t *testing.T) {
		f := newFixture(t)
		bad := f.root + "/x.app/../MyGoZip.app"
		_, err := New(Config{BundlePath: bad, AppGroup: testGroup, ExpectedTeamID: testTeamID, Manifest: f.manifest}, Deps{Runner: f.runner, Signatures: f.sigs, Store: f.store, HomeDir: f.home})
		if !errors.Is(err, ErrInvalidConfig) {
			t.Fatalf("New error = %v, want ErrInvalidConfig", err)
		}
	})
}

func TestInspectReportsOnlyProvablySelfItems(t *testing.T) {
	ctx := context.Background()
	validPolicy, err := integration.MarshalPolicy(integration.Policy{Version: 1, ManifestVersion: "sha256:" + strings.Repeat("a", 64), Language: integration.LanguageEnglish, LegacyExtras: false, CommandIDs: integration.DefaultPolicyCommandIDs()})
	if err != nil {
		t.Fatalf("MarshalPolicy: %v", err)
	}
	f := newFixture(t)
	snap, err := f.adapter.Inspect(ctx)
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if len(snap.Items) != 0 {
		t.Fatalf("initial Inspect items = %+v, want none (registered but ignored extension is not enabled)", snap.Items)
	}
	// Policy present (owned-looking marker) but election still ignore: only policy.
	f.sys.policy = PolicyState{Policy: string(validPolicy), PolicyPresent: true, Marker: SelfMarkerValue, MarkerPresent: true}
	snap, err = f.adapter.Inspect(ctx)
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if len(snap.Items) != 1 || snap.Items[0].ID != integration.ItemID(PolicyItemID) || snap.Items[0].Value != string(validPolicy) {
		t.Fatalf("policy-only Inspect = %+v", snap.Items)
	}
	// Election use at the canonical self path adds the election item.
	f.sys.matches[0].Election = electionUse
	snap, err = f.adapter.Inspect(ctx)
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if len(snap.Items) != 2 {
		t.Fatalf("enabled Inspect = %+v, want policy+election", snap.Items)
	}
	if _, ok := findItem(snap.Items, integration.ComponentContextMenu, integration.ItemID(ElectionItemID)); !ok {
		t.Fatalf("election item missing")
	}
	// Every non-use election prefix is reported as absent.
	for _, election := range []electionState{electionDefault, electionIgnore, electionDebugger, electionSuperseded, electionUnknown, electionHidden} {
		f.sys.matches[0].Election = election
		snap, err = f.adapter.Inspect(ctx)
		if err != nil {
			t.Fatalf("Inspect(%s): %v", election, err)
		}
		if _, ok := findItem(snap.Items, integration.ComponentContextMenu, integration.ItemID(ElectionItemID)); ok {
			t.Fatalf("election %q reported as enabled", election)
		}
	}
	// Foreign path or duplicate matches never count as the self extension.
	f.sys.matches[0].Election = electionUse
	f.sys.matches[0].Path = "/Applications/Other.app/Contents/PlugIns/MyGoZipFinder.appex"
	snap, err = f.adapter.Inspect(ctx)
	if err != nil {
		t.Fatalf("Inspect foreign: %v", err)
	}
	if _, ok := findItem(snap.Items, integration.ComponentContextMenu, integration.ItemID(ElectionItemID)); ok {
		t.Fatalf("foreign extension path reported as self election")
	}
	f.sys.matches[0].Path = f.appex
	f.sys.matches = append(f.sys.matches, f.sys.matches[0])
	snap, err = f.adapter.Inspect(ctx)
	if err != nil {
		t.Fatalf("Inspect duplicate: %v", err)
	}
	if _, ok := findItem(snap.Items, integration.ComponentContextMenu, integration.ItemID(ElectionItemID)); ok {
		t.Fatalf("duplicate extension matches reported as self election")
	}
	f.sys.matches = f.sys.matches[:1]
	// Untrusted/ad-hoc signature: neither policy nor election is provably ours.
	f.sys.appexSig.AdHoc = true
	reads := f.store.reads
	snap, err = f.adapter.Inspect(ctx)
	if err != nil {
		t.Fatalf("Inspect adhoc: %v", err)
	}
	if len(snap.Items) != 0 {
		t.Fatalf("adhoc Inspect items = %+v, want none", snap.Items)
	}
	if f.store.reads != reads {
		t.Fatalf("policy store was read without trusted signing/App Group authorization")
	}
	f.sys.appexSig.AdHoc = false
	// Fixture or group.-style App Group IDs never authorize a policy read.
	for _, group := range []string{"group.com.mygozip.app", "group.com.mygozip.app.fixture-unverified", "ZZZZZZZZZZ.com.mygozip.app"} {
		f.adapter.cfg.AppGroup = group
		reads := f.store.reads
		snap, err = f.adapter.Inspect(ctx)
		if err != nil {
			t.Fatalf("Inspect(%s): %v", group, err)
		}
		if _, ok := findItem(snap.Items, integration.ComponentContextMenu, integration.ItemID(PolicyItemID)); ok {
			t.Fatalf("App Group %q produced a policy item %+v", group, snap.Items)
		}
		if f.store.reads != reads {
			t.Fatalf("App Group %q was read by the store", group)
		}
	}
	f.adapter.cfg.AppGroup = testGroup
	// A policy value without the self marker is still reported (the core must
	// see it as an unowned/drifted item and preserve it).
	f.sys.matches[0].Election = electionIgnore
	f.sys.policy = PolicyState{Policy: string(validPolicy), PolicyPresent: true}
	snap, err = f.adapter.Inspect(ctx)
	if err != nil {
		t.Fatalf("Inspect unmarked: %v", err)
	}
	if len(snap.Items) != 1 || snap.Items[0].ID != integration.ItemID(PolicyItemID) {
		t.Fatalf("unmarked policy Inspect = %+v", snap.Items)
	}
	// Marker without policy reports nothing.
	f.sys.policy = PolicyState{Marker: SelfMarkerValue, MarkerPresent: true}
	snap, err = f.adapter.Inspect(ctx)
	if err != nil {
		t.Fatalf("Inspect marker-only: %v", err)
	}
	if len(snap.Items) != 0 {
		t.Fatalf("marker-only Inspect items = %+v", snap.Items)
	}
	// PlugInKit parse/runner failure is a hard observation error, not "off".
	raw := "not a plugin line\n"
	f.sys.pluginkitRaw = &raw
	if _, err := f.adapter.Inspect(ctx); !errors.Is(err, ErrObservation) {
		t.Fatalf("Inspect malformed pluginkit error = %v, want ErrObservation", err)
	}
	f.sys.pluginkitRaw = nil
	// Unreadable own Info.plist is a hard observation error as well.
	f.sys.plutilExit = 1
	if _, err := f.adapter.Inspect(ctx); !errors.Is(err, ErrObservation) {
		t.Fatalf("Inspect plutil failure error = %v, want ErrObservation", err)
	}
	f.sys.plutilExit = 0
	// Store read failure is a hard observation error (only when authorized).
	f.store.readErr = errors.New("store down")
	if _, err := f.adapter.Inspect(ctx); !errors.Is(err, ErrObservation) {
		t.Fatalf("Inspect store failure error = %v, want ErrObservation", err)
	}
	f.store.readErr = nil
}

func TestCompileOnlyContextMenuWithCanonicalPolicy(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	items, err := f.adapter.Compile(ctx, integration.Desired{OpenWith: true})
	if err != nil || len(items) != 0 {
		t.Fatalf("Compile(openWith only) = %+v, %v; want none", items, err)
	}
	items, err = f.adapter.Compile(ctx, integration.Desired{ContextMenu: true})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("Compile items = %+v, want policy+election", items)
	}
	policyItem, ok := findItem(items, integration.ComponentContextMenu, integration.ItemID(PolicyItemID))
	if !ok {
		t.Fatalf("policy item missing")
	}
	electionItem, ok := findItem(items, integration.ComponentContextMenu, integration.ItemID(ElectionItemID))
	if !ok || electionItem.Value != ElectionUse {
		t.Fatalf("election item = %+v", electionItem)
	}
	parsed, err := integration.ParsePolicy([]byte(policyItem.Value))
	if err != nil {
		t.Fatalf("policy item is not valid policy: %v", err)
	}
	wantVersion, _ := parseGeneratedManifest(f.manifest)
	wantPolicy, err := integration.ResolvePolicy(integration.Desired{ContextMenu: true}, wantVersion)
	if err != nil {
		t.Fatalf("ResolvePolicy: %v", err)
	}
	wantBytes, _ := integration.MarshalPolicy(wantPolicy)
	if policyItem.Value != string(wantBytes) {
		t.Fatalf("policy item is not the canonical ResolvePolicy output")
	}
	if parsed.ManifestVersion != wantVersion || len(parsed.CommandIDs) != 17 || parsed.Language != integration.LanguageEnglish || parsed.LegacyExtras {
		t.Fatalf("default policy = %+v", parsed)
	}
	// Explicit command group, language, and legacy extras.
	desired := integration.Desired{ContextMenu: true, CommandIDs: []string{"archive.open", "archive.openWith"}, LegacyExtras: true, Language: integration.LanguageChineseSimplified}
	items, err = f.adapter.Compile(ctx, desired)
	if err != nil || len(items) != 2 {
		t.Fatalf("Compile explicit = %+v, %v", items, err)
	}
	policyItem, _ = findItem(items, integration.ComponentContextMenu, integration.ItemID(PolicyItemID))
	parsed, err = integration.ParsePolicy([]byte(policyItem.Value))
	if err != nil {
		t.Fatalf("ParsePolicy explicit: %v", err)
	}
	if parsed.Language != integration.LanguageChineseSimplified || !parsed.LegacyExtras || strings.Join(parsed.CommandIDs, ",") != "archive.open,archive.openWith" {
		t.Fatalf("explicit policy = %+v", parsed)
	}
	// All commands with legacy extras resolve to 20 IDs.
	items, err = f.adapter.Compile(ctx, integration.Desired{ContextMenu: true, LegacyExtras: true})
	if err != nil || len(items) != 2 {
		t.Fatalf("Compile legacy = %+v, %v", items, err)
	}
	policyItem, _ = findItem(items, integration.ComponentContextMenu, integration.ItemID(PolicyItemID))
	parsed, _ = integration.ParsePolicy([]byte(policyItem.Value))
	if len(parsed.CommandIDs) != 20 {
		t.Fatalf("legacy policy has %d commands, want 20", len(parsed.CommandIDs))
	}
}

func TestUnsupportedPlatformFallback(t *testing.T) {
	f := newFixture(t)
	f.adapter.platform = false
	info, err := f.adapter.Info(context.Background())
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	if info.OpenWith.Supported || info.ContextMenu.Supported {
		t.Fatalf("fallback components must be unsupported: %+v", info)
	}
	if !containsReason(info.ContextMenu.Notes, ReasonUnsupportedPlatform) {
		t.Fatalf("fallback notes = %+v", info.ContextMenu.Notes)
	}
	snap, err := f.adapter.Inspect(context.Background())
	if err != nil || len(snap.Items) != 0 {
		t.Fatalf("fallback Inspect = %+v, %v", snap, err)
	}
	items, err := f.adapter.Compile(context.Background(), integration.Desired{ContextMenu: true})
	if err != nil || len(items) != 0 {
		t.Fatalf("fallback Compile = %+v, %v", items, err)
	}
	err = f.adapter.Mutate(context.Background(), integration.Mutation{Op: integration.MutationCreate, Item: integration.Item{Component: integration.ComponentContextMenu, ID: integration.ItemID(PolicyItemID), Value: "{}"}})
	if !errors.Is(err, ErrUnsupportedPlatform) {
		t.Fatalf("fallback Mutate error = %v, want ErrUnsupportedPlatform", err)
	}
}

func TestFixedCommandAllowlist(t *testing.T) {
	f := newFixture(t)
	app := f.bundle
	appex := f.appex
	plist := filepath.Join(f.home, "Library", "Group Containers", testGroup, "Library", "Preferences", testGroup+".plist")
	infoPlist := filepath.Join(app, "Contents", "Info.plist")
	valid := []Command{
		pluginkitMatchCommand(),
		pluginkitElectCommand(true),
		pluginkitElectCommand(false),
		pluginkitRemoveCommand(appex),
		lsregisterUnregisterCommand(app),
		codesignVerifyCommand(app),
		codesignDisplayCommand(appex),
		codesignEntitlementsCommand(app),
		plutilJSONCommand(infoPlist),
		plutilJSONCommand(plist),
		defaultsWriteCommand(plist, SelfMarkerDefaultsKey, SelfMarkerValue),
		defaultsWriteCommand(plist, PolicyDefaultsKey, `{"v":1}`),
		defaultsDeleteCommand(plist, PolicyDefaultsKey),
	}
	for _, cmd := range valid {
		if err := validateFixedCommand(cmd); err != nil {
			t.Fatalf("valid command %s rejected: %v", cmd.Kind, err)
		}
	}
	bad := []Command{
		{Kind: CmdPluginkitMatch, Path: "/bin/sh", Args: []string{"-m", "-A", "-D", "-v", "-i", ExtensionBundleIdentifier}},
		{Kind: CmdPluginkitMatch, Path: pluginkitBinary, Args: []string{"-m", "-v", "-i", ExtensionBundleIdentifier}},
		{Kind: CmdPluginkitMatch, Path: pluginkitBinary, Args: []string{"-m", "-A", "-D", "-v", "-i", "com.evil.other"}},
		{Kind: CmdPluginkitElectUse, Path: pluginkitBinary, Args: []string{"-e", "default", "-i", ExtensionBundleIdentifier}},
		{Kind: CmdPluginkitElectUse, Path: pluginkitBinary, Args: []string{"-e", "use", "-i", ExtensionBundleIdentifier, "extra"}},
		{Kind: CmdPluginkitRemove, Path: pluginkitBinary, Args: []string{"-r", "relative/MyGoZipFinder.appex"}},
		{Kind: CmdLSRegisterUnregister, Path: lsregisterBinary, Args: []string{"-u", app, "-R"}},
		{Kind: CmdCodesignVerify, Path: codesignBinary, Args: []string{"--verify", "--deep", app}},
		{Kind: CmdCodesignDisplay, Path: codesignBinary, Args: []string{"-dv", app}},
		{Kind: CmdCodesignEntitlements, Path: codesignBinary, Args: []string{"-d", "--entitlements", ":/tmp/x", app}},
		{Kind: CmdPlutilJSON, Path: plutilBinary, Args: []string{"-convert", "json", "-o", "-", "/etc/hosts"}},
		{Kind: CmdDefaultsWrite, Path: defaultsBinary, Args: []string{"write", filepath.Join(f.home, "Library", "Preferences", "com.mygozip.app.plist"), PolicyDefaultsKey, "-string", "x"}},
		{Kind: CmdDefaultsWrite, Path: defaultsBinary, Args: []string{"write", plist, "otherKey", "-string", "x"}},
		{Kind: CmdDefaultsWrite, Path: defaultsBinary, Args: []string{"write", plist, SelfMarkerDefaultsKey, "-string", "someone-else"}},
		{Kind: CmdDefaultsWrite, Path: defaultsBinary, Args: []string{"write", plist, PolicyDefaultsKey, "-string", strings.Repeat("x", 64*1024+1)}},
		{Kind: CmdDefaultsDelete, Path: defaultsBinary, Args: []string{"delete", plist, "otherKey"}},
		{Kind: "unknown", Path: "/bin/ls", Args: []string{app}},
	}
	for i, cmd := range bad {
		if err := validateFixedCommand(cmd); err == nil {
			t.Fatalf("bad command %d (%s) was accepted", i, cmd.Kind)
		}
	}
}

func TestPluginkitMatchParser(t *testing.T) {
	const id = "com.mygozip.app.finder"
	const path = "/Applications/MyGoZip.app/Contents/PlugIns/MyGoZipFinder.appex"
	line := func(prefix, ident, version, uuid, date, p string) string {
		return prefix + ident + "(" + version + ")\t" + uuid + "\t" + date + "\t" + p
	}
	uuid := "443741C3-B7E1-506E-AB72-EADB91A9BEC5"
	date := "2026-11-26 10:29:10 +0000"
	cases := []struct {
		name   string
		prefix string
		want   electionState
	}{
		{"use", "+    ", electionUse},
		{"ignore", "-    ", electionIgnore},
		{"debugger", "!    ", electionDebugger},
		{"superseded", "=    ", electionSuperseded},
		{"unknown", "?    ", electionUnknown},
		{"hidden", "H    ", electionHidden},
		{"default", "     ", electionDefault},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := line(tc.prefix, id, "0.1.0", uuid, date, path) + "\n (1 plug-in)\n"
			instances, err := parsePluginkitMatch([]byte(out), id)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if len(instances) != 1 || instances[0].Election != tc.want || instances[0].Path != path || instances[0].Version != "0.1.0" {
				t.Fatalf("instances = %+v", instances)
			}
		})
	}
	t.Run("no matches", func(t *testing.T) {
		instances, err := parsePluginkitMatch([]byte("  (no matches)\n"), id)
		if err != nil || len(instances) != 0 {
			t.Fatalf("instances = %+v, err = %v", instances, err)
		}
	})
	t.Run("two matches", func(t *testing.T) {
		out := line("+    ", id, "0.1.0", uuid, date, path) + "\n" + line("     ", id, "0.1.0", uuid, date, path) + "\n (2 plug-ins)\n"
		instances, err := parsePluginkitMatch([]byte(out), id)
		if err != nil || len(instances) != 2 {
			t.Fatalf("instances = %+v, err = %v", instances, err)
		}
	})
	bad := []string{
		"",
		"garbage\n",
		line("+    ", id, "0.1.0", uuid, date, path) + "\n",
		line("+    ", id, "0.1.0", uuid, date, path) + "\n (2 plug-ins)\n",
		line("+    ", "com.other.finder", "0.1.0", uuid, date, path) + "\n (1 plug-in)\n",
		line("X    ", id, "0.1.0", uuid, date, path) + "\n (1 plug-in)\n",
		line("+", id, "0.1.0", uuid, date, path) + "\n (1 plug-in)\n",
		line("+    ", id, "0.1.0", "not-a-uuid", date, path) + "\n (1 plug-in)\n",
		line("+    ", id, "0.1.0", uuid, "not a date", path) + "\n (1 plug-in)\n",
		line("+    ", id, "0.1.0", uuid, date, "relative/appex") + "\n (1 plug-in)\n",
		line("+    ", id, "bad version", uuid, date, path) + "\n (1 plug-in)\n",
		line("+    ", id, "0.1.0", uuid, date, path) + "\n (1 plug-in)\n extra\n",
		"  (no matches)\n" + line("+    ", id, "0.1.0", uuid, date, path) + "\n",
	}
	for i, out := range bad {
		if _, err := parsePluginkitMatch([]byte(out), id); err == nil {
			t.Fatalf("bad output %d was accepted: %q", i, out)
		}
	}
}

func TestOpenWithStateParsing(t *testing.T) {
	state := parseOpenWith([]documentType{
		{Role: "Viewer", HandlerRank: "Alternate", ItemContentType: []string{"public.zip-archive"}},
		{Role: "Viewer", HandlerRank: "Alternate", Extensions: []string{"7z"}},
		{Role: "Viewer", HandlerRank: "Default", Extensions: []string{"rar"}},
		{Role: "Viewer", HandlerRank: "", Extensions: []string{"tar"}},
		{Role: "Editor", HandlerRank: "Alternate", Extensions: []string{"gz"}},
		{Role: "Viewer", HandlerRank: "Alternate", Extensions: []string{"  "}},
	})
	if state.Alternate != 2 || state.Default != 2 {
		t.Fatalf("openWithState = %+v", state)
	}
	if !state.present() || (openWithState{}).present() {
		t.Fatalf("present() mismatch")
	}
	// A default rank entry alone does not make Open With present.
	onlyDefault := parseOpenWith([]documentType{{Role: "Viewer", HandlerRank: "Default", Extensions: []string{"zip"}}})
	if onlyDefault.present() || onlyDefault.Default != 1 {
		t.Fatalf("onlyDefault = %+v", onlyDefault)
	}
}

func TestAppGroupFormatAndFixtureRejection(t *testing.T) {
	valid := []string{testTeamID + ".com.mygozip.app", testTeamID + ".group.com.mygozip.app"}
	for _, group := range valid {
		if !validAppGroupForTeam(group, testTeamID) {
			t.Fatalf("valid group %q rejected", group)
		}
	}
	invalid := []string{
		"",
		"group.com.mygozip.app",
		"group.com.mygozip.app.fixture-unverified",
		"group.com.mygozip.app.unverified",
		"ZZZZZZZZZZ.com.mygozip.app",
		"ABCDE12345.",
		"ABCDE12345..com.mygozip.app",
		"ABCDE12345.placeholder",
		"ABCDE12345.example.app",
		"ABCDE12345.a/b",
		"ABCDE12345.a b",
	}
	for _, group := range invalid {
		if validAppGroupForTeam(group, testTeamID) {
			t.Fatalf("invalid group %q accepted", group)
		}
	}
}

var _ = regexp.MustCompile

func appexPathWithSuffix(base, suffix string) string { return base + suffix }

func TestSelfCommandGuardRejectsForeignTargets(t *testing.T) {
	f := newFixture(t)
	groupPlist := filepath.Join(f.home, "Library", "Group Containers", testGroup, "Library", "Preferences", testGroup+".plist")
	foreignApp := "/Applications/Other.app"
	foreignAppex := foreignApp + "/Contents/PlugIns/MyGoZipFinder.appex"
	foreignPlist := filepath.Join(f.home, "Library", "Preferences", "com.other.app.plist")
	cases := []Command{
		pluginkitRemoveCommand(foreignAppex),
		pluginkitRemoveCommand(appexPathWithSuffix(f.appex, "; rm -rf /")),
		lsregisterUnregisterCommand(foreignApp),
		codesignVerifyCommand(foreignApp),
		codesignDisplayCommand(foreignAppex),
		codesignEntitlementsCommand(foreignApp),
		plutilJSONCommand(foreignApp + "/Contents/Info.plist"),
		defaultsWriteCommand(foreignPlist, PolicyDefaultsKey, `{"v":1}`),
		defaultsDeleteCommand(foreignPlist, PolicyDefaultsKey),
	}
	for _, cmd := range cases {
		if err := validateSelfCommand(cmd, f.bundle, f.appex, f.home, testGroup); err == nil {
			t.Fatalf("foreign target accepted for %s", cmd.Kind)
		}
	}
	allowed := []Command{
		pluginkitMatchCommand(),
		pluginkitElectCommand(true),
		pluginkitElectCommand(false),
		pluginkitRemoveCommand(f.appex),
		lsregisterUnregisterCommand(f.bundle),
		codesignVerifyCommand(f.bundle),
		codesignDisplayCommand(f.appex),
		codesignEntitlementsCommand(f.appex),
		plutilJSONCommand(filepath.Join(f.bundle, "Contents", "Info.plist")),
		plutilJSONCommand(filepath.Join(f.appex, "Contents", "Info.plist")),
		plutilJSONCommand(groupPlist),
		defaultsWriteCommand(groupPlist, SelfMarkerDefaultsKey, SelfMarkerValue),
		defaultsWriteCommand(groupPlist, PolicyDefaultsKey, `{"v":1}`),
		defaultsDeleteCommand(groupPlist, SelfMarkerDefaultsKey),
	}
	for _, cmd := range allowed {
		if err := validateSelfCommand(cmd, f.bundle, f.appex, f.home, testGroup); err != nil {
			t.Fatalf("self command %s rejected: %v", cmd.Kind, err)
		}
	}
}
