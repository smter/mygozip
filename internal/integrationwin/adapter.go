package integrationwin

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"mygozip/internal/integration"
)

const (
	unavailableManifestVersion = "unsupported"
	powerShellSuffix           = "\\windows\\system32\\windowspowershell\\v1.0\\powershell.exe"
	maxPSOutputBytes           = 256 << 10
	maxPSErrorBytes            = 8 << 10
)

// Options configures the injectable Windows integration adapter. InstallDir is
// the trusted application install root used to derive the executable and
// shell DLL paths; PowerShellExe is the fixed system PowerShell executable.
type Options struct {
	InstallDir    string
	AppVersion    string
	PowerShellExe string
	Manifest      GeneratedManifest
	Package       PackageConfig
	Deps          Deps
}

// Deps are the injectable platform boundaries. Production code supplies the
// HKCU registry, os/exec PowerShell runner, read-only files, and real system
// probes; tests supply fakes and temporary files only.
type Deps struct {
	Registry  Registry
	Processes ProcessRunner
	Files     Files
	System    SystemInfo
}

// SystemOptions configures the real production adapter. The generated manifest
// and package identity come from the build's generated materials and signing
// configuration; nothing else is read from the user profile.
type SystemOptions struct {
	InstallDir string
	AppVersion string
	Manifest   GeneratedManifest
	Package    PackageConfig
}

type config struct {
	installDir    string
	appVersion    string
	powershellExe string
	manifest      GeneratedManifest
	packageSpec   packageSpec
	msixPath      string
	exePath       string
	shellDLLPath  string
	legacyCLSID   string
}

type Adapter struct {
	cfg         *config
	deps        Deps
	unsupported bool
}

func normalizeContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

func validateAppVersion(v string) error {
	if len(v) > 128 || !utf8.ValidString(v) || strings.ContainsRune(v, 0) {
		return fmt.Errorf("%w: invalid application version", ErrInvalidConfig)
	}
	return nil
}

func validateManifest(m GeneratedManifest) (GeneratedManifest, error) {
	if !sha256Pattern.MatchString(m.ManifestVersion) {
		return GeneratedManifest{}, fmt.Errorf("%w: invalid generated manifestVersion", ErrInvalidConfig)
	}
	if !uuidV4Pattern.MatchString(m.LegacyCLSID) || !uuidV4Pattern.MatchString(m.ModernCLSID) || m.LegacyCLSID == m.ModernCLSID {
		return GeneratedManifest{}, fmt.Errorf("%w: invalid shell class identities", ErrInvalidConfig)
	}
	if len(m.ReadableExtensions) == 0 || len(m.ReadableExtensions) > maxManifestExtension {
		return GeneratedManifest{}, fmt.Errorf("%w: invalid readable extension list", ErrInvalidConfig)
	}
	seen := make(map[string]struct{}, len(m.ReadableExtensions))
	exts := make([]string, 0, len(m.ReadableExtensions))
	for _, ext := range m.ReadableExtensions {
		if !validExtension(ext) {
			return GeneratedManifest{}, fmt.Errorf("%w: invalid readable extension", ErrInvalidConfig)
		}
		if _, dup := seen[ext]; dup {
			return GeneratedManifest{}, fmt.Errorf("%w: duplicate readable extension", ErrInvalidConfig)
		}
		seen[ext] = struct{}{}
		exts = append(exts, ext)
	}
	sort.Strings(exts)
	return GeneratedManifest{
		ManifestVersion:    m.ManifestVersion,
		ReadableExtensions: exts,
		LegacyCLSID:        m.LegacyCLSID,
		ModernCLSID:        m.ModernCLSID,
	}, nil
}

func validatePowerShellExe(p string) error {
	if err := validateWindowsAbsPath(p, 260, false); err != nil {
		return fmt.Errorf("%w: PowerShell executable path", ErrInvalidConfig)
	}
	if len(p) != 2+len(powerShellSuffix) || !strings.HasSuffix(strings.ToLower(p), powerShellSuffix) {
		return fmt.Errorf("%w: PowerShell executable must be the system PowerShell under System32", ErrInvalidConfig)
	}
	return nil
}

