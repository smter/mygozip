package enginehost

import (
	"errors"
	"fmt"
	"math"
	"os"
	"strings"

	"mygozip/internal/archive"
	"mygozip/internal/resourcebudget"
	"mygozip/internal/safefs"
)

// stageLimitsFeature is advertised by a worker in its verified manifest
// protocolFeatures list only when the platform backend's real staged extract
// and create seams are implemented. Both handlers always build the worker-side
// logical stage ledger from the request Limits and enforce it before bytes
// reach the stage. The host never sends a limits field to a worker that does
// not advertise this feature and refuses a budgeted staged run before any
// write; inspectPaged or updateToStage never imply stageLimits.
const stageLimitsFeature = "stageLimits"

func supportsStageLimitsFeature(features []string) bool {
	for _, f := range features {
		if f == stageLimitsFeature {
			return true
		}
	}
	return false
}

// stageLimitsUnsupported is the honest pre-write refusal for a worker that
// does not advertise enforced stage byte limits. Nothing has been sent or
// written, and no legacy unlimited fallback is attempted.
func stageLimitsUnsupported(stage, path string) *Error {
	return &Error{
		Code: CodeUnsupported, Stage: stage, Path: path, ExitCode: -1,
		Message: "the worker does not advertise verified stage byte limit support (stageLimits); refusing a budgeted staged write before writing; use a worker build whose extract and create paths enforce stage limits",
	}
}

// runBudget is the fixed resource policy snapshot used for Engine.Run and
// Engine.Inspect/Plan. The policy is copied into the Engine at OpenEngine and
// has no setter or context override; callers cannot change one Engine's
// policy after it is opened. Extract and Create use their own documented
// splits below. A future update implementation must derive its own complete
// set of copies (full old-archive snapshot and decode, new inputs, output
// verify decode) and account their combined peak; Create's V+2A split is
// create-specific and must not be reused as an update budget. No shared
// queue admission is claimed here; that remains outside this Host unit.
// Task-167's update windows are: old-archive snapshot O + main staged A + new
// snapshot A + new decode D_new, and old decode O + D_old, with the larger
// window required to fit R; the caller must derive and pass those stage limits
// explicitly (and not treat a header-only fingerprint or receipt as content).
//
// Scope of the R1 listing meters: Engine.Inspect, Plan test/extract, extract
// source re-inspect, create verification inspect, create input tree and staged
// tree assembly. PlanHash/checksum text and its recursive file tree, Hash
// results, FileOps, UI caches, the worker/C++ native heap and Go runtime
// overhead are not covered by these meters. Engine.plans retention remains
// unbounded in R1: plans are not evicted arbitrarily (a later unit may define
// a bounded retention policy with explicit PlanStale behavior).
type runBudget struct {
	policy resourcebudget.Policy
}

func newRunBudget(policy resourcebudget.Policy) runBudget {
	return runBudget{policy: policy}
}

// Policy returns the fixed policy snapshot by value.
func (b runBudget) Policy() resourcebudget.Policy { return b.policy }

// ListingLimits returns the listing entry/estimate limits for this policy.
func (b runBudget) ListingLimits() resourcebudget.ListingLimits {
	return b.policy.ListingLimits()
}

func (b runBudget) listingLimitsPtr() *resourcebudget.ListingLimits {
	l := b.ListingLimits()
	return &l
}

// Extract derives the main stage and private decode verify shares of the run
// ceiling. Their sum is exactly the run ceiling.
func (b runBudget) Extract() (resourcebudget.ExtractCeilings, error) {
	return resourcebudget.DeriveExtract(b.policy.MaxRunBytes, b.policy.PerFileBytes)
}

// Create derives the create-specific split from the real regular-file input
// total: V=max(I,1), A=(R-V)/2, archive and snapshot each A, private decode
// verify V. The combined peak V+2A does not exceed the run ceiling.
func (b runBudget) Create(inputBytes int64) (resourcebudget.CreateCeilings, error) {
	return resourcebudget.DeriveCreate(b.policy.MaxRunBytes, b.policy.PerFileBytes, inputBytes)
}

