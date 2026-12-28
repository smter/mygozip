package integrationmac

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
)

var manifestVersionPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// parseGeneratedManifest validates the wrapper of the generated self document
// and recomputes the manifest version from the exact payload bytes. It never
// trusts a literal carried elsewhere in the package.
func parseGeneratedManifest(data []byte) (string, error) {
	if len(data) == 0 {
		return "", fmt.Errorf("%w: generated manifest bytes are required", ErrManifest)
	}
	if len(data) > 4<<20 {
		return "", fmt.Errorf("%w: generated manifest is too large", ErrManifest)
	}
	var wrapper struct {
		Schema          string          `json:"schema"`
		V               int             `json:"v"`
		ManifestVersion string          `json:"manifestVersion"`
		Payload         json.RawMessage `json:"payload"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&wrapper); err != nil {
		return "", fmt.Errorf("%w: generated manifest wrapper is malformed", ErrManifest)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return "", fmt.Errorf("%w: generated manifest has trailing data", ErrManifest)
	}
	if wrapper.Schema != "mygozip.shell-manifest" || wrapper.V != 1 {
		return "", fmt.Errorf("%w: generated manifest wrapper schema/version is unsupported", ErrManifest)
	}
	if !manifestVersionPattern.MatchString(wrapper.ManifestVersion) {
		return "", fmt.Errorf("%w: generated manifest version is malformed", ErrManifest)
	}
	if len(wrapper.Payload) == 0 {
		return "", fmt.Errorf("%w: generated manifest payload is missing", ErrManifest)
	}
	var payload struct {
		SchemaVersion int `json:"schemaVersion"`
	}
	if err := json.Unmarshal(wrapper.Payload, &payload); err != nil || payload.SchemaVersion != 1 {
		return "", fmt.Errorf("%w: generated manifest payload schema version is unsupported", ErrManifest)
	}
	sum := sha256.Sum256(wrapper.Payload)
	want := "sha256:" + hex.EncodeToString(sum[:])
	if want != wrapper.ManifestVersion {
		return "", fmt.Errorf("%w: generated manifest payload hash does not match manifestVersion", ErrManifest)
	}
	return wrapper.ManifestVersion, nil
}
