package integration

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
)

// policySelectableFake wraps the shared fake adapter with the explicit
// read-only policy item selector. The fake itself stays unchanged so tests can
// also exercise adapters that do not implement PolicyItemIdentifier.
type policySelectableFake struct {
	*fakeAdapter
	id ItemID
}

func (a *policySelectableFake) PolicyItemID() ItemID { return a.id }

type policyHintedSelectableFake struct {
	*hintedFakeAdapter
	id ItemID
}

func (a *policyHintedSelectableFake) PolicyItemID() ItemID { return a.id }

// policyMultiLangFake models an adapter whose Compile emits several
// language-dependent context-menu items. The explicit selector must still
// identify the policy item without a second language-probe compile.
type policyMultiLangFake struct {
	*fakeAdapter
}

func (a *policyMultiLangFake) PolicyItemID() ItemID { return "menu:policy" }

func (a *policyMultiLangFake) Compile(ctx context.Context, desired Desired) ([]Item, error) {
	items, err := a.fakeAdapter.Compile(ctx, desired)
	if err != nil {
		return nil, err
	}
	if desired.ContextMenu {
		items = append(items, Item{Component: ComponentContextMenu, ID: "menu:lang", Value: "lang=" + string(desired.Language)})
	}
	return items, nil
}

// policySharedIDFake emits the selector ID once per component so the core
// must reject the ambiguous selection rather than guess a component.
type policySharedIDFake struct {
	*fakeAdapter
}

func (a *policySharedIDFake) PolicyItemID() ItemID { return "shared:id" }

func (a *policySharedIDFake) Compile(ctx context.Context, desired Desired) ([]Item, error) {
	var out []Item
	if desired.OpenWith {
		out = append(out, Item{Component: ComponentOpenWith, ID: "shared:id", Value: "open"})
	}
	if desired.ContextMenu {
		out = append(out, Item{Component: ComponentContextMenu, ID: "shared:id", Value: "menu"})
	}
	return out, nil
}

