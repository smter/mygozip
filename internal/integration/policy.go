package integration

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"unicode/utf8"

	"mygozip/internal/shellbridge"
)

// Shell policy document shared with native shell extensions.
//
// The non-sensitive policy is one compact UTF-8 JSON object at most
// MaxPolicyBytes long with exactly these fields:
//
//	{"v":1,"manifestVersion":"...","language":"en","legacyExtras":false,"commandIDs":["archive.open"]}
//
// v must be the integer 1. manifestVersion must be non-empty (at most 256
// bytes, no control characters) and equal both the adapter's
// PlatformInfo.ManifestVersion and the generated native table's manifest
// version. language is "en" or "zh-Hans". legacyExtras is a JSON boolean.
// commandIDs is a non-empty array of 1..20 distinct shellbridge allowlisted
// command IDs; a legacy-only ID requires legacyExtras=true. Unknown or
// duplicate keys, wrong types, trailing data, and missing fields are invalid.
//
// Storage contract for native readers (never written by native code):
//   - Windows: HKCU\Software\MyGoZip\Integration string value "Policy"
//     (REG_SZ) containing this JSON text.
//   - macOS: App Group shared UserDefaults string key "policy" containing
//     this JSON text.
//
// A missing, corrupt, mismatched-version, or invalid policy makes native
// extensions show no menu (fail closed); they must not guess defaults. Go
// adapters resolve desired configuration with ResolvePolicy, persist the
// canonical JSON with MarshalPolicy, and use the same manifest version in
// PlatformInfo and as an owned policy item.
const (
	// PolicyVersion is the only accepted shell policy schema version.
	PolicyVersion = 1
	// MaxPolicyBytes is the maximum canonical policy JSON size.
	MaxPolicyBytes = 4096
)

// Policy is the canonical non-sensitive policy shared with native shell
// extensions. It contains no passwords or other credentials.
type Policy struct {
	Version         int      `json:"v"`
	ManifestVersion string   `json:"manifestVersion"`
	Language        Language `json:"language"`
	LegacyExtras    bool     `json:"legacyExtras"`
	CommandIDs      []string `json:"commandIDs"`
}

func isLegacyOnlyShellCommand(id string) bool {
	for _, spec := range shellbridge.Commands() {
		if spec.ID == id {
			return spec.LegacyOnly
		}
	}
	return false
}

// DefaultPolicyCommandIDs returns the 17 non-legacy shell command IDs in
// allowlist order. It is the default group used when Desired.CommandIDs is
// empty and LegacyExtras is false.
func DefaultPolicyCommandIDs() []string {
	var out []string
	for _, spec := range shellbridge.Commands() {
		if !spec.LegacyOnly {
			out = append(out, spec.ID)
		}
	}
	return out
}

// LegacyPolicyCommandIDs returns the three legacy-only shell command IDs in
// allowlist order.
func LegacyPolicyCommandIDs() []string {
	var out []string
	for _, spec := range shellbridge.Commands() {
		if spec.LegacyOnly {
			out = append(out, spec.ID)
		}
	}
	return out
}

// Validate checks the policy schema and its relationship to the shell command
// allowlist. It does not consult any platform or filesystem state.
func (p Policy) Validate() error {
	if p.Version != PolicyVersion {
		return fmt.Errorf("%w: unsupported policy version", ErrInvalidPolicy)
	}
	if !validIdentifier(p.ManifestVersion, 256) {
		return fmt.Errorf("%w: invalid manifest version", ErrInvalidPolicy)
	}
	if p.Language != LanguageEnglish && p.Language != LanguageChineseSimplified {
		return fmt.Errorf("%w: unsupported policy language", ErrInvalidPolicy)
	}
	if len(p.CommandIDs) == 0 || len(p.CommandIDs) > len(shellbridge.CommandIDs()) {
		return fmt.Errorf("%w: invalid command list length", ErrInvalidPolicy)
	}
	seen := make(map[string]struct{}, len(p.CommandIDs))
	for _, id := range p.CommandIDs {
		if !validIdentifier(id, 64) || !shellbridge.IsShellCommand(id) {
			return fmt.Errorf("%w: command ID is not in the shell allowlist", ErrInvalidPolicy)
		}
		if _, dup := seen[id]; dup {
			return fmt.Errorf("%w: duplicate command ID", ErrInvalidPolicy)
		}
		seen[id] = struct{}{}
		if isLegacyOnlyShellCommand(id) && !p.LegacyExtras {
			return fmt.Errorf("%w: legacy-only command requires legacyExtras", ErrInvalidPolicy)
		}
	}
	return nil
}

