package integrationmac

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"mygozip/internal/integration"
)

var _ integration.Adapter = (*Adapter)(nil)

// observation is one read-only probe of the self bundle, embedded extension,
// code signatures, App Group preconditions, static Open With declaration, and
// PlugInKit registration/election.
type observation struct {
	supported bool

	bundleReason       string
	appexReason        string
	signingReason      string
	appGroupReason     string
	sdkReason          string
	registrationReason string

	bundleOK   bool
	appexOK    bool
	signingOK  bool
	appGroupOK bool
	sdkOK      bool

	appInfoErr   error
	appexInfoErr error
	signingErr   error
	pluginkitErr error

	openWith openWithState

	instances    []extensionInstance
	selfInstance *extensionInstance

	appSignature   SignatureInfo
	appexSignature SignatureInfo
}

func reason(code, message string) integration.Reason {
	return integration.Reason{Code: code, Message: message}
}

func hasDeveloperIDAuthority(authorities []string) bool {
	for _, authority := range authorities {
		if strings.HasPrefix(authority, "Developer ID Application:") {
			return true
		}
	}
	return false
}

func trustedSignature(sig SignatureInfo, teamID, identifier string) bool {
	return teamID != "" && sig.TeamID == teamID && sig.Identifier == identifier && !sig.AdHoc && hasDeveloperIDAuthority(sig.Authorities)
}

// validAppGroupForTeam enforces the macOS 13+ Team-prefixed form
// <ExpectedTeamID>.<reverse-DNS>. A bare group. identifier (iOS style), a
// fixture, a placeholder, or any other Team prefix is rejected; this adapter
// never synthesizes a Team, provisioning, or group name.
func validAppGroupForTeam(appGroup, teamID string) bool {
	if appGroup == "" || teamID == "" || !appGroupPattern.MatchString(appGroup) || strings.Contains(appGroup, "..") {
		return false
	}
	lower := strings.ToLower(appGroup)
	for _, marker := range []string{"fixture", "placeholder", "unverified", "changeme", "${", "example"} {
		if strings.Contains(lower, marker) {
			return false
		}
	}
	if !strings.HasPrefix(appGroup, teamID+".") {
		return false
	}
	suffix := appGroup[len(teamID)+1:]
	if suffix == "" || strings.HasPrefix(suffix, ".") || strings.HasSuffix(suffix, ".") || strings.Contains(suffix, "..") {
		return false
	}
	return true
}

func canonicalDir(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("not a real directory")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	if resolved != path {
		return fmt.Errorf("path is not canonical")
	}
	return nil
}

func canonicalFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return fmt.Errorf("not a regular file")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	if resolved != path {
		return fmt.Errorf("path is not canonical")
	}
	return nil
}

// readInfoPlist verifies the bundle directory and its Contents/Info.plist are
// canonical, non-link files, then reads the plist through fixed plutil JSON.
func (a *Adapter) readInfoPlist(ctx context.Context, bundlePath string) (infoPlist, error) {
	if err := canonicalDir(bundlePath); err != nil {
		return infoPlist{}, fmt.Errorf("%w: bundle directory is not canonical", ErrSelfIdentity)
	}
	infoPath := filepath.Join(bundlePath, "Contents", "Info.plist")
	if err := canonicalFile(infoPath); err != nil {
		return infoPlist{}, fmt.Errorf("%w: Info.plist is not a canonical regular file", ErrSelfIdentity)
	}
	result, err := a.deps.Runner.Run(ctx, plutilJSONCommand(infoPath))
	if err != nil {
		return infoPlist{}, fmt.Errorf("%w: %s: %w", ErrFixedCommand, CmdPlutilJSON, err)
	}
	if err := commandFailed(CmdPlutilJSON, result); err != nil {
		return infoPlist{}, fmt.Errorf("%w: Info.plist could not be read", ErrMalformedResult)
	}
	return parseInfoPlistJSON(result.Stdout)
}