func policyViewNewManager(t *testing.T, a Adapter, dir string) *Manager {
	t.Helper()
	m, err := New(a, Options{StateDir: dir, AppVersion: "1.2.3"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return m
}

func policyViewApply(t *testing.T, m *Manager, desired Desired) {
	t.Helper()
	plan, err := m.Plan(context.Background(), desired)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	res, err := m.Apply(context.Background(), plan, confirmFor(plan))
	if err != nil || !res.Complete {
		t.Fatalf("Apply: complete=%v err=%v result=%+v", res.Complete, err, res)
	}
}

func policyViewFixedDesired(legacy bool, lang Language) Desired {
	return Desired{
		ContextMenu:  true,
		CommandIDs:   []string{"archive.open", "archive.extract.smart", "archive.create.zip"},
		LegacyExtras: legacy,
		Language:     lang,
	}
}

func policyViewDesired(openWith, legacy bool, lang Language) Desired {
	ids := []string{"archive.open", "archive.extract.smart", "archive.create.zip"}
	if legacy {
		ids = append(ids, LegacyPolicyCommandIDs()...)
	}
	return Desired{
		OpenWith:     openWith,
		ContextMenu:  true,
		CommandIDs:   ids,
		LegacyExtras: legacy,
		Language:     lang,
	}
}

type policyViewEnv struct {
	fa      *fakeAdapter
	adapter Adapter
	manager *Manager
	dir     string
}

func policyViewSetup(t *testing.T, desired Desired, selector ItemID) *policyViewEnv {
	t.Helper()
	fa := newFakeAdapter()
	a := &policySelectableFake{fakeAdapter: fa, id: selector}
	dir := t.TempDir()
	m := policyViewNewManager(t, a, dir)
	policyViewApply(t, m, desired)
	return &policyViewEnv{fa: fa, adapter: a, manager: m, dir: dir}
}

func policyViewCompileTarget(t *testing.T, a Adapter, desired Desired) []Item {
	t.Helper()
	items, err := a.Compile(context.Background(), desired)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	return items
}

func policyViewFindTarget(t *testing.T, items []Item, component Component, id ItemID) Item {
	t.Helper()
	for _, item := range items {
		if item.Component == component && item.ID == id {
			return item
		}
	}
	t.Fatalf("target %s/%s not found in %+v", component, id, items)
	return Item{}
}

func policyViewEditState(t *testing.T, stateDir string, fn func(*ownedState)) {
	t.Helper()
	st, exists, err := loadOwnedState(stateDir)
	if err != nil {
		t.Fatalf("loadOwnedState: %v", err)
	}
	if !exists {
		t.Fatal("ownership state does not exist")
	}
	fn(&st)
	data, err := marshalOwnedState(st)
	if err != nil {
		t.Fatalf("marshalOwnedState: %v", err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, stateFileName), data, 0o600); err != nil {
		t.Fatalf("write state: %v", err)
	}
}

func policyViewDropEntry(st *ownedState, component Component, id ItemID) {
	out := st.Entries[:0]
	for _, entry := range st.Entries {
		if entry.Component != component || entry.ID != id {
			out = append(out, entry)
		}
	}
	st.Entries = out
}

func policyViewSetFingerprint(st *ownedState, component Component, id ItemID, fingerprint string) {
	for i := range st.Entries {
		if st.Entries[i].Component == component && st.Entries[i].ID == id {
			st.Entries[i].Fingerprint = fingerprint
			return
		}
	}
}

func policyViewEntry(t *testing.T, stateDir string, component Component, id ItemID) ownedEntry {
	t.Helper()
	st, exists, err := loadOwnedState(stateDir)
	if err != nil || !exists {
		t.Fatalf("loadOwnedState: exists=%v err=%v", exists, err)
	}
	for _, entry := range st.Entries {
		if entry.Component == component && entry.ID == id {
			return entry
		}
	}
	t.Fatalf("ownership entry %s/%s not found", component, id)
	return ownedEntry{}
}

func policyViewRequireUntrusted(t *testing.T, m *Manager, wantReason string) PolicyView {
	t.Helper()
	view, trusted, err := m.CurrentPolicy(context.Background())
	if err != nil {
		t.Fatalf("CurrentPolicy error = %v, want false/nil", err)
	}
	if trusted {
		t.Fatalf("CurrentPolicy trusted = true, want false (%s); view=%+v", wantReason, view)
	}
	if view.Reason != wantReason {
		t.Fatalf("reason = %q, want %q", view.Reason, wantReason)
	}
	if view.Policy.Version != 0 || view.Policy.ManifestVersion != "" || view.Policy.Language != "" || view.Policy.LegacyExtras || len(view.Policy.CommandIDs) != 0 {
		t.Fatalf("untrusted view carries policy: %+v", view.Policy)
	}
	return view
}

func policyViewRequireTrusted(t *testing.T, m *Manager, desired Desired, platform string) PolicyView {
	t.Helper()
	want, err := ResolvePolicy(desired, "manifest-1")
	if err != nil {
		t.Fatalf("ResolvePolicy: %v", err)
	}
	view, trusted, err := m.CurrentPolicy(context.Background())
	if err != nil {
		t.Fatalf("CurrentPolicy error = %v", err)
	}
	if !trusted {
		t.Fatalf("CurrentPolicy trusted = false reason=%q, want true", view.Reason)
	}
	if view.Reason != "" {
		t.Fatalf("trusted view reason = %q, want empty", view.Reason)
	}
	if view.Platform != platform {
		t.Fatalf("platform = %q, want %q", view.Platform, platform)
	}
	if !reflect.DeepEqual(view.Policy, want) {
		t.Fatalf("policy = %+v, want %+v", view.Policy, want)
	}
	if err := view.Policy.Validate(); err != nil {
		t.Fatalf("trusted policy Validate: %v", err)
	}
	return view
}

func TestCurrentPolicyTrustedViewAndDeepCopy(t *testing.T) {
	desired := policyViewDesired(false, true, LanguageChineseSimplified)
	env := policyViewSetup(t, desired, "menu:policy")
	mutationsBefore := len(env.fa.mutationLog())
	view := policyViewRequireTrusted(t, env.manager, desired, "testos")
	if !view.Policy.LegacyExtras || view.Policy.Language != LanguageChineseSimplified {
		t.Fatalf("trusted policy flags = legacy:%v language:%q", view.Policy.LegacyExtras, view.Policy.Language)
	}
	for _, id := range LegacyPolicyCommandIDs() {
		found := false
		for _, got := range view.Policy.CommandIDs {
			if got == id {
				found = true
			}
		}
		if !found {
			t.Fatalf("trusted policy missing legacy command %q", id)
		}
	}
	if len(env.fa.mutationLog()) != mutationsBefore {
		t.Fatalf("CurrentPolicy mutated adapter: before=%d after=%d", mutationsBefore, len(env.fa.mutationLog()))
	}
	if len(view.Policy.CommandIDs) == 0 {
		t.Fatal("trusted policy has no command IDs")
	}
	view.Policy.CommandIDs[0] = "mutated.command"
	view.Policy.Language = LanguageEnglish
	again := policyViewRequireTrusted(t, env.manager, desired, "testos")
	if again.Policy.CommandIDs[0] == "mutated.command" || again.Policy.Language == LanguageEnglish {
		t.Fatalf("returned policy aliases internal state: %+v", again.Policy)
	}
	if len(env.fa.mutationLog()) != mutationsBefore {
		t.Fatalf("second CurrentPolicy mutated adapter: before=%d after=%d", mutationsBefore, len(env.fa.mutationLog()))
	}
}

func TestCurrentPolicyReflectsCurrentAppliedPolicy(t *testing.T) {
	env := policyViewSetup(t, policyViewFixedDesired(false, LanguageEnglish), "menu:policy")
	policyViewRequireTrusted(t, env.manager, policyViewFixedDesired(false, LanguageEnglish), "testos")
	legacy := policyViewDesired(false, true, LanguageChineseSimplified)
	policyViewApply(t, env.manager, legacy)
	view := policyViewRequireTrusted(t, env.manager, legacy, "testos")
	if !view.Policy.LegacyExtras || view.Policy.Language != LanguageChineseSimplified {
		t.Fatalf("updated policy flags = legacy:%v language:%q", view.Policy.LegacyExtras, view.Policy.Language)
	}
	plain := policyViewFixedDesired(false, LanguageEnglish)
	policyViewApply(t, env.manager, plain)
	view = policyViewRequireTrusted(t, env.manager, plain, "testos")
	if view.Policy.LegacyExtras {
		t.Fatalf("legacy flag stuck true after applying false: %+v", view.Policy)
	}
}

func TestCurrentPolicyNoStateDoesNotCreateDirectoryOrMutate(t *testing.T) {
	fa := newFakeAdapter()
	a := &policySelectableFake{fakeAdapter: fa, id: "menu:policy"}
	dir := filepath.Join(t.TempDir(), "missing-state")
	m := policyViewNewManager(t, a, dir)
	view, trusted, err := m.CurrentPolicy(context.Background())
	if err != nil || trusted {
		t.Fatalf("CurrentPolicy = trusted:%v err:%v, want false/nil", trusted, err)
	}
	if view.Reason != PolicyReasonNoState {
		t.Fatalf("reason = %q, want %q", view.Reason, PolicyReasonNoState)
	}
	if view.Platform != "testos" {
		t.Fatalf("platform = %q, want testos", view.Platform)
	}
	if _, statErr := os.Stat(dir); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("CurrentPolicy created state dir: stat err=%v", statErr)
	}
	if len(fa.mutationLog()) != 0 {
		t.Fatalf("CurrentPolicy mutated adapter: %+v", fa.mutationLog())
	}
	info, inspect, compile, _ := fa.counts()
	if info != 1 || inspect != 1 || compile != 0 {
		t.Fatalf("adapter counts info=%d inspect=%d compile=%d, want 1/1/0", info, inspect, compile)
	}
}

func TestCurrentPolicySelectorValidation(t *testing.T) {
	desired := policyViewFixedDesired(false, LanguageEnglish)
	t.Run("absent interface", func(t *testing.T) {
		env := policyViewSetup(t, desired, "menu:policy")
		m := policyViewNewManager(t, env.fa, env.dir)
		_, _, compileBefore, _ := env.fa.counts()
		policyViewRequireUntrusted(t, m, PolicyReasonSelectorUnavailable)
		_, _, compileAfter, _ := env.fa.counts()
		if compileAfter != compileBefore {
			t.Fatalf("compile calls changed for selectorless adapter: before=%d after=%d", compileBefore, compileAfter)
		}
	})
	t.Run("empty selector", func(t *testing.T) {
		env := policyViewSetup(t, desired, "")
		policyViewRequireUntrusted(t, env.manager, PolicyReasonSelectorUnavailable)
	})
	t.Run("invalid selector", func(t *testing.T) {
		env := policyViewSetup(t, desired, ItemID("bad\nid"))
		policyViewRequireUntrusted(t, env.manager, PolicyReasonSelectorUnavailable)
	})
	t.Run("selector not in target", func(t *testing.T) {
		env := policyViewSetup(t, desired, "menu:not-there")
		policyViewRequireUntrusted(t, env.manager, PolicyReasonItemMissing)
	})
	t.Run("selector names non-context target", func(t *testing.T) {
		d := policyViewDesired(true, false, LanguageEnglish)
		env := policyViewSetup(t, d, "openwith:progid:zip")
		policyViewRequireUntrusted(t, env.manager, PolicyReasonItemAmbiguous)
	})
	t.Run("selector duplicate across components", func(t *testing.T) {
		fa := newFakeAdapter()
		a := &policySharedIDFake{fakeAdapter: fa}
		dir := t.TempDir()
		m := policyViewNewManager(t, a, dir)
		policyViewApply(t, m, policyViewDesired(true, false, LanguageEnglish))
		policyViewRequireUntrusted(t, m, PolicyReasonItemAmbiguous)
	})
	t.Run("selector missing from compile target", func(t *testing.T) {
		env := policyViewSetup(t, desired, "menu:policy")
		env.fa.setCompileOverride(Item{Component: ComponentContextMenu, ID: "menu:clsid", Value: "only"})
		policyViewRequireUntrusted(t, env.manager, PolicyReasonItemMissing)
	})
}

func TestCurrentPolicyComponentAndStateReasons(t *testing.T) {
	desired := policyViewFixedDesired(false, LanguageEnglish)
	t.Run("context menu disabled", func(t *testing.T) {
		env := policyViewSetup(t, Desired{OpenWith: true}, "menu:policy")
		policyViewRequireUntrusted(t, env.manager, PolicyReasonContextDisabled)
	})
	t.Run("unsupported", func(t *testing.T) {
		env := policyViewSetup(t, desired, "menu:policy")
		env.fa.setInfo(func(p *PlatformInfo) {
			p.ContextMenu = ComponentInfo{Supported: false, Mode: "fake-context-menu"}
		})
		policyViewRequireUntrusted(t, env.manager, PolicyReasonUnsupported)
	})
	t.Run("read only", func(t *testing.T) {
		env := policyViewSetup(t, desired, "menu:policy")
		env.fa.setInfo(func(p *PlatformInfo) { p.ContextMenu.ReadOnly = true })
		policyViewRequireUntrusted(t, env.manager, PolicyReasonReadOnly)
	})
	t.Run("blocked", func(t *testing.T) {
		env := policyViewSetup(t, desired, "menu:policy")
		env.fa.setInfo(func(p *PlatformInfo) { p.ContextMenu.Blocked = &Reason{Code: "signingRequired"} })
		policyViewRequireUntrusted(t, env.manager, PolicyReasonBlocked)
	})
	t.Run("manifest mismatch", func(t *testing.T) {
		env := policyViewSetup(t, desired, "menu:policy")
		env.fa.setInfo(func(p *PlatformInfo) { p.ManifestVersion = "manifest-2" })
		policyViewRequireUntrusted(t, env.manager, PolicyReasonManifestMismatch)
	})
	t.Run("stored desired invalid", func(t *testing.T) {
		env := policyViewSetup(t, desired, "menu:policy")
		policyViewEditState(t, env.dir, func(st *ownedState) {
			st.Desired.CommandIDs = []string{"archive.nope"}
		})
		policyViewRequireUntrusted(t, env.manager, PolicyReasonDesiredInvalid)
	})
}

func TestCurrentPolicyTargetItemTrustMatrix(t *testing.T) {
	desired := policyViewFixedDesired(false, LanguageEnglish)
	const policyID ItemID = "menu:policy"
	const otherID ItemID = "menu:clsid"
	tests := []struct {
		name   string
		mutate func(t *testing.T, env *policyViewEnv)
		want   string
	}{
		{
			name: "policy missing",
			mutate: func(t *testing.T, env *policyViewEnv) {
				env.fa.removeItem(ComponentContextMenu, policyID)
			},
			want: PolicyReasonItemMissing,
		},
		{
			name: "policy unowned",
			mutate: func(t *testing.T, env *policyViewEnv) {
				policyViewEditState(t, env.dir, func(st *ownedState) {
					policyViewDropEntry(st, ComponentContextMenu, policyID)
				})
			},
			want: PolicyReasonItemUnowned,
		},
		{
			name: "policy fingerprint mismatch",
			mutate: func(t *testing.T, env *policyViewEnv) {
				env.fa.setItem(Item{Component: ComponentContextMenu, ID: policyID, Value: "drifted"})
			},
			want: PolicyReasonFingerprintMismatch,
		},
		{
			name: "policy target mismatch with self-consistent claim",
			mutate: func(t *testing.T, env *policyViewEnv) {
				opposite := desired
				opposite.LegacyExtras = true
				oppositeItems := policyViewCompileTarget(t, env.adapter, opposite)
				oppositePolicy := policyViewFindTarget(t, oppositeItems, ComponentContextMenu, policyID)
				env.fa.setItem(oppositePolicy)
				policyViewEditState(t, env.dir, func(st *ownedState) {
					policyViewSetFingerprint(st, ComponentContextMenu, policyID, itemFingerprint(oppositePolicy))
				})
			},
			want: PolicyReasonTargetMismatch,
		},
		{
			name: "policy non-canonical target with self-consistent claim",
			mutate: func(t *testing.T, env *policyViewEnv) {
				target := policyViewCompileTarget(t, env.adapter, desired)
				policyTarget := policyViewFindTarget(t, target, ComponentContextMenu, policyID)
				nonCanonical := policyTarget
				nonCanonical.Value += " "
				env.fa.setItem(nonCanonical)
				policyViewEditState(t, env.dir, func(st *ownedState) {
					policyViewSetFingerprint(st, ComponentContextMenu, policyID, itemFingerprint(nonCanonical))
				})
			},
			want: PolicyReasonTargetMismatch,
		},
		{
			name: "other target missing",
			mutate: func(t *testing.T, env *policyViewEnv) {
				env.fa.removeItem(ComponentContextMenu, otherID)
			},
			want: PolicyReasonItemMissing,
		},
		{
			name: "other target unowned",
			mutate: func(t *testing.T, env *policyViewEnv) {
				policyViewEditState(t, env.dir, func(st *ownedState) {
					policyViewDropEntry(st, ComponentContextMenu, otherID)
				})
			},
			want: PolicyReasonItemUnowned,
		},
		{
			name: "other target fingerprint mismatch",
			mutate: func(t *testing.T, env *policyViewEnv) {
				env.fa.setItem(Item{Component: ComponentContextMenu, ID: otherID, Value: "drifted"})
			},
			want: PolicyReasonFingerprintMismatch,
		},
		{
			name: "other target mismatch with self-consistent claim",
			mutate: func(t *testing.T, env *policyViewEnv) {
				drifted := Item{Component: ComponentContextMenu, ID: otherID, Value: "drifted"}
				env.fa.setItem(drifted)
				policyViewEditState(t, env.dir, func(st *ownedState) {
					policyViewSetFingerprint(st, ComponentContextMenu, otherID, itemFingerprint(drifted))
				})
			},
			want: PolicyReasonTargetMismatch,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env := policyViewSetup(t, desired, policyID)
			policyViewRequireTrusted(t, env.manager, desired, "testos")
			tc.mutate(t, env)
			policyViewRequireUntrusted(t, env.manager, tc.want)
		})
	}
}

