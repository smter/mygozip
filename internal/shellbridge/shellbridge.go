// Package shellbridge defines the versioned request token passed from native
// file-manager extensions to the MyGoZip application.
//
// A token is a small JSON document carried as unpadded base64url ASCII. It
// names one of the three shell surfaces, one stable shell command ID, the
// selected absolute paths, an optional working directory, and an optional
// closed parameter set. The token is NOT an authorization: the application
// must decode it with the codec for the receiving channel and then run the
// same command registry resolution, Plan, gates, and confirmation path as any
// other entry point. It never carries passwords or other secrets.
//
// Selected paths and the working directory must already be Unicode NFC.
// Encode and Decode reject non-NFC input instead of normalizing it: a
// normalized spelling could name a different object on Windows. Direct
// filesystem browsing paths are outside this token contract.
//
// The package is deliberately passive: it does not start processes, build a
// command line, construct a URL, or execute shell commands. Callers pass the
// returned token as one opaque argument (Windows) or one URL query value
// (macOS); they must not interpolate it into a shell string. Errors never echo
// the token or user-supplied values.
package shellbridge

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"mygozip/internal/archive"
	"mygozip/internal/command"
)

// Protocol limits. MaxPayloadBytes is the decoded JSON budget that fits the
// encoded token budget: ceil(18000 * 4 / 3) == 24000.
const (
	// Version is the only accepted token schema version.
	Version = 1
	// MaxTokenASCII is the maximum length of the encoded token in ASCII bytes.
	MaxTokenASCII = 24000
	// MaxPayloadBytes is the maximum length of the decoded JSON payload.
	MaxPayloadBytes = 18000
	// MaxPaths is the maximum number of selected paths in one request.
	MaxPaths = 512
	// MaxPathBytes is the maximum length of one path or the working directory.
	MaxPathBytes = 4096
	// MaxTotalPathBytes is the maximum combined length of all selected paths.
	MaxTotalPathBytes = 16384
)

// Sentinel errors. Use errors.Is to classify a failure. Messages wrap these
// values with fixed context only and never include raw request values.
var (
	ErrInvalidToken       = errors.New("shellbridge: invalid token")
	ErrTokenTooLarge      = errors.New("shellbridge: token exceeds the ASCII limit")
	ErrPayloadTooLarge    = errors.New("shellbridge: payload exceeds the decoded limit")
	ErrMalformedJSON      = errors.New("shellbridge: malformed JSON payload")
	ErrUnsupportedVersion = errors.New("shellbridge: unsupported protocol version")
	ErrInvalidRequest     = errors.New("shellbridge: invalid request")
	ErrUnknownField       = errors.New("shellbridge: unknown field")
	ErrDuplicateField     = errors.New("shellbridge: duplicate field")
	ErrMissingField       = errors.New("shellbridge: missing required field")
	ErrInvalidSurface     = errors.New("shellbridge: invalid or unaccepted surface")
	ErrUnknownCommand     = errors.New("shellbridge: command is not in the shell allowlist")
	ErrInvalidParams      = errors.New("shellbridge: invalid or unexpected parameters")
	ErrInvalidPath        = errors.New("shellbridge: invalid path")
	ErrPathTooLong        = errors.New("shellbridge: path exceeds the length limit")
	ErrTooManyPaths       = errors.New("shellbridge: too many paths")
	ErrPathsTooLarge      = errors.New("shellbridge: combined path length exceeds the limit")
	ErrDuplicatePath      = errors.New("shellbridge: duplicate path")
)

// ErrNonNFCPath reports a token path (or working directory) that is valid
// UTF-8 but not Unicode NFC. It wraps ErrInvalidPath so callers can still
// classify it as an invalid path; native senders can match it explicitly to
// reject a non-NFC selection before minting a token. The codec never
// normalizes paths: on Windows a normalized spelling could name a different
// filesystem object than the one the sender selected.
var ErrNonNFCPath = fmt.Errorf("%w: path is not NFC-normalized", ErrInvalidPath)

// Surface identifies the native entry point that produced a request.
type Surface string