// UpdateCeilings is the fixed split of one archive-update run ceiling. The old
// source snapshot stays alive through the complete new-archive verification:
//
//	old decode:       O + D_old        <= R  (OldDecode total R-O)
//	worker update:    O + A            <= R
//	new verify:       O + 2*A + D_new  <= R  (NewSnapshot A, NewDecode R-O-2A)
//
// Therefore A = (R-O-V)/2 (reserving one byte for the new decode when V=0 so
// every issued stage limit stays positive) and NewDecode = R-O-2A, where V is
// the conservative new-content bound Retained+Inputs. The source snapshot is
// never silently released before new verification; every private root must
// report a successful cleanup before the next stage relies on that space.
type UpdateCeilings struct {
	SourceBytes        int64
	RetainedBytes      int64
	InputBytes         int64
	VerifyBytes        int64
	Main               StageLimits
	OldDecode          StageLimits
	NewSnapshot        StageLimits
	NewDecode          StageLimits
	OldDecodePeakBytes int64
	VerifyPeakBytes    int64
	MaxPeakBytes       int64
}

// Update derives the update stage shares from the old archive size O (the
// private source snapshot), the retained old regular-file bytes Dold and the
// new regular-file input bytes I. V=Dold+I bounds the content decode. The old
// snapshot is present during the whole new verify, so newDecode is
// R-O-2A (never R-2A). Every returned peak is <= R. Any private input
// snapshot or native internal spool that remains during the worker must be
// passed as extra bytes by a later caller (reserved for the advanced task);
// this helper covers the 123-Main lifecycle where inputs are hashed without a
// private copy.
func (b runBudget) Update(oldSize, retainedBytes, inputBytes int64) (UpdateCeilings, error) {
	r := b.policy.MaxRunBytes
	if oldSize <= 0 || retainedBytes < 0 || inputBytes < 0 {
		return UpdateCeilings{}, fmt.Errorf("%w: update byte inputs are invalid", resourcebudget.ErrInvalid)
	}
	v, verr := resourcebudget.SumInputBytes([]int64{retainedBytes, inputBytes})
	if verr != nil {
		return UpdateCeilings{}, verr
	}
	over := func(value int64) error {
		return &resourcebudget.BudgetError{Kind: resourcebudget.LimitRunBytes, Limit: r, Value: value}
	}
	if oldSize >= r {
		return UpdateCeilings{}, over(oldSize)
	}
	if retainedBytes > r-oldSize {
		return UpdateCeilings{}, over(oldSize + retainedBytes)
	}
	if v > r-oldSize {
		return UpdateCeilings{}, over(oldSize + v)
	}
	// The main stage and the new-decode stage must both have a positive
	// limit. V=0 (only directories/links remain) would leave NewDecode at
	// zero when R-O is even, so reserve one logical byte for that stage. This
	// only tightens A (A <= floor((R-O-V)/2) still holds) and keeps every
	// issued StageLimits valid. The whole window O+2A+max(V,1) must fit.
	vFloor := v
	if vFloor < 1 {
		vFloor = 1
	}
	if r-oldSize-vFloor < 2 {
		return UpdateCeilings{}, over(oldSize + vFloor + 2)
	}
	a := (r - oldSize - vFloor) / 2
	if a > r-oldSize {
		a = r - oldSize
	}
	if a <= 0 {
		return UpdateCeilings{}, over(oldSize + vFloor + 2)
	}
	oldDecodeTotal := r - oldSize
	newDecodeTotal := r - oldSize - 2*a
	oldPeak := oldSize + retainedBytes
	verifyPeak := oldSize + 2*a + v
	workerPeak := oldSize + a
	maxPeak := oldPeak
	if verifyPeak > maxPeak {
		maxPeak = verifyPeak
	}
	if workerPeak > maxPeak {
		maxPeak = workerPeak
	}
	if maxPeak > r || newDecodeTotal < v || newDecodeTotal < 1 || oldDecodeTotal <= 0 || a <= 0 {
		return UpdateCeilings{}, fmt.Errorf("%w: update ceiling arithmetic exceeded the run ceiling", resourcebudget.ErrInvalid)
	}
	return UpdateCeilings{
		SourceBytes: oldSize, RetainedBytes: retainedBytes, InputBytes: inputBytes, VerifyBytes: v,
		Main: b.Stage(a), OldDecode: b.Stage(oldDecodeTotal),
		NewSnapshot: StageLimits{TotalBytes: a}, NewDecode: b.Stage(newDecodeTotal),
		OldDecodePeakBytes: oldPeak, VerifyPeakBytes: verifyPeak, MaxPeakBytes: maxPeak,
	}, nil
}