func (a *Adapter) observe(ctx context.Context) *observation {
	o := &observation{supported: a.platform}
	if !a.platform {
		return o
	}
	// 1. Self app bundle and static Open With declaration.
	bundleInfo, err := a.readInfoPlist(ctx, a.cfg.BundlePath)
	if err == nil && bundleInfo.BundleIdentifier != AppBundleIdentifier {
		err = fmt.Errorf("%w: app bundle identifier is not the self identifier", ErrSelfIdentity)
	}
	if err != nil {
		o.appInfoErr = err
		o.bundleReason = ReasonSelfBundleUnsafe
	} else {
		o.bundleOK = true
		o.openWith = parseOpenWith(bundleInfo.DocumentTypes)
	}
	// 2. Embedded extension bundle identity and Finder Sync extension point.
	appexInfo, err := a.readInfoPlist(ctx, a.appex)
	if err == nil && appexInfo.BundleIdentifier != ExtensionBundleIdentifier {
		err = fmt.Errorf("%w: extension bundle identifier is not the self identifier", ErrSelfIdentity)
	}
	if err != nil {
		o.appexInfoErr = err
		o.appexReason = ReasonAppexInvalid
	} else {
		o.appexOK = true
		if appexInfo.Extension == nil || appexInfo.Extension.PointIdentifier != ExtensionPointIdentifier || appexInfo.Extension.PrincipalClass != ExtensionPrincipalClass {
			o.sdkReason = ReasonFinderSyncSDKUnavailable
		} else {
			o.sdkOK = true
		}
	}
	// 3. Code signatures and entitlements.
	appSig, appSigErr := a.deps.Signatures.Read(ctx, a.cfg.BundlePath)
	appexSig, appexSigErr := a.deps.Signatures.Read(ctx, a.appex)
	o.appSignature, o.appexSignature = appSig, appexSig
	switch {
	case a.cfg.ExpectedTeamID == "":
		o.signingReason = ReasonTrustedSigningMissing
	case appSigErr != nil || appexSigErr != nil:
		o.signingErr = errors.Join(appSigErr, appexSigErr)
		o.signingReason = ReasonTrustedSigningMissing
	case !trustedSignature(appSig, a.cfg.ExpectedTeamID, AppBundleIdentifier) || !trustedSignature(appexSig, a.cfg.ExpectedTeamID, ExtensionBundleIdentifier):
		o.signingReason = ReasonTrustedSigningMissing
	default:
		o.signingOK = true
	}
	// 4. App Group prerequisites. Entitlement and Team presence is only a
	// precondition; it is not proof of runtime App Group authorization.
	switch {
	case a.cfg.AppGroup == "":
		o.appGroupReason = ReasonAppGroupMissing
	case !validAppGroupForTeam(a.cfg.AppGroup, a.cfg.ExpectedTeamID):
		o.appGroupReason = ReasonAppGroupFormat
	case !o.signingOK || !o.bundleOK || !o.appexOK ||
		!containsString(appSig.AppGroups, a.cfg.AppGroup) || !containsString(appexSig.AppGroups, a.cfg.AppGroup) || !appexSig.Sandbox:
		o.appGroupReason = ReasonAppGroupUnauthorized
	default:
		dirs, dirErr := checkContainerDirs(a.home, a.cfg.AppGroup)
		switch {
		case dirErr != nil:
			o.appGroupReason = ReasonAppGroupContainerUnsafe
		case !dirs:
			o.appGroupReason = ReasonAppGroupContainerMissing
		default:
			o.appGroupOK = true
		}
	}
	// 5. PlugInKit registration and user election for the self identifier.
	result, runErr := a.deps.Runner.Run(ctx, pluginkitMatchCommand())
	switch {
	case runErr != nil:
		o.pluginkitErr = fmt.Errorf("%w: %s: %w", ErrFixedCommand, CmdPluginkitMatch, runErr)
		o.registrationReason = ReasonObservationFailed
	case result.ExitCode != 0:
		o.pluginkitErr = fmt.Errorf("%w: %s exited with status %d", ErrFixedCommand, CmdPluginkitMatch, result.ExitCode)
		o.registrationReason = ReasonObservationFailed
	default:
		instances, parseErr := parsePluginkitMatch(result.Stdout, ExtensionBundleIdentifier)
		if parseErr != nil {
			o.pluginkitErr = parseErr
			o.registrationReason = ReasonObservationFailed
			break
		}
		o.instances = instances
		switch {
		case len(instances) == 0:
			o.registrationReason = ReasonExtensionNotRegistered
		case len(instances) > 1:
			o.registrationReason = ReasonExtensionIdentityConflict
		default:
			instance := instances[0]
			if instance.Path != a.appex {
				o.registrationReason = ReasonExtensionIdentityConflict
			} else {
				o.selfInstance = &instance
			}
		}
	}
	return o
}