func newConfig(opts Options) (*config, error) {
	if err := validateWindowsAbsPath(opts.InstallDir, maxInstallDirLen, false); err != nil {
		return nil, err
	}
	if err := validateAppVersion(opts.AppVersion); err != nil {
		return nil, err
	}
	if err := validatePowerShellExe(opts.PowerShellExe); err != nil {
		return nil, err
	}
	manifest, err := validateManifest(opts.Manifest)
	if err != nil {
		return nil, err
	}
	spec, msixPath, err := normalizePackageSpec(opts.Package, opts.InstallDir)
	if err != nil {
		return nil, err
	}
	return &config{
		installDir:    opts.InstallDir,
		appVersion:    opts.AppVersion,
		powershellExe: opts.PowerShellExe,
		manifest:      manifest,
		packageSpec:   spec,
		msixPath:      msixPath,
		exePath:       opts.InstallDir + "\\MyGoZip.exe",
		shellDLLPath:  opts.InstallDir + "\\shell\\MyGoZipShell.dll",
		legacyCLSID:   manifest.LegacyCLSID,
	}, nil
}

// New builds an injectable adapter. It validates the trusted install root,
// manifest, package identity, fixed PowerShell path, and dependencies without
// touching the registry, filesystem, or any process.
func New(opts Options) (*Adapter, error) {
	cfg, err := newConfig(opts)
	if err != nil {
		return nil, err
	}
	if opts.Deps.Registry == nil || opts.Deps.Processes == nil || opts.Deps.Files == nil || opts.Deps.System == nil {
		return nil, fmt.Errorf("%w: all adapter dependencies are required", ErrInvalidConfig)
	}
	return &Adapter{cfg: cfg, deps: opts.Deps}, nil
}

func unsupportedInfo() integration.PlatformInfo {
	return integration.PlatformInfo{
		Platform:        PlatformName,
		ManifestVersion: unavailableManifestVersion,
		OpenWith:        integration.ComponentInfo{Supported: false, Mode: ModeUnavailable},
		ContextMenu:     integration.ComponentInfo{Supported: false, Mode: ModeUnavailable},
	}
}

// Info reports deterministic capabilities for this build and host. OpenWith is
// supported on Windows; discovery markers/index are metadata. A corrupt or
// missing index is preserved and reported as a note while markers remain
// authoritative; observation is blocked when visible own values lack complete
// marker/claim coverage. ContextMenu selects the Windows 10 legacy IContextMenu strategy or
// the Windows 11 signed sparse MSIX strategy by OS build; on Windows 11 the
// legacy strategy is never substituted when the signed package/signature/DLL
// architecture preconditions are missing. All missing preconditions are
// reported as Blocked reasons instead of errors, and none of them changes any
// state.
func (a *Adapter) Info(ctx context.Context) (integration.PlatformInfo, error) {
	if a.unsupported {
		return unsupportedInfo(), nil
	}
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return integration.PlatformInfo{}, fmt.Errorf("integrationwin: %w", err)
	}
	info := integration.PlatformInfo{
		Platform:        PlatformName,
		ManifestVersion: a.cfg.manifest.ManifestVersion,
	}
	openWith, err := a.openWithInfo(ctx)
	if err != nil {
		return integration.PlatformInfo{}, err
	}
	info.OpenWith = openWith
	contextMenu, err := a.contextMenuInfo(ctx)
	if err != nil {
		return integration.PlatformInfo{}, err
	}
	info.ContextMenu = contextMenu
	return info, nil
}

func (a *Adapter) hasAnyOpenWithValue(ctx context.Context, ext string) (bool, error) {
	if _, present, err := a.deps.Registry.Get(ctx, openWithProgIDsKey(ext), progIDForExtension(ext)); err != nil {
		return false, fmt.Errorf("integrationwin: inspect own OpenWith candidate: %w", err)
	} else if present {
		return true, nil
	}
	for _, spec := range []struct{ key, value string }{
		{progIDKey(ext), ""},
		{progIDIconKey(ext), ""},
		{progIDCommandKey(ext), ""},
	} {
		if _, present, err := a.deps.Registry.Get(ctx, spec.key, spec.value); err != nil {
			return false, fmt.Errorf("integrationwin: inspect own OpenWith value: %w", err)
		} else if present {
			return true, nil
		}
	}
	return false, nil
}