const (
	// SurfaceWin10Legacy is the Windows 10 legacy IContextMenu surface.
	SurfaceWin10Legacy Surface = "win10.legacy"
	// SurfaceWin11Modern is the Windows 11 modern IExplorerCommand surface.
	SurfaceWin11Modern Surface = "win11.modern"
	// SurfaceMacFinder is the macOS Finder Sync extension surface.
	SurfaceMacFinder Surface = "mac.finder"
)

var allSurfaces = []Surface{SurfaceWin10Legacy, SurfaceWin11Modern, SurfaceMacFinder}

func validSurface(s Surface) bool {
	switch s {
	case SurfaceWin10Legacy, SurfaceWin11Modern, SurfaceMacFinder:
		return true
	default:
		return false
	}
}

// ParamKind describes the closed parameter schema of a shell command.
type ParamKind uint8

const (
	// ParamsNone accepts no parameters object at all.
	ParamsNone ParamKind = iota
	// ParamsOpenType accepts only openType for archive.openWith.
	ParamsOpenType
)

// CommandSpec is one entry of the shell command allowlist. LegacyOnly commands
// are hidden by default and shown only when the user enables legacy extras.
type CommandSpec struct {
	ID         string
	LegacyOnly bool
	Params     ParamKind
}

// shellCommands is the canonical allowlist of the 20 shell commands from the
// architecture shell manifest design: 17 modern commands (three formerly
// email commands map to system sharing) plus three legacy-only commands.
// Order is stable and grouped as Open/Test, Extract, Add/Share, Hash, Legacy.
var shellCommands = []CommandSpec{
	{ID: string(command.IDArchiveOpen), Params: ParamsNone},
	{ID: string(command.IDArchiveTest), Params: ParamsNone},
	{ID: string(command.IDArchiveExtract), Params: ParamsNone},
	{ID: string(command.IDArchiveExtractHere), Params: ParamsNone},
	{ID: string(command.IDArchiveExtractSmart), Params: ParamsNone},
	{ID: string(command.IDArchiveExtractTo), Params: ParamsNone},
	{ID: string(command.IDArchiveCreate), Params: ParamsNone},
	{ID: string(command.IDArchiveCreate7z), Params: ParamsNone},
	{ID: string(command.IDArchiveCreateZip), Params: ParamsNone},
	{ID: string(command.IDArchiveCreateAndShare), Params: ParamsNone},
	{ID: string(command.IDArchiveCreate7zAndShare), Params: ParamsNone},
	{ID: string(command.IDArchiveCreateZipAndShare), Params: ParamsNone},
	{ID: string(command.IDArchiveHashCRC32), Params: ParamsNone},
	{ID: string(command.IDArchiveHashCRC64), Params: ParamsNone},
	{ID: string(command.IDArchiveHashSHA1), Params: ParamsNone},
	{ID: string(command.IDArchiveHashSHA256), Params: ParamsNone},
	{ID: string(command.IDArchiveHashAll), Params: ParamsNone},
	{ID: string(command.IDArchiveOpenWith), LegacyOnly: true, Params: ParamsOpenType},
	{ID: string(command.IDArchiveHashSHA256ToFile), LegacyOnly: true, Params: ParamsNone},
	{ID: string(command.IDArchiveTestChecksum), LegacyOnly: true, Params: ParamsNone},
}

// openTypeAllowed consults the archive catalog directly so the token schema
// cannot drift from the product's eight legacy Open with type values.
func openTypeAllowed(value string) bool {
	for _, openType := range archive.OpenTypes() {
		if openType.Value == value {
			return true
		}
	}
	return false
}

// Commands returns a copy of the shell command allowlist in stable order.
func Commands() []CommandSpec {
	out := make([]CommandSpec, len(shellCommands))
	copy(out, shellCommands)
	return out
}

// CommandIDs returns the allowlisted command IDs in stable order.
func CommandIDs() []string {
	out := make([]string, len(shellCommands))
	for i, spec := range shellCommands {
		out[i] = spec.ID
	}
	return out
}