func (o *observation) blockedReason() string {
	for _, code := range []string{o.bundleReason, o.appexReason, o.signingReason, o.appGroupReason, o.sdkReason, o.registrationReason} {
		if code != "" {
			return code
		}
	}
	return ""
}

// selfElectionUse reports whether the live PlugInKit instance is provably the
// self extension and its user election is "use". It is the only condition
// under which the election is reported as an owned item.
func selfElectionUse(o *observation) bool {
	return o.bundleOK && o.appexOK && o.signingOK && o.selfInstance != nil && o.selfInstance.Election == electionUse
}

func blockedMessage(code string) string {
	switch code {
	case ReasonSelfBundleUnsafe:
		return "The configured self app bundle is missing, not canonical, a symlink, unreadable, or has an unexpected bundle identifier."
	case ReasonAppexInvalid:
		return "The embedded Finder Sync extension is missing, not canonical, unreadable, or has an unexpected bundle identifier."
	case ReasonTrustedSigningMissing:
		return "A trusted Developer ID signature with the configured Team ID is required for the app and extension; an ad-hoc signature, an unset Team ID, or a missing configured Team ID is not accepted."
	case ReasonAppGroupMissing:
		return "No shared App Group ID is configured; a real Team-prefixed identifier is required and is never synthesized."
	case ReasonAppGroupFormat:
		return "The App Group ID must use the macOS 13+ <ExpectedTeamID>.<reverse-DNS> form with the exact expected Team ID; fixture, placeholder, and group.-only values are rejected."
	case ReasonAppGroupUnauthorized:
		return "The app and extension signatures/entitlements do not both contain the configured App Group, or the extension lacks the sandbox entitlement."
	case ReasonAppGroupContainerMissing:
		return "The App Group container does not exist in this user account; the adapter does not create or synthesize a container."
	case ReasonAppGroupContainerUnsafe:
		return "An App Group container path component is a symlink or not a directory; nothing will be read or written through it."
	case ReasonFinderSyncSDKUnavailable:
		return "The extension does not declare the Finder Sync extension point and principal class; a Finder Sync SDK build is required for the context menu."
	case ReasonExtensionIdentityConflict:
		return "PlugInKit reports another instance or path for this extension identifier; nothing will be changed."
	case ReasonExtensionNotRegistered:
		return "PlugInKit does not list the self extension yet; launch the signed app from its bundle so the embedded extension is discovered."
	case ReasonObservationFailed:
		return "The fixed PlugInKit query could not be completed or its output was not in the expected verbose format; state is not guessed."
	default:
		return "A required integration precondition is not met."
	}
}