// contextMenuInfo decides the strategy and reports the first missing
// precondition as a Blocked reason. It is a pure read: OS build/architecture,
// the PE machine of the installed shell DLL, the signed MSIX artifact and its
// Authenticode status. Missing SDK/signing output is a normal blocked state,
// never a reason to fall back to the legacy strategy on Windows 11.
func (a *Adapter) contextMenuInfo(ctx context.Context) (integration.ComponentInfo, error) {
	cm := integration.ComponentInfo{Supported: true}
	build, err := a.deps.System.OSBuild(ctx)
	if err != nil {
		cm.Mode = ModeUnavailable
		cm.Blocked = &integration.Reason{Code: ReasonOSBuildUnavailable, Message: "the Windows build number could not be determined; context menu integration is disabled"}
		return cm, nil
	}
	if build >= minWin11Build {
		cm.Mode = ModeSignedSparseMSIX
	} else {
		cm.Mode = ModeLegacyContextMenu
	}
	if reason := a.shellDLLReason(ctx); reason != nil {
		// The DLL architecture/availability is required by both strategies.
		cm.Blocked = reason
		return cm, nil
	}
	if cm.Mode == ModeLegacyContextMenu {
		return cm, nil
	}
	// Windows 11 modern strategy: only a trusted signed sparse MSIX matching
	// the configured identity/publisher/version can be deployed. The artifact
	// bytes are never inferred from a package name and mere package existence
	// is never treated as signature trust.
	st, serr := a.deps.Files.Stat(ctx, a.cfg.msixPath)
	if serr != nil || st.IsDir || st.Size <= 0 {
		cm.Blocked = &integration.Reason{
			Code:    ReasonMSIXMissing,
			Message: "the signed sparse MSIX artifact is unavailable (Windows SDK/MakeAppx/SignTool output or a trusted signing certificate is missing)",
		}
		return cm, nil
	}
	sig, err := a.readMSIXSignature(ctx)
	if err != nil {
		cm.Blocked = &integration.Reason{Code: ReasonMSIXSignatureUnavailable, Message: "the sparse MSIX signature could not be verified by Windows"}
		return cm, nil
	}
	if sig.Status != "Valid" {
		cm.Blocked = &integration.Reason{Code: ReasonMSIXSignatureNotTrusted, Message: "the sparse MSIX signature is not trusted by Windows; no package is deployed"}
		return cm, nil
	}
	if sig.Subject != a.cfg.packageSpec.Publisher {
		cm.Blocked = &integration.Reason{Code: ReasonMSIXPublisherMismatch, Message: "the sparse MSIX signer does not match the configured package publisher"}
		return cm, nil
	}
	return cm, nil
}

// shellDLLReason validates the installed shell DLL's PE machine against the
// native Explorer architecture. On ARM64 Windows an x64 DLL is rejected even
// when the running process is emulated x64; an x64 DLL can never stand in for
// the native ARM64 Explorer. The DLL is only read, never loaded or registered.
func (a *Adapter) shellDLLReason(ctx context.Context) *integration.Reason {
	arch, err := a.deps.System.NativeArch(ctx)
	if err != nil {
		return &integration.Reason{Code: ReasonNativeArchUnavailable, Message: "the native Windows architecture could not be determined; context menu integration is disabled"}
	}
	expected, ok := machineForArch(arch)
	if !ok {
		return &integration.Reason{Code: ReasonNativeArchUnavailable, Message: "the native Windows architecture is not supported; context menu integration is disabled"}
	}
	st, err := a.deps.Files.Stat(ctx, a.cfg.shellDLLPath)
	if err != nil {
		return &integration.Reason{Code: ReasonShellDLLMissing, Message: "the MyGoZip shell DLL is missing from the install directory"}
	}
	if st.IsDir || st.Size <= 0 {
		return &integration.Reason{Code: ReasonShellDLLInvalid, Message: "the MyGoZip shell DLL is not a valid PE file"}
	}
	machine, err := peMachine(ctx, a.deps.Files, a.cfg.shellDLLPath)
	if err != nil {
		return &integration.Reason{Code: ReasonShellDLLInvalid, Message: "the MyGoZip shell DLL does not have a valid PE header"}
	}
	if machine != expected {
		return &integration.Reason{
			Code:    ReasonShellDLLArchMismatch,
			Message: fmt.Sprintf("the shell DLL is %s but native Explorer is %s; an emulated or foreign architecture DLL is rejected", archNameForMachine(machine), archNameForArch(arch)),
		}
	}
	return nil
}

