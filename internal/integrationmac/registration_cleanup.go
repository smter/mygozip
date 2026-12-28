package integrationmac

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"mygozip/internal/integration"
)

// Registration cleanup is a separate, explicit uninstall step. It is not
// wired to integration.Manager: the core only knows the owned policy and
// election items, and a ContextMenu disable must not unregister the app or
// clear its static Open With declaration. The uninstall flow must first run
// core Cleanup (which ignores the election and removes owned items), then
// call PlanRegistrationCleanup and RemoveOwnedRegistration with explicit
// confirmation. Dragging the app to the Trash has no hook and never triggers
// this code.
const (
	RegistrationCleanupStepPluginkitRemove      = "pluginkit.remove"
	RegistrationCleanupStepLSRegisterUnregister = "lsregister.unregister"
)

// RegistrationCleanupRequest names the core ownership StateDir. The log is
// only read; its presence, schema, platform, and empty ownership claims are
// the ownership evidence that this installation managed the extension.
type RegistrationCleanupRequest struct {
	StateDir string `json:"stateDir"`
}

// RegisteredExtension is one parsed PlugInKit match for the self identifier.
type RegisteredExtension struct {
	Identifier string `json:"identifier"`
	Version    string `json:"version"`
	Path       string `json:"path"`
	Election   string `json:"election"`
}

// RegistrationCleanupStep is one fixed uninstall command.
type RegistrationCleanupStep struct {
	Op     string `json:"op"`
	Target string `json:"target"`
}

// RegistrationCleanupPlan is a read-only, digest-bound description of the
// uninstall cleanup of this installation's own extension registration and
// LaunchServices record. It comes from PlanRegistrationCleanup and is bound
// into RemoveOwnedRegistration by its Digest.
type RegistrationCleanupPlan struct {
	Platform            string                    `json:"platform"`
	BundlePath          string                    `json:"bundlePath"`
	AppexPath           string                    `json:"appexPath"`
	ExtensionIdentifier string                    `json:"extensionIdentifier"`
	TeamID              string                    `json:"teamId"`
	Election            string                    `json:"election"`
	Matches             []RegisteredExtension     `json:"matches"`
	OwnershipLogPath    string                    `json:"ownershipLogPath"`
	OwnershipLogDigest  string                    `json:"ownershipLogDigest"`
	Steps               []RegistrationCleanupStep `json:"steps"`
	Warnings            []string                  `json:"warnings,omitempty"`
	Digest              string                    `json:"digest"`
}

// RegistrationCleanupStepOutcome reports one fixed cleanup command.
type RegistrationCleanupStepOutcome struct {
	Step     RegistrationCleanupStep `json:"step"`
	Executed bool                    `json:"executed"`
	Error    string                  `json:"error,omitempty"`
}

// RegistrationCleanupResult reports the per-step outcomes and whether the
// self extension registration is gone from PlugInKit after the commands.
// LaunchServices database residuals are not observable from this package.
type RegistrationCleanupResult struct {
	Complete bool                             `json:"complete"`
	Steps    []RegistrationCleanupStepOutcome `json:"steps"`
	Warnings []string                         `json:"warnings,omitempty"`
}

type ownershipLog struct {
	Schema          *int              `json:"schema"`
	Platform        *string           `json:"platform"`
	AppVersion      *string           `json:"appVersion"`
	ManifestVersion *string           `json:"manifestVersion"`
	Desired         *ownershipDesired `json:"desired"`
	Entries         *[]ownershipEntry `json:"entries"`
	LastPlanDigest  json.RawMessage   `json:"lastPlanDigest,omitempty"`
}

type ownershipDesired struct {
	OpenWith     *bool           `json:"openWith"`
	ContextMenu  *bool           `json:"contextMenu"`
	CommandIDs   json.RawMessage `json:"commandIDs,omitempty"`
	LegacyExtras json.RawMessage `json:"legacyExtras,omitempty"`
	Language     json.RawMessage `json:"language,omitempty"`
}

type ownershipEntry struct {
	Component   *string `json:"component"`
	ID          *string `json:"id"`
	Fingerprint *string `json:"fingerprint"`
}

