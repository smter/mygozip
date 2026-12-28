package sfxformat

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// Arch is the Windows target architecture of a self-extracting archive.
type Arch string

const (
	ArchAMD64 Arch = "amd64"
	ArchARM64 Arch = "arm64"
)

// ResourceRole describes how the runtime host uses an embedded resource.
type ResourceRole string

const (
	RoleWorker  ResourceRole = "worker"
	RoleCore    ResourceRole = "core"
	RoleSupport ResourceRole = "support"
	RoleLicense ResourceRole = "license"
)

// Payload describes the 7z bytes stored after the host PE prefix.
type Payload struct {
	Size   uint64 `json:"size"`
	SHA256 string `json:"sha256"`
}

// Template describes the host PE prefix. SHA256 uses the canonical template
// digest defined in the package contract: the PE checksum and Security
// Directory entry are treated as zero so the digest remains stable after
// external Authenticode signing.
type Template struct {
	SHA256  string `json:"sha256"`
	BuildID string `json:"buildId"`
}

// Producer records build facts supplied by the assembler. It is not an
// authenticity, publisher or trust claim.
type Producer struct {
	AppVersion    string `json:"appVersion"`
	EngineBuildID string `json:"engineBuildId"`
}

// Resource describes an embedded host resource for the runtime host to match
// against its own embedded files. It does not add a resource blob to the
// container and is never trusted without comparing the actual embedded bytes.
type Resource struct {
	Role   ResourceRole `json:"role"`
	Name   string       `json:"name"`
	Size   uint64       `json:"size"`
	SHA256 string       `json:"sha256"`
}

// Manifest is the strict UTF-8 JSON document stored after the payload.
type Manifest struct {
	Schema     string     `json:"schema"`
	Format     string     `json:"format"`
	TargetArch Arch       `json:"targetArch"`
	Payload    Payload    `json:"payload"`
	Template   Template   `json:"template"`
	CreatedBy  Producer   `json:"createdBy"`
	Resources  []Resource `json:"resources"`
}

// Validate checks every manifest field, resource role/count, name, size and
// digest shape. It cannot check resource bytes (they are embedded in the host
// PE prefix), payload bytes or template bytes; those are checked by
// OpenContainer.
func (m Manifest) Validate() error {
	if m.Schema != ManifestSchema {
		return fmt.Errorf("%w: schema must be %q", ErrManifest, ManifestSchema)
	}
	if m.Format != Format7z {
		return fmt.Errorf("%w: format must be %q", ErrManifest, Format7z)
	}
	if !m.TargetArch.valid() {
		return fmt.Errorf("%w: unsupported target architecture", ErrArch)
	}
	if m.Payload.Size == 0 || m.Payload.Size > maxFileBytes {
		return fmt.Errorf("%w: payload size", ErrManifest)
	}
	if !validSHA256(m.Payload.SHA256) {
		return fmt.Errorf("%w: payload digest must be 64 lowercase hex characters", ErrManifest)
	}
	if !validSHA256(m.Template.SHA256) {
		return fmt.Errorf("%w: template digest must be 64 lowercase hex characters", ErrManifest)
	}
	if err := validateFactText("template buildId", m.Template.BuildID); err != nil {
		return err
	}
	if err := validateFactText("createdBy appVersion", m.CreatedBy.AppVersion); err != nil {
		return err
	}
	if err := validateFactText("createdBy engineBuildId", m.CreatedBy.EngineBuildID); err != nil {
		return err
	}
	return validateResources(m.Resources)
}

func (a Arch) valid() bool {
	return a == ArchAMD64 || a == ArchARM64
}

func validResourceRole(r ResourceRole) bool {
	switch r {
	case RoleWorker, RoleCore, RoleSupport, RoleLicense:
		return true
	default:
		return false
	}
}

