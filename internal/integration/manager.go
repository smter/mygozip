package integration

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
)

// Options configures a Manager. StateDir is a caller-provided private
// directory dedicated to integration state; on Unix it is created/restricted
// to 0700 and the state file to 0600. Applying never changes settings.Settings.
type Options struct {
	StateDir   string
	AppVersion string
}

// Manager owns planning, confirmation binding, the ownership log, the user
// lock, and per-item verification/rollback. One Manager may be shared by
// concurrent callers; mutating calls are serialized in-process and across
// processes through StateDir. Inspect and Plan are lock-free read-only
// operations.
type Manager struct {
	adapter    Adapter
	stateDir   string
	appVersion string
	sem        chan struct{}
}

// New validates options without touching the filesystem. The state directory
// may not exist yet; Apply and Cleanup create it privately, while Inspect and
// Plan treat a missing directory as an absent ownership log and never create
// it.
func New(adapter Adapter, opts Options) (*Manager, error) {
	if adapter == nil {
		return nil, fmt.Errorf("%w: adapter is required", ErrInvalidOptions)
	}
	if opts.StateDir == "" || !validText(opts.StateDir, 4096) {
		return nil, fmt.Errorf("%w: state directory is required", ErrInvalidOptions)
	}
	if !filepath.IsAbs(opts.StateDir) {
		return nil, fmt.Errorf("%w: state directory must be absolute", ErrInvalidOptions)
	}
	clean := filepath.Clean(opts.StateDir)
	if clean == "." || filepath.Dir(clean) == clean {
		return nil, fmt.Errorf("%w: state directory must not be a filesystem root", ErrInvalidOptions)
	}
	if !validText(opts.AppVersion, 128) {
		return nil, fmt.Errorf("%w: invalid app version", ErrInvalidOptions)
	}
	return &Manager{
		adapter:    adapter,
		stateDir:   clean,
		appVersion: opts.AppVersion,
		sem:        make(chan struct{}, 1),
	}, nil
}

func normalizeContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

func cloneFindings(in []Finding) []Finding {
	if len(in) == 0 {
		return nil
	}
	return append([]Finding(nil), in...)
}

func cloneSnapshot(in Snapshot) Snapshot {
	return Snapshot{Items: append([]Item(nil), in.Items...)}
}

func (m *Manager) readObserved(ctx context.Context) (PlatformInfo, Snapshot, ownedState, bool, error) {
	if err := ctx.Err(); err != nil {
		return PlatformInfo{}, Snapshot{}, ownedState{}, false, fmt.Errorf("integration: %w", err)
	}
	info, err := m.adapter.Info(ctx)
	if err != nil {
		return PlatformInfo{}, Snapshot{}, ownedState{}, false, fmt.Errorf("integration adapter info: %w", err)
	}
	if err := validatePlatformInfo(info); err != nil {
		return PlatformInfo{}, Snapshot{}, ownedState{}, false, err
	}
	owned, exists, err := loadOwnedState(m.stateDir)
	if err != nil {
		return PlatformInfo{}, Snapshot{}, ownedState{}, false, err
	}
	if exists && owned.Platform != info.Platform {
		return PlatformInfo{}, Snapshot{}, ownedState{}, false, ErrStatePlatform
	}
	// Hints come only from the strictly loaded self-owned state and are passed
	// before the actual Inspect; invalid state failed above and yields none.
	live, err := inspectAdapter(ctx, m.adapter, ownedItemHints(owned, exists))
	if err != nil {
		return PlatformInfo{}, Snapshot{}, ownedState{}, false, fmt.Errorf("integration adapter inspect: %w", err)
	}
	if err := live.validate(); err != nil {
		return PlatformInfo{}, Snapshot{}, ownedState{}, false, err
	}
	return info, live, owned, exists, nil
}

// Inspect returns the current observed state. It never writes, creates the
// state directory, or takes the mutation lock.
func (m *Manager) Inspect(ctx context.Context) (State, error) {
	ctx = normalizeContext(ctx)
	info, live, owned, exists, err := m.readObserved(ctx)
	if err != nil {
		return State{}, err
	}
	return buildState(info, live, owned, exists, m.appVersion)
}

// Plan computes the minimal diff for desired. It is pure and read-only: it
// never mutates the adapter, never creates state, and never takes the
// mutation lock. Confirmation digest binds desired, adapter info, ownership
// snapshot, steps, warnings, and blockers.
func (m *Manager) Plan(ctx context.Context, desired Desired) (Plan, error) {
	ctx = normalizeContext(ctx)
	if err := desired.validate(); err != nil {
		return Plan{}, err
	}
	return m.planReadOnly(ctx, PlanApply, desired.clone())
}