// Info reports per-component capabilities and prerequisites. It is read-only,
// deterministic for a given build/environment, and never claims the native
// UserDefaults suite has been read or that Finder loaded the extension.
func (a *Adapter) Info(ctx context.Context) (integration.PlatformInfo, error) {
	if err := ctx.Err(); err != nil {
		return integration.PlatformInfo{}, fmt.Errorf("integrationmac: %w", err)
	}
	info := integration.PlatformInfo{Platform: Platform, ManifestVersion: a.manifestVersion}
	if !a.platform {
		note := reason(ReasonUnsupportedPlatform, "The macOS integration adapter is only available on darwin.")
		info.OpenWith = integration.ComponentInfo{Supported: false, Notes: []integration.Reason{note}}
		info.ContextMenu = integration.ComponentInfo{Supported: false, Notes: []integration.Reason{note}}
		return info, nil
	}
	o := a.observe(ctx)
	info.OpenWith = a.openWithInfo(o)
	info.ContextMenu = a.contextMenuInfo(o)
	return info, nil
}

func (a *Adapter) openWithInfo(o *observation) integration.ComponentInfo {
	notes := []integration.Reason{
		reason(ReasonStaticOpenWith, "Open With is a static CFBundleDocumentTypes declaration (Viewer + Alternate) registered by LaunchServices when the app bundle is discovered; it cannot be toggled at runtime and is removed only with the app."),
		reason(ReasonDefaultHandlerUntouched, "MyGoZip never writes a default handler, LSSetDefault*, duti, or the user preferences domain; existing user defaults are preserved."),
		reason(ReasonMacOSVersionUnverified, "Command arguments and output formats were checked against the macOS 27.2 tools and the documented pluginkit manual; the macOS 13+ real-machine matrix is still required."),
	}
	if o.bundleReason != "" {
		notes = append(notes, reason(ReasonSelfBundleUnsafe, "The self app bundle or its Info.plist could not be verified; no Open With declaration is reported."))
	}
	if o.openWith.Default > 0 {
		notes = append(notes, reason(ReasonOpenWithDefaultFound, "The bundle contains a document type without LSHandlerRank=Alternate; only Viewer + Alternate entries count as present."))
	}
	return integration.ComponentInfo{
		Supported: true,
		ReadOnly:  true,
		Present:   o.openWith.Alternate > 0,
		Mode:      ModeOpenWithStaticAlternate,
		Notes:     notes,
	}
}

func (a *Adapter) contextMenuInfo(o *observation) integration.ComponentInfo {
	notes := []integration.Reason{
		reason(ReasonFinderSyncLoadingUnknown, "Finder Sync loading in Finder is not observable through pluginkit; an election is not proof that Finder loaded the menu."),
		reason(ReasonFinderSyncFileProviderLimit, "Finder Sync may not appear in FileProvider-backed locations such as iCloud Drive or synced Desktop/Documents."),
		reason(ReasonCleanupExplicitEntry, "Dragging the app to the Trash has no cleanup hook; use the explicit cleanup entry (core Cleanup then registration cleanup) before removing the app."),
		reason(ReasonNoFullDiskAccess, "The Finder Sync extension is sandboxed; no Full Disk Access or temporary sandbox exception is requested."),
		reason(ReasonPolicyVisibilityUnverified, "Applied policy is verified only as the App Group preferences file content; cfprefsd caching and the native UserDefaults(suiteName:) read are not verified at runtime."),
		reason(ReasonMacOSVersionUnverified, "Command arguments and output formats were checked against the macOS 27.2 tools and the documented pluginkit manual; the macOS 13+ real-machine matrix is still required."),
	}
	info := integration.ComponentInfo{Supported: true, Mode: ModeFinderSync, Notes: notes}
	if code := o.blockedReason(); code != "" {
		blocked := reason(code, blockedMessage(code))
		info.Blocked = &blocked
	}
	return info
}

func findItem(items []integration.Item, component integration.Component, id integration.ItemID) (integration.Item, bool) {
	for _, item := range items {
		if item.Component == component && item.ID == id {
			return item, true
		}
	}
	return integration.Item{}, false
}