func validateFactText(field, s string) error {
	if len(s) == 0 || len(s) > MaxTextBytes {
		return fmt.Errorf("%w: %s length must be 1..%d bytes", ErrManifest, field, MaxTextBytes)
	}
	if s[0] == 0x20 || s[len(s)-1] == 0x20 {
		return fmt.Errorf("%w: %s must not start or end with a space", ErrManifest, field)
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 || c > 0x7e || c == '/' || c == '\\' {
			return fmt.Errorf("%w: %s must be printable ASCII without path separators", ErrManifest, field)
		}
	}
	return nil
}

func validSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	nonZero := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= '0' && c <= '9':
			if c != '0' {
				nonZero = true
			}
		case c >= 'a' && c <= 'f':
			nonZero = true
		default:
			return false
		}
	}
	return nonZero
}

func validateResources(resources []Resource) error {
	if len(resources) == 0 {
		return fmt.Errorf("%w: at least one resource is required", ErrResource)
	}
	if len(resources) > MaxResources {
		return fmt.Errorf("%w: at most %d resources", ErrLimit, MaxResources)
	}
	var workers, cores, support, licenses int
	var total uint64
	keys := make([]string, 0, len(resources))
	seen := make(map[string]struct{}, len(resources))
	for _, r := range resources {
		if !validResourceRole(r.Role) {
			return fmt.Errorf("%w: unknown resource role", ErrResource)
		}
		switch r.Role {
		case RoleWorker:
			workers++
		case RoleCore:
			cores++
		case RoleSupport:
			support++
		case RoleLicense:
			licenses++
		}
		if err := validateResourceName(r.Name); err != nil {
			return err
		}
		if !resourceNameMatchesRole(r.Role, r.Name) {
			return fmt.Errorf("%w: resource name does not match its role", ErrResource)
		}
		if r.Size == 0 || r.Size > MaxResourceBytes {
			return fmt.Errorf("%w: resource size must be 1..%d bytes", ErrResource, MaxResourceBytes)
		}
		if !validSHA256(r.SHA256) {
			return fmt.Errorf("%w: resource digest must be 64 lowercase hex characters", ErrResource)
		}
		if total > MaxResourcesTotalBytes-r.Size {
			return fmt.Errorf("%w: total resource size exceeds %d bytes", ErrLimit, MaxResourcesTotalBytes)
		}
		total += r.Size
		key := foldedResourceKey(r.Name)
		if _, dup := seen[key]; dup {
			return fmt.Errorf("%w: duplicate resource name under case folding", ErrResource)
		}
		seen[key] = struct{}{}
		keys = append(keys, key)
	}
	if workers != MaxWorkerResources || cores != MaxCoreResources {
		return fmt.Errorf("%w: exactly one worker and one core resource are required", ErrResource)
	}
	if support > MaxSupportResources {
		return fmt.Errorf("%w: at most %d support resources", ErrLimit, MaxSupportResources)
	}
	if licenses < 1 || licenses > MaxLicenseResources {
		return fmt.Errorf("%w: license resources must be 1..%d", ErrResource, MaxLicenseResources)
	}
	for _, key := range keys {
		parts := strings.Split(key, "/")
		for i := 1; i < len(parts); i++ {
			if _, ok := seen[strings.Join(parts[:i], "/")]; ok {
				return fmt.Errorf("%w: resource name collides with another resource directory", ErrResource)
			}
		}
	}
	return nil
}

func resourceNameMatchesRole(role ResourceRole, name string) bool {
	base := name
	if i := strings.LastIndexByte(base, '/'); i >= 0 {
		base = base[i+1:]
	}
	lower := strings.ToLower(base)
	switch role {
	case RoleWorker:
		return len(base) > len(".exe") && strings.HasSuffix(lower, ".exe")
	case RoleCore, RoleSupport:
		return len(base) > len(".dll") && strings.HasSuffix(lower, ".dll")
	case RoleLicense:
		return true
	default:
		return false
	}
}

