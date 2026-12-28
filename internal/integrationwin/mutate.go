package integrationwin

import (
	"context"
	"fmt"

	"mygozip/internal/integration"
)

// Mutate performs exactly one self-scoped compare-and-set item mutation.
//
// Windows has no registry transaction or compare-and-swap. The precondition
// read and the single-value write/delete are separate operations; another
// process can change the value between them. This narrow race is accepted,
// documented, and not hidden: the adapter never claims global atomicity or an
// OS sandbox. The core's cooperative lock serializes cooperating callers and
// the adapter re-reads the value after every change, returning success only
// when the live state exactly matches the requested item.
//
// A failed mutation is attributed only when the adapter can prove the exact
// observed self item: it returns integration.PartialMutationError with
// Residual copied from the real observed item when the observed value is
// exactly the requested item. Any other observation (including absence,
// unknown intermediate state, or a value that differs from both the
// precondition and the requested item) is returned as a plain error without a
// boolean-only attestation, so the core preserves third-party or unknown state.
func (a *Adapter) Mutate(ctx context.Context, mutation integration.Mutation) error {
	if a.unsupported {
		return ErrUnsupported
	}
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("integrationwin: %w", err)
	}
	if err := validateMutationShape(mutation); err != nil {
		return err
	}
	parsed, err := parseItem(mutation.Item, a.cfg)
	if err != nil {
		return err
	}
	switch mutation.Op {
	case integration.MutationCreate, integration.MutationUpdate:
		if err := a.cfg.validateTargetValue(parsed); err != nil {
			return err
		}
		if err := a.preflightWrite(ctx, parsed); err != nil {
			return err
		}
	case integration.MutationDelete:
		if err := a.cfg.validateDeleteValue(parsed); err != nil {
			return err
		}
	default:
		return fmt.Errorf("%w: unknown mutation operation", ErrInvalidItem)
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("integrationwin: %w", err)
	}
	if parsed.kind == kindMSIXPackage {
		return a.mutatePackage(ctx, mutation, parsed)
	}
	return a.mutateRegistry(ctx, mutation, parsed)
}

func validateMutationShape(m integration.Mutation) error {
	switch m.Op {
	case integration.MutationCreate:
		if m.Expect.Present || m.Expect.Value != "" {
			return fmt.Errorf("%w: create requires an absent precondition", ErrInvalidItem)
		}
	case integration.MutationUpdate:
		if !m.Expect.Present || m.Expect.Value == "" {
			return fmt.Errorf("%w: update requires a present precondition value", ErrInvalidItem)
		}
	case integration.MutationDelete:
		if !m.Expect.Present || m.Expect.Value == "" {
			return fmt.Errorf("%w: delete requires a present precondition value", ErrInvalidItem)
		}
		if m.Expect.Value != m.Item.Value {
			return fmt.Errorf("%w: delete precondition must equal the observed item value", ErrInvalidItem)
		}
	default:
		return fmt.Errorf("%w: unknown mutation operation", ErrInvalidItem)
	}
	return nil
}

// preflightWrite rejects registry writes for components that Info would report
// as blocked or that the current Windows version/strategy must not use. Delete
// operations never call this, so obsolete own items remain cleanable when a
// signing tool or DLL is missing.
func (a *Adapter) preflightWrite(ctx context.Context, p parsedItem) error {
	switch p.kind {
	case kindProgID, kindProgIDIcon, kindProgIDCommand, kindOpenWithCandidate:
		return nil
	case kindMSIXPackage:
		return nil // validated and checked in mutatePackage
	case kindLegacyInproc, kindLegacyThreading, kindLegacyHandlerFile, kindLegacyHandlerDir, kindPolicy:
		cm, err := a.contextMenuInfo(ctx)
		if err != nil {
			return err
		}
		if cm.Blocked != nil {
			return fmt.Errorf("%w: context menu integration is blocked (%s)", ErrUnexpectedState, cm.Blocked.Code)
		}
		if p.kind == kindPolicy {
			if cm.Mode != ModeLegacyContextMenu && cm.Mode != ModeSignedSparseMSIX {
				return fmt.Errorf("%w: context menu mode is unavailable", ErrUnexpectedState)
			}
			return nil
		}
		if cm.Mode != ModeLegacyContextMenu {
			return fmt.Errorf("%w: legacy context menu registration is not used on this Windows version", ErrUnexpectedState)
		}
		return nil
	default:
		return fmt.Errorf("%w: unknown item kind", ErrInvalidItem)
	}
}

func partialMutationError(err error, observed integration.Item) error {
	residual := observed
	return &integration.PartialMutationError{Err: err, Residual: &residual}
}

