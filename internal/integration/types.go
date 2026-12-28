package integration

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"strings"
	"unicode"
	"unicode/utf8"

	"mygozip/internal/shellbridge"
)

// Component identifies one independently controlled surface integration.
// Open With and the file-manager context menu have separate states, plans,
// and ownership entries; a single enabled boolean cannot describe them.
type Component string

const (
	// ComponentOpenWith is the Open With candidate registration surface.
	ComponentOpenWith Component = "openWith"
	// ComponentContextMenu is the file-manager context menu surface.
	ComponentContextMenu Component = "contextMenu"
)

func (c Component) valid() bool {
	return c == ComponentOpenWith || c == ComponentContextMenu
}

func componentOrder() []Component {
	return []Component{ComponentOpenWith, ComponentContextMenu}
}

// ComponentStatus is the observed status of one component.
type ComponentStatus string

const (
	// StatusUnsupported means this build has no implementation for the
	// component on this platform.
	StatusUnsupported ComponentStatus = "unsupported"
	// StatusBlocked means the component exists on this platform but a
	// precondition (for example a signing identity) is missing.
	StatusBlocked ComponentStatus = "blocked"
	// StatusReadOnly means the component is a static bundle declaration that
	// cannot be toggled at runtime; Present reports whether it is declared.
	StatusReadOnly ComponentStatus = "readOnly"
	// StatusOff means there is no live owned item or static declaration.
	StatusOff ComponentStatus = "off"
	// StatusApplied means all owned items match their recorded fingerprints
	// and the recorded manifest/app version is current.
	StatusApplied ComponentStatus = "applied"
	// StatusPartial means some owned items are missing or were changed
	// outside MyGoZip, or the component is otherwise not fully applied.
	StatusPartial ComponentStatus = "partial"
	// StatusNeedsReapply means the owned items still match, but the recorded
	// app version or manifest version differs from the current one.
	StatusNeedsReapply ComponentStatus = "needsReapply"
)

// Language identifies the policy label language stored for native shell
// extensions. Empty means the adapter chooses its default.
type Language string

const (
	LanguageEnglish           Language = "en"
	LanguageChineseSimplified Language = "zh-Hans"
)

// Desired is the user's requested integration configuration. It contains no
// secrets and is bound into the plan digest.
type Desired struct {
	OpenWith     bool     `json:"openWith"`
	ContextMenu  bool     `json:"contextMenu"`
	CommandIDs   []string `json:"commandIDs,omitempty"`
	LegacyExtras bool     `json:"legacyExtras,omitempty"`
	Language     Language `json:"language,omitempty"`
}

func (d Desired) clone() Desired {
	out := d
	if d.CommandIDs != nil {
		out.CommandIDs = append([]string(nil), d.CommandIDs...)
	}
	return out
}

func (d Desired) enabled(c Component) bool {
	switch c {
	case ComponentOpenWith:
		return d.OpenWith
	case ComponentContextMenu:
		return d.ContextMenu
	default:
		return false
	}
}

func (d Desired) validate() error {
	if d.Language != "" && d.Language != LanguageEnglish && d.Language != LanguageChineseSimplified {
		return fmt.Errorf("%w: unsupported language", ErrInvalidDesired)
	}
	if len(d.CommandIDs) > len(shellbridge.CommandIDs()) {
		return fmt.Errorf("%w: too many command IDs", ErrInvalidDesired)
	}
	seen := make(map[string]struct{}, len(d.CommandIDs))
	for _, id := range d.CommandIDs {
		if !validIdentifier(id, 64) {
			return fmt.Errorf("%w: invalid command ID", ErrInvalidDesired)
		}
		if !shellbridge.IsShellCommand(id) {
			return fmt.Errorf("%w: command ID is not in the shell allowlist", ErrInvalidDesired)
		}
		if !d.LegacyExtras && isLegacyOnlyShellCommand(id) {
			return fmt.Errorf("%w: legacy-only command requires legacy extras", ErrInvalidDesired)
		}
		if _, dup := seen[id]; dup {
			return fmt.Errorf("%w: duplicate command ID", ErrInvalidDesired)
		}
		seen[id] = struct{}{}
	}
	return nil
}

// ItemID is an adapter-defined stable identifier within a component, for
// example a registry key path, a package identity, or an extension id. It is
// non-secret and never a password.
type ItemID string