func validateResourceName(name string) error {
	if name == "" || len(name) > MaxResourceNameBytes {
		return fmt.Errorf("%w: resource name must be 1..%d bytes", ErrResource, MaxResourceNameBytes)
	}
	if !utf8.ValidString(name) {
		return fmt.Errorf("%w: resource name is not valid UTF-8", ErrResource)
	}
	if strings.ContainsRune(name, '\\') || strings.HasPrefix(name, "/") || strings.HasSuffix(name, "/") {
		return fmt.Errorf("%w: resource name must be a canonical relative path", ErrResource)
	}
	parts := strings.Split(name, "/")
	if len(parts) > MaxResourcePathComponents {
		return fmt.Errorf("%w: resource name has too many path components", ErrResource)
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return fmt.Errorf("%w: resource name has an empty or dot component", ErrResource)
		}
		if strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") {
			return fmt.Errorf("%w: resource path component ends with a dot or space", ErrResource)
		}
		if isReservedDeviceName(part) {
			return fmt.Errorf("%w: resource path component is a Windows device name", ErrResource)
		}
		for _, r := range part {
			if r == 0 || unicode.IsControl(r) {
				return fmt.Errorf("%w: resource path component contains a control character", ErrResource)
			}
			switch r {
			case '<', '>', ':', '"', '|', '?', '*':
				return fmt.Errorf("%w: resource path component contains a Windows-forbidden character", ErrResource)
			}
		}
	}
	return nil
}

func isReservedDeviceName(comp string) bool {
	base := comp
	if i := strings.IndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}
	base = strings.TrimRight(base, " .")
	if base == "" {
		return false
	}
	upper := strings.ToUpper(base)
	switch upper {
	case "CON", "PRN", "AUX", "NUL", "CLOCK$", "CONIN$", "CONOUT$":
		return true
	}
	if len(upper) == 4 && (strings.HasPrefix(upper, "COM") || strings.HasPrefix(upper, "LPT")) {
		return upper[3] >= '0' && upper[3] <= '9'
	}
	return false
}

func foldedResourceKey(name string) string {
	parts := strings.Split(name, "/")
	for i, p := range parts {
		parts[i] = norm.NFC.String(cases.Fold().String(norm.NFC.String(p)))
	}
	return strings.Join(parts, "/")
}

// EncodeManifest validates m and returns its canonical compact JSON encoding
// (no trailing newline, HTML escaping disabled, resources in supplied order).
func EncodeManifest(m Manifest) ([]byte, error) {
	if err := m.Validate(); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(m); err != nil {
		return nil, fmt.Errorf("%w: manifest encoding", ErrManifest)
	}
	out := buf.Bytes()
	if len(out) > 0 && out[len(out)-1] == '\n' {
		out = out[:len(out)-1]
	}
	if len(out) > MaxManifestBytes {
		return nil, fmt.Errorf("%w: manifest exceeds %d bytes", ErrLimit, MaxManifestBytes)
	}
	res := make([]byte, len(out))
	copy(res, out)
	return res, nil
}