// PlanCleanup computes the plan that removes every owned item whose live
// value still matches its ownership fingerprint. Read-only static declarations
// are reported as non-blocking warnings; they are removed only with the app.
func (m *Manager) PlanCleanup(ctx context.Context) (Plan, error) {
	ctx = normalizeContext(ctx)
	return m.planReadOnly(ctx, PlanCleanup, Desired{})
}

func (m *Manager) planReadOnly(ctx context.Context, kind PlanKind, desired Desired) (Plan, error) {
	info, live, owned, exists, err := m.readObserved(ctx)
	if err != nil {
		return Plan{}, err
	}
	var target []Item
	if kind == PlanApply {
		target, err = m.adapter.Compile(ctx, desired)
		if err != nil {
			return Plan{}, fmt.Errorf("integration adapter compile: %w", err)
		}
		if err := validateItems(target, "target"); err != nil {
			return Plan{}, err
		}
	}
	return buildPlan(kind, desired, info, live, owned, exists, m.appVersion, target)
}

// Apply executes a confirmed apply plan. It requires explicit confirmation
// bound to plan.Digest, takes the in-process and user-level locks, recomputes
// the plan, and rejects a stale digest without mutating anything. Only owned
// items whose live value matches the plan are touched. On a failed or
// cancelled step, verified earlier steps are rolled back individually in
// reverse order; an ownership item changed by another actor is preserved and
// reported. There is no global atomic transaction.
func (m *Manager) Apply(ctx context.Context, plan Plan, confirm Confirmation) (Result, error) {
	return m.execute(ctx, PlanApply, plan, confirm)
}

// Cleanup executes a confirmed cleanup plan. It deletes only owned items
// whose live value matches their recorded fingerprint, keeps successful
// deletions when another item fails (so a retry can finish), and never
// deletes third-party items. Static read-only declarations are reported as
// warnings and remain until the app bundle is removed. There is no global
// atomic transaction.
func (m *Manager) Cleanup(ctx context.Context, plan Plan, confirm Confirmation) (Result, error) {
	return m.execute(ctx, PlanCleanup, plan, confirm)
}

type appliedStep struct {
	idx       int
	step      Step
	prev      ownedEntry
	hadPrev   bool
	synthetic bool
}

// pendingMutationFailure keeps a failed mutation's attribution conditions when
// the immediate post-error observation was unavailable. A later successful
// observation resolves the condition exactly once; it never turns into an
// open-ended license to claim future values.
type pendingMutationFailure struct {
	idx   int
	step  Step
	proof mutationResidualEvidence
}

func checkStepPrecondition(step Step, cur Item, present bool) error {
	switch step.Op {
	case StepCreate:
		if present {
			return fmt.Errorf("%w: item already exists before create", ErrPrecondition)
		}
	case StepUpdate, StepDelete:
		if !present {
			return fmt.Errorf("%w: item no longer exists", ErrPrecondition)
		}
		if step.Expected == nil || cur != *step.Expected {
			return fmt.Errorf("%w: current value differs from the planned value", ErrPrecondition)
		}
	default:
		return fmt.Errorf("%w: unknown step operation", ErrPrecondition)
	}
	return nil
}

func checkStepPostcondition(step Step, cur Item, present bool) error {
	switch step.Op {
	case StepCreate, StepUpdate:
		if !present || cur != step.Item {
			return fmt.Errorf("%w: item does not have the requested value after the change", ErrPrecondition)
		}
	case StepDelete:
		if present {
			return fmt.Errorf("%w: item still exists after delete", ErrPrecondition)
		}
	default:
		return fmt.Errorf("%w: unknown step operation", ErrPrecondition)
	}
	return nil
}

func itemInPreState(step Step, cur Item, present bool) bool {
	switch step.Op {
	case StepCreate:
		return !present
	case StepUpdate:
		return present && step.Expected != nil && cur == *step.Expected
	case StepDelete:
		return present && cur == step.Item
	default:
		return false
	}
}

func reconcileEntries(working map[itemKey]ownedEntry, live Snapshot) []ownedEntry {
	liveByKey := snapshotMap(live)
	out := make(map[itemKey]ownedEntry, len(working))
	for key, e := range working {
		li, ok := liveByKey[key]
		if !ok {
			continue
		}
		if itemFingerprint(li) == e.Fingerprint {
			out[key] = e
		}
	}
	return sortedEntries(out)
}