// MarshalPolicy validates p and returns its canonical compact UTF-8 JSON. It
// never includes a newline and never exceeds MaxPolicyBytes.
func MarshalPolicy(p Policy) ([]byte, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	canonical := p
	canonical.CommandIDs = append([]string(nil), p.CommandIDs...)
	data, err := jsonMarshal(canonical)
	if err != nil {
		return nil, fmt.Errorf("%w: cannot encode policy", ErrInvalidPolicy)
	}
	if len(data) > MaxPolicyBytes {
		return nil, fmt.Errorf("%w: policy document exceeds the size limit", ErrInvalidPolicy)
	}
	return data, nil
}

type rawPolicy struct {
	Version         *int      `json:"v"`
	ManifestVersion *string   `json:"manifestVersion"`
	Language        *string   `json:"language"`
	LegacyExtras    *bool     `json:"legacyExtras"`
	CommandIDs      *[]string `json:"commandIDs"`
}

// ParsePolicy strictly parses and validates a policy JSON document. It is the
// reference parser for the shared policy and mirrors the native fail-closed
// contract described on Policy.
func ParsePolicy(data []byte) (Policy, error) {
	if len(data) > MaxPolicyBytes {
		return Policy{}, fmt.Errorf("%w: policy document exceeds the size limit", ErrInvalidPolicy)
	}
	if !utf8.Valid(data) {
		return Policy{}, fmt.Errorf("%w: policy is not UTF-8", ErrInvalidPolicy)
	}
	if err := rejectDuplicateKeys(data); err != nil {
		return Policy{}, fmt.Errorf("%w: %v", ErrInvalidPolicy, err)
	}
	var raw rawPolicy
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raw); err != nil {
		return Policy{}, fmt.Errorf("%w: malformed policy document", ErrInvalidPolicy)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return Policy{}, fmt.Errorf("%w: trailing data", ErrInvalidPolicy)
	}
	if raw.Version == nil || raw.ManifestVersion == nil || raw.Language == nil || raw.LegacyExtras == nil || raw.CommandIDs == nil {
		return Policy{}, fmt.Errorf("%w: missing required field", ErrInvalidPolicy)
	}
	p := Policy{
		Version:         *raw.Version,
		ManifestVersion: *raw.ManifestVersion,
		Language:        Language(*raw.Language),
		LegacyExtras:    *raw.LegacyExtras,
		CommandIDs:      append([]string(nil), (*raw.CommandIDs)...),
	}
	if err := p.Validate(); err != nil {
		return Policy{}, err
	}
	return p, nil
}

// ResolvePolicy turns desired configuration into the concrete policy written
// for native extensions. An empty command list resolves to the 17 non-legacy
// commands, or all 20 when LegacyExtras is true. An explicit list is kept as
// given. An empty language resolves to "en". manifestVersion must be the same
// non-empty version reported by PlatformInfo.
func ResolvePolicy(desired Desired, manifestVersion string) (Policy, error) {
	if err := desired.validate(); err != nil {
		return Policy{}, err
	}
	if !validIdentifier(manifestVersion, 256) {
		return Policy{}, fmt.Errorf("%w: invalid manifest version", ErrInvalidPolicy)
	}
	language := desired.Language
	if language == "" {
		language = LanguageEnglish
	}
	var ids []string
	if len(desired.CommandIDs) == 0 {
		ids = append(ids, DefaultPolicyCommandIDs()...)
		if desired.LegacyExtras {
			ids = append(ids, LegacyPolicyCommandIDs()...)
		}
	} else {
		ids = append([]string(nil), desired.CommandIDs...)
	}
	p := Policy{
		Version:         PolicyVersion,
		ManifestVersion: manifestVersion,
		Language:        language,
		LegacyExtras:    desired.LegacyExtras,
		CommandIDs:      ids,
	}
	if err := p.Validate(); err != nil {
		return Policy{}, err
	}
	return p, nil
}
