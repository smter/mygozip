package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"unicode/utf8"

	"mygozip/internal/safefs"
)

const (
	stateSchemaVersion = 1
	stateFileName      = "integration-state.json"
	lockFileName       = "integration.lock"
	// MaxStateBytes is the maximum accepted ownership state document size.
	MaxStateBytes       = 1 << 20
	maxOwnedEntries     = 4096
	maxStoredCommandIDs = 64
)

// ownedEntry is one ownership claim recorded by a successful apply. The
// fingerprint is the hash of the item identity and value recorded at the time
// of ownership; the value itself is deliberately not persisted.
type ownedEntry struct {
	Component   Component `json:"component"`
	ID          ItemID    `json:"id"`
	Fingerprint string    `json:"fingerprint"`
}

// ownedState is the persisted ownership log. It is an audit/drift-detection
// record, not an authority that an item is currently applied.
type ownedState struct {
	Schema          int          `json:"schema"`
	Platform        string       `json:"platform"`
	AppVersion      string       `json:"appVersion"`
	ManifestVersion string       `json:"manifestVersion"`
	Desired         Desired      `json:"desired"`
	Entries         []ownedEntry `json:"entries"`
	LastPlanDigest  string       `json:"lastPlanDigest,omitempty"`
}

type stateDir interface {
	close() error
	lock(ctx context.Context) (func(), error)
	readState() (data []byte, exists bool, id safefs.FileIdentity, err error)
	saveState(data []byte, expectedExists bool, expectedID safefs.FileIdentity) error
	// verifyCanonical confirms that the configured state directory path still
	// names the exact directory opened for this operation. A replaced,
	// re-created, missing, or symlinked path reports ErrStateChanged.
	verifyCanonical() error
}

// loadOwnedState reads the ownership log without creating the state
// directory. A missing directory or file is an absent state.
func loadOwnedState(stateDirPath string) (ownedState, bool, error) {
	dir, exists, err := openStateDir(stateDirPath, false)
	if err != nil {
		return ownedState{}, false, err
	}
	if !exists {
		return ownedState{}, false, nil
	}
	defer dir.close()
	if err := dir.verifyCanonical(); err != nil {
		return ownedState{}, false, err
	}
	data, fileExists, _, err := dir.readState()
	if err != nil {
		return ownedState{}, false, err
	}
	if !fileExists {
		if err := dir.verifyCanonical(); err != nil {
			return ownedState{}, false, err
		}
		return ownedState{}, false, nil
	}
	if err := dir.verifyCanonical(); err != nil {
		return ownedState{}, false, err
	}
	st, err := parseOwnedState(data)
	if err != nil {
		return ownedState{}, false, err
	}
	return st, true, nil
}

func normalizeOwnedState(st ownedState) ownedState {
	out := st
	out.Schema = stateSchemaVersion
	out.Desired = st.Desired.clone()
	if out.Entries == nil {
		out.Entries = []ownedEntry{}
	} else {
		out.Entries = append([]ownedEntry(nil), st.Entries...)
	}
	sort.Slice(out.Entries, func(i, j int) bool {
		return entryLess(out.Entries[i], out.Entries[j])
	})
	return out
}

func entryLess(a, b ownedEntry) bool {
	if a.Component != b.Component {
		return componentRank(a.Component) < componentRank(b.Component)
	}
	return a.ID < b.ID
}

func componentRank(c Component) int {
	switch c {
	case ComponentOpenWith:
		return 0
	case ComponentContextMenu:
		return 1
	default:
		return 2
	}
}

func marshalOwnedState(st ownedState) ([]byte, error) {
	st = normalizeOwnedState(st)
	data, err := jsonMarshal(st)
	if err != nil {
		return nil, fmt.Errorf("%w: cannot encode ownership state", ErrStateCorrupt)
	}
	data = append(data, '\n')
	if len(data) > MaxStateBytes {
		return nil, ErrStateTooLarge
	}
	return data, nil
}

type rawOwnedEntry struct {
	Component   *Component `json:"component"`
	ID          *ItemID    `json:"id"`
	Fingerprint *string    `json:"fingerprint"`
}

type rawDesired struct {
	OpenWith     *bool           `json:"openWith"`
	ContextMenu  *bool           `json:"contextMenu"`
	CommandIDs   json.RawMessage `json:"commandIDs"`
	LegacyExtras json.RawMessage `json:"legacyExtras"`
	Language     json.RawMessage `json:"language"`
}

type rawOwnedState struct {
	Schema          *int             `json:"schema"`
	Platform        *string          `json:"platform"`
	AppVersion      *string          `json:"appVersion"`
	ManifestVersion *string          `json:"manifestVersion"`
	Desired         *rawDesired      `json:"desired"`
	Entries         *[]rawOwnedEntry `json:"entries"`
	LastPlanDigest  json.RawMessage  `json:"lastPlanDigest"`
}