// Item is one independently owned unit of system integration state. Value is
// an adapter-defined canonical non-secret serialization used for drift
// detection; it is never persisted to the ownership log (only its hash is).
type Item struct {
	Component Component `json:"component"`
	ID        ItemID    `json:"id"`
	Value     string    `json:"value"`
}

type itemKey struct {
	component Component
	id        ItemID
}

func (i Item) key() itemKey { return itemKey{component: i.Component, id: i.ID} }

// Reason is a machine code plus optional human-readable text for a state or
// capability explanation. Messages must never contain secrets.
type Reason struct {
	Code    string `json:"code"`
	Message string `json:"message,omitempty"`
}

// Finding is a plan warning or blocker about one component or item.
type Finding struct {
	Code      string    `json:"code"`
	Component Component `json:"component,omitempty"`
	ItemID    ItemID    `json:"id,omitempty"`
	Message   string    `json:"message,omitempty"`
}

// Stable finding/reason codes produced by the core.
const (
	CodeReadOnlyStatic        = "readOnlyStatic"
	CodeCannotDisableReadOnly = "cannotDisableReadOnly"
	CodeNotRemovedReadOnly    = "notRemovedReadOnly"
	CodeComponentUnsupported  = "componentUnsupported"
	CodeComponentBlocked      = "componentBlocked"
	CodeOwnershipChanged      = "ownershipChanged"
	CodeOwnedItemMissing      = "ownedItemMissing"
	CodeUnownedItem           = "unownedItem"
	CodeAppVersionChanged     = "appVersionChanged"
	CodeManifestChanged       = "manifestChanged"
	CodeOwnedOnReadOnly       = "ownedItemsOnReadOnly"
)

// ComponentInfo is the adapter's read-only capability report for one
// component. Blocked is non-nil when Supported is true but a precondition is
// missing; the component cannot receive new or updated items until resolved,
// though removal of already owned matching items remains possible.
type ComponentInfo struct {
	Supported bool     `json:"supported"`
	ReadOnly  bool     `json:"readOnly,omitempty"`
	Present   bool     `json:"present,omitempty"`
	Mode      string   `json:"mode,omitempty"`
	Blocked   *Reason  `json:"blocked,omitempty"`
	Notes     []Reason `json:"notes,omitempty"`
}

// PlatformInfo is the adapter's static/per-run capability report. Platform
// and ManifestVersion identify the ownership namespace and the compiled
// manifest/policy version that produced the adapter's items.
type PlatformInfo struct {
	Platform        string        `json:"platform"`
	ManifestVersion string        `json:"manifestVersion"`
	OpenWith        ComponentInfo `json:"openWith"`
	ContextMenu     ComponentInfo `json:"contextMenu"`
}

func (p PlatformInfo) component(c Component) ComponentInfo {
	switch c {
	case ComponentOpenWith:
		return p.OpenWith
	case ComponentContextMenu:
		return p.ContextMenu
	default:
		return ComponentInfo{}
	}
}

// Snapshot is the adapter's live read-only view of integration-relevant
// items. A missing item is absent from Items.
type Snapshot struct {
	Items []Item `json:"items"`
}

// Precondition is the live state an adapter mutation requires immediately
// before changing anything. Value is meaningful only when Present is true.
type Precondition struct {
	Present bool   `json:"present"`
	Value   string `json:"value,omitempty"`
}

// MutationOp is one per-item adapter operation.
type MutationOp string

const (
	MutationCreate MutationOp = "create"
	MutationUpdate MutationOp = "update"
	MutationDelete MutationOp = "delete"
)

// Mutation is one per-item operation with its required precondition. Adapters
// must check Expect against live state and leave the system untouched when it
// does not match. Adapters must implement per-item atomicity or report any
// residual change through a non-nil error; the core verifies with Inspect.
type Mutation struct {
	Op     MutationOp   `json:"op"`
	Item   Item         `json:"item"`
	Expect Precondition `json:"expect"`
}

// StepOp is a planned item change.
type StepOp string

const (
	StepCreate StepOp = "create"
	StepUpdate StepOp = "update"
	StepDelete StepOp = "delete"
)

// Step is one item change bound into the plan digest. For update and delete,
// Expected is the live item the step may touch; for create it is nil.
type Step struct {
	Op       StepOp `json:"op"`
	Item     Item   `json:"item"`
	Expected *Item  `json:"expected,omitempty"`
}

