package fileops

import (
	"fmt"

	"mygozip/internal/safefs"
)

// Op identifies one filesystem operation supported by this package.
type Op uint8

const (
	// OpCreateDir creates one new directory inside an existing target directory.
	OpCreateDir Op = iota + 1
	// OpCreateFile creates one new empty regular file inside an existing target
	// directory.
	OpCreateFile
	// OpCopy copies files and/or directory trees into an existing target
	// directory, keeping each source basename.
	OpCopy
	// OpMove copies files and/or directory trees into an existing target
	// directory, keeping each source basename, and removes each source only
	// after its target was fully published and the staging area was cleaned.
	OpMove
	// OpRename renames one entry inside its current parent directory using the
	// same publish-then-remove-source sequence as OpMove.
	OpRename
	// OpTrash moves entries to the OS trash through the injected Trash adapter.
	// It never falls back to permanent deletion.
	OpTrash
	// OpDeletePermanent removes entries and directory trees without using the
	// OS trash. It requires explicit confirmation and removes only entries that
	// still match the planned snapshot.
	OpDeletePermanent
)

// String returns the stable operation name.
func (o Op) String() string {
	switch o {
	case OpCreateDir:
		return "create-dir"
	case OpCreateFile:
		return "create-file"
	case OpCopy:
		return "copy"
	case OpMove:
		return "move"
	case OpRename:
		return "rename"
	case OpTrash:
		return "trash"
	case OpDeletePermanent:
		return "delete-permanent"
	default:
		return "unknown"
	}
}

// ConflictPolicy decides what an operation does when a target entry already
// exists. The zero value asks and never writes.
type ConflictPolicy uint8

const (
	// ConflictAsk reports conflicting targets. Plan.Confirm fails with
	// *ConflictError for such a plan, so no Run can overwrite or merge; callers
	// re-plan with a different policy after asking the user.
	ConflictAsk ConflictPolicy = iota
	// ConflictReplace replaces existing regular files only. Every such target
	// must be explicitly confirmed with its exact safefs.FileIdentity from the
	// plan. Directories, links, and other entries are never replaced or merged.
	ConflictReplace
	// ConflictSkip leaves conflicting targets untouched, skips those items,
	// and continues with the remaining items.
	ConflictSkip
)

// String returns the stable policy name.
func (p ConflictPolicy) String() string {
	switch p {
	case ConflictAsk:
		return "ask"
	case ConflictReplace:
		return "replace"
	case ConflictSkip:
		return "skip"
	default:
		return "unknown"
	}
}

// Request describes one user-intended filesystem operation. Paths must be
// absolute; the package cleans them lexically.
//
// Field requirements per operation:
//   - OpCreateDir, OpCreateFile: TargetDir and Name; no Sources.
//   - OpCopy, OpMove: at least one Source and TargetDir; no Name.
//   - OpRename: exactly one Source and Name; no TargetDir.
//   - OpTrash, OpDeletePermanent: at least one Source; no TargetDir/Name and
//     Conflict must be the zero value (ConflictAsk).
type Request struct {
	// Op selects the operation.
	Op Op
	// Sources are the selected absolute source paths.
	Sources []string
	// TargetDir is the absolute existing directory that receives new entries.
	// It must be a real directory, not a symbolic link or reparse point.
	TargetDir string
	// Name is a single new path component for OpCreateDir, OpCreateFile, and
	// OpRename.
	Name string
	// Conflict selects target-conflict behavior for create, copy, move, and
	// rename.
	Conflict ConflictPolicy
}

// Conflict describes one existing target entry observed by Plan.
type Conflict struct {
	// Source is the absolute source path for transfer operations; it is empty
	// for OpCreateDir and OpCreateFile.
	Source string
	// Target is the absolute target path.
	Target string
	// Kind is the kind of the existing target entry.
	Kind safefs.OutputKind
	// Identity is the existing target entry's identity as observed by safefs.
	// A Replace confirmation must repeat it exactly.
	Identity safefs.FileIdentity
	// Replaceable reports whether the current policy and source kind allow
	// replacing this target after explicit identity confirmation. Only existing
	// regular files can be replaced.
	Replaceable bool
}