func TestCurrentPolicyUsesObservedValueNotStoredDesired(t *testing.T) {
	for _, storedLegacy := range []bool{false, true} {
		storedLegacy := storedLegacy
		t.Run(fmt.Sprintf("stored legacy %v", storedLegacy), func(t *testing.T) {
			desired := policyViewFixedDesired(storedLegacy, LanguageEnglish)
			env := policyViewSetup(t, desired, "menu:policy")
			policyViewRequireTrusted(t, env.manager, desired, "testos")
			originalPolicy, ok := env.fa.liveItem(ComponentContextMenu, "menu:policy")
			if !ok {
				t.Fatal("policy item missing after apply")
			}
			originalEntry := policyViewEntry(t, env.dir, ComponentContextMenu, "menu:policy")
			opposite := desired
			opposite.LegacyExtras = !storedLegacy
			oppositeItems := policyViewCompileTarget(t, env.adapter, opposite)
			oppositePolicy := policyViewFindTarget(t, oppositeItems, ComponentContextMenu, "menu:policy")
			if oppositePolicy == originalPolicy {
				t.Fatalf("opposite target unexpectedly equals current target: %+v", oppositePolicy)
			}
			env.fa.setItem(oppositePolicy)
			policyViewEditState(t, env.dir, func(st *ownedState) {
				policyViewSetFingerprint(st, ComponentContextMenu, "menu:policy", itemFingerprint(oppositePolicy))
			})
			policyViewRequireUntrusted(t, env.manager, PolicyReasonTargetMismatch)
			env.fa.setItem(originalPolicy)
			policyViewEditState(t, env.dir, func(st *ownedState) {
				policyViewSetFingerprint(st, ComponentContextMenu, "menu:policy", originalEntry.Fingerprint)
			})
			policyViewRequireTrusted(t, env.manager, desired, "testos")
		})
	}
}