// OpenTypes returns the accepted archive.openWith openType values in the
// archive catalog's stable order.
func OpenTypes() []string {
	types := archive.OpenTypes()
	out := make([]string, len(types))
	for i, openType := range types {
		out[i] = openType.Value
	}
	return out
}

// IsShellCommand reports whether id is one of the allowlisted shell commands.
func IsShellCommand(id string) bool {
	return lookupCommand(id) != nil
}

func lookupCommand(id string) *CommandSpec {
	for i := range shellCommands {
		if shellCommands[i].ID == id {
			return &shellCommands[i]
		}
	}
	return nil
}

// Params is the optional closed parameter set. Currently only archive.openWith
// accepts openType.
type Params struct {
	OpenType string `json:"openType,omitempty"`
}

// Request is the decoded shell request. Version must equal Version in encode
// input; decode always returns Version == Version.
type Request struct {
	Version int      `json:"v"`
	Surface Surface  `json:"surface"`
	Command string   `json:"command"`
	Paths   []string `json:"paths"`
	CWD     string   `json:"cwd,omitempty"`
	Params  *Params  `json:"params,omitempty"`
}

// Codec validates and encodes requests for a chosen set of receiving surfaces.
// A receiver must construct its codec with only the surfaces of the channels
// it accepts so a token minted for another entry point is rejected.
type Codec struct {
	surfaces map[Surface]struct{}
}

// NewCodec returns a codec accepting exactly the given surfaces. At least one
// valid surface is required.
func NewCodec(surfaces ...Surface) (*Codec, error) {
	if len(surfaces) == 0 {
		return nil, fmt.Errorf("%w: at least one surface is required", ErrInvalidSurface)
	}
	c := &Codec{surfaces: make(map[Surface]struct{}, len(surfaces))}
	for _, s := range surfaces {
		if !validSurface(s) {
			return nil, fmt.Errorf("%w: unsupported surface", ErrInvalidSurface)
		}
		if _, dup := c.surfaces[s]; dup {
			return nil, fmt.Errorf("%w: duplicate surface", ErrInvalidSurface)
		}
		c.surfaces[s] = struct{}{}
	}
	return c, nil
}

// DefaultCodec returns a codec accepting all three defined surfaces. It is
// intended for tests and shared tooling; receiving app channels should use
// NewCodec with their own surface set.
func DefaultCodec() *Codec {
	c, err := NewCodec(allSurfaces...)
	if err != nil {
		panic(err)
	}
	return c
}

// Encode validates req and returns a canonical unpadded base64url token. The
// returned string contains only ASCII base64url characters.
func (c *Codec) Encode(req Request) (string, error) {
	if err := c.validate(req); err != nil {
		return "", err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(req); err != nil {
		return "", fmt.Errorf("%w: cannot encode request", ErrInvalidRequest)
	}
	payload := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	if len(payload) > MaxPayloadBytes {
		return "", ErrPayloadTooLarge
	}
	token := base64.RawURLEncoding.EncodeToString(payload)
	if len(token) > MaxTokenASCII {
		return "", ErrTokenTooLarge
	}
	return token, nil
}

// Decode parses and strictly validates one token. The token is untrusted
// input: malformed, unknown, oversized, or non-canonical encodings are
// rejected. Decoding never authorizes a command; callers must still resolve
// and plan it against live selection, capabilities, and gates.
func (c *Codec) Decode(token string) (Request, error) {
	if c == nil || len(c.surfaces) == 0 {
		return Request{}, fmt.Errorf("%w: codec has no accepted surfaces", ErrInvalidSurface)
	}
	if token == "" {
		return Request{}, fmt.Errorf("%w: empty token", ErrInvalidToken)
	}
	if len(token) > MaxTokenASCII {
		return Request{}, ErrTokenTooLarge
	}
	if !isBase64URL(token) || len(token)%4 == 1 {
		return Request{}, fmt.Errorf("%w: token is not canonical base64url", ErrInvalidToken)
	}
	payload, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return Request{}, fmt.Errorf("%w: token cannot be decoded", ErrInvalidToken)
	}
	if len(payload) > MaxPayloadBytes {
		return Request{}, ErrPayloadTooLarge
	}
	if base64.RawURLEncoding.EncodeToString(payload) != token {
		return Request{}, fmt.Errorf("%w: non-canonical base64url encoding", ErrInvalidToken)
	}
	req, err := decodeStrictRequest(payload)
	if err != nil {
		return Request{}, err
	}
	if err := c.validate(req); err != nil {
		return Request{}, err
	}
	return req, nil
}