// readOwnershipEvidence strictly reads the core ownership log (read-only) and
// requires: a regular non-link file, schema 1, platform darwin, complete
// metadata, and no remaining ownership claims. That makes registration
// cleanup unavailable unless core Cleanup already completed.
func readOwnershipEvidence(stateDir, expectedManifest string) (path, digest string, err error) {
	if !validPathText(stateDir) || filepath.Base(stateDir) == "" {
		return "", "", fmt.Errorf("%w: state directory is not a clean absolute path", ErrInvalidConfig)
	}
	path = filepath.Join(stateDir, "integration-state.json")
	info, lerr := os.Lstat(path)
	if os.IsNotExist(lerr) {
		return "", "", fmt.Errorf("%w: no ownership log exists for this state directory", ErrRegistrationNotOwned)
	}
	if lerr != nil {
		return "", "", fmt.Errorf("%w: ownership log cannot be inspected", ErrRegistrationNotOwned)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return "", "", fmt.Errorf("%w: ownership log is a symlink or not a regular file", ErrRegistrationNotOwned)
	}
	if info.Size() > 1<<20 {
		return "", "", fmt.Errorf("%w: ownership log is too large", ErrRegistrationNotOwned)
	}
	data, rerr := os.ReadFile(path)
	if rerr != nil {
		return "", "", fmt.Errorf("%w: ownership log cannot be read", ErrRegistrationNotOwned)
	}
	sum := sha256.Sum256(data)
	digest = "sha256:" + hex.EncodeToString(sum[:])
	var raw ownershipLog
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if derr := dec.Decode(&raw); derr != nil {
		return "", "", fmt.Errorf("%w: ownership log is malformed", ErrRegistrationNotOwned)
	}
	var trailing any
	if derr := dec.Decode(&trailing); derr != io.EOF {
		return "", "", fmt.Errorf("%w: ownership log has trailing data", ErrRegistrationNotOwned)
	}
	if raw.Schema == nil || *raw.Schema != 1 || raw.Platform == nil || *raw.Platform != Platform || raw.AppVersion == nil || raw.ManifestVersion == nil || *raw.ManifestVersion == "" || *raw.ManifestVersion != expectedManifest || raw.Desired == nil || raw.Desired.OpenWith == nil || raw.Desired.ContextMenu == nil || raw.Entries == nil {
		return "", "", fmt.Errorf("%w: ownership log is not a completed %s integration log for the current manifest", ErrRegistrationNotOwned, Platform)
	}
	if len(*raw.Entries) != 0 {
		return "", "", fmt.Errorf("%w: the ownership log still has %d claim(s); run core Cleanup before registration cleanup", ErrRegistrationCleanupNotReady, len(*raw.Entries))
	}
	return path, digest, nil
}