// Replacement is one explicit consent to replace an existing regular file. The
// identity must equal the identity shown by the plan for that target.
type Replacement struct {
	// Target is the absolute target path from Conflict.
	Target string
	// Identity is the safefs.FileIdentity the user was shown.
	Identity safefs.FileIdentity
}

// Confirmation is a token proving the caller reviewed the plan and supplied the
// required replacement identities. The zero value is never valid. Construct it
// with [Plan.Confirm]; it binds to exactly one plan digest.
type Confirmation struct {
	plan [32]byte
	repl []Replacement
	ok   bool
}

// ReplacementConsent reports the replacements carried by the confirmation.
func (c Confirmation) ReplacementConsent() []Replacement {
	if !c.ok {
		return nil
	}
	return append([]Replacement(nil), c.repl...)
}

// Status is the outcome of one item in a run.
type Status uint8

const (
	// StatusDone means the item completed fully.
	StatusDone Status = iota + 1
	// StatusSkipped means an existing target conflict was left untouched under
	// ConflictSkip.
	StatusSkipped
	// StatusPartial means the item changed some target or source entries before
	// stopping. Published and Removed count what is known to have happened.
	StatusPartial
	// StatusFailed means the item failed without any counted target or source
	// change (or a trash adapter failure).
	StatusFailed
	// StatusCanceled means the context was canceled before the item finished.
	// Earlier items and any counted Published/Removed entries remain.
	StatusCanceled
)

// String returns the stable status name.
func (s Status) String() string {
	switch s {
	case StatusDone:
		return "done"
	case StatusSkipped:
		return "skipped"
	case StatusPartial:
		return "partial"
	case StatusFailed:
		return "failed"
	case StatusCanceled:
		return "canceled"
	default:
		return "unknown"
	}
}

// Published counts entries published into the target root before an item
// returned, including partial publishes. Bytes are intentionally not claimed
// here because safefs.Commit does not report which files succeeded.
type Published struct {
	// Files is the number of regular files published.
	Files int
	// Dirs is the number of target directories created by the commit, including
	// implicit parents.
	Dirs int
	// Links is the number of symbolic links published.
	Links int
}

// Removed counts source entries actually removed from their original location.
type Removed struct {
	// Files is the number of regular files removed.
	Files int
	// Dirs is the number of directories removed. Non-empty directories are
	// never removed and are reported in Leftovers instead.
	Dirs int
	// Links is the number of symbolic links removed.
	Links int
	// Other is the number of special entries removed.
	Other int
}

// ItemResult is the outcome of one requested source or created entry.
type ItemResult struct {
	// Source is the absolute source path; empty for create operations.
	Source string
	// Target is the absolute target path; empty for trash/delete operations.
	Target string
	// Status is the item outcome.
	Status Status
	// Published counts target entries published by this item, including partial
	// publishes.
	Published Published
	// Removed counts source entries actually removed by this item.
	Removed Removed
	// Leftovers lists absolute source paths that were not removed, for example
	// because they changed after planning, the directory gained new entries, a
	// removal failed, or cancellation stopped source cleanup after publishing.
	Leftovers []string
	// Err is the item's error, nil for done or skipped items.
	Err error
}

// Result is the outcome of [Service.Run].
type Result struct {
	// Op is the requested operation.
	Op Op
	// Items is one result per requested source (or one for create operations),
	// in request order.
	Items []ItemResult
	// Canceled is true when cancellation interrupted execution. Items not yet
	// started are reported as StatusCanceled with a nil Published/Removed count.
	Canceled bool
}

// Phase names a progress point inside an item. Progress is synchronous and
// describes work already observed; it is not a promise of completion.
type Phase uint8

const (
	// PhasePrepare means the item is about to stage or move its entries.
	PhasePrepare Phase = iota + 1
	// PhaseCopy means source bytes are being streamed into staging.
	PhaseCopy
	// PhasePublish means staging is complete and about to be published. No
	// target byte is visible yet when this event is emitted.
	PhasePublish
	// PhaseRemoveSource means a published move/rename is removing source entries.
	PhaseRemoveSource
	// PhaseTrash means the trash adapter is being invoked.
	PhaseTrash
	// PhaseRemove means permanent deletion is removing source entries.
	PhaseRemove
	// PhaseDone means the item finished successfully.
	PhaseDone
)

