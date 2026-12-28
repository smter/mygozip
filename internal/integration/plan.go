package integration

import (
	"context"
	"fmt"
	"sort"
)

func lookupItem(s Snapshot, key itemKey) (Item, bool) {
	for _, item := range s.Items {
		if item.key() == key {
			return item, true
		}
	}
	return Item{}, false
}

func snapshotMap(s Snapshot) map[itemKey]Item {
	out := make(map[itemKey]Item, len(s.Items))
	for _, item := range s.Items {
		out[item.key()] = item
	}
	return out
}

func entriesForComponent(st ownedState, comp Component) []ownedEntry {
	var out []ownedEntry
	for _, e := range normalizeOwnedState(st).Entries {
		if e.Component == comp {
			out = append(out, e)
		}
	}
	return out
}

type planBase struct {
	AppVersion string            `json:"appVersion"`
	Info       PlatformInfo      `json:"info"`
	Ownership  ownershipSnapshot `json:"ownership"`
}

type planDigestMaterial struct {
	Kind       PlanKind  `json:"kind"`
	Desired    Desired   `json:"desired"`
	Steps      []Step    `json:"steps"`
	Warnings   []Finding `json:"warnings,omitempty"`
	Blockers   []Finding `json:"blockers,omitempty"`
	BaseDigest string    `json:"baseDigest"`
}

func planBaseDigest(info PlatformInfo, owned ownedState, ownedExists bool, appVersion string) (string, error) {
	return digestJSON(planBase{
		AppVersion: appVersion,
		Info:       info,
		Ownership:  snapshotOwnership(owned, ownedExists),
	})
}

func planDigest(kind PlanKind, desired Desired, steps []Step, warnings, blockers []Finding, baseDigest string) (string, error) {
	return digestJSON(planDigestMaterial{
		Kind:       kind,
		Desired:    desired,
		Steps:      steps,
		Warnings:   warnings,
		Blockers:   blockers,
		BaseDigest: baseDigest,
	})
}