// parseOwnedState strictly decodes a state document: bounded size, UTF-8,
// duplicate-key rejection, unknown-field rejection, required fields and types,
// valid components/identifiers/fingerprints, and a supported schema version.
func parseOwnedState(data []byte) (ownedState, error) {
	if len(data) > MaxStateBytes {
		return ownedState{}, ErrStateTooLarge
	}
	if !utf8.Valid(data) {
		return ownedState{}, fmt.Errorf("%w: state is not UTF-8", ErrStateCorrupt)
	}
	if err := rejectDuplicateKeys(data); err != nil {
		return ownedState{}, fmt.Errorf("%w: %s", ErrStateCorrupt, err.Error())
	}
	var raw rawOwnedState
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raw); err != nil {
		return ownedState{}, fmt.Errorf("%w: malformed state document", ErrStateCorrupt)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return ownedState{}, fmt.Errorf("%w: trailing state data", ErrStateCorrupt)
	}
	if raw.Schema == nil || raw.Platform == nil || raw.AppVersion == nil || raw.ManifestVersion == nil || raw.Desired == nil || raw.Entries == nil {
		return ownedState{}, fmt.Errorf("%w: missing required field", ErrStateCorrupt)
	}
	if *raw.Schema != stateSchemaVersion {
		return ownedState{}, fmt.Errorf("%w: unsupported schema version", ErrStateCorrupt)
	}
	st := ownedState{
		Schema:          stateSchemaVersion,
		Platform:        *raw.Platform,
		AppVersion:      *raw.AppVersion,
		ManifestVersion: *raw.ManifestVersion,
	}
	if !validIdentifier(st.Platform, 64) || !validText(st.AppVersion, 256) || !validText(st.ManifestVersion, 256) {
		return ownedState{}, fmt.Errorf("%w: invalid state metadata", ErrStateCorrupt)
	}
	if len(raw.LastPlanDigest) > 0 {
		if rawIsNull(raw.LastPlanDigest) {
			return ownedState{}, fmt.Errorf("%w: null last plan digest", ErrStateCorrupt)
		}
		var digest string
		if err := json.Unmarshal(raw.LastPlanDigest, &digest); err != nil {
			return ownedState{}, fmt.Errorf("%w: invalid last plan digest", ErrStateCorrupt)
		}
		if digest == "" || !validFingerprint(digest) {
			return ownedState{}, fmt.Errorf("%w: invalid last plan digest", ErrStateCorrupt)
		}
		st.LastPlanDigest = digest
	}
	if raw.Desired.OpenWith == nil || raw.Desired.ContextMenu == nil {
		return ownedState{}, fmt.Errorf("%w: incomplete stored desired", ErrStateCorrupt)
	}
	desired := Desired{OpenWith: *raw.Desired.OpenWith, ContextMenu: *raw.Desired.ContextMenu}
	if len(raw.Desired.CommandIDs) > 0 {
		if rawIsNull(raw.Desired.CommandIDs) {
			return ownedState{}, fmt.Errorf("%w: null stored command IDs", ErrStateCorrupt)
		}
		var ids []string
		if err := json.Unmarshal(raw.Desired.CommandIDs, &ids); err != nil {
			return ownedState{}, fmt.Errorf("%w: invalid stored command IDs", ErrStateCorrupt)
		}
		desired.CommandIDs = append([]string(nil), ids...)
	}
	if len(raw.Desired.LegacyExtras) > 0 {
		if rawIsNull(raw.Desired.LegacyExtras) {
			return ownedState{}, fmt.Errorf("%w: null stored legacy flag", ErrStateCorrupt)
		}
		if err := json.Unmarshal(raw.Desired.LegacyExtras, &desired.LegacyExtras); err != nil {
			return ownedState{}, fmt.Errorf("%w: invalid stored legacy flag", ErrStateCorrupt)
		}
	}
	if len(raw.Desired.Language) > 0 {
		if rawIsNull(raw.Desired.Language) {
			return ownedState{}, fmt.Errorf("%w: null stored language", ErrStateCorrupt)
		}
		var lang string
		if err := json.Unmarshal(raw.Desired.Language, &lang); err != nil {
			return ownedState{}, fmt.Errorf("%w: invalid stored language", ErrStateCorrupt)
		}
		desired.Language = Language(lang)
	}
	if err := validateStoredDesired(desired); err != nil {
		return ownedState{}, err
	}
	st.Desired = desired
	if len(*raw.Entries) > maxOwnedEntries {
		return ownedState{}, fmt.Errorf("%w: too many ownership entries", ErrStateCorrupt)
	}
	seen := make(map[itemKey]struct{}, len(*raw.Entries))
	for _, re := range *raw.Entries {
		if re.Component == nil || re.ID == nil || re.Fingerprint == nil {
			return ownedState{}, fmt.Errorf("%w: incomplete ownership entry", ErrStateCorrupt)
		}
		e := ownedEntry{Component: *re.Component, ID: *re.ID, Fingerprint: *re.Fingerprint}
		if !e.Component.valid() || !validIdentifier(string(e.ID), maxItemIDBytes) || !validFingerprint(e.Fingerprint) {
			return ownedState{}, fmt.Errorf("%w: invalid ownership entry", ErrStateCorrupt)
		}
		key := itemKey{component: e.Component, id: e.ID}
		if _, dup := seen[key]; dup {
			return ownedState{}, fmt.Errorf("%w: duplicate ownership entry", ErrStateCorrupt)
		}
		seen[key] = struct{}{}
		st.Entries = append(st.Entries, e)
	}
	return normalizeOwnedState(st), nil
}

func rawIsNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func validateStoredDesired(d Desired) error {
	if len(d.CommandIDs) > maxStoredCommandIDs {
		return fmt.Errorf("%w: too many stored command IDs", ErrStateCorrupt)
	}
	seen := make(map[string]struct{}, len(d.CommandIDs))
	for _, id := range d.CommandIDs {
		if !validIdentifier(id, 64) {
			return fmt.Errorf("%w: invalid stored command ID", ErrStateCorrupt)
		}
		if _, dup := seen[id]; dup {
			return fmt.Errorf("%w: duplicate stored command ID", ErrStateCorrupt)
		}
		seen[id] = struct{}{}
	}
	if len(d.Language) > 64 || !validText(string(d.Language), 64) {
		return fmt.Errorf("%w: invalid stored language", ErrStateCorrupt)
	}
	return nil
}

func rejectDuplicateKeys(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := scanJSONValue(dec, 0); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return fmt.Errorf("trailing data")
	}
	return nil
}

func scanJSONValue(dec *json.Decoder, depth int) error {
	if depth > 32 {
		return fmt.Errorf("JSON is too deep")
	}
	tok, err := dec.Token()
	if err != nil {
		return fmt.Errorf("malformed JSON")
	}
	d, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch d {
	case '{':
		seen := make(map[string]bool)
		for dec.More() {
			kt, err := dec.Token()
			if err != nil {
				return fmt.Errorf("malformed JSON")
			}
			key, ok := kt.(string)
			if !ok {
				return fmt.Errorf("malformed JSON")
			}
			if seen[key] {
				return fmt.Errorf("duplicate key")
			}
			seen[key] = true
			if err := scanJSONValue(dec, depth+1); err != nil {
				return err
			}
		}
		end, err := dec.Token()
		if err != nil {
			return fmt.Errorf("malformed JSON")
		}
		if ed, ok := end.(json.Delim); !ok || ed != '}' {
			return fmt.Errorf("malformed JSON")
		}
	case '[':
		for dec.More() {
			if err := scanJSONValue(dec, depth+1); err != nil {
				return err
			}
		}
		end, err := dec.Token()
		if err != nil {
			return fmt.Errorf("malformed JSON")
		}
		if ed, ok := end.(json.Delim); !ok || ed != ']' {
			return fmt.Errorf("malformed JSON")
		}
	default:
		return fmt.Errorf("malformed JSON")
	}
	return nil
}

// ownershipSnapshot is the part of the ownership log bound into a plan. It
// deliberately excludes LastPlanDigest so that updating the audit digest does
// not change the identity of a no-op plan.
type ownershipSnapshot struct {
	Exists          bool         `json:"exists"`
	Platform        string       `json:"platform,omitempty"`
	AppVersion      string       `json:"appVersion,omitempty"`
	ManifestVersion string       `json:"manifestVersion,omitempty"`
	Desired         Desired      `json:"desired"`
	Entries         []ownedEntry `json:"entries,omitempty"`
}

func snapshotOwnership(st ownedState, exists bool) ownershipSnapshot {
	if !exists {
		return ownershipSnapshot{}
	}
	st = normalizeOwnedState(st)
	return ownershipSnapshot{
		Exists:          true,
		Platform:        st.Platform,
		AppVersion:      st.AppVersion,
		ManifestVersion: st.ManifestVersion,
		Desired:         st.Desired.clone(),
		Entries:         st.Entries,
	}
}

func cloneOwnedEntries(st ownedState) map[itemKey]ownedEntry {
	out := make(map[itemKey]ownedEntry, len(st.Entries))
	for _, e := range st.Entries {
		out[itemKey{component: e.Component, id: e.ID}] = e
	}
	return out
}

func sortedEntries(entries map[itemKey]ownedEntry) []ownedEntry {
	out := make([]ownedEntry, 0, len(entries))
	for _, e := range entries {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return entryLess(out[i], out[j]) })
	return out
}
