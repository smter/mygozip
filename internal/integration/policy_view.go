package integration

import (
	"context"
	"fmt"
	"sort"
)

// PolicyView is a read-only projection of the current trusted shell policy.
// It is never persisted and contains no backend-specific item encoding or
// platform command fields. A trusted view always carries a canonical
// [Policy] whose manifest version matches the current adapter observation.
type PolicyView struct {
	Policy   Policy `json:"policy"`
	Platform string `json:"platform,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// PolicyItemIdentifier is an optional, pure read-only adapter capability
// that names the stable context-menu item carrying the canonical shell policy
// document. Adapters must return the same item ID their Compile and Inspect
// implementations use; the method performs no I/O, exposes no item value,
// and grants no ownership. The core never decodes backend item values.
type PolicyItemIdentifier interface {
	PolicyItemID() ItemID
}

// Stable untrusted reasons for CurrentPolicy. They are non-secret and never
// contain paths, tokens, passwords, or raw policy values.
const (
	PolicyReasonNoState             = "noOwnershipState"
	PolicyReasonContextDisabled     = "contextMenuDisabled"
	PolicyReasonUnsupported         = "componentUnsupported"
	PolicyReasonReadOnly            = "componentReadOnly"
	PolicyReasonBlocked             = "componentBlocked"
	PolicyReasonManifestMismatch    = "manifestMismatch"
	PolicyReasonDesiredInvalid      = "storedDesiredInvalid"
	PolicyReasonPolicyInvalid       = "policyInvalid"
	PolicyReasonSelectorUnavailable = "policyItemSelectorUnavailable"
	PolicyReasonItemAmbiguous       = "policyItemAmbiguous"
	PolicyReasonItemMissing         = "policyItemMissing"
	PolicyReasonItemUnowned         = "policyItemUnowned"
	PolicyReasonFingerprintMismatch = "policyFingerprintMismatch"
	PolicyReasonTargetMismatch      = "policyValueMismatch"
)

// CurrentPolicy returns the currently observed, self-owned, canonical shell
// policy only when every current context-menu target is proven to match the
// current adapter manifest and its recorded ownership fingerprint. It never
// mutates, never creates the state directory, never reads UI drafts,
// preferences, or caches, and never wraps the adapter, so the core per-call
// KnownOwnedInspector hints remain effective.
//
// The policy item is selected explicitly through [PolicyItemIdentifier]; the
// core does not infer it from encoded values or from value differences. A
// single read-only Compile of the owned Desired yields the required
// context-menu targets (policy plus any marker, election, registration, or
// package items). Every such target must be present in the same observed
// snapshot, carry an ownership entry, match that entry fingerprint, and equal
// the compiled target. Open With targets are deliberately not part of this
// trust decision because Open With can be read-only.
//
// The boolean reports trust. A false result with a nil error carries a stable
// Reason and a zero Policy; callers must fail closed. Errors are returned for
// context cancellation, state read/parse/unsafe/platform failures, adapter
// Info/Inspect/Compile failures, or invalid adapter data.
func (m *Manager) CurrentPolicy(ctx context.Context) (PolicyView, bool, error) {
	ctx = normalizeContext(ctx)
	info, live, owned, exists, err := m.readObserved(ctx)
	if err != nil {
		return PolicyView{}, false, err
	}
	view := PolicyView{Platform: info.Platform}
	if !exists {
		view.Reason = PolicyReasonNoState
		return view, false, nil
	}
	cm := info.ContextMenu
	switch {
	case !cm.Supported:
		view.Reason = PolicyReasonUnsupported
		return view, false, nil
	case cm.ReadOnly:
		view.Reason = PolicyReasonReadOnly
		return view, false, nil
	case cm.Blocked != nil:
		view.Reason = PolicyReasonBlocked
		return view, false, nil
	}
	if owned.ManifestVersion != info.ManifestVersion {
		view.Reason = PolicyReasonManifestMismatch
		return view, false, nil
	}
	if !owned.Desired.ContextMenu {
		view.Reason = PolicyReasonContextDisabled
		return view, false, nil
	}
	if err := owned.Desired.validate(); err != nil {
		view.Reason = PolicyReasonDesiredInvalid
		return view, false, nil
	}
	policy, err := ResolvePolicy(owned.Desired, info.ManifestVersion)
	if err != nil {
		view.Reason = PolicyReasonDesiredInvalid
		return view, false, nil
	}
	if _, err := MarshalPolicy(policy); err != nil {
		view.Reason = PolicyReasonPolicyInvalid
		return view, false, nil
	}
	selector, ok := m.adapter.(PolicyItemIdentifier)
	if !ok {
		view.Reason = PolicyReasonSelectorUnavailable
		return view, false, nil
	}
	policyID := selector.PolicyItemID()
	if !validIdentifier(string(policyID), maxItemIDBytes) {
		view.Reason = PolicyReasonSelectorUnavailable
		return view, false, nil
	}
	target, err := m.adapter.Compile(ctx, owned.Desired.clone())
	if err != nil {
		return PolicyView{}, false, fmt.Errorf("integration adapter compile: %w", err)
	}
	if err := validateItems(target, "target"); err != nil {
		return PolicyView{}, false, err
	}
	if reason := policyTargetReason(target, policyID); reason != "" {
		view.Reason = reason
		return view, false, nil
	}
	for _, item := range contextMenuTargets(target) {
		key := item.key()
		liveItem, present := lookupItem(live, key)
		if !present {
			view.Reason = PolicyReasonItemMissing
			return view, false, nil
		}
		entry, ok := ownedEntryForKey(owned, key)
		if !ok {
			view.Reason = PolicyReasonItemUnowned
			return view, false, nil
		}
		if itemFingerprint(liveItem) != entry.Fingerprint {
			view.Reason = PolicyReasonFingerprintMismatch
			return view, false, nil
		}
		if liveItem != item {
			view.Reason = PolicyReasonTargetMismatch
			return view, false, nil
		}
	}
	view.Policy = clonePolicy(policy)
	return view, true, nil
}

// policyTargetReason checks that the explicit selector names exactly one
// compiled context-menu target item. Empty, non-context-menu, duplicate, or
// missing selections fail closed.
func policyTargetReason(target []Item, policyID ItemID) string {
	matches := 0
	contextMatches := 0
	for _, item := range target {
		if item.ID != policyID {
			continue
		}
		matches++
		if item.Component == ComponentContextMenu {
			contextMatches++
		}
	}
	switch {
	case matches == 0:
		return PolicyReasonItemMissing
	case matches > 1 || contextMatches != 1:
		return PolicyReasonItemAmbiguous
	default:
		return ""
	}
}

// contextMenuTargets returns the compiled context-menu targets in stable ID
// order. Open With targets are excluded so a read-only or drifted Open With
// declaration cannot contaminate the context-menu policy trust decision.
func contextMenuTargets(target []Item) []Item {
	out := make([]Item, 0, len(target))
	for _, item := range target {
		if item.Component == ComponentContextMenu {
			out = append(out, item)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func ownedEntryForKey(owned ownedState, key itemKey) (ownedEntry, bool) {
	for _, entry := range normalizeOwnedState(owned).Entries {
		if entry.Component == key.component && entry.ID == key.id {
			return entry, true
		}
	}
	return ownedEntry{}, false
}

func clonePolicy(in Policy) Policy {
	out := in
	if in.CommandIDs != nil {
		out.CommandIDs = append([]string(nil), in.CommandIDs...)
	}
	return out
}