// String returns the stable phase name.
func (p Phase) String() string {
	switch p {
	case PhasePrepare:
		return "prepare"
	case PhaseCopy:
		return "copy"
	case PhasePublish:
		return "publish"
	case PhaseRemoveSource:
		return "remove-source"
	case PhaseTrash:
		return "trash"
	case PhaseRemove:
		return "remove"
	case PhaseDone:
		return "done"
	default:
		return "unknown"
	}
}

// Progress is one synchronous progress event. Callers must not block or start
// another Run on the same blocking goroutine; canceling the context from the
// callback is supported and observed at the next checkpoint.
type Progress struct {
	// Op is the running operation.
	Op Op
	// ItemIndex is the zero-based index of the current item.
	ItemIndex int
	// ItemCount is the number of items in the run.
	ItemCount int
	// Source is the item's absolute source path; empty for create operations.
	Source string
	// Target is the item's absolute target path; empty for trash/delete.
	Target string
	// Phase is the current progress point.
	Phase Phase
	// BytesDone is the number of source bytes staged so far for this item.
	BytesDone int64
	// BytesTotal is the planned source byte total for this item.
	BytesTotal int64
	// EntriesDone is the number of entries staged or removed so far for this
	// item, depending on the phase.
	EntriesDone int
	// EntriesTotal is the number of entries in the item's planned snapshot.
	EntriesTotal int
}

// RunOptions configures [Service.Run].
type RunOptions struct {
	// Progress, when non-nil, receives synchronous progress events. Canceling
	// the run context from the callback stops at the next checkpoint; finished
	// items and anything already published or removed are reported honestly.
	Progress func(Progress)
	// afterPublish is a test seam that runs after a successful commit and
	// before staging cleanup. Production callers leave it nil; it lets tests
	// prove that a cleanup failure never removes a published move's source.
	afterPublish func()
}

// ItemSummary is the read-only effect summary exposed by a plan for
// confirmation dialogs and logs. It never contains secrets.
type ItemSummary struct {
	// Source is the absolute source path; empty for create operations.
	Source string
	// Target is the absolute target path; empty for trash/delete operations.
	Target string
	// Kind is the kind of the selected source, or the target kind for create.
	Kind safefs.OutputKind
	// Entries is the number of filesystem entries in the item's snapshot,
	// including the item itself for directories.
	Entries int
	// Bytes is the total size of regular files in the snapshot.
	Bytes int64
}

// Plan is an immutable, read-only preflight description of one operation. Its
// methods return copies; the only way to authorize [Service.Run] is
// [Plan.Confirm]. The zero value is not a valid plan: [Plan.Confirm] rejects
// it with ErrInvalidRequest, and [Service.Run] never authorizes it (a missing or
// foreign confirmation fails first; a matching token fails validation with
// ErrInvalidRequest).
type Plan struct {
	id        [32]byte
	req       Request
	rootDir   string
	rootID    safefs.FileIdentity
	items     []planItem
	conflicts []Conflict
}

// planItem is the internal immutable description of one requested item.
type planItem struct {
	sourceAbs  string
	targetAbs  string
	targetRel  string
	targetPath safefs.RelativePath
	kind       safefs.OutputKind
	snap       *sourceSnapshot
	mapping    []safefs.OutputMappingFile
	entries    int
	bytes      int64
}

// Op returns the planned operation.
func (p *Plan) Op() Op {
	if p == nil {
		return 0
	}
	return p.req.Op
}

// Sources returns the cleaned absolute sources in request order.
func (p *Plan) Sources() []string {
	if p == nil {
		return nil
	}
	return append([]string(nil), p.req.Sources...)
}

// TargetDir returns the cleaned absolute target directory, or empty for
// trash/delete/rename plans.
func (p *Plan) TargetDir() string {
	if p == nil {
		return ""
	}
	return p.req.TargetDir
}

