package enginehost

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"

	"mygozip/internal/archive"
	"mygozip/internal/resourcebudget"
)

// EngineOptions configures OpenEngine.
type EngineOptions struct {
	// WorkerPath and ModuleDir identify the fixed worker executable and its
	// build directory, as required by Start.
	WorkerPath string
	ModuleDir  string
	// Gates are the independently verified stage gates. A nil map means the
	// verified read checkpoint only (GateRead). Write gates are honored only
	// when the platform implements the safe staging bridge; on Windows and
	// other platforms they are forced false. GateNativeExtension is a caller
	// verification decision too: it is never enabled by interop evidence or
	// runtime capabilities alone, and the product composition keeps it off
	// until the native write unit is independently verified. Passing a write
	// gate true never skips the staging, host verification or cleanup steps.
	Gates archive.StageGates
	// Catalog defaults to archive.DefaultCatalog().
	Catalog *archive.Catalog
	// RunPolicy fixes the logical resource policy for every Run/Inspect/Plan
	// on this engine. Nil selects resourcebudget.DefaultPolicy() (Auto), never
	// the legacy unlimited behavior. An explicit policy is validated here and
	// copied by value into the engine; later mutation of the caller's value has
	// no effect and there is no runtime setter or context override. A staging
	// worker must advertise the stageLimits protocol feature before any
	// extract/create write is attempted.
	RunPolicy *resourcebudget.Policy
}

// planState is Engine-owned runtime state for one planned operation. It is
// never serialized into OperationPlan and never carries a password or handle.
type planState struct {
	listing *IndexedListing
	guard   guardResult
	fp      *fingerprintData
	update  *updatePlanState
}

// Engine implements archive.Engine over one started worker Client and the
// shared catalog. Capabilities and Inspect are read-only; Plan never writes;
// Run re-validates the plan and its fingerprints before doing anything.
type Engine struct {
	client    *Client
	catalog   *archive.Catalog
	manifest  EngineManifest
	build     archive.BuildInfo
	snapshot  string
	gates     archive.StageGates
	caps      archive.Capabilities
	writeCaps archive.Capabilities

	// workerPath and moduleDir let Run spawn the staged writer and the fresh
	// reader verification worker with the same pinned build as OpenEngine.
	workerPath string
	moduleDir  string

	// runPolicy is the immutable policy snapshot copied at OpenEngine. Every
	// Run derives its stage, verify, snapshot and listing limits from this
	// fixed value, so a caller cannot relax or swap the policy mid-run.
	runPolicy resourcebudget.Policy
	// stageLimits records the verified manifest protocolFeatures result; it is
	// only an additional pre-write gate for staged writes and never replaces
	// the write gates or capability projection.
	stageLimits bool
	// mode is fixed when the engine is opened. The zero value is the normal
	// product engine; engineModeSFX is only set by OpenSfxEngine and never
	// changes after open.
	mode engineMode

	mu    sync.Mutex
	plans map[string]*planState

	closed atomic.Bool
}

var _ archive.Engine = (*Engine)(nil)

// OpenEngine starts the fixed worker, performs the verified Hello handshake,
// derives the deterministic build/snapshot identity and projects the live
// capabilities through the catalog and stage gates.
func OpenEngine(ctx context.Context, opts EngineOptions) (*Engine, error) {
	return openEngine(ctx, opts, engineModeNormal)
}