func TestCurrentPolicyDriftRestoresAfterLiveReversion(t *testing.T) {
	desired := policyViewFixedDesired(false, LanguageEnglish)
	env := policyViewSetup(t, desired, "menu:policy")
	originalPolicy, _ := env.fa.liveItem(ComponentContextMenu, "menu:policy")
	originalOther, _ := env.fa.liveItem(ComponentContextMenu, "menu:clsid")
	policyViewRequireTrusted(t, env.manager, desired, "testos")
	env.fa.setItem(Item{Component: ComponentContextMenu, ID: "menu:policy", Value: "drift"})
	policyViewRequireUntrusted(t, env.manager, PolicyReasonFingerprintMismatch)
	env.fa.setItem(originalPolicy)
	policyViewRequireTrusted(t, env.manager, desired, "testos")
	env.fa.setItem(Item{Component: ComponentContextMenu, ID: "menu:clsid", Value: "drift"})
	policyViewRequireUntrusted(t, env.manager, PolicyReasonFingerprintMismatch)
	env.fa.setItem(originalOther)
	policyViewRequireTrusted(t, env.manager, desired, "testos")
}

func TestCurrentPolicyDoesNotMixOpenWith(t *testing.T) {
	desired := policyViewDesired(true, false, LanguageEnglish)
	env := policyViewSetup(t, desired, "menu:policy")
	policyViewRequireTrusted(t, env.manager, desired, "testos")
	target := policyViewCompileTarget(t, env.adapter, desired)
	openItem := policyViewFindTarget(t, target, ComponentOpenWith, "openwith:progid:zip")
	env.fa.removeItem(ComponentOpenWith, openItem.ID)
	policyViewRequireTrusted(t, env.manager, desired, "testos")
	openValue := policyViewFindTarget(t, target, ComponentOpenWith, "openwith:value:zip")
	env.fa.setItem(Item{Component: ComponentOpenWith, ID: openValue.ID, Value: "drifted"})
	policyViewRequireTrusted(t, env.manager, desired, "testos")
	env.fa.setInfo(func(p *PlatformInfo) { p.OpenWith.ReadOnly = true })
	policyViewRequireTrusted(t, env.manager, desired, "testos")
}