// Name returns the requested new name for create and rename plans.
func (p *Plan) Name() string {
	if p == nil {
		return ""
	}
	return p.req.Name
}

// Policy returns the conflict policy requested for the plan.
func (p *Plan) Policy() ConflictPolicy {
	if p == nil {
		return ConflictAsk
	}
	return p.req.Conflict
}

// Conflicts returns the target conflicts observed while planning. It is a
// copy; changing it does not change the plan.
func (p *Plan) Conflicts() []Conflict {
	if p == nil {
		return nil
	}
	return append([]Conflict(nil), p.conflicts...)
}

// RequiredReplacements returns one target identity per planned conflict. For
// ConflictReplace, every returned identity must be supplied to [Plan.Confirm]
// when all conflicts are replaceable.
func (p *Plan) RequiredReplacements() []Replacement {
	if p == nil {
		return nil
	}
	out := make([]Replacement, 0, len(p.conflicts))
	for _, c := range p.conflicts {
		out = append(out, Replacement{Target: c.Target, Identity: c.Identity})
	}
	return out
}

// Items returns the effect summary for each requested item in request order.
func (p *Plan) Items() []ItemSummary {
	if p == nil {
		return nil
	}
	out := make([]ItemSummary, len(p.items))
	for i := range p.items {
		it := &p.items[i]
		out[i] = ItemSummary{
			Source:  it.sourceAbs,
			Target:  it.targetAbs,
			Kind:    it.kind,
			Entries: it.entries,
			Bytes:   it.bytes,
		}
	}
	return out
}

// Confirm returns a Confirmation bound to this plan. Every mutating Run
// requires one; the zero Confirmation is rejected. Under ConflictAsk, a plan
// with conflicts cannot be confirmed: the caller must re-plan after asking. A
// zero-valued or malformed plan is rejected with ErrInvalidRequest and issues
// no token.
// Under ConflictReplace, replacements must contain exactly one entry for every
// planned conflict with the identical target and identity. Under ConflictSkip,
// replacements must be empty. No other plan accepts replacements.
func (p *Plan) Confirm(replacements ...Replacement) (Confirmation, error) {
	if err := p.validate(); err != nil {
		return Confirmation{}, err
	}
	switch p.req.Conflict {
	case ConflictAsk:
		if len(p.conflicts) > 0 {
			return Confirmation{}, &ConflictError{Conflicts: append([]Conflict(nil), p.conflicts...)}
		}
		if len(replacements) > 0 {
			return Confirmation{}, fmt.Errorf("%w: plan has no replaceable conflicts", ErrConfirmationMismatch)
		}
	case ConflictReplace:
		for _, c := range p.conflicts {
			if !c.Replaceable {
				return Confirmation{}, &ConflictError{Conflicts: append([]Conflict(nil), p.conflicts...)}
			}
		}
		used := make([]bool, len(p.conflicts))
		for _, r := range replacements {
			matched := false
			for i, c := range p.conflicts {
				if used[i] || r.Target != c.Target {
					continue
				}
				if r.Identity != c.Identity {
					return Confirmation{}, fmt.Errorf("%w: identity for %q does not match the planned target", ErrConfirmationMismatch, c.Target)
				}
				used[i] = true
				matched = true
				break
			}
			if !matched {
				return Confirmation{}, fmt.Errorf("%w: replacement target %q is not a planned conflict", ErrConfirmationMismatch, r.Target)
			}
		}
		for i, ok := range used {
			if !ok {
				return Confirmation{}, fmt.Errorf("%w: missing identity confirmation for %q", ErrConfirmationRequired, p.conflicts[i].Target)
			}
		}
	case ConflictSkip:
		if len(replacements) > 0 {
			return Confirmation{}, fmt.Errorf("%w: skip policy takes no replacements", ErrConfirmationMismatch)
		}
	default:
		return Confirmation{}, invalidf("unknown conflict policy %d", p.req.Conflict)
	}
	return Confirmation{
		plan: p.id,
		repl: append([]Replacement(nil), replacements...),
		ok:   true,
	}, nil
}