// openEngine is the single open path for the normal and SFX-only engines. The
// mode is an internal parameter: callers cannot pass a write gate that turns
// the SFX mode into a general-purpose writer.
func openEngine(ctx context.Context, opts EngineOptions, mode engineMode) (*Engine, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	runPolicy, perr := engineRunPolicy(opts.RunPolicy)
	if perr != nil {
		return nil, perr
	}
	// The resident reader inherits the immutable engine mode. Default
	// OpenEngine still starts a normal client; an SFX engine's reader is an
	// SFX client, so package-internal hashing cannot bypass the extract-only
	// admission.
	client, err := startWorkerMode(opts.WorkerPath, opts.ModuleDir, nil, mode)
	if err != nil {
		return nil, err
	}
	manifest, herr := client.Hello(ctx)
	if herr != nil {
		_ = client.Close()
		return nil, herr
	}
	build, berr := manifestBuildInfo(manifest)
	if berr != nil {
		_ = client.Close()
		return nil, berr
	}
	snapshot, serr := capabilitySnapshotID(build, manifest.Capabilities)
	if serr != nil {
		_ = client.Close()
		return nil, serr
	}
	gates := engineGatesForMode(opts.Gates, mode)
	caps, cerr := projectCapabilities(manifest, build, snapshot, gates)
	if cerr != nil {
		_ = client.Close()
		return nil, cerr
	}
	// Hasher metadata alone does not prove the worker can execute a hash
	// request. Only when the caller verified GateHash do we spend an isolated
	// short-lived worker to probe real hash execution and publish only the
	// executable hashers; the resident reader is never sent an unsupported
	// message. Without GateHash the hash path stays gated off at the app
	// boundary, so the default UI starts no probe and creates no probe files.
	if gates.Verified(archive.GateHash) {
		executable := probeHashCapabilities(ctx, client.workerPath, client.moduleDir, caps.Hashers)
		if len(executable) != len(caps.Hashers) {
			manifest = narrowManifestHashers(manifest, executable)
			snapshot, serr = capabilitySnapshotID(build, manifest.Capabilities)
			if serr != nil {
				_ = client.Close()
				return nil, serr
			}
			caps, cerr = projectCapabilities(manifest, build, snapshot, gates)
			if cerr != nil {
				_ = client.Close()
				return nil, cerr
			}
		}
	}
	planningGates := make(archive.StageGates, len(gates)+2)
	for gate, verified := range gates {
		planningGates[gate] = verified
	}
	// Create planning validates runtime codec/format availability even when the
	// caller has not verified the write gates; Run still requires the verified
	// gate and this platform's staged write bridge.
	if mode == engineModeNormal {
		planningGates[archive.GateCreate] = true
		planningGates[archive.GateNativeExtension] = true
	}
	writeCaps, werr := projectCapabilities(manifest, build, snapshot, planningGates)
	if werr != nil {
		_ = client.Close()
		return nil, werr
	}
	catalog := opts.Catalog
	if catalog == nil {
		catalog = archive.DefaultCatalog()
	}
	return &Engine{
		client: client, catalog: catalog, manifest: manifest, build: build, snapshot: snapshot,
		gates: gates, caps: caps, writeCaps: writeCaps, plans: make(map[string]*planState),
		workerPath: opts.WorkerPath, moduleDir: opts.ModuleDir,
		runPolicy: runPolicy, stageLimits: client.stageLimits, mode: mode,
	}, nil
}

// engineGates returns the effective published gates. A nil map means the
// verified read checkpoint. Write gates are honored from caller input only
// when this platform implements the safe staging bridge; otherwise they are
// forced off so an unsupported platform can never advertise or run a write.
// GateNativeExtension stays closed unless the caller explicitly verified it;
// it is never derived from interop checks or live capabilities alone.
func engineGates(passed archive.StageGates) archive.StageGates {
	out := make(archive.StageGates, len(passed)+1)
	if passed == nil {
		out[archive.GateRead] = true
	} else {
		for gate, verified := range passed {
			out[gate] = verified
		}
	}
	if !stagedWriteSupported() {
		out[archive.GateExtractSafe] = false
		out[archive.GateCreate] = false
		out[archive.GateNativeExtension] = false
	}
	return out
}

// Close closes the worker client. It is safe to call more than once.
func (e *Engine) Close() error {
	if e == nil {
		return nil
	}
	e.closed.Store(true)
	if e.client != nil {
		return e.client.Close()
	}
	return nil
}

func (e *Engine) closedError(stage string) *Error {
	if e != nil && e.closed.Load() {
		return &Error{Code: CodeClosed, Stage: stage, Message: "engine is closed", ExitCode: -1}
	}
	return nil
}

