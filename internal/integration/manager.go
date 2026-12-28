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
	live, err := m.adapter.Inspect(ctx)
	if err != nil {
		return PlatformInfo{}, Snapshot{}, ownedState{}, false, fmt.Errorf("integration adapter inspect: %w", err)
	}
	if err := live.validate(); err != nil {
		return PlatformInfo{}, Snapshot{}, ownedState{}, false, err
	}
	owned, exists, err := loadOwnedState(m.stateDir)
	if err != nil {
		return PlatformInfo{}, Snapshot{}, ownedState{}, false, err
	}
	if exists && owned.Platform != info.Platform {
		return PlatformInfo{}, Snapshot{}, ownedState{}, false, ErrStatePlatform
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
	idx     int
	prev    ownedEntry
	hadPrev bool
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
	live, err := m.adapter.Inspect(ctx)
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
	lastLive := cloneSnapshot(live)
	updateLive := func(s Snapshot) { lastLive = cloneSnapshot(s) }
	rollbackCtx := context.WithoutCancel(ctx)
	var failErr error

	for i := range recomputed.Steps {
		if err := ctx.Err(); err != nil {
			failErr = errors.Join(failErr, err)
			break
		}
		step := recomputed.Steps[i]
		fresh, ierr := m.adapter.Inspect(ctx)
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
		if merr := m.adapter.Mutate(ctx, step.mutation()); merr != nil {
			outcomes[i].Status = StepFailed
			outcomes[i].Error = merr.Error()
			e := fmt.Errorf("integration %s %s: %w", step.Op, step.Item.ID, merr)
			if kind == PlanApply {
				failErr = e
				if ctx.Err() != nil {
					failErr = errors.Join(failErr, ctx.Err())
				}
				break
			}
			failErr = errors.Join(failErr, e)
			if ctx.Err() != nil || errors.Is(merr, context.Canceled) || errors.Is(merr, context.DeadlineExceeded) {
				if ctx.Err() != nil {
					failErr = errors.Join(failErr, ctx.Err())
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
		key := step.Item.key()
		prev, had := working[key]
		if step.Op != StepDelete {
			working[key] = ownedEntry{Component: step.Item.Component, ID: step.Item.ID, Fingerprint: itemFingerprint(step.Item)}
		}
		applied = append(applied, appliedStep{idx: i, prev: prev, hadPrev: had})
		outcomes[i].Status = StepApplied
		outcomes[i].Error = ""

		after, aerr := m.adapter.Inspect(rollbackCtx)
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
		after, aerr := m.adapter.Inspect(rollbackCtx)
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
	inspectAfterOperation()

	// rollback individually restores verified reverse-order steps. It runs
	// with cancellation detached so user cancellation cannot strand partial
	// writes. It only touches items that still hold the value written by this
	// run; third-party changes are preserved and reported as rollbackFailed.
	rollback := func() error {
		var rbErrs []error
		for ai := len(applied) - 1; ai >= 0; ai-- {
			rec := applied[ai]
			idx := rec.idx
			step := outcomes[idx].Step
			key := step.Item.key()
			priorLive, lerr := m.adapter.Inspect(rollbackCtx)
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
						after, aerr := m.adapter.Inspect(rollbackCtx)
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
				outcomes[idx].Status = StepRollbackFailed
				outcomes[idx].Error = rbErr.Error()
				rbErrs = append(rbErrs, rbErr)
				continue
			}
			outcomes[idx].Status = StepRolledBack
			outcomes[idx].Error = ""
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

	if kind == PlanApply && failErr != nil {
		if rbErr := rollback(); rbErr != nil {
			failErr = errors.Join(failErr, rbErr)
		}
		inspectAfterOperation()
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
	if shouldSave {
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
				if rbErr := rollback(); rbErr != nil {
					failErr = errors.Join(failErr, rbErr)
				}
				inspectAfterOperation()
			} else {
				failErr = errors.Join(failErr, serr)
			}
		} else {
			persisted = updated
			persistedExists = true
		}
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