func archNameForArch(a Arch) string {
	switch a {
	case ArchAMD64:
		return "x64"
	case ArchARM64:
		return "arm64"
	default:
		return string(a)
	}
}

// Inspect returns the live own items only. It reads the own discovery index to
// learn which own OpenWith extensions to examine, then reads only self paths:
// the product ProgIDs, the .<ext>\OpenWithProgids value named after the
// product ProgID (never the .<ext> default value or any foreign value), the
// product CLSID/handler keys, the product policy value, and the installed
// MyGoZip package. It never enumerates Software\Classes, never reads
// UserChoice, and never reads defaults of shared parent keys.
func (a *Adapter) Inspect(ctx context.Context) (integration.Snapshot, error) {
	return a.inspectOpenWith(ctx, nil)
}

// InspectWithKnownOwned implements the optional core KnownOwnedInspector
// capability. known is a per-call, read-only, sorted copy of item IDs from
// strictly loaded core ownership state. The adapter defends against caller
// mutation by copying and validating each ID against its own fixed OpenWith
// path shapes; hints never change ownership, never carry values, and never
// cause a write. There is no shared mutable hint state, so concurrent
// Managers sharing this Adapter cannot overwrite each other's discovery and
// lose an obsolete item.
func (a *Adapter) InspectWithKnownOwned(ctx context.Context, known []integration.ItemID) (integration.Snapshot, error) {
	hints := append([]integration.ItemID(nil), known...)
	return a.inspectOpenWith(ctx, claimedOpenWithExts(hints))
}

func (a *Adapter) inspectOpenWith(ctx context.Context, claimed []string) (integration.Snapshot, error) {
	if a.unsupported {
		return integration.Snapshot{Items: []integration.Item{}}, nil
	}
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return integration.Snapshot{}, fmt.Errorf("integrationwin: %w", err)
	}
	items := make([]integration.Item, 0, 8)
	disc, err := a.readDiscovery(ctx, claimed)
	if err != nil {
		return integration.Snapshot{}, err
	}
	scan, err := a.scanOpenWith(ctx, disc)
	if err != nil {
		return integration.Snapshot{}, err
	}
	// Fail closed: if visible own OpenWith values lack valid discovery
	// markers, other obsolete own values may be hidden. Returning an error
	// prevents the core from treating unseen keys as absent and releasing
	// their ownership claims. Metadata is never rewritten here.
	if uncovered := uncoveredLiveExts(disc, scan); len(uncovered) > 0 {
		return integration.Snapshot{}, observationIncompleteError(uncovered)
	}
	items = append(items, scan.items...)
	for _, spec := range a.fixedRegistrySpecs() {
		item, present, err := a.liveRegistryItem(ctx, spec.key, spec.valueName, spec.component)
		if err != nil {
			return integration.Snapshot{}, err
		}
		if present {
			items = append(items, item)
		}
	}
	pkgItem, present, err := a.livePackageItem(ctx)
	if err != nil {
		return integration.Snapshot{}, err
	}
	if present {
		items = append(items, pkgItem)
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Component != items[j].Component {
			return items[i].Component < items[j].Component
		}
		return items[i].ID < items[j].ID
	})
	return integration.Snapshot{Items: items}, nil
}

type regSpec struct {
	key       string
	valueName string
	component integration.Component
}

func openWithSpecs(ext string) []regSpec {
	return []regSpec{
		{key: openWithProgIDsKey(ext), valueName: progIDForExtension(ext), component: integration.ComponentOpenWith},
		{key: progIDKey(ext), valueName: "", component: integration.ComponentOpenWith},
		{key: progIDIconKey(ext), valueName: "", component: integration.ComponentOpenWith},
		{key: progIDCommandKey(ext), valueName: "", component: integration.ComponentOpenWith},
	}
}