// inspectWithObs returns only provably self items: the shared policy key when
// the App Group preconditions hold, and the use election when the PlugInKit
// instance is the canonical self appex with a trusted self Team. A missing
// file or an existing but unelected bundle is never reported as enabled.
func (a *Adapter) inspectWithObs(ctx context.Context) ([]integration.Item, *observation, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, fmt.Errorf("integrationmac: %w", err)
	}
	if !a.platform {
		return nil, &observation{supported: false}, nil
	}
	o := a.observe(ctx)
	if o.appInfoErr != nil {
		return nil, o, fmt.Errorf("%w: the self app Info.plist could not be verified", ErrObservation)
	}
	if o.pluginkitErr != nil {
		return nil, o, fmt.Errorf("%w: PlugInKit state could not be observed: %w", ErrObservation, o.pluginkitErr)
	}
	var items []integration.Item
	if o.appGroupOK {
		state, err := a.deps.Store.ReadPolicy(ctx, a.cfg.AppGroup)
		if err != nil {
			return nil, o, fmt.Errorf("%w: shared policy could not be observed: %w", ErrObservation, err)
		}
		if state.PolicyPresent {
			items = append(items, integration.Item{Component: integration.ComponentContextMenu, ID: integration.ItemID(PolicyItemID), Value: state.Policy})
		}
	}
	if selfElectionUse(o) {
		items = append(items, integration.Item{Component: integration.ComponentContextMenu, ID: integration.ItemID(ElectionItemID), Value: ElectionUse})
	}
	return items, o, nil
}

// Inspect implements integration.Adapter. It never writes and never creates
// the App Group container.
func (a *Adapter) Inspect(ctx context.Context) (integration.Snapshot, error) {
	items, _, err := a.inspectWithObs(ctx)
	if err != nil {
		return integration.Snapshot{}, err
	}
	return integration.Snapshot{Items: items}, nil
}

// PolicyItemID is a pure read-only capability used by the core trusted policy
// view. It names the stable context-menu item carrying the canonical shared
// policy document; it performs no I/O, reads no value, and grants no ownership.
func (a *Adapter) PolicyItemID() integration.ItemID {
	return integration.ItemID(PolicyItemID)
}

// Compile implements integration.Adapter. Open With is read-only and never
// yields items; the context menu yields the canonical policy item and the use
// election only when every prerequisite is satisfied.
func (a *Adapter) Compile(ctx context.Context, desired integration.Desired) ([]integration.Item, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("integrationmac: %w", err)
	}
	if !a.platform {
		return nil, nil
	}
	o := a.observe(ctx)
	if o.blockedReason() != "" || !desired.ContextMenu {
		return nil, nil
	}
	policy, err := integration.ResolvePolicy(desired, a.manifestVersion)
	if err != nil {
		return nil, err
	}
	data, err := integration.MarshalPolicy(policy)
	if err != nil {
		return nil, err
	}
	return []integration.Item{
		{Component: integration.ComponentContextMenu, ID: integration.ItemID(PolicyItemID), Value: string(data)},
		{Component: integration.ComponentContextMenu, ID: integration.ItemID(ElectionItemID), Value: ElectionUse},
	}, nil
}

// Mutate implements integration.Adapter: one compare-and-set item operation.
// Every mutation re-reads live state before and after the fixed command; the
// narrow pre-check-to-command race is inherent because the OS offers no CAS.
func (a *Adapter) Mutate(ctx context.Context, mutation integration.Mutation) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("integrationmac: %w", err)
	}
	if !a.platform {
		return fmt.Errorf("%w: %s", ErrUnsupportedPlatform, mutation.Op)
	}
	if err := validateMutation(mutation); err != nil {
		return err
	}
	live, o, err := a.inspectWithObs(ctx)
	if err != nil {
		return err
	}
	current, present := findItem(live, mutation.Item.Component, mutation.Item.ID)
	if err := checkPrecondition(mutation, current, present); err != nil {
		return err
	}
	switch mutation.Item.ID {
	case integration.ItemID(PolicyItemID):
		return a.mutatePolicy(ctx, mutation, o)
	case integration.ItemID(ElectionItemID):
		return a.mutateElection(ctx, mutation, o)
	default:
		return fmt.Errorf("%w: unknown item identifier", ErrUnsupportedItem)
	}
}