func sortItemsByID(items []Item) []Item {
	out := append([]Item(nil), items...)
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func sortStepsByID(steps []Step) {
	sort.Slice(steps, func(i, j int) bool { return steps[i].Item.ID < steps[j].Item.ID })
}

// buildPlan computes a pure plan from already validated observations. It does
// not read or write any state and never calls Mutate.
func buildPlan(kind PlanKind, desired Desired, info PlatformInfo, live Snapshot, owned ownedState, ownedExists bool, appVersion string, target []Item) (Plan, error) {
	if kind != PlanApply && kind != PlanCleanup {
		return Plan{}, fmt.Errorf("%w: unknown plan kind", ErrInvalidPlan)
	}
	if err := validatePlatformInfo(info); err != nil {
		return Plan{}, err
	}
	if err := live.validate(); err != nil {
		return Plan{}, err
	}
	if kind == PlanApply {
		if err := desired.validate(); err != nil {
			return Plan{}, err
		}
		desired = desired.clone()
	} else {
		desired = Desired{}
		if len(target) != 0 {
			return Plan{}, fmt.Errorf("%w: cleanup must not have target items", ErrInvalidPlan)
		}
	}
	if err := validateItems(target, "target"); err != nil {
		return Plan{}, err
	}
	targetByComponent := map[Component][]Item{}
	for _, item := range target {
		cinfo := info.component(item.Component)
		if !cinfo.Supported || cinfo.ReadOnly || cinfo.Blocked != nil {
			return Plan{}, fmt.Errorf("%w: target item for unavailable component %s", ErrInvalidAdapter, item.Component)
		}
		if !desired.enabled(item.Component) {
			return Plan{}, fmt.Errorf("%w: target item for disabled component %s", ErrInvalidAdapter, item.Component)
		}
		targetByComponent[item.Component] = append(targetByComponent[item.Component], item)
	}
	for _, comp := range componentOrder() {
		targetByComponent[comp] = sortItemsByID(targetByComponent[comp])
	}
	liveByKey := snapshotMap(live)
	baseDigest, err := planBaseDigest(info, owned, ownedExists, appVersion)
	if err != nil {
		return Plan{}, err
	}
	plan := Plan{
		Kind:       kind,
		Desired:    desired,
		Steps:      []Step{},
		BaseDigest: baseDigest,
	}
	for _, comp := range componentOrder() {
		cinfo := info.component(comp)
		compDesired := kind == PlanApply && desired.enabled(comp)
		entries := entriesForComponent(owned, comp)
		compTarget := targetByComponent[comp]

		if cinfo.ReadOnly {
			if len(entries) > 0 {
				for _, e := range entries {
					plan.Blockers = append(plan.Blockers, Finding{
						Code:      CodeOwnedOnReadOnly,
						Component: comp,
						ItemID:    e.ID,
						Message:   "an ownership claim exists for a read-only component; nothing was changed",
					})
				}
			}
			if kind == PlanApply {
				if !compDesired && cinfo.Present {
					plan.Warnings = append(plan.Warnings, Finding{
						Code:      CodeCannotDisableReadOnly,
						Component: comp,
						Message:   "this component is a static read-only declaration and cannot be disabled at runtime",
					})
				}
			} else if cinfo.Present {
				plan.Warnings = append(plan.Warnings, Finding{
					Code:      CodeNotRemovedReadOnly,
					Component: comp,
					Message:   "this component is a static read-only declaration; removing the application bundle removes it",
				})
			}
			continue
		}
		if kind == PlanApply && compDesired && !cinfo.Supported {
			plan.Blockers = append(plan.Blockers, Finding{
				Code:      CodeComponentUnsupported,
				Component: comp,
				Message:   "component is not supported on this platform",
			})
			continue
		}
		if kind == PlanApply && compDesired && cinfo.Blocked != nil {
			msg := "component precondition is not met"
			if cinfo.Blocked.Message != "" {
				msg = cinfo.Blocked.Message
			}
			plan.Blockers = append(plan.Blockers, Finding{
				Code:      CodeComponentBlocked,
				Component: comp,
				Message:   msg,
			})
			continue
		}

		matched := map[itemKey]Item{}
		drifted := map[itemKey]bool{}
		for _, e := range entries {
			key := itemKey{component: comp, id: e.ID}
			liveItem, present := liveByKey[key]
			if !present {
				// Missing owned items are already gone; the claim is released
				// and a desired item is recreated as needed.
				continue
			}
			if itemFingerprint(liveItem) != e.Fingerprint {
				drifted[key] = true
				plan.Blockers = append(plan.Blockers, Finding{
					Code:      CodeOwnershipChanged,
					Component: comp,
					ItemID:    e.ID,
					Message:   "item was changed outside MyGoZip; it is preserved and its ownership claim will be released",
				})
				continue
			}
			matched[key] = liveItem
		}

		targetKeys := map[itemKey]bool{}
		if compDesired { // kind == PlanApply is implied; component is supported, unblocked, writable.
			var updates []Step
			var creates []Step
			for _, item := range compTarget {
				key := item.key()
				targetKeys[key] = true
				_, present := liveByKey[key]
				if present {
					if drifted[key] {
						continue
					}
					ownedLive, isOwned := matched[key]
					if isOwned {
						if ownedLive.Value == item.Value {
							continue
						}
						expected := ownedLive
						updates = append(updates, Step{Op: StepUpdate, Item: item, Expected: &expected})
					} else {
						plan.Blockers = append(plan.Blockers, Finding{
							Code:      CodeUnownedItem,
							Component: comp,
							ItemID:    item.ID,
							Message:   "an item not owned by MyGoZip exists at this location; it is preserved",
						})
					}
					continue
				}
				creates = append(creates, Step{Op: StepCreate, Item: item})
			}
			sortStepsByID(updates)
			sortStepsByID(creates)
			plan.Steps = append(plan.Steps, updates...)
			plan.Steps = append(plan.Steps, creates...)
		}

		var deletes []Step
		for _, e := range entries {
			key := itemKey{component: comp, id: e.ID}
			liveItem, ok := matched[key]
			if !ok {
				continue
			}
			if compDesired && targetKeys[key] {
				continue
			}
			expected := liveItem
			deletes = append(deletes, Step{Op: StepDelete, Item: liveItem, Expected: &expected})
		}
		sortStepsByID(deletes)
		plan.Steps = append(plan.Steps, deletes...)
	}
	plan.Digest, err = planDigest(plan.Kind, plan.Desired, plan.Steps, plan.Warnings, plan.Blockers, plan.BaseDigest)
	if err != nil {
		return Plan{}, err
	}
	return plan, nil
}

func dedupeReasons(in []Reason) []Reason {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(in))
	out := make([]Reason, 0, len(in))
	for _, r := range in {
		key := r.Code + "\x00" + r.Message
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, r)
	}
	return out
}