func (s Step) mutation() Mutation {
	op := MutationCreate
	expect := Precondition{Present: false}
	switch s.Op {
	case StepCreate:
		op = MutationCreate
	case StepUpdate:
		op = MutationUpdate
		expect = Precondition{Present: true, Value: s.Expected.Value}
	case StepDelete:
		op = MutationDelete
		expect = Precondition{Present: true, Value: s.Expected.Value}
	}
	return Mutation{Op: op, Item: s.Item, Expect: expect}
}

func (s Step) compensation() Mutation {
	switch s.Op {
	case StepCreate:
		return Mutation{
			Op:     MutationDelete,
			Item:   s.Item,
			Expect: Precondition{Present: true, Value: s.Item.Value},
		}
	case StepUpdate:
		return Mutation{
			Op:     MutationUpdate,
			Item:   *s.Expected,
			Expect: Precondition{Present: true, Value: s.Item.Value},
		}
	case StepDelete:
		return Mutation{
			Op:     MutationCreate,
			Item:   s.Item,
			Expect: Precondition{Present: false},
		}
	default:
		return Mutation{}
	}
}

// PlanKind distinguishes an apply plan from a cleanup plan.
type PlanKind string

const (
	PlanApply   PlanKind = "apply"
	PlanCleanup PlanKind = "cleanup"
)

// Plan is a pure, serializable, digest-bound description of the minimal safe
// diff. Inspect and Plan never write state. Warnings are informational;
// Blockers mean the requested state cannot be fully achieved and an apply or
// cleanup will report Incomplete after applying the safe steps.
type Plan struct {
	Kind       PlanKind  `json:"kind"`
	Desired    Desired   `json:"desired"`
	Steps      []Step    `json:"steps"`
	Warnings   []Finding `json:"warnings,omitempty"`
	Blockers   []Finding `json:"blockers,omitempty"`
	BaseDigest string    `json:"baseDigest"`
	Digest     string    `json:"digest"`
}

// Confirmation authorizes Apply or Cleanup for exactly one plan digest. The
// caller obtains it from an explicit user action; it is never persisted and
// never travels in a shell token or URL.
type Confirmation struct {
	Explicit   bool   `json:"explicit"`
	PlanDigest string `json:"planDigest"`
}

// StepStatus is the final outcome of one planned step.
type StepStatus string

const (
	StepApplied        StepStatus = "applied"
	StepFailed         StepStatus = "failed"
	StepNotRun         StepStatus = "notRun"
	StepRolledBack     StepStatus = "rolledBack"
	StepRollbackFailed StepStatus = "rollbackFailed"
)

// StepOutcome reports one step after execution, including failures and
// per-item rollback results. Error text is diagnostic and contains no secrets.
type StepOutcome struct {
	Step   Step       `json:"step"`
	Status StepStatus `json:"status"`
	Error  string     `json:"error,omitempty"`
}

// Result reports the complete per-step outcome and the final observed state.
// Complete is false whenever a blocker, failed step, cancelled operation,
// rollback failure, or state persistence failure left the request unmet.
// When a step fails, earlier steps of an apply are rolled back individually;
// cleanup keeps successful deletions so retry can finish. There is no global
// atomic transaction across items or components.
type Result struct {
	Kind     PlanKind      `json:"kind"`
	Complete bool          `json:"complete"`
	Steps    []StepOutcome `json:"steps"`
	Warnings []Finding     `json:"warnings,omitempty"`
	Blockers []Finding     `json:"blockers,omitempty"`
	State    State         `json:"state"`
}

// ComponentState reports the observed state of one component.
type ComponentState struct {
	Status       ComponentStatus `json:"status"`
	Mode         string          `json:"mode,omitempty"`
	ReadOnly     bool            `json:"readOnly,omitempty"`
	Active       bool            `json:"active"`
	NeedsReapply bool            `json:"needsReapply,omitempty"`
	Reasons      []Reason        `json:"reasons,omitempty"`
}

// State is the read-only observed integration state. Enabled is true when any
// component is active, including a static read-only mac Open With declaration.
type State struct {
	Platform     string         `json:"platform"`
	Supported    bool           `json:"supported"`
	Enabled      bool           `json:"enabled"`
	OpenWith     ComponentState `json:"openWith"`
	ContextMenu  ComponentState `json:"contextMenu"`
	NeedsReapply bool           `json:"needsReapply"`
	Reasons      []Reason       `json:"reasons,omitempty"`
}

const (
	maxItemIDBytes    = 512
	maxItemValueBytes = 64 * 1024
	maxItems          = 8192
	maxModeBytes      = 128
	maxReasonBytes    = 1024
)