func validateMutation(mutation integration.Mutation) error {
	if mutation.Item.Component != integration.ComponentContextMenu {
		return fmt.Errorf("%w: only contextMenu items are owned on macOS", ErrUnsupportedItem)
	}
	switch mutation.Item.ID {
	case integration.ItemID(PolicyItemID):
		switch mutation.Op {
		case integration.MutationCreate, integration.MutationUpdate:
			policy, err := integration.ParsePolicy([]byte(mutation.Item.Value))
			if err != nil {
				return fmt.Errorf("%w: policy value is not a valid shared policy", ErrPolicyState)
			}
			canonical, err := integration.MarshalPolicy(policy)
			if err != nil || string(canonical) != mutation.Item.Value {
				return fmt.Errorf("%w: policy value is not canonical JSON", ErrPolicyState)
			}
		case integration.MutationDelete:
		default:
			return fmt.Errorf("%w: unknown mutation operation", integration.ErrPrecondition)
		}
	case integration.ItemID(ElectionItemID):
		if mutation.Item.Value != ElectionUse {
			return fmt.Errorf("%w: unsupported election value", ErrUnsupportedItem)
		}
		if mutation.Op != integration.MutationCreate && mutation.Op != integration.MutationUpdate && mutation.Op != integration.MutationDelete {
			return fmt.Errorf("%w: unknown mutation operation", integration.ErrPrecondition)
		}
	default:
		return fmt.Errorf("%w: unknown item identifier", ErrUnsupportedItem)
	}
	return nil
}

func checkPrecondition(mutation integration.Mutation, current integration.Item, present bool) error {
	switch mutation.Op {
	case integration.MutationCreate:
		if present {
			return fmt.Errorf("%w: item already exists before create", integration.ErrPrecondition)
		}
	case integration.MutationUpdate:
		// An update changes the live value (Expect) to the target value (Item);
		// the target need not equal the live value.
		if !present || !mutation.Expect.Present || current.Value != mutation.Expect.Value {
			return fmt.Errorf("%w: live value differs from the planned value", integration.ErrPrecondition)
		}
	case integration.MutationDelete:
		// A delete removes exactly the live value named by both fields.
		if !present || !mutation.Expect.Present || current.Value != mutation.Expect.Value || mutation.Item.Value != current.Value {
			return fmt.Errorf("%w: live value differs from the planned value", integration.ErrPrecondition)
		}
	default:
		return fmt.Errorf("%w: unknown mutation operation", integration.ErrPrecondition)
	}
	return nil
}