func TestCurrentPolicyMultipleLanguageDependentTargets(t *testing.T) {
	fa := newFakeAdapter()
	a := &policyMultiLangFake{fakeAdapter: fa}
	dir := t.TempDir()
	m := policyViewNewManager(t, a, dir)
	desired := policyViewFixedDesired(false, LanguageEnglish)
	policyViewApply(t, m, desired)
	policyViewRequireTrusted(t, m, desired, "testos")
	target := policyViewCompileTarget(t, a, desired)
	policyViewFindTarget(t, target, ComponentContextMenu, "menu:lang")
	zh := desired
	zh.Language = LanguageChineseSimplified
	policyViewApply(t, m, zh)
	view := policyViewRequireTrusted(t, m, zh, "testos")
	if view.Policy.Language != LanguageChineseSimplified {
		t.Fatalf("language = %q, want zh-Hans", view.Policy.Language)
	}
	fa.removeItem(ComponentContextMenu, "menu:lang")
	policyViewRequireUntrusted(t, m, PolicyReasonItemMissing)
}

func TestCurrentPolicyPlatformSeparation(t *testing.T) {
	faA := newFakeAdapter()
	aA := &policySelectableFake{fakeAdapter: faA, id: "menu:policy"}
	dirA := t.TempDir()
	mA := policyViewNewManager(t, aA, dirA)
	desired := policyViewFixedDesired(false, LanguageEnglish)
	policyViewApply(t, mA, desired)
	policyViewRequireTrusted(t, mA, desired, "testos")
	faB := newFakeAdapter()
	faB.setInfo(func(p *PlatformInfo) { p.Platform = "otheros" })
	aB := &policySelectableFake{fakeAdapter: faB, id: "menu:policy"}
	dirB := t.TempDir()
	mB := policyViewNewManager(t, aB, dirB)
	policyViewApply(t, mB, desired)
	policyViewRequireTrusted(t, mB, desired, "otheros")
	faC := newFakeAdapter()
	faC.setInfo(func(p *PlatformInfo) { p.Platform = "otheros" })
	aC := &policySelectableFake{fakeAdapter: faC, id: "menu:policy"}
	mC := policyViewNewManager(t, aC, dirA)
	view, trusted, err := mC.CurrentPolicy(context.Background())
	if !errors.Is(err, ErrStatePlatform) {
		t.Fatalf("platform mismatch error = %v, want ErrStatePlatform", err)
	}
	if trusted {
		t.Fatalf("platform mismatch trusted = true, view=%+v", view)
	}
}

