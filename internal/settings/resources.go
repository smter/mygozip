package settings

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"

	"mygozip/internal/resourcebudget"
)

// ResourceMode selects where the logical resource policy comes from. Auto
// uses the built-in engineering defaults; Custom requires every numeric limit
// explicitly. Neither mode is a physical memory, RSS or disk quota.
type ResourceMode string

const (
	// ResourceModeAuto uses the built-in default resource policy.
	ResourceModeAuto ResourceMode = "auto"
	// ResourceModeCustom uses the explicit limits stored beside the mode.
	ResourceModeCustom ResourceMode = "custom"
)

// Resources is the persisted non-password resource configuration. In Auto
// mode every numeric field must be absent (zero in memory); in Custom mode
// MaxRunBytes, SharedBytes, MaxConcurrentRuns, MaxEntries and MaxListingBytes
// are required and PerFileBytes is optional (zero means no extra per-file
// cap). The numeric ranges are validated by resourcebudget.Policy.
type Resources struct {
	Mode              ResourceMode `json:"mode"`
	MaxRunBytes       int64        `json:"maxRunBytes,omitempty"`
	SharedBytes       int64        `json:"sharedBytes,omitempty"`
	MaxConcurrentRuns int          `json:"maxConcurrentRuns,omitempty"`
	MaxEntries        int          `json:"maxEntries,omitempty"`
	MaxListingBytes   int64        `json:"maxListingBytes,omitempty"`
	PerFileBytes      int64        `json:"perFileBytes,omitempty"`
}

// DefaultResources returns the first-run automatic resource configuration.
func DefaultResources() Resources { return Resources{Mode: ResourceModeAuto} }

// Validate checks the mode and, in Custom mode, the underlying policy bounds.
func (r Resources) Validate() error {
	_, err := r.Policy()
	return err
}

// Policy resolves the configuration into the validated logical policy. Auto
// returns the shared engineering defaults; Custom validates every field with
// resourcebudget.Policy.Validate. Errors wrap ErrInvalid and never echo the
// submitted values or keys.
func (r Resources) Policy() (resourcebudget.Policy, error) {
	switch r.Mode {
	case ResourceModeAuto:
		if r.MaxRunBytes != 0 || r.SharedBytes != 0 || r.MaxConcurrentRuns != 0 || r.MaxEntries != 0 || r.MaxListingBytes != 0 || r.PerFileBytes != 0 {
			return resourcebudget.Policy{}, fmt.Errorf("%w: resource limits must be omitted in auto mode", ErrInvalid)
		}
		return resourcebudget.DefaultPolicy(), nil
	case ResourceModeCustom:
		p := resourcebudget.Policy{
			MaxRunBytes:       r.MaxRunBytes,
			SharedBytes:       r.SharedBytes,
			MaxConcurrentRuns: r.MaxConcurrentRuns,
			MaxEntries:        r.MaxEntries,
			MaxListingBytes:   r.MaxListingBytes,
			PerFileBytes:      r.PerFileBytes,
		}
		if err := p.Validate(); err != nil {
			return resourcebudget.Policy{}, fmt.Errorf("%w: resource limits are outside the supported range: %w", ErrInvalid, err)
		}
		return p, nil
	default:
		return resourcebudget.Policy{}, fmt.Errorf("%w: resource mode is not supported", ErrInvalid)
	}
}

// MarshalJSON writes Auto as exactly the mode and Custom as the mode plus the
// configured limits (an omitted zero per-file cap stays omitted). An invalid
// configuration is an encoding error rather than a misleading document.
func (r Resources) MarshalJSON() ([]byte, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	if r.Mode == ResourceModeAuto {
		return []byte(`{"mode":"auto"}`), nil
	}
	return json.Marshal(struct {
		Mode              ResourceMode `json:"mode"`
		MaxRunBytes       int64        `json:"maxRunBytes"`
		SharedBytes       int64        `json:"sharedBytes"`
		MaxConcurrentRuns int          `json:"maxConcurrentRuns"`
		MaxEntries        int          `json:"maxEntries"`
		MaxListingBytes   int64        `json:"maxListingBytes"`
		PerFileBytes      int64        `json:"perFileBytes,omitempty"`
	}{
		Mode:              r.Mode,
		MaxRunBytes:       r.MaxRunBytes,
		SharedBytes:       r.SharedBytes,
		MaxConcurrentRuns: r.MaxConcurrentRuns,
		MaxEntries:        r.MaxEntries,
		MaxListingBytes:   r.MaxListingBytes,
		PerFileBytes:      r.PerFileBytes,
	})
}