// UpdateRebuildCeilings is the fixed split of one advanced update/rebuild run.
// O is the original archive snapshot (kept through the whole run). V is the
// largest per-round output payload bound (including duplicated copies and new
// inputs). Aout caps the final archive output of every round:
//
//	Aout = floor((R - O - max(V,1)) / 2)
//
// The worker stage limit is NOT Aout: it must hold the native rebuild spool K
// plus the produced archive. For a round whose previous verified snapshot is
// prevActual bytes, the writer aggregate limit is W = R - O - prevActual and the
// native ledger enforces K + actualOutput <= W. The old-decode limit of the same
// round is also R - O - prevActual. After the worker succeeds and has removed K,
// the host checks actualOutput <= Aout, snapshots the output (<= Aout), releases
// the previous snapshot only after a proven cleanup, and verifies the new
// archive with O + actualOutput + actualOutput + Dnew <= R (Dnew <= V <=
// R - O - 2*Aout). Every peak is bounded by R; per-file limits come from the
// real policy and are never clamped to Aout.
type UpdateRebuildCeilings struct {
	SourceBytes    int64
	DecodeBytes    int64
	PayloadBytes   int64
	OutputCap      int64
	NewDecodeTotal int64
	MaxPeakBytes   int64
}

// UpdateRebuild derives the advanced rebuild shares from the old archive size
// O, the largest per-round old decode bound Dold and the largest per-round
// output payload bound V (Dold <= V). Any host raw decode or spool that remains
// during the writer is refused before the writer starts, never silently counted
// as free.
func (b runBudget) UpdateRebuild(oldSize, decodeBytes, payloadBytes int64) (UpdateRebuildCeilings, error) {
	r := b.policy.MaxRunBytes
	if oldSize <= 0 || decodeBytes < 0 || payloadBytes < 0 {
		return UpdateRebuildCeilings{}, fmt.Errorf("%w: update rebuild byte inputs are invalid", resourcebudget.ErrInvalid)
	}
	over := func(value int64) error {
		return &resourcebudget.BudgetError{Kind: resourcebudget.LimitRunBytes, Limit: r, Value: value}
	}
	// satAdd reports a value above r without wrapping when the logical sum
	// would overflow int64; the error value is diagnostic only.
	satAdd := func(a, b int64) int64 {
		if a > math.MaxInt64-b {
			return math.MaxInt64
		}
		return a + b
	}
	if oldSize >= r {
		return UpdateRebuildCeilings{}, over(oldSize)
	}
	if decodeBytes > r-oldSize {
		return UpdateRebuildCeilings{}, over(satAdd(oldSize, decodeBytes))
	}
	if decodeBytes > payloadBytes {
		return UpdateRebuildCeilings{}, fmt.Errorf("%w: the old decode bound exceeds the output payload bound", resourcebudget.ErrInvalid)
	}
	v := payloadBytes
	vFloor := v
	if vFloor < 1 {
		vFloor = 1
	}
	if v > r-oldSize {
		return UpdateRebuildCeilings{}, over(satAdd(oldSize, v))
	}
	if r-oldSize-vFloor < 2 {
		return UpdateRebuildCeilings{}, over(satAdd(satAdd(oldSize, vFloor), 2))
	}
	aout := (r - oldSize - vFloor) / 2
	newDecode := r - oldSize - 2*aout
	if aout <= 0 || newDecode < v || newDecode < 1 {
		return UpdateRebuildCeilings{}, over(satAdd(satAdd(oldSize, vFloor), 2))
	}
	oldPeak := oldSize + decodeBytes
	workerPeak := oldSize + v + aout
	verifyPeak := oldSize + 2*aout + v
	maxPeak := oldPeak
	if workerPeak > maxPeak {
		maxPeak = workerPeak
	}
	if verifyPeak > maxPeak {
		maxPeak = verifyPeak
	}
	if maxPeak > r {
		return UpdateRebuildCeilings{}, fmt.Errorf("%w: update rebuild ceiling arithmetic exceeded the run ceiling", resourcebudget.ErrInvalid)
	}
	return UpdateRebuildCeilings{
		SourceBytes: oldSize, DecodeBytes: decodeBytes, PayloadBytes: v,
		OutputCap: aout, NewDecodeTotal: newDecode, MaxPeakBytes: maxPeak,
	}, nil
}