func TestCurrentPolicyErrors(t *testing.T) {
	desired := policyViewFixedDesired(false, LanguageEnglish)
	t.Run("info error", func(t *testing.T) {
		env := policyViewSetup(t, desired, "menu:policy")
		boom := errors.New("info boom")
		env.fa.mu.Lock()
		env.fa.infoErr = boom
		env.fa.mu.Unlock()
		_, trusted, err := env.manager.CurrentPolicy(context.Background())
		if !errors.Is(err, boom) || trusted {
			t.Fatalf("CurrentPolicy = trusted:%v err:%v, want info boom", trusted, err)
		}
	})
	t.Run("inspect error", func(t *testing.T) {
		env := policyViewSetup(t, desired, "menu:policy")
		boom := errors.New("inspect boom")
		env.fa.mu.Lock()
		env.fa.inspectErr = boom
		env.fa.mu.Unlock()
		_, trusted, err := env.manager.CurrentPolicy(context.Background())
		if !errors.Is(err, boom) || trusted {
			t.Fatalf("CurrentPolicy = trusted:%v err:%v, want inspect boom", trusted, err)
		}
	})
	t.Run("compile error", func(t *testing.T) {
		env := policyViewSetup(t, desired, "menu:policy")
		boom := errors.New("compile boom")
		env.fa.mu.Lock()
		env.fa.compileErr = boom
		env.fa.mu.Unlock()
		_, trusted, err := env.manager.CurrentPolicy(context.Background())
		if !errors.Is(err, boom) || trusted {
			t.Fatalf("CurrentPolicy = trusted:%v err:%v, want compile boom", trusted, err)
		}
	})
	t.Run("context canceled", func(t *testing.T) {
		env := policyViewSetup(t, desired, "menu:policy")
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, trusted, err := env.manager.CurrentPolicy(ctx)
		if !errors.Is(err, context.Canceled) || trusted {
			t.Fatalf("CurrentPolicy = trusted:%v err:%v, want context.Canceled", trusted, err)
		}
	})
	t.Run("corrupt state", func(t *testing.T) {
		env := policyViewSetup(t, desired, "menu:policy")
		if err := os.WriteFile(filepath.Join(env.dir, stateFileName), []byte("{"), 0o600); err != nil {
			t.Fatalf("write corrupt state: %v", err)
		}
		_, trusted, err := env.manager.CurrentPolicy(context.Background())
		if !errors.Is(err, ErrStateCorrupt) || trusted {
			t.Fatalf("CurrentPolicy = trusted:%v err:%v, want ErrStateCorrupt", trusted, err)
		}
	})
	t.Run("invalid adapter info", func(t *testing.T) {
		env := policyViewSetup(t, desired, "menu:policy")
		env.fa.setInfo(func(p *PlatformInfo) { p.Platform = "" })
		_, trusted, err := env.manager.CurrentPolicy(context.Background())
		if !errors.Is(err, ErrInvalidAdapter) || trusted {
			t.Fatalf("CurrentPolicy = trusted:%v err:%v, want ErrInvalidAdapter", trusted, err)
		}
	})
	t.Run("invalid compile target", func(t *testing.T) {
		env := policyViewSetup(t, desired, "menu:policy")
		env.fa.setCompileOverride(
			Item{Component: ComponentContextMenu, ID: "menu:policy", Value: "a"},
			Item{Component: ComponentContextMenu, ID: "menu:policy", Value: "b"},
		)
		_, trusted, err := env.manager.CurrentPolicy(context.Background())
		if !errors.Is(err, ErrInvalidAdapter) || trusted {
			t.Fatalf("CurrentPolicy = trusted:%v err:%v, want ErrInvalidAdapter", trusted, err)
		}
	})
}