// ParseManifest strictly parses and validates one manifest. Unknown,
// wrong-case or duplicate JSON fields, credential-like keys, null values,
// trailing data and oversized documents are rejected. No raw manifest value
// is echoed in errors.
func ParseManifest(data []byte) (Manifest, error) {
	var zero Manifest
	if len(data) == 0 {
		return zero, fmt.Errorf("%w: empty manifest", ErrManifest)
	}
	if len(data) > MaxManifestBytes {
		return zero, fmt.Errorf("%w: manifest exceeds %d bytes", ErrLimit, MaxManifestBytes)
	}
	if !utf8.Valid(data) {
		return zero, fmt.Errorf("%w: manifest is not valid UTF-8", ErrManifest)
	}
	if err := validateManifestJSON(data); err != nil {
		return zero, err
	}
	root, err := objectFields(data, "schema", "format", "targetArch", "payload", "template", "createdBy", "resources")
	if err != nil {
		return zero, err
	}
	m := Manifest{}
	if m.Schema, err = stringField(root["schema"]); err != nil {
		return zero, err
	}
	if m.Format, err = stringField(root["format"]); err != nil {
		return zero, err
	}
	arch, err := stringField(root["targetArch"])
	if err != nil {
		return zero, err
	}
	m.TargetArch = Arch(arch)
	payload, err := objectFields(root["payload"], "size", "sha256")
	if err != nil {
		return zero, err
	}
	if m.Payload.Size, err = uintField(payload["size"]); err != nil {
		return zero, err
	}
	if m.Payload.SHA256, err = stringField(payload["sha256"]); err != nil {
		return zero, err
	}
	template, err := objectFields(root["template"], "sha256", "buildId")
	if err != nil {
		return zero, err
	}
	if m.Template.SHA256, err = stringField(template["sha256"]); err != nil {
		return zero, err
	}
	if m.Template.BuildID, err = stringField(template["buildId"]); err != nil {
		return zero, err
	}
	createdBy, err := objectFields(root["createdBy"], "appVersion", "engineBuildId")
	if err != nil {
		return zero, err
	}
	if m.CreatedBy.AppVersion, err = stringField(createdBy["appVersion"]); err != nil {
		return zero, err
	}
	if m.CreatedBy.EngineBuildID, err = stringField(createdBy["engineBuildId"]); err != nil {
		return zero, err
	}
	items, err := arrayField(root["resources"])
	if err != nil {
		return zero, err
	}
	if len(items) > MaxResources {
		return zero, fmt.Errorf("%w: at most %d resources", ErrLimit, MaxResources)
	}
	m.Resources = make([]Resource, 0, len(items))
	for _, raw := range items {
		fields, err := objectFields(raw, "role", "name", "size", "sha256")
		if err != nil {
			return zero, err
		}
		var r Resource
		role, err := stringField(fields["role"])
		if err != nil {
			return zero, err
		}
		r.Role = ResourceRole(role)
		if r.Name, err = stringField(fields["name"]); err != nil {
			return zero, err
		}
		if r.Size, err = uintField(fields["size"]); err != nil {
			return zero, err
		}
		if r.SHA256, err = stringField(fields["sha256"]); err != nil {
			return zero, err
		}
		m.Resources = append(m.Resources, r)
	}
	if err := m.Validate(); err != nil {
		return zero, err
	}
	return cloneManifest(m), nil
}

func cloneManifest(m Manifest) Manifest {
	if m.Resources != nil {
		res := make([]Resource, len(m.Resources))
		copy(res, m.Resources)
		m.Resources = res
	}
	return m
}

func objectFields(raw []byte, required ...string) (map[string]json.RawMessage, error) {
	b := bytes.TrimSpace(raw)
	if len(b) == 0 || b[0] != '{' {
		return nil, fmt.Errorf("%w: expected object", ErrManifest)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(b, &fields); err != nil {
		return nil, fmt.Errorf("%w: invalid object", ErrManifest)
	}
	if len(fields) != len(required) {
		return nil, fmt.Errorf("%w: unknown or missing field", ErrManifest)
	}
	for _, key := range required {
		if _, ok := fields[key]; !ok {
			return nil, fmt.Errorf("%w: missing field", ErrManifest)
		}
	}
	return fields, nil
}

func stringField(raw []byte) (string, error) {
	b := bytes.TrimSpace(raw)
	if len(b) == 0 || b[0] != '"' {
		return "", fmt.Errorf("%w: expected string", ErrManifest)
	}
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return "", fmt.Errorf("%w: invalid string", ErrManifest)
	}
	return s, nil
}

func uintField(raw []byte) (uint64, error) {
	b := bytes.TrimSpace(raw)
	if len(b) == 0 {
		return 0, fmt.Errorf("%w: expected unsigned integer", ErrManifest)
	}
	for i := 0; i < len(b); i++ {
		if b[i] < '0' || b[i] > '9' {
			return 0, fmt.Errorf("%w: expected unsigned integer", ErrManifest)
		}
	}
	if len(b) > 1 && b[0] == '0' {
		return 0, fmt.Errorf("%w: expected canonical unsigned integer", ErrManifest)
	}
	v, err := strconv.ParseUint(string(b), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%w: unsigned integer out of range", ErrManifest)
	}
	return v, nil
}