func validIdentifier(s string, max int) bool {
	if s == "" || len(s) > max || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if r == 0 || unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func validText(s string, max int) bool {
	if len(s) > max || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if r == 0 {
			return false
		}
	}
	return true
}

func validateItem(item Item) error {
	if !item.Component.valid() {
		return fmt.Errorf("%w: invalid component", ErrInvalidAdapter)
	}
	if !validIdentifier(string(item.ID), maxItemIDBytes) {
		return fmt.Errorf("%w: invalid item id", ErrInvalidAdapter)
	}
	if len(item.Value) > maxItemValueBytes || !utf8.ValidString(item.Value) {
		return fmt.Errorf("%w: invalid item value", ErrInvalidAdapter)
	}
	if strings.ContainsRune(item.Value, 0) {
		return fmt.Errorf("%w: item value contains NUL", ErrInvalidAdapter)
	}
	return nil
}

func validateItems(items []Item, kind string) error {
	if len(items) > maxItems {
		return fmt.Errorf("%w: too many items in %s", ErrInvalidAdapter, kind)
	}
	seen := make(map[itemKey]struct{}, len(items))
	for _, item := range items {
		if err := validateItem(item); err != nil {
			return err
		}
		key := item.key()
		if _, dup := seen[key]; dup {
			return fmt.Errorf("%w: duplicate item in %s", ErrInvalidAdapter, kind)
		}
		seen[key] = struct{}{}
	}
	return nil
}

func validateReason(r Reason) error {
	if !validIdentifier(r.Code, 128) {
		return fmt.Errorf("%w: invalid reason code", ErrInvalidAdapter)
	}
	if !validText(r.Message, maxReasonBytes) {
		return fmt.Errorf("%w: invalid reason message", ErrInvalidAdapter)
	}
	return nil
}

func validateComponentInfo(c ComponentInfo) error {
	if c.ReadOnly && !c.Supported {
		return fmt.Errorf("%w: read-only component must be supported", ErrInvalidAdapter)
	}
	if c.Blocked != nil && !c.Supported {
		return fmt.Errorf("%w: blocked component must be supported", ErrInvalidAdapter)
	}
	if len(c.Mode) > maxModeBytes || !validText(c.Mode, maxModeBytes) {
		return fmt.Errorf("%w: invalid component mode", ErrInvalidAdapter)
	}
	if c.Blocked != nil {
		if err := validateReason(*c.Blocked); err != nil {
			return err
		}
	}
	if len(c.Notes) > 8 {
		return fmt.Errorf("%w: too many component notes", ErrInvalidAdapter)
	}
	for _, note := range c.Notes {
		if err := validateReason(note); err != nil {
			return err
		}
	}
	return nil
}

func validatePlatformInfo(info PlatformInfo) error {
	if !validIdentifier(info.Platform, 64) {
		return fmt.Errorf("%w: invalid platform", ErrInvalidAdapter)
	}
	if !validIdentifier(info.ManifestVersion, 256) {
		return fmt.Errorf("%w: invalid manifest version", ErrInvalidAdapter)
	}
	if err := validateComponentInfo(info.OpenWith); err != nil {
		return err
	}
	if err := validateComponentInfo(info.ContextMenu); err != nil {
		return err
	}
	return nil
}

func (s Snapshot) validate() error {
	return validateItems(s.Items, "snapshot")
}

func itemFingerprint(item Item) string {
	h := sha256.New()
	writeFingerprintField(h, "mygozip.integration.item.v1")
	writeFingerprintField(h, string(item.Component))
	writeFingerprintField(h, string(item.ID))
	writeFingerprintField(h, item.Value)
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

func writeFingerprintField(h hash.Hash, s string) {
	var size [8]byte
	binary.BigEndian.PutUint64(size[:], uint64(len(s)))
	h.Write(size[:])
	h.Write([]byte(s))
}

func validFingerprint(s string) bool {
	if len(s) != len("sha256:")+sha256.Size*2 || !strings.HasPrefix(s, "sha256:") {
		return false
	}
	for _, r := range s[len("sha256:"):] {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) {
			return false
		}
	}
	return true
}

func digestJSON(v any) (string, error) {
	data, err := jsonMarshal(v)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// jsonMarshal is a tiny indirection so digest and state serialization use one
// canonical encoder without HTML escaping.
func jsonMarshal(v any) ([]byte, error) {
	var buf strings.Builder
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	out := strings.TrimSuffix(buf.String(), "\n")
	return []byte(out), nil
}