func TestCurrentPolicyPerCallHintsAndConcurrency(t *testing.T) {
	fa := newFakeAdapter()
	h := newHintedFake(fa)
	a := &policyHintedSelectableFake{hintedFakeAdapter: h, id: "menu:policy"}
	dir := t.TempDir()
	m := policyViewNewManager(t, a, dir)
	desired := policyViewFixedDesired(false, LanguageEnglish)
	policyViewApply(t, m, desired)
	policyItem, ok := fa.liveItem(ComponentContextMenu, "menu:policy")
	if !ok {
		t.Fatal("policy item missing after apply")
	}
	h.hide(policyItem)
	snap, err := h.Inspect(context.Background())
	if err != nil {
		t.Fatalf("plain hinted Inspect: %v", err)
	}
	if _, present := lookupItem(snap, itemKey{component: ComponentContextMenu, id: "menu:policy"}); present {
		t.Fatal("plain Inspect without hints still exposed hidden policy item")
	}
	wantIDs := stateEntryIDs(t, dir)
	if len(wantIDs) == 0 {
		t.Fatal("expected ownership entries after apply")
	}
	before := len(h.hintLog())
	policyViewRequireTrusted(t, m, desired, "testos")
	logs := h.hintLog()
	if len(logs) != before+1 {
		t.Fatalf("hint calls = %d, want %d", len(logs), before+1)
	}
	if !equalIDs(logs[before].ids, wantIDs) || logs[before].canceled {
		t.Fatalf("hint record = %+v, want sorted state IDs %v", logs[before], wantIDs)
	}
	const calls = 12
	start := len(h.hintLog())
	var wg sync.WaitGroup
	errCh := make(chan error, calls)
	for i := 0; i < calls; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			view, trusted, err := m.CurrentPolicy(context.Background())
			if err != nil {
				errCh <- err
				return
			}
			if !trusted {
				errCh <- fmt.Errorf("concurrent CurrentPolicy untrusted reason=%q", view.Reason)
				return
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent CurrentPolicy: %v", err)
	}
	logs = h.hintLog()
	if len(logs) != start+calls {
		t.Fatalf("concurrent hint calls = %d, want %d", len(logs), start+calls)
	}
	for _, rec := range logs[start:] {
		if !equalIDs(rec.ids, wantIDs) || rec.canceled {
			t.Fatalf("concurrent hint record = %+v, want sorted state IDs %v", rec, wantIDs)
		}
	}
}