// fixedRegistrySpecs lists the non-extension self paths: the shell policy and
// the legacy COM registration values. The discovery index is deliberately not
// an integration Item; it is handled separately and never reported.
func (a *Adapter) fixedRegistrySpecs() []regSpec {
	c := a.cfg
	return []regSpec{
		{key: integrationKeyPath, valueName: policyValueName, component: integration.ComponentContextMenu},
		{key: c.legacyInprocKey(), valueName: "", component: integration.ComponentContextMenu},
		{key: c.legacyInprocKey(), valueName: "ThreadingModel", component: integration.ComponentContextMenu},
		{key: c.handlerFileKey(), valueName: "", component: integration.ComponentContextMenu},
		{key: c.handlerDirKey(), valueName: "", component: integration.ComponentContextMenu},
	}
}

func (a *Adapter) liveRegistryItem(ctx context.Context, key, valueName string, comp integration.Component) (integration.Item, bool, error) {
	rv, present, err := a.deps.Registry.Get(ctx, key, valueName)
	if err != nil {
		return integration.Item{}, false, fmt.Errorf("integrationwin: inspect own registry value: %w", err)
	}
	if !present {
		return integration.Item{}, false, nil
	}
	return integration.Item{
		Component: comp,
		ID:        integration.ItemID(regItemID(key, valueName)),
		Value:     encodeRegValue(rv),
	}, true, nil
}

func (a *Adapter) livePackageItem(ctx context.Context) (integration.Item, bool, error) {
	rows, err := a.queryPackages(ctx)
	if err != nil {
		return integration.Item{}, false, err
	}
	if len(rows) == 0 {
		return integration.Item{}, false, nil
	}
	if len(rows) > 1 {
		return integration.Item{}, false, fmt.Errorf("%w: more than one installed package matches the MyGoZip identity", ErrUnexpectedState)
	}
	row := rows[0]
	if row.Name != a.cfg.packageSpec.Name {
		return integration.Item{}, false, fmt.Errorf("%w: package query returned an unexpected identity", ErrUnexpectedState)
	}
	spec := row.packageSpec()
	value, err := encodePackageItem(spec)
	if err != nil {
		return integration.Item{}, false, fmt.Errorf("%w: installed package state is malformed", ErrUnexpectedState)
	}
	return integration.Item{
		Component: integration.ComponentContextMenu,
		ID:        integration.ItemID(msixItemPrefix + spec.Name),
		Value:     value,
	}, true, nil
}

// PolicyItemID is a pure read-only capability used by the core trusted policy
// view. It names the stable context-menu registry item carrying the canonical
// policy value; it performs no I/O, reads no value, and grants no ownership.
func (a *Adapter) PolicyItemID() integration.ItemID {
	return integration.ItemID(regItemID(integrationKeyPath, policyValueName))
}