// buildState computes observed state from validated adapter data and the
// ownership log. It never writes anything.
func buildState(info PlatformInfo, live Snapshot, owned ownedState, ownedExists bool, appVersion string) (State, error) {
	if err := validatePlatformInfo(info); err != nil {
		return State{}, err
	}
	if err := live.validate(); err != nil {
		return State{}, err
	}
	liveByKey := snapshotMap(live)
	state := State{Platform: info.Platform}
	for _, comp := range componentOrder() {
		cinfo := info.component(comp)
		entries := entriesForComponent(owned, comp)
		cs := ComponentState{Mode: cinfo.Mode, ReadOnly: cinfo.ReadOnly}
		var reasons []Reason
		matched, drifted := 0, 0
		for _, e := range entries {
			liveItem, present := liveByKey[itemKey{component: comp, id: e.ID}]
			switch {
			case !present:
				reasons = append(reasons, Reason{Code: CodeOwnedItemMissing, Message: "an owned item is no longer present"})
			case itemFingerprint(liveItem) != e.Fingerprint:
				drifted++
				reasons = append(reasons, Reason{Code: CodeOwnershipChanged, Message: "an owned item was changed outside MyGoZip"})
			default:
				matched++
			}
		}
		versionChanged := ownedExists && len(entries) > 0 && (owned.AppVersion != appVersion || owned.ManifestVersion != info.ManifestVersion)
		needsReapply := versionChanged && matched > 0
		cs.NeedsReapply = needsReapply
		if needsReapply {
			if owned.AppVersion != appVersion {
				reasons = append(reasons, Reason{Code: CodeAppVersionChanged, Message: "the application version changed since this integration was applied"})
			}
			if owned.ManifestVersion != info.ManifestVersion {
				reasons = append(reasons, Reason{Code: CodeManifestChanged, Message: "the shell manifest or policy version changed since this integration was applied"})
			}
		}
		activeOwned := matched+drifted > 0
		switch {
		case !cinfo.Supported:
			cs.Status = StatusUnsupported
			cs.Active = activeOwned
			for _, note := range cinfo.Notes {
				reasons = append(reasons, note)
			}
		case cinfo.ReadOnly:
			cs.Status = StatusReadOnly
			cs.Active = cinfo.Present
			cs.ReadOnly = true
			cs.NeedsReapply = false
			reasons = append(reasons, Reason{Code: CodeReadOnlyStatic, Message: "static bundle declaration; it cannot be toggled at runtime"})
			for _, note := range cinfo.Notes {
				reasons = append(reasons, note)
			}
			if len(entries) > 0 {
				reasons = append(reasons, Reason{Code: CodeOwnedOnReadOnly, Message: "an ownership claim exists for a read-only component"})
			}
		case cinfo.Blocked != nil:
			cs.Status = StatusBlocked
			cs.Active = activeOwned
			reasons = append(reasons, *cinfo.Blocked)
			for _, note := range cinfo.Notes {
				reasons = append(reasons, note)
			}
		default:
			cs.Active = activeOwned
			switch {
			case len(entries) == 0:
				cs.Status = StatusOff
			case matched == len(entries):
				if needsReapply {
					cs.Status = StatusNeedsReapply
				} else {
					cs.Status = StatusApplied
				}
			case matched+drifted == 0:
				cs.Status = StatusOff
			default:
				cs.Status = StatusPartial
			}
			for _, note := range cinfo.Notes {
				reasons = append(reasons, note)
			}
		}
		cs.Reasons = dedupeReasons(reasons)
		switch comp {
		case ComponentOpenWith:
			state.OpenWith = cs
		case ComponentContextMenu:
			state.ContextMenu = cs
		}
	}
	state.Supported = info.OpenWith.Supported || info.ContextMenu.Supported
	state.Enabled = state.OpenWith.Active || state.ContextMenu.Active
	state.NeedsReapply = state.OpenWith.NeedsReapply || state.ContextMenu.NeedsReapply
	state.Reasons = dedupeReasons(append(append([]Reason(nil), state.OpenWith.Reasons...), state.ContextMenu.Reasons...))
	return state, nil
}

// KnownOwnedInspector is an optional read-only adapter capability. The core
// passes a sorted copy of the item IDs from strictly loaded ownership state
// as discovery hints before an actual Inspect, so adapters with self-managed
// side metadata can still observe their own obsolete keys. Hints never carry
// values or fingerprints, never make an item owned, and never bypass the
// core's fingerprint/CAS checks; the core still decides ownership. Adapters
// that do not implement it keep the plain Inspect behavior.
type KnownOwnedInspector interface {
	InspectWithKnownOwned(ctx context.Context, known []ItemID) (Snapshot, error)
}

// ownedItemHints returns a sorted copy of the strictly loaded owned-state item
// IDs. An absent state yields no hints; a malformed state is rejected earlier
// and never produces hints.
func ownedItemHints(owned ownedState, exists bool) []ItemID {
	if !exists || len(owned.Entries) == 0 {
		return nil
	}
	ids := make([]ItemID, 0, len(owned.Entries))
	for _, entry := range owned.Entries {
		ids = append(ids, entry.ID)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

// inspectAdapter passes a local copy of the hints to adapters that implement
// KnownOwnedInspector. The hints are read-only: each call gets its own copy,
// no shared mutable adapter state is involved, and adapters without the
// optional interface behave exactly as before.
func inspectAdapter(ctx context.Context, adapter Adapter, hints []ItemID) (Snapshot, error) {
	if known, ok := adapter.(KnownOwnedInspector); ok {
		return known.InspectWithKnownOwned(ctx, append([]ItemID(nil), hints...))
	}
	return adapter.Inspect(ctx)
}