func arrayField(raw []byte) ([]json.RawMessage, error) {
	b := bytes.TrimSpace(raw)
	if len(b) == 0 || b[0] != '[' {
		return nil, fmt.Errorf("%w: expected array", ErrManifest)
	}
	var items []json.RawMessage
	if err := json.Unmarshal(b, &items); err != nil {
		return nil, fmt.Errorf("%w: invalid array", ErrManifest)
	}
	return items, nil
}

func validateManifestJSON(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := scanJSONValue(dec, 0); err != nil {
		return err
	}
	tok, err := dec.Token()
	if err == io.EOF {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w: malformed JSON", ErrManifest)
	}
	_ = tok
	return fmt.Errorf("%w: trailing data", ErrManifest)
}

func scanJSONValue(dec *json.Decoder, depth int) error {
	if depth > maxJSONDepth {
		return fmt.Errorf("%w: manifest nesting too deep", ErrLimit)
	}
	tok, err := dec.Token()
	if err != nil {
		return fmt.Errorf("%w: malformed JSON", ErrManifest)
	}
	switch v := tok.(type) {
	case json.Delim:
		switch v {
		case '{':
			seen := make(map[string]struct{}, 8)
			for dec.More() {
				ktok, err := dec.Token()
				if err != nil {
					return fmt.Errorf("%w: malformed JSON", ErrManifest)
				}
				key, ok := ktok.(string)
				if !ok {
					return fmt.Errorf("%w: malformed JSON object key", ErrManifest)
				}
				if isCredentialKey(key) {
					return fmt.Errorf("%w", ErrCredential)
				}
				if _, dup := seen[key]; dup {
					return fmt.Errorf("%w: duplicate JSON field", ErrManifest)
				}
				if len(seen) >= maxJSONObjectKeys {
					return fmt.Errorf("%w: too many JSON fields", ErrLimit)
				}
				seen[key] = struct{}{}
				if err := scanJSONValue(dec, depth+1); err != nil {
					return err
				}
			}
			end, err := dec.Token()
			if err != nil {
				return fmt.Errorf("%w: malformed JSON", ErrManifest)
			}
			if d, ok := end.(json.Delim); !ok || d != '}' {
				return fmt.Errorf("%w: malformed JSON object", ErrManifest)
			}
		case '[':
			count := 0
			for dec.More() {
				count++
				if count > maxJSONArrayItems {
					return fmt.Errorf("%w: too many JSON array items", ErrLimit)
				}
				if err := scanJSONValue(dec, depth+1); err != nil {
					return err
				}
			}
			end, err := dec.Token()
			if err != nil {
				return fmt.Errorf("%w: malformed JSON", ErrManifest)
			}
			if d, ok := end.(json.Delim); !ok || d != ']' {
				return fmt.Errorf("%w: malformed JSON array", ErrManifest)
			}
		default:
			return fmt.Errorf("%w: unexpected JSON delimiter", ErrManifest)
		}
	case string, json.Number, bool, nil:
		return nil
	default:
		return fmt.Errorf("%w: unexpected JSON token", ErrManifest)
	}
	return nil
}

func isCredentialKey(key string) bool {
	// Normalize separators and case so password-like aliases such as
	// "api-key", "api_key" and "apiKey" are all rejected. The fixed schema
	// has no field that collides with these names.
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(key)) {
		if r == '_' || r == '-' || r == ' ' {
			continue
		}
		b.WriteRune(r)
	}
	k := b.String()
	switch k {
	case "password", "passwd", "pwd", "passphrase", "pass", "secret", "secrets",
		"credential", "credentials", "token", "tokens", "apikey", "privatekey",
		"accesskey", "secretkey", "clientsecret", "authorization", "auth",
		"bearer", "cookie", "cookies", "session", "sessionid":
		return true
	default:
		return false
	}
}