// Stage returns the Limits for one already-derived stage share of the run
// ceiling. totalBytes must be positive; per-file zero stays zero and a
// positive policy cap is clamped to the stage share. It is generic so a later
// update derivation can allocate its own stage set without reusing Create.
func (b runBudget) Stage(totalBytes int64) StageLimits {
	perFile := b.policy.PerFileBytes
	if perFile > totalBytes {
		perFile = totalBytes
	}
	return StageLimits{TotalBytes: totalBytes, PerFileBytes: perFile}
}

// engineRunPolicy validates and copies an explicit RunPolicy. Nil selects the
// Auto defaults, never the legacy unlimited behavior; a zero or invalid
// explicit policy is rejected at OpenEngine instead of silently becoming Auto.
func engineRunPolicy(in *resourcebudget.Policy) (resourcebudget.Policy, *Error) {
	if in == nil {
		return resourcebudget.DefaultPolicy(), nil
	}
	p := *in
	if err := p.Validate(); err != nil {
		return resourcebudget.Policy{}, &Error{Code: CodeInvalidRequest, Stage: "start", Message: "the configured resource run policy is invalid", ExitCode: -1}
	}
	return p, nil
}

// quotaErrorFromBudget maps a pure resource-budget refusal to the stable host
// QuotaExceeded code. The message contains only numeric limits/values and
// never echoes caller-supplied paths or text; invalid budget input stays
// InvalidRequest rather than being misclassified as quota.
func quotaErrorFromBudget(stage, path string, err error) *Error {
	var be *resourcebudget.BudgetError
	if errors.As(err, &be) && be != nil {
		switch be.Kind {
		case resourcebudget.LimitRunBytes:
			return &Error{Code: CodeQuotaExceeded, Stage: stage, Path: path, ExitCode: -1, Message: fmt.Sprintf("the operation exceeds the configured run byte budget (limit %d, value %d); raise the resource limit or reduce the input", be.Limit, be.Value)}
		case resourcebudget.LimitListingEntries:
			return &Error{Code: CodeQuotaExceeded, Stage: stage, Path: path, ExitCode: -1, Message: fmt.Sprintf("the listing exceeds the configured resource budget (entry limit %d, value %d); raise the resource limit or choose a smaller source", be.Limit, be.Value)}
		case resourcebudget.LimitListingBytes:
			return &Error{Code: CodeQuotaExceeded, Stage: stage, Path: path, ExitCode: -1, Message: fmt.Sprintf("the listing exceeds the configured resource budget (estimated byte limit %d, value %d); raise the resource limit or choose a smaller source", be.Limit, be.Value)}
		}
	}
	if errors.Is(err, resourcebudget.ErrBudget) {
		return &Error{Code: CodeQuotaExceeded, Stage: stage, Path: path, ExitCode: -1, Message: "the operation exceeds the configured resource budget; raise the resource limit or reduce the input"}
	}
	return &Error{Code: CodeInvalidRequest, Stage: stage, Path: path, ExitCode: -1, Message: "the configured resource budget is invalid"}
}

// snapshotQuotaError reports the host snapshot copy exceeding its derived A
// byte share. It never names the private snapshot path or file name.
func snapshotQuotaError(limit, value int64) *Error {
	return &Error{
		Code: CodeQuotaExceeded, Stage: "verify", ExitCode: -1,
		Message: fmt.Sprintf("the private verification snapshot exceeds the configured run byte budget (snapshot limit %d, value %d); raise the resource limit or reduce the input", limit, value),
	}
}