func sameOwnedExceptDigest(a, b ownedState) bool {
	if a.Platform != b.Platform || a.AppVersion != b.AppVersion || a.ManifestVersion != b.ManifestVersion {
		return false
	}
	if !desiredEqual(a.Desired, b.Desired) {
		return false
	}
	an := normalizeOwnedState(a).Entries
	bn := normalizeOwnedState(b).Entries
	if len(an) != len(bn) {
		return false
	}
	for i := range an {
		if an[i] != bn[i] {
			return false
		}
	}
	return true
}

func desiredEqual(a, b Desired) bool {
	if a.OpenWith != b.OpenWith || a.ContextMenu != b.ContextMenu || a.LegacyExtras != b.LegacyExtras || a.Language != b.Language {
		return false
	}
	if len(a.CommandIDs) != len(b.CommandIDs) {
		return false
	}
	for i := range a.CommandIDs {
		if a.CommandIDs[i] != b.CommandIDs[i] {
			return false
		}
	}
	return true
}

func (m *Manager) execute(ctx context.Context, kind PlanKind, plan Plan, confirm Confirmation) (Result, error) {
	ctx = normalizeContext(ctx)
	result := Result{Kind: kind}
	if plan.Kind != kind {
		return result, fmt.Errorf("%w: plan kind does not match the operation", ErrInvalidPlan)
	}
	if !confirm.Explicit {
		return result, ErrConfirmationRequired
	}
	if confirm.PlanDigest == "" || plan.Digest == "" || confirm.PlanDigest != plan.Digest {
		return result, ErrConfirmationMismatch
	}
	var desired Desired
	if kind == PlanApply {
		if err := plan.Desired.validate(); err != nil {
			return result, err
		}
		desired = plan.Desired.clone()
	}

	select {
	case m.sem <- struct{}{}:
	case <-ctx.Done():
		return result, fmt.Errorf("integration: %w", ctx.Err())
	}
	defer func() { <-m.sem }()

	dir, _, err := openStateDir(m.stateDir, true)
	if err != nil {
		return result, err
	}
	defer dir.close()
	release, err := dir.lock(ctx)
	if err != nil {
		return result, err
	}
	defer release()

	data, loadedExists, fileID, err := dir.readState()
	if err != nil {
		return result, err
	}
	var loaded ownedState
	if loadedExists {
		loaded, err = parseOwnedState(data)
		if err != nil {
			return result, err
		}
	}
	// Read-only discovery hints from the strictly loaded ownership state. They
	// are passed by value to each actual adapter Inspect and never grant
	// ownership; fingerprint/CAS checks below still decide every claim.
	hints := ownedItemHints(loaded, loadedExists)

	info, err := m.adapter.Info(ctx)
	if err != nil {
		return result, fmt.Errorf("integration adapter info: %w", err)
	}
	if err := validatePlatformInfo(info); err != nil {
		return result, err
	}
	if loadedExists && loaded.Platform != info.Platform {
		return result, ErrStatePlatform
	}
	live, err := inspectAdapter(ctx, m.adapter, hints)
	if err != nil {
		return result, fmt.Errorf("integration adapter inspect: %w", err)
	}
	if err := live.validate(); err != nil {
		return result, err
	}
	var target []Item
	if kind == PlanApply {
		target, err = m.adapter.Compile(ctx, desired)
		if err != nil {
			return result, fmt.Errorf("integration adapter compile: %w", err)
		}
		if err := validateItems(target, "target"); err != nil {
			return result, err
		}
	}
	recomputed, err := buildPlan(kind, desired, info, live, loaded, loadedExists, m.appVersion, target)
	if err != nil {
		return result, err
	}
	if recomputed.Digest != confirm.PlanDigest {
		return result, ErrStalePlan
	}

	result.Warnings = cloneFindings(recomputed.Warnings)
	result.Blockers = cloneFindings(recomputed.Blockers)
	outcomes := make([]StepOutcome, len(recomputed.Steps))
	for i, step := range recomputed.Steps {
		outcomes[i] = StepOutcome{Step: step, Status: StepNotRun}
	}
	working := cloneOwnedEntries(loaded)
	var applied []appliedStep
	var pendingFailures []pendingMutationFailure
	lastLive := cloneSnapshot(live)
	updateLive := func(s Snapshot) { lastLive = cloneSnapshot(s) }
	rollbackCtx := context.WithoutCancel(ctx)
	var failErr error
	joinFail := func(err error) {
		if err == nil {
			return
		}
		if failErr == nil {
			failErr = err
		} else {
			failErr = errors.Join(failErr, err)
		}
	}
	var stateDirErr error
	stateDirJoined := false
	rolledBack := false
	checkStateDir := func() {
		if stateDirErr == nil {
			if derr := dir.verifyCanonical(); derr != nil {
				stateDirErr = derr
			}
		}
		if stateDirErr != nil && !stateDirJoined {
			joinFail(stateDirErr)
			stateDirJoined = true
		}
	}
	reportConflict := func(idx int, step Step, code, message string) {
		joinFail(fmt.Errorf("%w: %s", ErrPrecondition, message))
		result.Blockers = append(result.Blockers, Finding{
			Code:      code,
			Component: step.Item.Component,
			ItemID:    step.Item.ID,
			Message:   message,
		})
		if outcomes[idx].Error != "" {
			outcomes[idx].Error += "; " + message
		} else {
			outcomes[idx].Error = message
		}
	}
	// resolveFailedResidual attributes a failed mutation's observed residual
	// exactly once. For create/update, a bound attestation snapshot is
	// authoritative: only that exact frozen snapshot is attributable, and a
	// strict intended match is not a fallback. Without a snapshot, strict
	// intended matching or a bool-only first observation applies as before.
	// Deletes keep their strict intended-absence semantics. Anything else is
	// preserved as third-party state with no write and no claim.
	resolveFailedResidual := func(idx int, step Step, proof mutationResidualEvidence, observed Snapshot) {
		key := step.Item.key()
		cur, present := lookupItem(observed, key)
		if itemInPreState(step, cur, present) {
			return
		}
		attributable := false
		snapshotMismatch := false
		switch step.Op {
		case StepCreate, StepUpdate:
			if proof.hasSnapshot {
				// A bound snapshot is authoritative for create/update. Never
				// fall back to strict intended (a third party may have written
				// exactly the intended value while the attested residual differs).
				attributable = proof.snapshot.key() == key && present && cur == proof.snapshot
				snapshotMismatch = !attributable
			} else if present && cur == step.Item {
				attributable = true
			} else if proof.attested && present {
				attributable = true
			}
		case StepDelete:
			// Absence is the strict intended result of a delete; snapshot
			// binding does not change delete semantics.
			attributable = !present
		}
		if !attributable {
			delete(working, key)
			switch {
			case step.Op == StepCreate:
				msg := "an item with an unattributed value appeared during a failed create; it is preserved and not claimed"
				if snapshotMismatch {
					msg = "the live value does not match the attested residual snapshot; it is preserved and not claimed"
				}
				reportConflict(idx, step, CodeUnownedItem, msg)
			case step.Op == StepUpdate && !present:
				reportConflict(idx, step, CodeOwnedItemMissing, "the item disappeared during a failed update; ownership was released and the conflict is preserved")
			case step.Op == StepUpdate:
				msg := "the item changed to an unattributed value during a failed update; it is preserved, not overwritten and not claimed"
				if snapshotMismatch {
					msg = "the live value does not match the attested residual snapshot; it is preserved, not overwritten and not claimed"
				}
				reportConflict(idx, step, CodeOwnershipChanged, msg)
			default:
				reportConflict(idx, step, CodeOwnershipChanged, "the item changed to an unattributed value during a failed delete; it is preserved and not claimed")
			}
			return
		}
		if kind == PlanApply {
			switch step.Op {
			case StepCreate:
				prev, had := working[key]
				working[key] = ownedEntry{Component: cur.Component, ID: cur.ID, Fingerprint: itemFingerprint(cur)}
				applied = append(applied, appliedStep{
					idx:       idx,
					step:      Step{Op: StepCreate, Item: cur},
					prev:      prev,
					hadPrev:   had,
					synthetic: true,
				})
			case StepUpdate:
				if step.Expected == nil {
					delete(working, key)
					reportConflict(idx, step, CodeOwnershipChanged, "the item changed during a failed update without a recorded prior value; it is preserved and not claimed")
					return
				}
				expected := *step.Expected
				prev, had := working[key]
				working[key] = ownedEntry{Component: cur.Component, ID: cur.ID, Fingerprint: itemFingerprint(cur)}
				applied = append(applied, appliedStep{
					idx:       idx,
					step:      Step{Op: StepUpdate, Item: cur, Expected: &expected},
					prev:      prev,
					hadPrev:   had,
					synthetic: true,
				})
			case StepDelete:
				item := step.Item
				if step.Expected != nil {
					item = *step.Expected
				}
				expected := item
				prev, had := working[key]
				applied = append(applied, appliedStep{
					idx:       idx,
					step:      Step{Op: StepDelete, Item: item, Expected: &expected},
					prev:      prev,
					hadPrev:   had,
					synthetic: true,
				})
			}
		} else if step.Op == StepDelete {
			delete(working, key)
		}
	}

	for i := range recomputed.Steps {
		if stateDirErr != nil {
			outcomes[i].Status = StepFailed
			outcomes[i].Error = stateDirErr.Error()
			break
		}
		if err := ctx.Err(); err != nil {
			failErr = errors.Join(failErr, err)
			break
		}
		step := recomputed.Steps[i]
		checkStateDir()
		if stateDirErr != nil {
			outcomes[i].Status = StepFailed
			outcomes[i].Error = stateDirErr.Error()
			break
		}
		fresh, ierr := inspectAdapter(ctx, m.adapter, hints)
		if ierr != nil {
			e := fmt.Errorf("integration adapter inspect before step: %w", ierr)
			outcomes[i].Status = StepFailed
			outcomes[i].Error = e.Error()
			if kind == PlanApply {
				failErr = e
				break
			}
			failErr = errors.Join(failErr, e)
			if ctx.Err() != nil {
				failErr = errors.Join(failErr, ctx.Err())
				break
			}
			continue
		}
		if verr := fresh.validate(); verr != nil {
			e := fmt.Errorf("integration adapter snapshot before step: %w", verr)
			outcomes[i].Status = StepFailed
			outcomes[i].Error = e.Error()
			if kind == PlanApply {
				failErr = e
			} else {
				failErr = errors.Join(failErr, e)
			}
			break
		}
		updateLive(fresh)
		checkStateDir()
		if stateDirErr != nil {
			outcomes[i].Status = StepFailed
			outcomes[i].Error = stateDirErr.Error()
			break
		}
		cur, present := lookupItem(fresh, step.Item.key())
		if perr := checkStepPrecondition(step, cur, present); perr != nil {
			outcomes[i].Status = StepFailed
			outcomes[i].Error = perr.Error()
			e := fmt.Errorf("integration %s %s: %w", step.Op, step.Item.ID, perr)
			if kind == PlanApply {
				failErr = e
				break
			}
			failErr = errors.Join(failErr, e)
			if ctx.Err() != nil {
				failErr = errors.Join(failErr, ctx.Err())
				break
			}
			continue
		}
		key := step.Item.key()
		merr := m.adapter.Mutate(ctx, step.mutation())
		// The adapter call may have changed the live item before an external
		// rename replaced the state directory. Check the configured path
		// immediately after every mutation, before any postcondition read or
		// persistence decision, so a swap can never be reported complete.
		checkStateDir()
		if merr != nil {
			outcomes[i].Status = StepFailed
			outcomes[i].Error = merr.Error()
			e := fmt.Errorf("integration %s %s: %w", step.Op, step.Item.ID, merr)
			joinFail(e)
			// ErrPrecondition is the adapter's promise that the item was not
			// changed (for example, a third party took it over). Preserve it
			// untouched and do not claim it. Any other error may have left a
			// residual, but only attribute it to this step when the adapter
			// explicitly attests its own write or the live item exactly
			// matches the strict intended result. An unattributed value is
			// third-party state: never write it, never claim it, and report
			// the conflict.
			if !errors.Is(merr, ErrPrecondition) {
				proof := mutationResidualEvidenceFromError(merr)
				// Bound the immediate post-failure observations. One retry can
				// absorb a transient adapter observation failure; if both
				// attempts fail, keep this failed step's attribution conditions
				// for a later (including final) successful observation.
				const maxPostFailureInspectAttempts = 2
				observedOK := false
				var after Snapshot
				for attempt := 0; attempt < maxPostFailureInspectAttempts; attempt++ {
					cand, aerr := inspectAdapter(rollbackCtx, m.adapter, hints)
					if aerr != nil {
						joinFail(fmt.Errorf("integration adapter inspect after failed %s: %w", step.Op, aerr))
						continue
					}
					if verr := cand.validate(); verr != nil {
						joinFail(fmt.Errorf("integration adapter snapshot after failed %s: %w", step.Op, verr))
						continue
					}
					after = cand
					observedOK = true
					break
				}
				if observedOK {
					updateLive(after)
					resolveFailedResidual(i, step, proof, after)
				} else {
					// Keep the failed step, its original error, and its
					// attribution proof for a later successful observation. If
					// observations stay unavailable, report unknown and make no
					// write or claim.
					pendingFailures = append(pendingFailures, pendingMutationFailure{
						idx:   i,
						step:  step,
						proof: proof,
					})
				}
			}
			if stateDirErr != nil {
				break
			}
			if kind == PlanApply {
				if ctx.Err() != nil {
					joinFail(ctx.Err())
				}
				break
			}
			if ctx.Err() != nil || errors.Is(merr, context.Canceled) || errors.Is(merr, context.DeadlineExceeded) {
				if ctx.Err() != nil {
					joinFail(ctx.Err())
				}
				break
			}
			continue
		}
		// The adapter reported success. Record a tentative claim before
		// verification so a failed verification still lets Apply compensate
		// this step (and a verification failure never loses the residual).
		// A delete keeps its existing claim until the absence is verified, so
		// an unverifiable delete cannot silently drop ownership.
		prev, had := working[key]
		if step.Op != StepDelete {
			working[key] = ownedEntry{Component: step.Item.Component, ID: step.Item.ID, Fingerprint: itemFingerprint(step.Item)}
		}
		applied = append(applied, appliedStep{idx: i, step: step, prev: prev, hadPrev: had})
		outcomes[i].Status = StepApplied
		outcomes[i].Error = ""
		if stateDirErr != nil {
			// The mutation returned success, but the configured state path no
			// longer names the locked directory. Apply must roll the write
			// back; Cleanup keeps its successful deletions.
			if kind == PlanApply {
				outcomes[i].Status = StepFailed
				outcomes[i].Error = stateDirErr.Error()
			}
			break
		}

		after, aerr := inspectAdapter(rollbackCtx, m.adapter, hints)
		if aerr != nil {
			e := fmt.Errorf("integration adapter inspect after step: %w", aerr)
			outcomes[i].Status = StepFailed
			outcomes[i].Error = e.Error()
			if kind == PlanApply {
				failErr = e
			} else {
				failErr = errors.Join(failErr, e)
			}
			break
		}
		if verr := after.validate(); verr != nil {
			e := fmt.Errorf("integration adapter snapshot after step: %w", verr)
			outcomes[i].Status = StepFailed
			outcomes[i].Error = e.Error()
			if kind == PlanApply {
				failErr = e
			} else {
				failErr = errors.Join(failErr, e)
			}
			break
		}
		updateLive(after)
		cur, present = lookupItem(after, step.Item.key())
		if postErr := checkStepPostcondition(step, cur, present); postErr != nil {
			// A success reply whose item is still in its pre-state is a
			// no-op: withdraw the tentative claim and report failure. Other
			// unexpected values remain tentatively recorded so Apply's
			// conditional rollback reports the residual instead of losing it.
			if itemInPreState(step, cur, present) {
				applied = applied[:len(applied)-1]
				if step.Op != StepDelete {
					if had {
						working[key] = prev
					} else {
						delete(working, key)
					}
				}
			}
			outcomes[i].Status = StepFailed
			outcomes[i].Error = postErr.Error()
			e := fmt.Errorf("integration %s %s: %w", step.Op, step.Item.ID, postErr)
			if kind == PlanApply {
				failErr = e
				break
			}
			failErr = errors.Join(failErr, e)
			if ctx.Err() != nil {
				failErr = errors.Join(failErr, ctx.Err())
				break
			}
			continue
		}
		if step.Op == StepDelete {
			delete(working, key)
		}
	}

	// Final read-only observation, bypassing cancellation so a cancelled
	// operation still reconciles against the real live state. A failed apply
	// must verify with Inspect before it can be reported complete.
	liveUnknown := false
	inspectAfterOperation := func() {
		after, aerr := inspectAdapter(rollbackCtx, m.adapter, hints)
		if aerr != nil {
			liveUnknown = true
			e := fmt.Errorf("integration adapter inspect after operation: %w", aerr)
			if kind == PlanApply && failErr == nil {
				failErr = e
			} else {
				failErr = errors.Join(failErr, e)
			}
			return
		}
		if verr := after.validate(); verr != nil {
			liveUnknown = true
			e := fmt.Errorf("integration adapter snapshot after operation: %w", verr)
			if kind == PlanApply && failErr == nil {
				failErr = e
			} else {
				failErr = errors.Join(failErr, e)
			}
			return
		}
		updateLive(after)
		liveUnknown = false
	}
	resolvePending := func() {
		if liveUnknown || len(pendingFailures) == 0 {
			return
		}
		pending := pendingFailures
		pendingFailures = nil
		for _, p := range pending {
			resolveFailedResidual(p.idx, p.step, p.proof, lastLive)
		}
	}
	inspectAfterOperation()
	resolvePending()
	// A state directory replaced during the final observation must not be
	// mistaken for the lock-holding directory when deciding to persist.
	checkStateDir()

	// rollback individually restores verified reverse-order steps. It runs
	// with cancellation detached so user cancellation cannot strand partial
	// writes. It only touches items that still hold the value written by this
	// run; third-party changes are preserved and reported as rollbackFailed.
	rollback := func() error {
		var rbErrs []error
		for ai := len(applied) - 1; ai >= 0; ai-- {
			rec := applied[ai]
			idx := rec.idx
			step := rec.step
			key := step.Item.key()
			priorLive, lerr := inspectAdapter(rollbackCtx, m.adapter, hints)
			var rbErr error
			if lerr != nil {
				rbErr = fmt.Errorf("integration rollback inspect: %w", lerr)
			} else if verr := priorLive.validate(); verr != nil {
				rbErr = fmt.Errorf("integration rollback snapshot: %w", verr)
			} else {
				updateLive(priorLive)
				cur, present := lookupItem(priorLive, key)
				alreadyRestored := false
				switch step.Op {
				case StepCreate:
					if !present {
						alreadyRestored = true
					} else if cur != step.Item {
						rbErr = fmt.Errorf("%w: rollback target no longer holds the value written by this run", ErrPrecondition)
					}
				case StepUpdate:
					if present && step.Expected != nil && cur == *step.Expected {
						alreadyRestored = true
					} else if !present || cur != step.Item {
						rbErr = fmt.Errorf("%w: rollback target no longer holds the value written by this run", ErrPrecondition)
					}
				case StepDelete:
					if present && cur == step.Item {
						alreadyRestored = true
					} else if present {
						rbErr = fmt.Errorf("%w: rollback target differs from the deleted item", ErrPrecondition)
					}
				}
				if rbErr == nil && !alreadyRestored {
					if merr := m.adapter.Mutate(rollbackCtx, step.compensation()); merr != nil {
						rbErr = fmt.Errorf("integration rollback %s %s: %w", step.Op, step.Item.ID, merr)
					} else {
						after, aerr := inspectAdapter(rollbackCtx, m.adapter, hints)
						if aerr != nil {
							rbErr = fmt.Errorf("integration rollback verify: %w", aerr)
						} else if verr := after.validate(); verr != nil {
							rbErr = fmt.Errorf("integration rollback snapshot: %w", verr)
						} else {
							updateLive(after)
							cur, present := lookupItem(after, key)
							restored := false
							switch step.Op {
							case StepCreate:
								restored = !present
							case StepUpdate:
								restored = present && step.Expected != nil && cur == *step.Expected
							case StepDelete:
								restored = present && cur == step.Item
							}
							if !restored {
								rbErr = fmt.Errorf("%w: rollback did not restore the prior item state", ErrPrecondition)
							}
						}
					}
				}
			}
			if rbErr != nil {
				if rec.synthetic {
					// The planned step already failed with the adapter's error;
					// keep that failure visible and append the residual rollback
					// failure. The working claim for the observed residual is
					// retained so reconciliation persists it when it still
					// matches the live value (and drops it on a conflict).
					outcomes[idx].Status = StepRollbackFailed
					if outcomes[idx].Error != "" {
						outcomes[idx].Error += "; residual rollback: " + rbErr.Error()
					} else {
						outcomes[idx].Error = rbErr.Error()
					}
				} else {
					outcomes[idx].Status = StepRollbackFailed
					outcomes[idx].Error = rbErr.Error()
				}
				rbErrs = append(rbErrs, rbErr)
				continue
			}
			if !rec.synthetic {
				outcomes[idx].Status = StepRolledBack
				outcomes[idx].Error = ""
			}
			if rec.hadPrev {
				working[key] = rec.prev
			} else {
				delete(working, key)
			}
		}
		if len(rbErrs) > 0 {
			return fmt.Errorf("%w: %d step(s) could not be restored: %w", ErrRollbackFailed, len(rbErrs), errors.Join(rbErrs...))
		}
		return nil
	}

	doRollback := func() {
		if kind != PlanApply || rolledBack {
			return
		}
		rolledBack = true
		for {
			if rbErr := rollback(); rbErr != nil {
				failErr = errors.Join(failErr, rbErr)
			}
			inspectAfterOperation()
			before := len(applied)
			resolvePending()
			if liveUnknown || len(applied) == before {
				break
			}
			// A pending failed mutation was attributed from the post-rollback
			// observation and added a synthetic step; compensate it too.
		}
	}

	if kind == PlanApply && failErr != nil {
		doRollback()
	}
	checkStateDir()
	if kind == PlanApply && !rolledBack && failErr != nil {
		doRollback()
		checkStateDir()
	}
	if len(pendingFailures) > 0 {
		for _, p := range pendingFailures {
			msg := "residual state is unknown after bounded post-failure observations and final inspection; no additional write or ownership claim was made; manual inspection required"
			joinFail(fmt.Errorf("integration %s %s: %s", p.step.Op, p.step.Item.ID, msg))
			code := CodeOwnershipChanged
			if p.step.Op == StepCreate {
				code = CodeUnownedItem
			}
			result.Blockers = append(result.Blockers, Finding{
				Code:      code,
				Component: p.step.Item.Component,
				ItemID:    p.step.Item.ID,
				Message:   msg,
			})
			if outcomes[p.idx].Error != "" {
				outcomes[p.idx].Error += "; " + msg
			} else {
				outcomes[p.idx].Error = msg
			}
		}
		pendingFailures = nil
	}

	// Reconcile ownership claims with the observed live state. A claim is
	// retained only while the live item still matches its recorded
	// fingerprint; changed or missing items are released. When the final
	// inspection itself failed, keep the working claims instead of dropping
	// residuals against a stale snapshot; a later Inspect/Cleanup will
	// reconcile them against the real state.
	var entries []ownedEntry
	if liveUnknown {
		entries = sortedEntries(working)
	} else {
		entries = reconcileEntries(working, lastLive)
	}
	candidate := ownedState{
		Schema:          stateSchemaVersion,
		Platform:        info.Platform,
		AppVersion:      loaded.AppVersion,
		ManifestVersion: loaded.ManifestVersion,
		Desired:         loaded.Desired.clone(),
		Entries:         entries,
		LastPlanDigest:  loaded.LastPlanDigest,
	}
	if !loadedExists {
		candidate.AppVersion = ""
		candidate.ManifestVersion = ""
		candidate.Desired = Desired{}
	}
	updateMetadata := false
	if kind == PlanApply && failErr == nil {
		updateMetadata = true
		candidate.AppVersion = m.appVersion
		candidate.ManifestVersion = info.ManifestVersion
		candidate.Desired = desired.clone()
	}
	if kind == PlanCleanup && (failErr == nil || len(applied) > 0) {
		updateMetadata = true
		candidate.AppVersion = m.appVersion
		candidate.ManifestVersion = info.ManifestVersion
		candidate.Desired = Desired{}
	}
	// A failed apply can leave residual owned items when rollback itself
	// fails. Record current metadata when such residual items are first
	// persisted, so the retained claims are not reported as a stale version.
	if !loadedExists && len(candidate.Entries) > 0 && !updateMetadata {
		candidate.AppVersion = m.appVersion
		candidate.ManifestVersion = info.ManifestVersion
	}

	persisted := loaded
	persistedExists := loadedExists
	shouldSave := false
	if loadedExists {
		shouldSave = !sameOwnedExceptDigest(candidate, loaded)
	} else {
		shouldSave = len(candidate.Entries) > 0
	}
	if shouldSave && stateDirErr != nil {
		// The configured state path no longer names the locked directory.
		// Never persist into the old descriptor after detecting a swap; the
		// error was already joined into failErr and Apply has rolled back.
	} else if shouldSave {
		updated := normalizeOwnedState(candidate)
		if updateMetadata {
			updated.LastPlanDigest = confirm.PlanDigest
		}
		data, merr := marshalOwnedState(updated)
		if merr != nil {
			failErr = errors.Join(failErr, merr)
		} else if serr := dir.saveState(data, loadedExists, fileID); serr != nil {
			if kind == PlanApply && failErr == nil {
				// Never leave writes unrecorded: roll back and report both the
				// state-persistence failure and any rollback result.
				failErr = serr
				doRollback()
			} else {
				failErr = errors.Join(failErr, serr)
			}
		} else {
			persisted = updated
			persistedExists = true
		}
	}
	// Close the last window between a successful save (or a skipped save) and
	// building the result: a swap here must still surface as ErrStateChanged
	// and must not be reported complete.
	checkStateDir()
	if kind == PlanApply && !rolledBack && failErr != nil {
		doRollback()
	}

	finalState, stateErr := buildState(info, lastLive, persisted, persistedExists, m.appVersion)
	if stateErr != nil {
		failErr = errors.Join(failErr, stateErr)
	}
	result.Steps = outcomes
	result.State = finalState

	finalErr := failErr
	if len(recomputed.Blockers) > 0 {
		incomplete := fmt.Errorf("%w: %d item(s) were preserved or blocked; see blockers", ErrIncomplete, len(recomputed.Blockers))
		if finalErr == nil {
			finalErr = incomplete
		} else {
			finalErr = errors.Join(finalErr, incomplete)
		}
	}
	complete := finalErr == nil
	if complete {
		for _, o := range outcomes {
			if o.Status != StepApplied {
				complete = false
				break
			}
		}
	}
	result.Complete = complete
	if finalErr != nil {
		return result, finalErr
	}
	return result, nil
}