func (c *Codec) validate(req Request) error {
	if c == nil || len(c.surfaces) == 0 {
		return fmt.Errorf("%w: codec has no accepted surfaces", ErrInvalidSurface)
	}
	if req.Version != Version {
		return fmt.Errorf("%w: got version %d", ErrUnsupportedVersion, req.Version)
	}
	if !validSurface(req.Surface) {
		// Do not echo the rejected value.
		return fmt.Errorf("%w: unknown surface", ErrInvalidSurface)
	}
	if _, ok := c.surfaces[req.Surface]; !ok {
		return fmt.Errorf("%w: surface is not accepted by this channel", ErrInvalidSurface)
	}
	spec := lookupCommand(req.Command)
	if spec == nil {
		return fmt.Errorf("%w", ErrUnknownCommand)
	}
	switch spec.Params {
	case ParamsNone:
		if req.Params != nil {
			return fmt.Errorf("%w: command takes no parameters", ErrInvalidParams)
		}
	case ParamsOpenType:
		if req.Params != nil && !openTypeAllowed(req.Params.OpenType) {
			return fmt.Errorf("%w: unsupported openType", ErrInvalidParams)
		}
	default:
		return fmt.Errorf("%w: unsupported command parameter schema", ErrInvalidParams)
	}
	if len(req.Paths) == 0 {
		return fmt.Errorf("%w: no paths", ErrInvalidPath)
	}
	if len(req.Paths) > MaxPaths {
		return ErrTooManyPaths
	}
	seen := make(map[string]struct{}, len(req.Paths))
	total := 0
	for i, p := range req.Paths {
		if len(p) > MaxPathBytes {
			return fmt.Errorf("%w: paths[%d]", ErrPathTooLong, i)
		}
		if err := validatePath(req.Surface, p); err != nil {
			return fmt.Errorf("%w: paths[%d]", err, i)
		}
		total += len(p)
		if total > MaxTotalPathBytes {
			return ErrPathsTooLarge
		}
		key := p
		if req.Surface != SurfaceMacFinder {
			key = strings.ToLower(p)
		}
		if _, dup := seen[key]; dup {
			return fmt.Errorf("%w: paths[%d]", ErrDuplicatePath, i)
		}
		seen[key] = struct{}{}
	}
	if req.CWD != "" {
		if len(req.CWD) > MaxPathBytes {
			return fmt.Errorf("%w: cwd", ErrPathTooLong)
		}
		if err := validatePath(req.Surface, req.CWD); err != nil {
			return fmt.Errorf("%w: cwd", err)
		}
	}
	return nil
}