func TestCurrentPolicyUntrustedDoesNotBlockCleanup(t *testing.T) {
	desired := policyViewFixedDesired(false, LanguageEnglish)
	env := policyViewSetup(t, desired, "menu:policy")
	env.fa.setInfo(func(p *PlatformInfo) { p.ContextMenu.ReadOnly = true })
	policyViewRequireUntrusted(t, env.manager, PolicyReasonReadOnly)
	env.fa.setInfo(func(p *PlatformInfo) { p.ContextMenu.ReadOnly = false })
	policyViewRequireTrusted(t, env.manager, desired, "testos")
	boom := errors.New("compile boom")
	env.fa.mu.Lock()
	env.fa.compileErr = boom
	env.fa.mu.Unlock()
	_, trusted, err := env.manager.CurrentPolicy(context.Background())
	if !errors.Is(err, boom) || trusted {
		t.Fatalf("CurrentPolicy = trusted:%v err:%v, want compile boom", trusted, err)
	}
	env.fa.mu.Lock()
	env.fa.compileErr = nil
	env.fa.mu.Unlock()
	cleanupPlan, err := env.manager.PlanCleanup(context.Background())
	if err != nil {
		t.Fatalf("PlanCleanup: %v", err)
	}
	res, err := env.manager.Cleanup(context.Background(), cleanupPlan, confirmFor(cleanupPlan))
	if err != nil || !res.Complete {
		t.Fatalf("Cleanup: complete=%v err=%v result=%+v", res.Complete, err, res)
	}
	if ids := stateEntryIDs(t, env.dir); len(ids) != 0 {
		t.Fatalf("state claims after cleanup = %v, want none", ids)
	}
}