// UnmarshalJSON enforces the strict resources schema: an object with a mode of
// "auto" and no numeric fields at all, or a mode of "custom" with every
// required numeric field and an optional perFileBytes. Unknown fields, null,
// arrays, strings, fractional numbers and trailing data are rejected. Errors
// wrap ErrInvalid and never echo the submitted keys or values.
func (r *Resources) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return fmt.Errorf("%w: resources must be a JSON object", ErrInvalid)
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	var fields map[string]json.RawMessage
	if err := dec.Decode(&fields); err != nil {
		return fmt.Errorf("%w: resources are not valid JSON", ErrInvalid)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return fmt.Errorf("%w: resources have trailing data", ErrInvalid)
	}
	if fields == nil {
		return fmt.Errorf("%w: resources must be a JSON object", ErrInvalid)
	}
	allowed := map[string]bool{
		"mode": true, "maxRunBytes": true, "sharedBytes": true, "maxConcurrentRuns": true,
		"maxEntries": true, "maxListingBytes": true, "perFileBytes": true,
	}
	for key := range fields {
		if !allowed[key] {
			return fmt.Errorf("%w: resources contain an unknown field", ErrInvalid)
		}
	}
	rawMode, ok := fields["mode"]
	if !ok {
		return fmt.Errorf("%w: resources need a mode", ErrInvalid)
	}
	mode, err := decodeResourceString(rawMode)
	if err != nil {
		return err
	}
	var next Resources
	switch ResourceMode(mode) {
	case ResourceModeAuto:
		for _, key := range []string{"maxRunBytes", "sharedBytes", "maxConcurrentRuns", "maxEntries", "maxListingBytes", "perFileBytes"} {
			if _, present := fields[key]; present {
				return fmt.Errorf("%w: resource limits must be omitted in auto mode", ErrInvalid)
			}
		}
		next = DefaultResources()
	case ResourceModeCustom:
		next.Mode = ResourceModeCustom
		readInt64 := func(key string, required bool) (int64, error) {
			raw, present := fields[key]
			if !present {
				if required {
					return 0, fmt.Errorf("%w: resources are missing a required field", ErrInvalid)
				}
				return 0, nil
			}
			value, err := decodeResourceInt64(raw)
			if err != nil {
				return 0, err
			}
			return value, nil
		}
		readInt := func(key string) (int, error) {
			raw, present := fields[key]
			if !present {
				return 0, fmt.Errorf("%w: resources are missing a required field", ErrInvalid)
			}
			value, err := decodeResourceInt(raw)
			if err != nil {
				return 0, err
			}
			return value, nil
		}
		if next.MaxRunBytes, err = readInt64("maxRunBytes", true); err != nil {
			return err
		}
		if next.SharedBytes, err = readInt64("sharedBytes", true); err != nil {
			return err
		}
		if next.MaxConcurrentRuns, err = readInt("maxConcurrentRuns"); err != nil {
			return err
		}
		if next.MaxEntries, err = readInt("maxEntries"); err != nil {
			return err
		}
		if next.MaxListingBytes, err = readInt64("maxListingBytes", true); err != nil {
			return err
		}
		if next.PerFileBytes, err = readInt64("perFileBytes", false); err != nil {
			return err
		}
	default:
		return fmt.Errorf("%w: resource mode is not supported", ErrInvalid)
	}
	if _, err := next.Policy(); err != nil {
		return err
	}
	*r = next
	return nil
}

func errResourceValue() error {
	return fmt.Errorf("%w: resources contain an invalid value", ErrInvalid)
}

func decodeResourceString(raw json.RawMessage) (string, error) {
	dec := json.NewDecoder(bytes.NewReader(bytes.TrimSpace(raw)))
	var value any
	if err := dec.Decode(&value); err != nil {
		return "", errResourceValue()
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return "", errResourceValue()
	}
	text, ok := value.(string)
	if !ok {
		return "", errResourceValue()
	}
	return text, nil
}

func decodeResourceInt64(raw json.RawMessage) (int64, error) {
	dec := json.NewDecoder(bytes.NewReader(bytes.TrimSpace(raw)))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return 0, errResourceValue()
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return 0, errResourceValue()
	}
	number, ok := value.(json.Number)
	if !ok {
		return 0, errResourceValue()
	}
	parsed, err := number.Int64()
	if err != nil {
		return 0, errResourceValue()
	}
	return parsed, nil
}

func decodeResourceInt(raw json.RawMessage) (int, error) {
	value, err := decodeResourceInt64(raw)
	if err != nil {
		return 0, err
	}
	const maxInt = int64(^uint(0) >> 1)
	const minInt = -maxInt - 1
	if value < minInt || value > maxInt {
		return 0, errResourceValue()
	}
	return int(value), nil
}