func decodeStrictRequest(payload []byte) (Request, error) {
	if !utf8.Valid(payload) {
		return Request{}, fmt.Errorf("%w: payload is not UTF-8", ErrMalformedJSON)
	}
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return Request{}, fmt.Errorf("%w", ErrMalformedJSON)
	}
	d, ok := tok.(json.Delim)
	if !ok || d != '{' {
		return Request{}, fmt.Errorf("%w: top level must be an object", ErrInvalidRequest)
	}
	var req Request
	seen := make(map[string]bool, 6)
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return Request{}, fmt.Errorf("%w", ErrMalformedJSON)
		}
		key, ok := kt.(string)
		if !ok {
			return Request{}, fmt.Errorf("%w", ErrMalformedJSON)
		}
		if seen[key] {
			return Request{}, fmt.Errorf("%w: duplicate key", ErrDuplicateField)
		}
		seen[key] = true
		switch key {
		case "v":
			n, err := readNumberToken(dec)
			if err != nil {
				return Request{}, err
			}
			iv, perr := strconv.Atoi(n)
			if perr != nil {
				return Request{}, fmt.Errorf("%w: version must be an integer", ErrInvalidRequest)
			}
			req.Version = iv
		case "surface":
			s, err := readStringToken(dec)
			if err != nil {
				return Request{}, err
			}
			req.Surface = Surface(s)
		case "command":
			s, err := readStringToken(dec)
			if err != nil {
				return Request{}, err
			}
			req.Command = s
		case "paths":
			paths, err := readPaths(dec)
			if err != nil {
				return Request{}, err
			}
			req.Paths = paths
		case "cwd":
			s, err := readStringToken(dec)
			if err != nil {
				return Request{}, err
			}
			if s == "" {
				return Request{}, fmt.Errorf("%w: cwd must not be empty", ErrInvalidPath)
			}
			req.CWD = s
		case "params":
			params, err := readParams(dec)
			if err != nil {
				return Request{}, err
			}
			req.Params = params
		default:
			return Request{}, fmt.Errorf("%w", ErrUnknownField)
		}
	}
	end, err := dec.Token()
	if err != nil {
		return Request{}, fmt.Errorf("%w", ErrMalformedJSON)
	}
	if d, ok := end.(json.Delim); !ok || d != '}' {
		return Request{}, fmt.Errorf("%w", ErrMalformedJSON)
	}
	if extra, err := dec.Token(); err != io.EOF {
		if err != nil {
			return Request{}, fmt.Errorf("%w", ErrMalformedJSON)
		}
		_ = extra
		return Request{}, fmt.Errorf("%w: trailing data", ErrMalformedJSON)
	}
	for _, required := range []string{"v", "surface", "command", "paths"} {
		if !seen[required] {
			return Request{}, fmt.Errorf("%w: %s", ErrMissingField, required)
		}
	}
	return req, nil
}

func readNumberToken(dec *json.Decoder) (string, error) {
	tok, err := dec.Token()
	if err != nil {
		return "", fmt.Errorf("%w", ErrMalformedJSON)
	}
	n, ok := tok.(json.Number)
	if !ok {
		return "", fmt.Errorf("%w: expected a number", ErrInvalidRequest)
	}
	return string(n), nil
}

func readStringToken(dec *json.Decoder) (string, error) {
	tok, err := dec.Token()
	if err != nil {
		return "", fmt.Errorf("%w", ErrMalformedJSON)
	}
	s, ok := tok.(string)
	if !ok {
		return "", fmt.Errorf("%w: expected a string", ErrInvalidRequest)
	}
	return s, nil
}

func readPaths(dec *json.Decoder) ([]string, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("%w", ErrMalformedJSON)
	}
	d, ok := tok.(json.Delim)
	if !ok || d != '[' {
		return nil, fmt.Errorf("%w: paths must be an array", ErrInvalidRequest)
	}
	var paths []string
	for dec.More() {
		if len(paths) >= MaxPaths {
			return nil, ErrTooManyPaths
		}
		s, err := readStringToken(dec)
		if err != nil {
			return nil, err
		}
		paths = append(paths, s)
	}
	end, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("%w", ErrMalformedJSON)
	}
	if d, ok := end.(json.Delim); !ok || d != ']' {
		return nil, fmt.Errorf("%w", ErrMalformedJSON)
	}
	if paths == nil {
		paths = []string{}
	}
	return paths, nil
}

func readParams(dec *json.Decoder) (*Params, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("%w", ErrMalformedJSON)
	}
	d, ok := tok.(json.Delim)
	if !ok || d != '{' {
		return nil, fmt.Errorf("%w: params must be an object", ErrInvalidParams)
	}
	p := &Params{}
	seen := make(map[string]bool, 1)
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("%w", ErrMalformedJSON)
		}
		key, ok := kt.(string)
		if !ok {
			return nil, fmt.Errorf("%w", ErrMalformedJSON)
		}
		if seen[key] {
			return nil, fmt.Errorf("%w", ErrDuplicateField)
		}
		seen[key] = true
		if key != "openType" {
			return nil, fmt.Errorf("%w", ErrUnknownField)
		}
		s, err := readStringToken(dec)
		if err != nil {
			return nil, err
		}
		p.OpenType = s
	}
	end, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("%w", ErrMalformedJSON)
	}
	if d, ok := end.(json.Delim); !ok || d != '}' {
		return nil, fmt.Errorf("%w", ErrMalformedJSON)
	}
	return p, nil
}