func (a *Adapter) mutatePolicy(ctx context.Context, mutation integration.Mutation, o *observation) error {
	if !o.appGroupOK {
		return fmt.Errorf("%w: app group prerequisites are not met", ErrAppGroup)
	}
	state, err := a.deps.Store.ReadPolicy(ctx, a.cfg.AppGroup)
	if err != nil {
		return fmt.Errorf("%w: shared policy read failed: %w", ErrPolicyState, err)
	}
	item := mutation.Item
	switch mutation.Op {
	case integration.MutationCreate, integration.MutationUpdate:
		if state.MarkerPresent && state.Marker != SelfMarkerValue {
			return fmt.Errorf("%w: a self marker belonging to another writer exists", integration.ErrPrecondition)
		}
		if mutation.Op == integration.MutationCreate && state.PolicyPresent {
			return fmt.Errorf("%w: shared policy already exists", integration.ErrPrecondition)
		}
		if mutation.Op == integration.MutationUpdate && (!state.PolicyPresent || state.Policy != mutation.Expect.Value) {
			return fmt.Errorf("%w: shared policy changed before update", integration.ErrPrecondition)
		}
		writeErr := a.deps.Store.WritePolicy(ctx, a.cfg.AppGroup, item.Value)
		after, readErr := a.deps.Store.ReadPolicy(ctx, a.cfg.AppGroup)
		if writeErr != nil {
			if readErr == nil && after.PolicyPresent && after.Policy == item.Value && after.MarkerPresent && after.Marker == SelfMarkerValue {
				residual := item
				return &integration.PartialMutationError{Err: writeErr, Residual: &residual}
			}
			return writeErr
		}
		if readErr != nil {
			return fmt.Errorf("%w: shared policy could not be verified after write: %w", ErrPolicyState, readErr)
		}
		if !after.PolicyPresent || after.Policy != item.Value || !after.MarkerPresent || after.Marker != SelfMarkerValue {
			return fmt.Errorf("%w: shared policy did not match the intended value after write", ErrPolicyState)
		}
		return nil
	case integration.MutationDelete:
		if !state.PolicyPresent || state.Policy != mutation.Expect.Value || !state.MarkerPresent || state.Marker != SelfMarkerValue {
			return fmt.Errorf("%w: shared policy or self marker no longer matches before delete", integration.ErrPrecondition)
		}
		deleteErr := a.deps.Store.DeletePolicy(ctx, a.cfg.AppGroup)
		after, readErr := a.deps.Store.ReadPolicy(ctx, a.cfg.AppGroup)
		if deleteErr != nil {
			// A delete's strict intended result is absence; the core observes
			// that directly. Return the plain error without a bool attestation.
			return deleteErr
		}
		if readErr != nil {
			return fmt.Errorf("%w: shared policy could not be verified after delete: %w", ErrPolicyState, readErr)
		}
		if after.PolicyPresent {
			return fmt.Errorf("%w: shared policy is still present after delete", ErrPolicyState)
		}
		return nil
	}
	return fmt.Errorf("%w: unknown mutation operation", integration.ErrPrecondition)
}

func (a *Adapter) mutateElection(ctx context.Context, mutation integration.Mutation, o *observation) error {
	if !o.bundleOK || !o.appexOK || !o.signingOK || o.selfInstance == nil {
		return fmt.Errorf("%w: extension identity or registration is not usable", ErrSelfIdentity)
	}
	item := mutation.Item
	switch mutation.Op {
	case integration.MutationCreate, integration.MutationUpdate:
		if err := runFixed(ctx, a.deps.Runner, pluginkitElectCommand(true)); err != nil {
			if selfElectionUse(a.observe(ctx)) {
				residual := item
				return &integration.PartialMutationError{Err: err, Residual: &residual}
			}
			return err
		}
		after := a.observe(ctx)
		if after.pluginkitErr != nil {
			return fmt.Errorf("%w: election could not be verified after use: %w", ErrObservation, after.pluginkitErr)
		}
		if !selfElectionUse(after) {
			return fmt.Errorf("%w: election did not become use", ErrFixedCommand)
		}
		return nil
	case integration.MutationDelete:
		var errs []error
		if err := runFixed(ctx, a.deps.Runner, pluginkitElectCommand(false)); err != nil {
			errs = append(errs, err)
		}
		after := a.observe(ctx)
		if after.pluginkitErr != nil {
			errs = append(errs, fmt.Errorf("%w: election could not be verified after ignore: %w", ErrObservation, after.pluginkitErr))
			return errors.Join(errs...)
		}
		if selfElectionUse(after) {
			errs = append(errs, fmt.Errorf("%w: election is still in use after ignore", ErrFixedCommand))
			return errors.Join(errs...)
		}
		if len(errs) > 0 {
			// A delete's strict intended result is absence; the core observes that
			// directly. Return the plain joined error without a bool attestation.
			return errors.Join(errs...)
		}
		return nil
	}
	return fmt.Errorf("%w: unknown mutation operation", integration.ErrPrecondition)
}