// Compile translates the desired configuration into the complete set of
// target items, honouring the user's explicit per-component choice and the
// adapter's capability/blockers: no items are returned for a disabled,
// read-only, unsupported, or blocked component. The policy is the canonical
// ResolvePolicy/MarshalPolicy document for the generated manifest version. The
// OpenWith discovery index is not an Item (it is maintained by Mutate as
// metadata); all item paths are built only from the fixed own prefixes and
// validated simple extensions.
func (a *Adapter) Compile(ctx context.Context, desired integration.Desired) ([]integration.Item, error) {
	if a.unsupported {
		if _, err := integration.ResolvePolicy(desired, unavailableManifestVersion); err != nil {
			return nil, fmt.Errorf("integrationwin: invalid desired configuration: %w", err)
		}
		return []integration.Item{}, nil
	}
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("integrationwin: %w", err)
	}
	policy, err := integration.ResolvePolicy(desired, a.cfg.manifest.ManifestVersion)
	if err != nil {
		return nil, fmt.Errorf("integrationwin: %w", err)
	}
	info, err := a.Info(ctx)
	if err != nil {
		return nil, err
	}
	items := make([]integration.Item, 0, len(a.cfg.manifest.ReadableExtensions)*4+6)
	if desired.OpenWith && info.OpenWith.Supported && !info.OpenWith.ReadOnly && info.OpenWith.Blocked == nil {
		for _, ext := range a.cfg.manifest.ReadableExtensions {
			items = append(items, openWithTargetItems(a.cfg, ext)...)
		}
	}
	if desired.ContextMenu && info.ContextMenu.Supported && !info.ContextMenu.ReadOnly && info.ContextMenu.Blocked == nil {
		policyData, err := integration.MarshalPolicy(policy)
		if err != nil {
			return nil, fmt.Errorf("integrationwin: %w", err)
		}
		items = append(items, integration.Item{
			Component: integration.ComponentContextMenu,
			ID:        integration.ItemID(regItemID(integrationKeyPath, policyValueName)),
			Value:     encodeRegValue(szValue(string(policyData))),
		})
		switch info.ContextMenu.Mode {
		case ModeLegacyContextMenu:
			items = append(items, legacyCOMTargetItems(a.cfg)...)
		case ModeSignedSparseMSIX:
			value, err := encodePackageItem(a.cfg.packageSpec)
			if err != nil {
				return nil, err
			}
			items = append(items, integration.Item{
				Component: integration.ComponentContextMenu,
				ID:        integration.ItemID(msixItemPrefix + a.cfg.packageSpec.Name),
				Value:     value,
			})
		default:
			return nil, fmt.Errorf("%w: context menu mode is unavailable", ErrUnexpectedState)
		}
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].ID != items[j].ID {
			return items[i].ID < items[j].ID
		}
		return items[i].Component < items[j].Component
	})
	for _, item := range items {
		p, err := parseItem(item, a.cfg)
		if err != nil {
			return nil, fmt.Errorf("integrationwin: internal target item: %w", err)
		}
		if err := a.cfg.validateTargetValue(p); err != nil {
			return nil, fmt.Errorf("integrationwin: internal target item: %w", err)
		}
	}
	return items, nil
}

func openWithTargetItems(c *config, ext string) []integration.Item {
	return []integration.Item{
		{
			Component: integration.ComponentOpenWith,
			ID:        integration.ItemID(regItemID(progIDKey(ext), "")),
			Value:     encodeRegValue(szValue(displayName)),
		},
		{
			Component: integration.ComponentOpenWith,
			ID:        integration.ItemID(regItemID(progIDIconKey(ext), "")),
			Value:     encodeRegValue(szValue(c.exePath + ",0")),
		},
		{
			Component: integration.ComponentOpenWith,
			ID:        integration.ItemID(regItemID(progIDCommandKey(ext), "")),
			Value:     encodeRegValue(szValue("\"" + c.exePath + "\" \"%1\"")),
		},
		{
			Component: integration.ComponentOpenWith,
			ID:        integration.ItemID(regItemID(openWithProgIDsKey(ext), progIDForExtension(ext))),
			Value:     encodeRegValue(RegistryValue{Type: RegistryNone, Data: nil}),
		},
	}
}

func legacyCOMTargetItems(c *config) []integration.Item {
	return []integration.Item{
		{
			Component: integration.ComponentContextMenu,
			ID:        integration.ItemID(regItemID(c.legacyInprocKey(), "")),
			Value:     encodeRegValue(szValue(c.shellDLLPath)),
		},
		{
			Component: integration.ComponentContextMenu,
			ID:        integration.ItemID(regItemID(c.legacyInprocKey(), "ThreadingModel")),
			Value:     encodeRegValue(szValue(threadingModelValue)),
		},
		{
			Component: integration.ComponentContextMenu,
			ID:        integration.ItemID(regItemID(c.handlerFileKey(), "")),
			Value:     encodeRegValue(szValue(c.handlerCLSIDValue())),
		},
		{
			Component: integration.ComponentContextMenu,
			ID:        integration.ItemID(regItemID(c.handlerDirKey(), "")),
			Value:     encodeRegValue(szValue(c.handlerCLSIDValue())),
		},
	}
}