func isBase64URL(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
			continue
		}
		return false
	}
	return true
}

func validatePath(surface Surface, p string) error {
	if p == "" || len(p) > MaxPathBytes || !utf8.ValidString(p) {
		return ErrInvalidPath
	}
	// The wire contract is canonical NFC. Do not normalize here: silently
	// rewriting a path could target another object on Windows. Direct
	// filesystem browsing paths are outside this token contract.
	if !norm.NFC.IsNormalString(p) {
		return ErrNonNFCPath
	}
	for _, r := range p {
		if r == 0 || unicode.IsControl(r) {
			return ErrInvalidPath
		}
	}
	switch surface {
	case SurfaceWin10Legacy, SurfaceWin11Modern:
		return validateWindowsPath(p)
	case SurfaceMacFinder:
		return validatePOSIXPath(p)
	default:
		return ErrInvalidPath
	}
}

func validatePOSIXPath(p string) error {
	if !strings.HasPrefix(p, "/") || strings.Contains(p, "\\") {
		return ErrInvalidPath
	}
	if p == "/" {
		return nil
	}
	if strings.HasSuffix(p, "/") {
		return ErrInvalidPath
	}
	for _, comp := range strings.Split(p[1:], "/") {
		if comp == "" || comp == "." || comp == ".." {
			return ErrInvalidPath
		}
	}
	return nil
}

func validateWindowsPath(p string) error {
	if strings.Contains(p, "/") {
		return ErrInvalidPath
	}
	switch {
	case strings.HasPrefix(p, "\\\\?\\"):
		rest := p[4:]
		switch {
		case strings.HasPrefix(rest, "UNC\\"):
			return validateUNC(rest[4:])
		case len(rest) >= 3 && isASCIIAlpha(rest[0]) && rest[1] == ':' && rest[2] == '\\':
			return validateDriveTail(rest[3:])
		default:
			return ErrInvalidPath
		}
	case strings.HasPrefix(p, "\\\\"):
		if strings.HasPrefix(p, "\\\\.\\") || strings.HasPrefix(p, "\\\\?\\") {
			return ErrInvalidPath
		}
		return validateUNC(p[2:])
	default:
		if len(p) < 3 || !isASCIIAlpha(p[0]) || p[1] != ':' || p[2] != '\\' {
			return ErrInvalidPath
		}
		return validateDriveTail(p[3:])
	}
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z')
}

func validateDriveTail(tail string) error {
	if tail == "" {
		return nil
	}
	for _, comp := range strings.Split(tail, "\\") {
		if !validWindowsComponent(comp) {
			return ErrInvalidPath
		}
	}
	return nil
}

func validateUNC(rest string) error {
	parts := strings.Split(rest, "\\")
	if len(parts) < 2 {
		return ErrInvalidPath
	}
	for _, comp := range parts {
		if !validWindowsComponent(comp) {
			return ErrInvalidPath
		}
	}
	return nil
}

func validWindowsComponent(comp string) bool {
	if comp == "" || comp == "." || comp == ".." {
		return false
	}
	if strings.HasSuffix(comp, ".") || strings.HasSuffix(comp, " ") {
		return false
	}
	for _, r := range comp {
		switch r {
		case '<', '>', '"', '|', '?', '*', ':':
			return false
		}
		if r == 0 || unicode.IsControl(r) {
			return false
		}
	}
	return !isWindowsReservedName(comp)
}

func isWindowsReservedName(comp string) bool {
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
		return upper[3] == '0' || (upper[3] >= '1' && upper[3] <= '9')
	}
	return false
}