func contextError(stage, path string, err error) *Error {
	if errors.Is(err, context.DeadlineExceeded) {
		return &Error{Code: CodeTimeout, Stage: stage, Path: path, Message: "operation timed out", ExitCode: -1}
	}
	return &Error{Code: CodeCancelled, Stage: stage, Path: path, Message: "operation cancelled", ExitCode: -1}
}

func (e *Engine) remember(id string, st *planState) {
	e.mu.Lock()
	if e.plans == nil {
		e.plans = make(map[string]*planState)
	}
	e.plans[id] = st
	e.mu.Unlock()
}

func (e *Engine) planState(id string) *planState {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.plans[id]
}

func (e *Engine) anyReadable() bool {
	for _, fc := range e.caps.Formats {
		if fc.Read {
			return true
		}
	}
	return false
}

func copyCapabilities(c archive.Capabilities) archive.Capabilities {
	out := c
	out.Formats = make([]archive.FormatCapability, len(c.Formats))
	for i, fc := range c.Formats {
		if fc.WriteCodecs != nil {
			fc.WriteCodecs = append([]archive.Codec{}, fc.WriteCodecs...)
		}
		if fc.WriteEncryption != nil {
			fc.WriteEncryption = append([]archive.EncryptionSupport{}, fc.WriteEncryption...)
		}
		out.Formats[i] = fc
	}
	out.Hashers = append([]archive.RuntimeHasher(nil), c.Hashers...)
	return out
}

// Capabilities returns the cached capability projection from the verified
// handshake. It is constant for a given build/platform/stage; Plan and Run use
// the same snapshot identity.
func (e *Engine) Capabilities(ctx context.Context) (archive.Capabilities, error) {
	if err := e.closedError("capabilities"); err != nil {
		return archive.Capabilities{}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return archive.Capabilities{}, contextError("capabilities", "", err)
	}
	return copyCapabilities(e.caps), nil
}

func listingToArchive(listing IndexedListing) (archive.ArchiveListing, *Error) {
	out := archive.ArchiveListing{Format: listing.Format}
	for _, item := range listing.Items {
		entry := item.Entry
		codec, _ := codecForEngineMethod(string(entry.Method))
		out.Entries = append(out.Entries, archive.Entry{
			Path: entry.Path, Directory: entry.Directory, Size: entry.Size, PackedSize: entry.PackedSize,
			Method: codec, Encrypted: entry.Encrypted, LinkTarget: entry.LinkTarget,
		})
	}
	return out, nil
}

// Inspect maps a real worker listing to the domain ArchiveListing. A non-empty
// legacy format hint is rejected as Unsupported instead of being ignored or
// guessed; unsafe paths remain visible in the listing and are rejected by Plan.
func (e *Engine) Inspect(ctx context.Context, source archive.ArchiveRef, opts archive.InspectOptions) (archive.ArchiveListing, error) {
	if err := e.closedError("inspect"); err != nil {
		return archive.ArchiveListing{}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return archive.ArchiveListing{}, contextError("inspect", source.Path, err)
	}
	if err := source.Validate(); err != nil {
		return archive.ArchiveListing{}, archivePlanError("inspect", source.Path, err)
	}
	if opts.FormatHint != "" {
		return archive.ArchiveListing{}, formatHintUnsupported("inspect", source.Path)
	}
	if !e.anyReadable() {
		return archive.ArchiveListing{}, &Error{Code: CodeUnsupported, Stage: "inspect", Path: source.Path, Message: "no archive format is readable in the verified capability snapshot", ExitCode: -1}
	}
	src, rerr := resolveReadSource(source)
	if rerr != nil {
		return archive.ArchiveListing{}, rerr
	}
	listing, err := e.client.inspectIndexedLimited(ctx, src, "", e.listingLimits())
	if err != nil {
		return archive.ArchiveListing{}, err
	}
	out, lerr := listingToArchive(listing)
	if lerr != nil {
		return archive.ArchiveListing{}, lerr
	}
	return out, nil
}