func registryItemFor(component integration.Component, key, valueName string, rv RegistryValue) integration.Item {
	return integration.Item{
		Component: component,
		ID:        integration.ItemID(regItemID(key, valueName)),
		Value:     encodeRegValue(rv),
	}
}

func (a *Adapter) observeRegistry(ctx context.Context, key, valueName string) (RegistryValue, bool, error) {
	return a.deps.Registry.Get(ctx, key, valueName)
}

func (a *Adapter) mutateRegistry(ctx context.Context, m integration.Mutation, p parsedItem) error {
	component := p.component()
	current, present, err := a.observeRegistry(ctx, p.key, p.valueName)
	if err != nil {
		return fmt.Errorf("integrationwin: read current own value: %w", err)
	}
	currentValue := ""
	if present {
		currentValue = encodeRegValue(current)
	}
	switch m.Op {
	case integration.MutationCreate:
		if present {
			return fmt.Errorf("%w: the value already exists", integration.ErrPrecondition)
		}
	case integration.MutationUpdate, integration.MutationDelete:
		if !present || currentValue != m.Expect.Value {
			return fmt.Errorf("%w: the current value differs from the expected precondition", integration.ErrPrecondition)
		}
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("integrationwin: %w", err)
	}

	switch m.Op {
	case integration.MutationCreate, integration.MutationUpdate:
		target, err := decodeRegValue(m.Item.Value)
		if err != nil {
			return err
		}
		var writes discoveryWrites
		openWithTarget := p.kind == kindProgID || p.kind == kindProgIDIcon || p.kind == kindProgIDCommand || p.kind == kindOpenWithCandidate
		if openWithTarget {
			writes, err = a.ensureDiscoveryForWrite(ctx, p.ext)
			if err != nil {
				// Metadata may have been partially written (markers before the
				// index, index before the value). Roll back only what this call
				// wrote and only while no own value is live; the error stays
				// visible either way.
				a.rollbackDiscoveryWrites(ctx, writes, p.ext)
				return err
			}
		}
		if err := ctx.Err(); err != nil {
			if openWithTarget {
				a.rollbackDiscoveryWrites(ctx, writes, p.ext)
			}
			return fmt.Errorf("integrationwin: %w", err)
		}
		setErr := a.deps.Registry.Set(ctx, p.key, p.valueName, target)
		// Observe truth after the single-value write, whether or not Set reported
		// an error. This is the only evidence used for success or attribution.
		observed, obsPresent, obsErr := a.observeRegistry(ctx, p.key, p.valueName)
		if setErr != nil {
			if openWithTarget {
				a.rollbackDiscoveryWrites(ctx, writes, p.ext)
			}
			if obsErr != nil || !obsPresent {
				return fmt.Errorf("integrationwin: write own value failed: %w", setErr)
			}
			observedValue := encodeRegValue(observed)
			if observedValue == m.Item.Value {
				return partialMutationError(setErr, registryItemFor(component, p.key, p.valueName, observed))
			}
			// The observation matches neither the requested item nor proves a
			// self-only remainder. Return a plain error; third-party or unknown
			// state is preserved by the core.
			return fmt.Errorf("integrationwin: write own value failed: %w", setErr)
		}
		if obsErr != nil {
			return fmt.Errorf("integrationwin: verify own value after write: %w", obsErr)
		}
		if !obsPresent || encodeRegValue(observed) != m.Item.Value {
			return fmt.Errorf("%w: the value did not match the requested item after the write", ErrUnexpectedState)
		}
		return nil

	case integration.MutationDelete:
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("integrationwin: %w", err)
		}
		delErr := a.deps.Registry.Delete(ctx, p.key, p.valueName)
		_, obsPresent, obsErr := a.observeRegistry(ctx, p.key, p.valueName)
		if delErr != nil {
			// Never attach a boolean-only attestation. The core's delete
			// semantics attribute only observed absence.
			return fmt.Errorf("integrationwin: delete own value failed: %w", delErr)
		}
		if obsErr != nil {
			return fmt.Errorf("integrationwin: verify own value after delete: %w", obsErr)
		}
		if obsPresent {
			return fmt.Errorf("%w: the value still exists after the delete", ErrUnexpectedState)
		}
		for _, key := range p.pruneKeysForConfig(a.cfg) {
			if err := a.deps.Registry.DeleteKeyIfEmpty(ctx, key); err != nil {
				return fmt.Errorf("integrationwin: prune own empty key: %w", err)
			}
		}
		if p.kind == kindProgID || p.kind == kindProgIDIcon || p.kind == kindProgIDCommand || p.kind == kindOpenWithCandidate {
			if err := a.cleanupDiscoveryIfNoValues(ctx); err != nil {
				return err
			}
		}
		if p.kind == kindPolicy {
			if err := a.deps.Registry.DeleteKeyIfEmpty(ctx, integrationKeyPath); err != nil {
				return fmt.Errorf("integrationwin: prune own empty integration key: %w", err)
			}
		}
		return nil
	default:
		return fmt.Errorf("%w: unknown mutation operation", ErrInvalidItem)
	}
}

func equalStringSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (a *Adapter) anyOpenWithValues(ctx context.Context, exts []string) (bool, error) {
	for _, ext := range exts {
		live, err := a.hasAnyOpenWithValue(ctx, ext)
		if err != nil {
			return false, err
		}
		if live {
			return true, nil
		}
	}
	return false, nil
}

// packageState is the current single-package observation used for CAS and
// post-verification.
type packageState struct {
	present bool
	item    integration.Item
}

func (a *Adapter) observePackage(ctx context.Context) (packageState, error) {
	rows, err := a.queryPackages(ctx)
	if err != nil {
		return packageState{}, err
	}
	if len(rows) == 0 {
		return packageState{}, nil
	}
	if len(rows) > 1 {
		return packageState{}, fmt.Errorf("%w: more than one installed package matches the MyGoZip identity", ErrUnexpectedState)
	}
	row := rows[0]
	if row.Name != a.cfg.packageSpec.Name {
		return packageState{}, fmt.Errorf("%w: package query returned an unexpected identity", ErrUnexpectedState)
	}
	spec := row.packageSpec()
	value, err := encodePackageItem(spec)
	if err != nil {
		return packageState{}, fmt.Errorf("%w: installed package state is malformed", ErrUnexpectedState)
	}
	return packageState{
		present: true,
		item: integration.Item{
			Component: integration.ComponentContextMenu,
			ID:        integration.ItemID(msixItemPrefix + spec.Name),
			Value:     value,
		},
	}, nil
}

func (a *Adapter) mutatePackage(ctx context.Context, m integration.Mutation, p parsedItem) error {
	if m.Op != integration.MutationDelete {
		cm, err := a.contextMenuInfo(ctx)
		if err != nil {
			return err
		}
		if cm.Mode != ModeSignedSparseMSIX {
			return fmt.Errorf("%w: the signed sparse MSIX strategy is not active on this Windows version", ErrUnexpectedState)
		}
		if cm.Blocked != nil {
			return fmt.Errorf("%w: context menu integration is blocked (%s)", ErrUnexpectedState, cm.Blocked.Code)
		}
	}
	state, err := a.observePackage(ctx)
	if err != nil {
		return err
	}
	switch m.Op {
	case integration.MutationCreate:
		if state.present {
			return fmt.Errorf("%w: the package is already registered", integration.ErrPrecondition)
		}
	case integration.MutationUpdate, integration.MutationDelete:
		if !state.present || state.item.Value != m.Expect.Value {
			return fmt.Errorf("%w: the installed package differs from the expected precondition", integration.ErrPrecondition)
		}
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("integrationwin: %w", err)
	}

	switch m.Op {
	case integration.MutationCreate, integration.MutationUpdate:
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("integrationwin: %w", err)
		}
		addErr := a.addPackage(ctx, p.pkg)
		after, obsErr := a.observePackage(ctx)
		if addErr != nil {
			if obsErr != nil {
				return fmt.Errorf("integrationwin: package deployment failed and the state is unknown: %w", addErr)
			}
			if after.present && after.item.Value == m.Item.Value {
				// The exact real observed state equals the requested package:
				// bind the attestation to that snapshot. Any other observation
				// is returned as a plain error and preserved.
				return partialMutationError(addErr, after.item)
			}
			return fmt.Errorf("integrationwin: package deployment failed: %w", addErr)
		}
		if obsErr != nil {
			return fmt.Errorf("integrationwin: verify package after deployment failed: %w", obsErr)
		}
		if !after.present || after.item.Value != m.Item.Value {
			return fmt.Errorf("%w: the package did not match the requested item after deployment", ErrUnexpectedState)
		}
		return nil

	case integration.MutationDelete:
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("integrationwin: %w", err)
		}
		removeErr := a.removePackage(ctx, p.pkg)
		after, obsErr := a.observePackage(ctx)
		if removeErr != nil {
			return fmt.Errorf("integrationwin: package removal failed: %w", removeErr)
		}
		if obsErr != nil {
			return fmt.Errorf("integrationwin: verify package after removal failed: %w", obsErr)
		}
		if after.present {
			return fmt.Errorf("%w: the package is still registered after removal", ErrUnexpectedState)
		}
		return nil
	default:
		return fmt.Errorf("%w: unknown mutation operation", ErrInvalidItem)
	}
}