func registrationPlanDigest(plan RegistrationCleanupPlan) (string, error) {
	material := plan
	material.Digest = ""
	data, err := json.Marshal(material)
	if err != nil {
		return "", fmt.Errorf("%w: registration cleanup plan cannot be encoded", ErrMalformedResult)
	}
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// PlanRegistrationCleanup is read-only. It returns a digest-bound plan to
// remove only the self extension registration and the self app LaunchServices
// record. It refuses unless: the self bundle/appex identity and Team verify;
// every PlugInKit match for the self identifier is the canonical self appex
// (no foreign copy, no duplicate); the core ownership log is valid, belongs to
// this platform, has no remaining ownership claims, and the live election is
// not still "use". Missing/corrupt state is never treated as ownership.
func (a *Adapter) PlanRegistrationCleanup(ctx context.Context, req RegistrationCleanupRequest) (RegistrationCleanupPlan, error) {
	if err := ctx.Err(); err != nil {
		return RegistrationCleanupPlan{}, fmt.Errorf("integrationmac: %w", err)
	}
	if !a.platform {
		return RegistrationCleanupPlan{}, fmt.Errorf("%w: registration cleanup is only available on darwin", ErrUnsupportedPlatform)
	}
	o := a.observe(ctx)
	if !o.bundleOK || !o.appexOK || !o.signingOK {
		return RegistrationCleanupPlan{}, fmt.Errorf("%w: the self bundle, extension, or trusted Team ID could not be verified", ErrSelfIdentity)
	}
	if o.pluginkitErr != nil {
		return RegistrationCleanupPlan{}, fmt.Errorf("%w: PlugInKit state could not be observed: %w", ErrObservation, o.pluginkitErr)
	}
	for _, instance := range o.instances {
		if instance.Path != a.appex {
			return RegistrationCleanupPlan{}, fmt.Errorf("%w: PlugInKit lists a foreign path for the self extension identifier", ErrSelfIdentity)
		}
	}
	if len(o.instances) > 1 {
		return RegistrationCleanupPlan{}, fmt.Errorf("%w: PlugInKit lists multiple instances for the self extension identifier", ErrSelfIdentity)
	}
	if o.selfInstance != nil && o.selfInstance.Election == electionUse {
		return RegistrationCleanupPlan{}, fmt.Errorf("%w: the extension election is still in use; run core Cleanup first", ErrRegistrationCleanupNotReady)
	}
	logPath, logDigest, err := readOwnershipEvidence(req.StateDir, a.manifestVersion)
	if err != nil {
		return RegistrationCleanupPlan{}, err
	}
	plan := RegistrationCleanupPlan{
		Platform:            Platform,
		BundlePath:          a.cfg.BundlePath,
		AppexPath:           a.appex,
		ExtensionIdentifier: ExtensionBundleIdentifier,
		TeamID:              a.cfg.ExpectedTeamID,
		OwnershipLogPath:    logPath,
		OwnershipLogDigest:  logDigest,
		Matches:             []RegisteredExtension{},
		Steps:               []RegistrationCleanupStep{},
		Warnings: []string{
			"LaunchServices database state is not observable here; lsregister -u success is accepted as the removal request being processed, and residuals require a real-machine check.",
			"PlugInKit may rediscover an appex that is still installed; deleting the app removes the source.",
			"The static Open With declaration remains in the app bundle; removing the app removes it.",
		},
	}
	if o.selfInstance != nil {
		plan.Election = string(o.selfInstance.Election)
		plan.Steps = append(plan.Steps, RegistrationCleanupStep{Op: RegistrationCleanupStepPluginkitRemove, Target: a.appex})
	}
	for _, instance := range o.instances {
		plan.Matches = append(plan.Matches, RegisteredExtension{Identifier: instance.Identifier, Version: instance.Version, Path: instance.Path, Election: string(instance.Election)})
	}
	plan.Steps = append(plan.Steps, RegistrationCleanupStep{Op: RegistrationCleanupStepLSRegisterUnregister, Target: a.cfg.BundlePath})
	digest, err := registrationPlanDigest(plan)
	if err != nil {
		return RegistrationCleanupPlan{}, err
	}
	plan.Digest = digest
	return plan, nil
}

// RemoveOwnedRegistration executes the confirmed, digest-bound registration
// cleanup. It requires Explicit=true and the exact plan digest, recomputes the
// plan (rejecting stale plans), re-validates identity and ownership evidence,
// and runs only the fixed pluginkit -r <self appex> and lsregister -u <self app>
// commands from the recomputed plan. A failure leaves a per-step result and an
// incomplete error; a retry needs a fresh plan.
func (a *Adapter) RemoveOwnedRegistration(ctx context.Context, plan RegistrationCleanupPlan, confirm integration.Confirmation) (RegistrationCleanupResult, error) {
	result := RegistrationCleanupResult{}
	if err := ctx.Err(); err != nil {
		return result, fmt.Errorf("integrationmac: %w", err)
	}
	if !a.platform {
		return result, fmt.Errorf("%w: registration cleanup is only available on darwin", ErrUnsupportedPlatform)
	}
	if !confirm.Explicit {
		return result, integration.ErrConfirmationRequired
	}
	if confirm.PlanDigest == "" || plan.Digest == "" || confirm.PlanDigest != plan.Digest {
		return result, integration.ErrConfirmationMismatch
	}
	if plan.Platform != Platform || plan.BundlePath != a.cfg.BundlePath || plan.AppexPath != a.appex || plan.ExtensionIdentifier != ExtensionBundleIdentifier || plan.TeamID != a.cfg.ExpectedTeamID {
		return result, fmt.Errorf("%w: registration cleanup plan does not match this adapter", ErrInvalidPlan)
	}
	if filepath.Base(plan.OwnershipLogPath) != "integration-state.json" {
		return result, fmt.Errorf("%w: registration cleanup plan has an unexpected ownership log path", ErrInvalidPlan)
	}
	if digested, derr := registrationPlanDigest(plan); derr != nil || digested != plan.Digest {
		return result, fmt.Errorf("%w: registration cleanup plan does not match its digest", ErrInvalidPlan)
	}
	fresh, err := a.PlanRegistrationCleanup(ctx, RegistrationCleanupRequest{StateDir: filepath.Dir(plan.OwnershipLogPath)})
	if err != nil {
		return result, err
	}
	if fresh.Digest != plan.Digest {
		return result, integration.ErrStalePlan
	}
	result.Warnings = fresh.Warnings
	var errs []error
	for _, step := range fresh.Steps {
		outcome := RegistrationCleanupStepOutcome{Step: step}
		var stepErr error
		switch step.Op {
		case RegistrationCleanupStepPluginkitRemove:
			if step.Target != a.appex {
				stepErr = fmt.Errorf("%w: unexpected pluginkit removal target", ErrMalformedResult)
			} else {
				stepErr = runFixed(ctx, a.deps.Runner, pluginkitRemoveCommand(a.appex))
			}
		case RegistrationCleanupStepLSRegisterUnregister:
			if step.Target != a.cfg.BundlePath {
				stepErr = fmt.Errorf("%w: unexpected LaunchServices target", ErrMalformedResult)
			} else {
				stepErr = runFixed(ctx, a.deps.Runner, lsregisterUnregisterCommand(a.cfg.BundlePath))
			}
		default:
			stepErr = fmt.Errorf("%w: unknown registration cleanup step", ErrMalformedResult)
		}
		if stepErr != nil {
			outcome.Error = stepErr.Error()
			errs = append(errs, stepErr)
		} else {
			outcome.Executed = true
		}
		result.Steps = append(result.Steps, outcome)
	}
	after := a.observe(ctx)
	switch {
	case after.pluginkitErr != nil:
		errs = append(errs, fmt.Errorf("%w: PlugInKit state could not be verified after registration cleanup: %w", ErrObservation, after.pluginkitErr))
	case after.selfInstance != nil:
		errs = append(errs, fmt.Errorf("%w: the self extension is still listed by PlugInKit after registration cleanup", ErrRegistrationCleanupIncomplete))
	}
	if len(errs) > 0 {
		result.Complete = false
		return result, errors.Join(append([]error{ErrRegistrationCleanupIncomplete}, errs...)...)
	}
	result.Complete = true
	return result, nil
}