// meterLegacyListing meters a fully decoded legacy single-frame archive. The
// legacy frame is still bounded by MaxFrameBytes and must be unmarshaled before
// its entries exist in memory; metering happens before any IndexedListing or
// rawListing is assembled so an over-limit listing returns no partial state.
func meterLegacyListing(limits *resourcebudget.ListingLimits, items []archiveItemWire) error {
	if limits == nil {
		return nil
	}
	m, err := resourcebudget.NewListingMeter(*limits)
	if err != nil {
		return err
	}
	for _, it := range items {
		if err := m.Add(it.Path, it.SymlinkTarget, it.Method); err != nil {
			return err
		}
	}
	return nil
}

func newListingMeter(limits *resourcebudget.ListingLimits) (*resourcebudget.ListingMeter, error) {
	if limits == nil {
		return nil, nil
	}
	return resourcebudget.NewListingMeter(*limits)
}

// CleanupIncomplete reports whether host-owned temporary data (main staging
// directory, verification snapshot, or private verify root) was not proven
// removed. A normal result carries the structured cleanupFailed warning; an
// error carries the structured Error.CleanupIncomplete flag (or the
// cleanupIncompleteError wrapper that preserves the original error identity).
// It never inspects error text and never classifies I/O or invalid-request
// errors as quota errors. Callers deciding whether reserved bytes may be
// released use this helper instead of parsing messages.
func CleanupIncomplete(result archive.RunResult, err error) bool {
	if err != nil {
		var ce *cleanupIncompleteError
		if errors.As(err, &ce) && ce != nil {
			return true
		}
		var ee *Error
		if errors.As(err, &ee) && ee != nil && ee.CleanupIncomplete {
			return true
		}
	}
	for _, w := range result.Warnings {
		if w.Code == warnCleanupFailed {
			return true
		}
	}
	return false
}

// cleanupIncompleteError preserves an underlying non-*Error error (for example
// context.Canceled) and its errors.Is/errors.As identity while recording that a
// cleanup attempt also failed. Host error codes themselves are never rewritten.
type cleanupIncompleteError struct {
	err    error
	suffix string
}

func (e *cleanupIncompleteError) Error() string {
	if e == nil || e.err == nil {
		return "cleanup incomplete"
	}
	return appendCleanupSuffix(e.err.Error(), e.suffix)
}

func (e *cleanupIncompleteError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.err
}

func appendCleanupSuffix(msg, suffix string) string {
	if suffix == "" {
		return msg
	}
	needle := strings.TrimSpace(strings.TrimPrefix(suffix, ";"))
	if needle != "" && strings.Contains(msg, needle) {
		return msg
	}
	return msg + suffix
}

// markCleanupIncomplete returns an error that keeps the original stable code
// (or wrapped error identity) and records that cleanup was not proven complete.
// It never replaces an IO/Invalid/Quota error with a different code.
func markCleanupIncomplete(err error, suffix string) error {
	if err == nil {
		return nil
	}
	var ee *Error
	if errors.As(err, &ee) && ee != nil {
		cp := *ee
		cp.CleanupIncomplete = true
		cp.Message = appendCleanupSuffix(cp.Message, suffix)
		return &cp
	}
	return &cleanupIncompleteError{err: err, suffix: suffix}
}

// The cleanup seams are nil in production. Tests replace them to inject a
// cleanup failure without changing the classification of the run error.
var (
	cleanupStageHook        func(root *safefs.Root, stage *safefs.Stage) error
	removeSnapshotDirHook   func(path string) error
	removeVerifyRootDirHook func(path string) error
)

func cleanupStageForRun(root *safefs.Root, stage *safefs.Stage) error {
	if cleanupStageHook != nil {
		return cleanupStageHook(root, stage)
	}
	return cleanupStage(root, stage)
}

func removeSnapshotDir(path string) error {
	if removeSnapshotDirHook != nil {
		return removeSnapshotDirHook(path)
	}
	return os.RemoveAll(path)
}

func removeVerifyRootDir(path string) error {
	if removeVerifyRootDirHook != nil {
		return removeVerifyRootDirHook(path)
	}
	return os.RemoveAll(path)
}

// listingLimits returns a fresh pointer copy of this engine's fixed listing
// limits so no caller can mutate the Engine policy through it.
func (e *Engine) listingLimits() *resourcebudget.ListingLimits {
	l := e.runPolicy.ListingLimits()
	return &l
}

func (e *Engine) runBudget() runBudget {
	return newRunBudget(e.runPolicy)
}
