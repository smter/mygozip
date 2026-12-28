package integrationwin

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func wrapManifestPayload(payload string) []byte {
	sum := sha256.Sum256([]byte(payload))
	return []byte(fmt.Sprintf(`{"schema":"mygozip.shell-manifest","v":1,"manifestVersion":"sha256:%x","payload":%s}`, sum, payload))
}

func manifestPayload(exts string) string {
	return `{"windowsIdentity":{"schemaVersion":1,"legacyContextMenuClsid":"` + testLegacyCLSID + `","modernExplorerCommandClsid":"` + testModernCLSID + `"},"associations":{"readableExtensions":` + exts + `}}`
}

func TestParseGeneratedManifestRealArtifact(t *testing.T) {
	data := realManifestBytes(t)
	m, err := ParseGeneratedManifest(data)
	if err != nil {
		t.Fatalf("parse committed generated manifest: %v", err)
	}
	if m.LegacyCLSID != testLegacyCLSID || m.ModernCLSID != testModernCLSID {
		t.Fatalf("CLSIDs %q/%q do not match the committed identity", m.LegacyCLSID, m.ModernCLSID)
	}
	var wrapper struct {
		ManifestVersion string          `json:"manifestVersion"`
		Payload         json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal(data, &wrapper); err != nil {
		t.Fatalf("independent decode: %v", err)
	}
	sum := sha256.Sum256(wrapper.Payload)
	want := "sha256:" + hex.EncodeToString(sum[:])
	if m.ManifestVersion != want || wrapper.ManifestVersion != want {
		t.Fatalf("manifest version %q != independently recomputed payload digest %q", m.ManifestVersion, want)
	}
	if !compactJSONOutsideStrings(wrapper.Payload) {
		t.Fatal("committed payload is not compact JSON")
	}
	if len(m.ReadableExtensions) != 158 {
		t.Fatalf("readable extension count = %d, want 158 from the pinned production runtime", len(m.ReadableExtensions))
	}
	if !sort.StringsAreSorted(m.ReadableExtensions) {
		t.Fatal("parsed extensions are not sorted")
	}
	seen := map[string]bool{}
	for _, ext := range m.ReadableExtensions {
		if !validExtension(ext) || seen[ext] {
			t.Fatalf("invalid or duplicate extension %q", ext)
		}
		seen[ext] = true
	}
	// identity.json is the single stable CLSID source; the generated wrapper
	// must agree with it.
	idBytes, err := os.ReadFile(filepath.Join("..", "..", "native", "shell", "windows", "identity.json"))
	if err != nil {
		t.Fatalf("read identity.json: %v", err)
	}
	var identity struct {
		SchemaVersion              int    `json:"schemaVersion"`
		LegacyContextMenuClsid     string `json:"legacyContextMenuClsid"`
		ModernExplorerCommandClsid string `json:"modernExplorerCommandClsid"`
	}
	if err := json.Unmarshal(idBytes, &identity); err != nil {
		t.Fatalf("decode identity.json: %v", err)
	}
	if identity.SchemaVersion != 1 || identity.LegacyContextMenuClsid != m.LegacyCLSID || identity.ModernExplorerCommandClsid != m.ModernCLSID {
		t.Fatal("generated identity drifted from identity.json")
	}
	// associations.json must carry the same manifestVersion and extension set.
	assocBytes, err := os.ReadFile(filepath.Join("..", "..", "native", "shell", "generated", "associations.json"))
	if err != nil {
		t.Fatalf("read associations.json: %v", err)
	}
	var assoc struct {
		ManifestVersion string `json:"manifestVersion"`
		Payload         struct {
			ReadableExtensions []string `json:"readableExtensions"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(assocBytes, &assoc); err != nil {
		t.Fatalf("decode associations.json: %v", err)
	}
	if assoc.ManifestVersion != m.ManifestVersion {
		t.Fatal("associations.json and shell-menu.json manifest versions differ")
	}
	assocExts := append([]string(nil), assoc.Payload.ReadableExtensions...)
	sort.Strings(assocExts)
	if strings.Join(assocExts, ",") != strings.Join(m.ReadableExtensions, ",") {
		t.Fatal("associations.json readableExtensions differ from shell-menu.json")
	}
}

func TestParseGeneratedManifestSyntheticAndUnknownPayload(t *testing.T) {
	payload := `{"windowsIdentity":{"schemaVersion":1,"legacyContextMenuClsid":"` + testLegacyCLSID + `","modernExplorerCommandClsid":"` + testModernCLSID + `"},"associations":{"readableExtensions":["zip","7z"]},"unknownSection":{"paths":["../../evil","HKCU/Software/Classes/.zip"]},"documentTypes":[{"evil":true}]}`
	data := wrapManifestPayload(payload)
	m, err := ParseGeneratedManifest(append(data, '\n'))
	if err != nil {
		t.Fatalf("unknown generated sections should be ignored: %v", err)
	}
	if strings.Join(m.ReadableExtensions, ",") != "7z,zip" {
		t.Fatalf("extensions = %v, want sorted [7z zip]", m.ReadableExtensions)
	}
	if m.LegacyCLSID != testLegacyCLSID || m.ModernCLSID != testModernCLSID {
		t.Fatal("identity not parsed from payload")
	}
}

func TestParseGeneratedManifestRejectsTampering(t *testing.T) {
	basePayload := manifestPayload(`["zip","7z"]`)
	valid := wrapManifestPayload(basePayload)
	if _, err := ParseGeneratedManifest(valid); err != nil {
		t.Fatalf("base synthetic manifest must parse: %v", err)
	}
	withVersion := func(payload, version string) []byte {
		return []byte(fmt.Sprintf(`{"schema":"mygozip.shell-manifest","v":1,"manifestVersion":"%s","payload":%s}`, version, payload))
	}
	goodVersion := "sha256:" + func() string { s := sha256.Sum256([]byte(basePayload)); return hex.EncodeToString(s[:]) }()
	zeroVersion := "sha256:" + strings.Repeat("0", 64)
	identityPrefix := `"windowsIdentity":{"schemaVersion":1,"legacyContextMenuClsid":"` + testLegacyCLSID + `","modernExplorerCommandClsid":"` + testModernCLSID + `"}`
	mk := func(exts string) string {
		return `{` + identityPrefix + `,"associations":{"readableExtensions":` + exts + `}}`
	}
	cases := []struct {
		name string
		data []byte
	}{
		{"stale hash after extension change", bytes.Replace(valid, []byte("[\"zip\",\"7z\"]"), []byte("[\"zip\",\"7z\",\"exe\"]"), 1)},
		{"zero manifest version", withVersion(basePayload, zeroVersion)},
		{"malformed manifest version", withVersion(basePayload, "sha256:xyz")},
		{"pretty payload with recomputed hash", wrapManifestPayload(`{"windowsIdentity": {"schemaVersion":1,"legacyContextMenuClsid":"` + testLegacyCLSID + `","modernExplorerCommandClsid":"` + testModernCLSID + `"},"associations":{"readableExtensions":["zip"]}}`)},
		{"leading top-level whitespace", append([]byte(" "), valid...)},
		{"top-level unknown field", []byte(strings.TrimSuffix(string(valid), "}") + `,"extra":1}`)},
		{"schema wrong", []byte(strings.Replace(string(valid), `"mygozip.shell-manifest"`, `"other"`, 1))},
		{"wrapper version 2", []byte(strings.Replace(string(valid), `"v":1`, `"v":2`, 1))},
		{"wrapper version string", []byte(strings.Replace(string(valid), `"v":1`, `"v":"1"`, 1))},
		{"payload array", wrapManifestPayload(`[]`)},
		{"payload null", wrapManifestPayload(`null`)},
		{"missing identity", wrapManifestPayload(`{"associations":{"readableExtensions":["zip"]}}`)},
		{"missing associations", wrapManifestPayload(`{"windowsIdentity":{"schemaVersion":1,"legacyContextMenuClsid":"` + testLegacyCLSID + `","modernExplorerCommandClsid":"` + testModernCLSID + `"}}`)},
		{"identity schema 2", wrapManifestPayload(`{"windowsIdentity":{"schemaVersion":2,"legacyContextMenuClsid":"` + testLegacyCLSID + `","modernExplorerCommandClsid":"` + testModernCLSID + `"},"associations":{"readableExtensions":["zip"]}}`)},
		{"identity missing clsid", wrapManifestPayload(`{"windowsIdentity":{"schemaVersion":1,"legacyContextMenuClsid":"` + testLegacyCLSID + `"},"associations":{"readableExtensions":["zip"]}}`)},
		{"identity uppercase clsid", wrapManifestPayload(`{"windowsIdentity":{"schemaVersion":1,"legacyContextMenuClsid":"` + strings.ToUpper(testLegacyCLSID) + `","modernExplorerCommandClsid":"` + testModernCLSID + `"},"associations":{"readableExtensions":["zip"]}}`)},
		{"identity non-v4 clsid", wrapManifestPayload(`{"windowsIdentity":{"schemaVersion":1,"legacyContextMenuClsid":"b943b142-32e7-c894-b9d9-e9845d0f31d7","modernExplorerCommandClsid":"` + testModernCLSID + `"},"associations":{"readableExtensions":["zip"]}}`)},
		{"identity duplicate clsid", wrapManifestPayload(`{"windowsIdentity":{"schemaVersion":1,"legacyContextMenuClsid":"` + testLegacyCLSID + `","modernExplorerCommandClsid":"` + testLegacyCLSID + `"},"associations":{"readableExtensions":["zip"]}}`)},
		{"extensions missing", wrapManifestPayload(identityPrefix[:0] + `{"windowsIdentity":{"schemaVersion":1,"legacyContextMenuClsid":"` + testLegacyCLSID + `","modernExplorerCommandClsid":"` + testModernCLSID + `"},"associations":{}}`)},
		{"extensions null", wrapManifestPayload(mk(`null`))},
		{"extensions empty", wrapManifestPayload(mk(`[]`))},
		{"extensions wrong element type", wrapManifestPayload(mk(`["zip",7]`))},
		{"extensions not array", wrapManifestPayload(mk(`"zip"`))},
		{"uppercase extension", wrapManifestPayload(mk(`["ZIP"]`))},
		{"dotted extension", wrapManifestPayload(mk(`["a.b"]`))},
		{"traversal extension", wrapManifestPayload(mk(`["../x"]`))},
		{"space extension", wrapManifestPayload(mk(`["a b"]`))},
		{"empty extension", wrapManifestPayload(mk(`[""]`))},
		{"overlong extension", wrapManifestPayload(mk(`["abcdefghijklmnopq"]`))},
		{"duplicate extension", wrapManifestPayload(mk(`["zip","zip"]`))},
		{"duplicate payload key", wrapManifestPayload(`{"windowsIdentity":{"schemaVersion":1,"legacyContextMenuClsid":"` + testLegacyCLSID + `","modernExplorerCommandClsid":"` + testModernCLSID + `"},"associations":{"readableExtensions":["zip"]},"associations":{"readableExtensions":["7z"]}}`)},
		{"BOM prefix", append([]byte{0xEF, 0xBB, 0xBF}, valid...)},
		{"invalid UTF-8", append(append([]byte(nil), valid...), 0xff)},
		{"huge input", bytes.Repeat([]byte(" "), maxManifestBytes+1)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseGeneratedManifest(tc.data); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}
	// A wrong manifestVersion that is otherwise well-formed must be rejected
	// for the digest mismatch, not merely for its format.
	if _, err := ParseGeneratedManifest(withVersion(basePayload, zeroVersion)); err == nil || !strings.Contains(err.Error(), "payload digest") {
		t.Fatalf("digest mismatch error = %v", err)
	}
	_ = goodVersion
}
