// Package archive defines the domain model and the engine contract for
// MyGoZip archive operations.
//
// Callers select intent and options; Plan resolves them into an immutable,
// serializable OperationPlan; Run executes only such a plan. No plan, request,
// event or result carries a password: encryption is a mode, and a password is
// supplied from memory at Run time.
package archive

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

var (
	// ErrInvalid marks a value that violates a model invariant.
	ErrInvalid = errors.New("archive: invalid value")
	// ErrUnsupported marks a selection that the capability snapshot does not allow.
	ErrUnsupported = errors.New("archive: unsupported")
	// ErrCredentialParameter marks an attempt to pass a password or other
	// credential as a compression parameter.
	ErrCredentialParameter = errors.New("archive: credentials are not parameters")
)

func validToken(raw string) bool {
	if raw == "" {
		return false
	}
	for _, r := range raw {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-', r == '+':
		default:
			return false
		}
	}
	return true
}

func validateAbsPath(kind, path string) error {
	if path == "" {
		return fmt.Errorf("%w: empty %s", ErrInvalid, kind)
	}
	if strings.ContainsRune(path, 0) {
		return fmt.Errorf("%w: %s contains NUL", ErrInvalid, kind)
	}
	if !filepath.IsAbs(path) {
		return fmt.Errorf("%w: %s must be absolute: %q", ErrInvalid, kind, path)
	}
	if filepath.Clean(path) != path {
		return fmt.Errorf("%w: %s must be clean: %q", ErrInvalid, kind, path)
	}
	return nil
}

func validateSegment(kind, name string) error {
	if name == "" || name == "." || name == ".." {
		return fmt.Errorf("%w: %s must be one path segment, got %q", ErrInvalid, kind, name)
	}
	if strings.ContainsAny(name, `/\`) || strings.ContainsRune(name, 0) {
		return fmt.Errorf("%w: %s must not contain a path separator or NUL: %q", ErrInvalid, kind, name)
	}
	return nil
}

func validateInputs(inputs []string) error {
	if len(inputs) == 0 {
		return fmt.Errorf("%w: no inputs", ErrInvalid)
	}
	seen := make(map[string]struct{}, len(inputs))
	for _, input := range inputs {
		if err := validateAbsPath("input", input); err != nil {
			return err
		}
		if _, dup := seen[input]; dup {
			return fmt.Errorf("%w: duplicate input %q", ErrInvalid, input)
		}
		seen[input] = struct{}{}
	}
	return nil
}

// credentialParameterKeys are password channels, not compression parameters.
// "pass" is deliberately absent: for Deflate and BZip2 it is the pass count,
// a legitimate parameter.
var credentialParameterKeys = map[string]struct{}{
	"password": {},
	"passwd":   {},
	"pwd":      {},
	"secret":   {},
	"p":        {},
}

// reservedParameterKeys are carried by typed selections, not by parameters.
var reservedParameterKeys = map[string]struct{}{
	"x": {},
	"m": {},
}

// isCredentialParameterKey reports whether a raw key names a credential
// channel. Besides exact parameter names it recognizes command-line forms
// such as 7-Zip's "-p<password>" and generic "--password=<password>" or
// "password=<password>" tokens. It matches channel names, never substrings:
// "pass" and other legitimate pass-related names stay allowed.
func isCredentialParameterKey(key string) bool {
	lower := strings.ToLower(key)
	if _, ok := credentialParameterKeys[lower]; ok {
		return true
	}
	// 7-Zip passes the password as an attached -p<password> option. Long
	// flag forms are matched by channel name so "--password<secret>" and
	// "--password=<secret>" are both treated as credentials.
	for _, flag := range []string{"-p", "--password", "--passwd", "--pwd", "--secret"} {
		if strings.HasPrefix(lower, flag) {
			return true
		}
	}
	name := strings.TrimLeft(lower, "-/")
	if _, ok := credentialParameterKeys[name]; ok {
		return true
	}
	for _, separator := range []string{"=", ":", " ", "\t"} {
		if before, _, found := strings.Cut(name, separator); found {
			if _, ok := credentialParameterKeys[before]; ok {
				return true
			}
		}
	}
	return false
}

// validateParameterKey checks one parameter key. Credential channels are
// recognized before syntax so a raw token that may carry a password, such as
// "-p<secret>", never appears in an error. Invalid raw keys are not echoed
// either; only the safe reserved names can be named.
func validateParameterKey(key string) error {
	if key == "" {
		return fmt.Errorf("%w: empty parameter key", ErrInvalid)
	}
	if isCredentialParameterKey(key) {
		return fmt.Errorf("%w: parameter key is a credential channel, not a compression parameter", ErrCredentialParameter)
	}
	if key[0] < 'a' || key[0] > 'z' {
		return fmt.Errorf("%w: parameter key must start with a lowercase letter", ErrInvalid)
	}
	for i := 1; i < len(key); i++ {
		c := key[i]
		if !(c >= 'a' && c <= 'z') && !(c >= '0' && c <= '9') && c != '_' {
			return fmt.Errorf("%w: parameter key must contain only lowercase letters, digits and underscore", ErrInvalid)
		}
	}
	if _, ok := reservedParameterKeys[key]; ok {
		return fmt.Errorf("%w: %q is selected by level or method, not as a parameter", ErrInvalid, key)
	}
	return nil
}

func validateParameterValue(value string) error {
	if value == "" {
		return fmt.Errorf("%w: empty parameter value", ErrInvalid)
	}
	if strings.TrimSpace(value) != value {
		return fmt.Errorf("%w: parameter value has leading or trailing whitespace", ErrInvalid)
	}
	for _, r := range value {
		if r == 0 || r == '\n' || r == '\r' || r == '=' {
			return fmt.Errorf("%w: parameter value contains an invalid character", ErrInvalid)
		}
	}
	return nil
}

// Format identifies an archive format. Values are stable identifiers, not
// labels: display names and file extensions belong to the UI and catalog. A
// format's read and write availability comes from a Capabilities snapshot, not
// from the identifier (RAR, for example, is read-only in MyGoZip).
type Format string

const (
	Format7z    Format = "7z"
	FormatZip   Format = "zip"
	FormatGZip  Format = "gzip"
	FormatBZip2 Format = "bzip2"
	FormatXZ    Format = "xz"
	FormatTar   Format = "tar"
	FormatWim   Format = "wim"
	FormatRar   Format = "rar"
	FormatRar5  Format = "rar5"
	// Native single-file handlers kept as extension targets; a capability
	// snapshot decides whether a build actually offers them.
	FormatZstd   Format = "zst"
	FormatBrotli Format = "br"
	FormatLZ4    Format = "lz4"
	FormatLZ5    Format = "lz5"
	FormatLizard Format = "liz"
)

// Valid reports whether f is a well-formed lowercase format identifier.
// Catalog membership is a separate question answered by Capabilities.
func (f Format) Valid() bool {
	raw := string(f)
	return validToken(raw) && strings.ToLower(raw) == raw
}

// Codec identifies a compression method or codec. Values are the canonical
// method names used in engine properties (m=LZMA2, m=Deflate). Codecs are a
// different axis from archive formats: a codec may be a format's only method
// or an external method inside 7z.
type Codec string

const (
	CodecStore   Codec = "Copy"
	CodecLZMA    Codec = "LZMA"
	CodecLZMA2   Codec = "LZMA2"
	CodecPPMd    Codec = "PPMd"
	CodecBZip2   Codec = "BZip2"
	CodecDeflate Codec = "Deflate"
	CodecZstd    Codec = "Zstd"
	CodecBrotli  Codec = "Brotli"
	CodecLZ4     Codec = "LZ4"
	CodecLZ5     Codec = "LZ5"
	CodecLizard  Codec = "Lizard"
)

// Valid reports whether c is a well-formed codec identifier.
func (c Codec) Valid() bool { return validToken(string(c)) }

// CompressionLevel is an explicit compression level. Standard 7z and Zip
// levels use 0..9, with LevelMaximum (7) and LevelUltra (9) as distinct
// choices; native handlers may allow higher levels up to 49. Valid reports
// whether a level is in the known 0..49 domain; capability sets decide which
// levels a format accepts. Use the constants so 7 is never written for Ultra
// or 9 for Maximum.
type CompressionLevel uint8

const (
	LevelStore   CompressionLevel = 0
	LevelFastest CompressionLevel = 1
	LevelNormal  CompressionLevel = 5
	LevelMaximum CompressionLevel = 7
	LevelUltra   CompressionLevel = 9
)

// maxExplicitLevel is the highest level known to a native handler (Lizard's
// range ends at 49). Standard formats stay within 0..9 through their allowed
// level sets.
const maxExplicitLevel CompressionLevel = 49

// Valid reports whether l is within the known 0..49 level domain.
func (l CompressionLevel) Valid() bool { return l <= maxExplicitLevel }

// IsMaximum reports whether l is Maximum (7), not Ultra.
func (l CompressionLevel) IsMaximum() bool { return l == LevelMaximum }

// IsUltra reports whether l is Ultra (9), not Maximum.
func (l CompressionLevel) IsUltra() bool { return l == LevelUltra }

// LevelSet is the set of explicit compression levels a format or method
// accepts. It covers the known 0..49 domain: standard 7z and Zip levels stay
// in 0..9 through their capability sets, while native handlers may allow up
// to 49. Bits above 49 are invalid: a level must be representable and
// allowed, never silently truncated.
type LevelSet uint64

const allLevelsBits LevelSet = LevelSet(1)<<(maxExplicitLevel+1) - 1

// NewLevelSet builds a set from explicit levels; a level outside 0..49 is an
// error rather than a silently ignored bit.
func NewLevelSet(levels ...CompressionLevel) (LevelSet, error) {
	var set LevelSet
	for _, level := range levels {
		if !level.Valid() {
			return 0, fmt.Errorf("%w: compression level %d is outside 0..%d", ErrInvalid, uint8(level), uint8(maxExplicitLevel))
		}
		set |= LevelSet(1) << level
	}
	return set, nil
}

// Validate rejects bits outside the known 0..49 level domain.
func (s LevelSet) Validate() error {
	if s&^allLevelsBits != 0 {
		return fmt.Errorf("%w: level set contains levels outside 0..%d", ErrInvalid, maxExplicitLevel)
	}
	return nil
}

// Contains reports whether l is in the set. An invalid level is never in it.
func (s LevelSet) Contains(l CompressionLevel) bool {
	return l.Valid() && s&(LevelSet(1)<<l) != 0
}

// Empty reports whether no level is allowed.
func (s LevelSet) Empty() bool { return s == 0 }

// Levels returns the levels in the set in ascending order.
func (s LevelSet) Levels() []CompressionLevel {
	levels := make([]CompressionLevel, 0, int(maxExplicitLevel)+1)
	for level := LevelStore; level <= maxExplicitLevel; level++ {
		if s.Contains(level) {
			levels = append(levels, level)
		}
	}
	return levels
}

// LevelSelection is the compression level choice: automatic (the zero value)
// or one explicit level. Auto sends no x property; an explicit level sends
// x=level, so Maximum sends x=7 and Ultra sends x=9. The encoding keeps the
// zero value automatic and makes an out-of-range level impossible to build.
type LevelSelection struct {
	levelPlusOne uint8
}

// AutoLevel returns the automatic level choice, which omits x.
func AutoLevel() LevelSelection { return LevelSelection{} }

// ExplicitLevel returns a selection for one valid level.
func ExplicitLevel(level CompressionLevel) (LevelSelection, error) {
	if !level.Valid() {
		return LevelSelection{}, fmt.Errorf("%w: compression level %d is outside 0..%d", ErrInvalid, uint8(level), uint8(maxExplicitLevel))
	}
	return LevelSelection{levelPlusOne: uint8(level) + 1}, nil
}

// IsAuto reports whether the level is left automatic.
func (s LevelSelection) IsAuto() bool { return s.levelPlusOne == 0 }

// Level returns the explicit level and true, or false when automatic.
func (s LevelSelection) Level() (CompressionLevel, bool) {
	if s.levelPlusOne == 0 || s.levelPlusOne > uint8(maxExplicitLevel)+1 {
		return 0, false
	}
	return CompressionLevel(s.levelPlusOne - 1), true
}

// Property returns the x property for an explicit level. Auto sends nothing,
// not a default x.
func (s LevelSelection) Property() (Property, bool) {
	level, ok := s.Level()
	if !ok {
		return Property{}, false
	}
	return Property{Key: "x", Value: strconv.Itoa(int(level))}, true
}

// Validate checks that an explicit level is in the allowed set. Auto is always
// allowed, including for formats that offer no level choice at all.
func (s LevelSelection) Validate(allowed LevelSet) error {
	if s.IsAuto() {
		return nil
	}
	level, ok := s.Level()
	if !ok {
		return fmt.Errorf("%w: compression level selection is out of range", ErrInvalid)
	}
	if !allowed.Contains(level) {
		return fmt.Errorf("%w: compression level %d is not allowed (allowed: %v)", ErrUnsupported, uint8(level), allowed.Levels())
	}
	return nil
}

// MarshalJSON encodes Auto as "auto" and an explicit level as its number, so
// the zero value and an explicit 0 (Store) stay distinguishable.
func (s LevelSelection) MarshalJSON() ([]byte, error) {
	if s.IsAuto() {
		return []byte(`"auto"`), nil
	}
	level, ok := s.Level()
	if !ok {
		return nil, fmt.Errorf("%w: compression level selection is out of range", ErrInvalid)
	}
	return []byte(strconv.Itoa(int(level))), nil
}

// UnmarshalJSON accepts "auto" or an explicit level 0..49 and rejects
// anything else instead of defaulting to Auto.
func (s *LevelSelection) UnmarshalJSON(data []byte) error {
	raw := strings.TrimSpace(string(data))
	if raw == `"auto"` {
		*s = AutoLevel()
		return nil
	}
	if raw == "null" {
		return fmt.Errorf("%w: compression level must be \"auto\" or 0..%d, got null", ErrInvalid, maxExplicitLevel)
	}
	var n int
	if err := json.Unmarshal(data, &n); err != nil {
		return fmt.Errorf("%w: compression level must be \"auto\" or 0..%d, got %s", ErrInvalid, maxExplicitLevel, raw)
	}
	if n < 0 || n > int(maxExplicitLevel) {
		return fmt.Errorf("%w: compression level %d is outside 0..%d", ErrInvalid, n, maxExplicitLevel)
	}
	sel, err := ExplicitLevel(CompressionLevel(n))
	if err != nil {
		return err
	}
	*s = sel
	return nil
}

// Property is one engine attribute to send, such as x=7 or memuse=80%.
type Property struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// AutoState is the state of one compression parameter in a resolved plan.
// Automatic parameters stay automatic: AutoOmit sends nothing, while
// AutoSendDefault sends the schema's default value as the original does (for
// example memuse=80%). Custom sends the user's value. A displayed default is
// not a state and never turns an automatic parameter into a custom one.
type AutoState string

const (
	// AutoOmit leaves the property out; the handler or encoder default applies.
	AutoOmit AutoState = "omit"
	// AutoSendDefault sends the schema's default value while staying automatic.
	AutoSendDefault AutoState = "sendDefault"
	// Custom sends a value the user set explicitly.
	Custom AutoState = "custom"
)

// Valid reports whether s is one of the three parameter states.
func (s AutoState) Valid() bool {
	switch s {
	case AutoOmit, AutoSendDefault, Custom:
		return true
	}
	return false
}

// ParameterValue is one compression parameter in a resolved plan. Value is
// empty for AutoOmit and non-empty for AutoSendDefault and Custom, so a
// default that is sent can never be mistaken for a user value.
type ParameterValue struct {
	Key   string    `json:"key"`
	State AutoState `json:"state"`
	Value string    `json:"value,omitempty"`
}

// NewAutoOmitParameter returns a parameter left automatic and omitted from the
// engine properties; the handler or encoder default applies.
func NewAutoOmitParameter(key string) (ParameterValue, error) {
	if err := validateParameterKey(key); err != nil {
		return ParameterValue{}, err
	}
	return ParameterValue{Key: key, State: AutoOmit}, nil
}

// NewAutoSendDefaultParameter returns a parameter left automatic whose
// schema-declared default value is sent (for example memuse=80%). The value
// comes from the capability schema, not the user, and the state stays
// AutoSendDefault.
func NewAutoSendDefaultParameter(key, defaultValue string) (ParameterValue, error) {
	if err := validateParameterKey(key); err != nil {
		return ParameterValue{}, err
	}
	if err := validateParameterValue(defaultValue); err != nil {
		return ParameterValue{}, fmt.Errorf("parameter %q: %w", key, err)
	}
	return ParameterValue{Key: key, State: AutoSendDefault, Value: defaultValue}, nil
}

// NewCustomParameter returns a parameter the user set explicitly.
func NewCustomParameter(key, value string) (ParameterValue, error) {
	if err := validateParameterKey(key); err != nil {
		return ParameterValue{}, err
	}
	if err := validateParameterValue(value); err != nil {
		return ParameterValue{}, fmt.Errorf("parameter %q: %w", key, err)
	}
	return ParameterValue{Key: key, State: Custom, Value: value}, nil
}

// Validate checks the state/value invariant and the key rules. A zero value or
// an empty value with a sending state is rejected.
func (p ParameterValue) Validate() error {
	if err := validateParameterKey(p.Key); err != nil {
		return err
	}
	switch p.State {
	case AutoOmit:
		if p.Value != "" {
			return fmt.Errorf("%w: omitted parameter %q must not carry a value", ErrInvalid, p.Key)
		}
	case AutoSendDefault, Custom:
		if err := validateParameterValue(p.Value); err != nil {
			return fmt.Errorf("parameter %q: %w", p.Key, err)
		}
	default:
		return fmt.Errorf("%w: parameter %q has unknown state %q", ErrInvalid, p.Key, p.State)
	}
	return nil
}

// Property returns the engine property this parameter contributes. AutoOmit
// contributes nothing; AutoSendDefault and Custom both contribute their value
// but keep distinct states so a default is never reported as user input.
func (p ParameterValue) Property() (Property, bool) {
	switch p.State {
	case AutoSendDefault, Custom:
		return Property{Key: p.Key, Value: p.Value}, true
	default:
		return Property{}, false
	}
}

// EncryptionMode is the encryption scheme selected for a created archive. A
// plan holds only the scheme; the password is supplied from memory at Run time
// and never stored in a plan, request, event or result.
type EncryptionMode string

const (
	EncryptionNone      EncryptionMode = "none"
	EncryptionAES256    EncryptionMode = "aes256"
	EncryptionZipCrypto EncryptionMode = "zipCrypto"
)

// Valid reports whether m is a known encryption mode.
func (m EncryptionMode) Valid() bool {
	switch m {
	case EncryptionNone, EncryptionAES256, EncryptionZipCrypto:
		return true
	}
	return false
}

// Encryption is the non-secret part of the encryption choice: the scheme and,
// where the scheme supports it, whether file names are encrypted too. It never
// contains a password.
type Encryption struct {
	Mode           EncryptionMode `json:"mode"`
	EncryptHeaders bool           `json:"encryptHeaders,omitempty"`
}

// Validate checks the mode and header-encryption combination. Header
// encryption requires AES-256: it is impossible with no cipher and with the
// weak ZipCrypto scheme. Whether a format supports a mode is a capability
// question answered by OperationPlan.ValidateAgainst.
func (e Encryption) Validate() error {
	if !e.Mode.Valid() {
		return fmt.Errorf("%w: unknown encryption mode %q", ErrInvalid, e.Mode)
	}
	if e.EncryptHeaders && e.Mode != EncryptionAES256 {
		return fmt.Errorf("%w: header encryption requires AES-256, not %q", ErrInvalid, e.Mode)
	}
	return nil
}

// OverwritePolicy is how Run handles an existing destination item. Ask is the
// safe default: nothing is overwritten without confirmation. Per-item answers
// given at Run time are not part of a plan.
type OverwritePolicy string

const (
	OverwriteAsk            OverwritePolicy = "ask"
	OverwriteReplace        OverwritePolicy = "replace"
	OverwriteSkip           OverwritePolicy = "skip"
	OverwriteAutoRename     OverwritePolicy = "autoRename"
	OverwriteRenameExisting OverwritePolicy = "renameExisting"
)

// Valid reports whether p is a known overwrite policy.
func (p OverwritePolicy) Valid() bool {
	switch p {
	case OverwriteAsk, OverwriteReplace, OverwriteSkip, OverwriteAutoRename, OverwriteRenameExisting:
		return true
	}
	return false
}

// Warning is a non-fatal finding the user should see before confirming a plan,
// such as weak encryption, a receiver compatibility requirement or a Windows
// SFX target. Code is a stable machine-readable identifier; Message is safe
// text that never contains a password.
type Warning struct {
	Code    string `json:"code"`
	Message string `json:"message,omitempty"`
}

// Validate checks that the warning carries a stable code.
func (w Warning) Validate() error {
	if strings.TrimSpace(w.Code) == "" {
		return fmt.Errorf("%w: warning has no code", ErrInvalid)
	}
	return nil
}

// ArchiveRef identifies one archive source. Path is an absolute, cleaned path
// to the archive, or to its first volume when Volumes is set. A multi-volume
// archive is still one ArchiveRef: Volumes lists the complete ordered volume
// set and starts with Path.
type ArchiveRef struct {
	Path    string   `json:"path"`
	Volumes []string `json:"volumes,omitempty"`
}

// NewArchiveRef returns a single-file archive reference for an absolute path.
func NewArchiveRef(path string) (ArchiveRef, error) {
	ref := ArchiveRef{Path: path}
	if err := ref.Validate(); err != nil {
		return ArchiveRef{}, err
	}
	return ref, nil
}

// Validate checks that Path is absolute and clean and that Volumes, when
// present, is an ordered set without duplicates starting at Path.
func (r ArchiveRef) Validate() error {
	if err := validateAbsPath("archive path", r.Path); err != nil {
		return err
	}
	if len(r.Volumes) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(r.Volumes))
	for i, volume := range r.Volumes {
		if err := validateAbsPath("archive volume", volume); err != nil {
			return err
		}
		if i == 0 && volume != r.Path {
			return fmt.Errorf("%w: archive volumes must start with the archive path", ErrInvalid)
		}
		if _, dup := seen[volume]; dup {
			return fmt.Errorf("%w: duplicate archive volume %q", ErrInvalid, volume)
		}
		seen[volume] = struct{}{}
	}
	return nil
}

// BuildInfo identifies the engine build a plan or capability snapshot belongs
// to. A plan runs only on the same build, so upstream provenance, patch set and
// protocol version travel with it.
type BuildInfo struct {
	UpstreamTag    string `json:"upstreamTag"`
	UpstreamCommit string `json:"upstreamCommit"`
	Patch          string `json:"patch,omitempty"`
	Protocol       int    `json:"protocol"`
}

// Validate checks that the build carries its upstream provenance and protocol.
func (b BuildInfo) Validate() error {
	if b.UpstreamTag == "" {
		return fmt.Errorf("%w: empty upstream tag", ErrInvalid)
	}
	if b.UpstreamCommit == "" {
		return fmt.Errorf("%w: empty upstream commit", ErrInvalid)
	}
	if b.Protocol <= 0 {
		return fmt.Errorf("%w: protocol version must be positive", ErrInvalid)
	}
	return nil
}

// EncryptionSupport is one encryption mode a format can write, and whether
// file names can be encrypted too.
type EncryptionSupport struct {
	Mode             EncryptionMode `json:"mode"`
	HeaderEncryption bool           `json:"headerEncryption,omitempty"`
}

// FormatCapability is the per-format projection of a capability snapshot. Read
// and write are independent, so a read-only format can never advertise write
// codecs, levels or encryption. WriteLevels is the set of explicit levels
// allowed when creating; WriteCodecs lists the explicitly selectable methods
// (empty when the format does not offer a method choice, like Tar);
// WriteEncryption lists selectable encryption modes besides none.
type FormatCapability struct {
	Format          Format              `json:"format"`
	Read            bool                `json:"read"`
	Write           bool                `json:"write"`
	WriteLevels     LevelSet            `json:"writeLevels,omitempty"`
	WriteCodecs     []Codec             `json:"writeCodecs,omitempty"`
	WriteEncryption []EncryptionSupport `json:"writeEncryption,omitempty"`
}

// Validate checks the capability's own invariants: a valid format entry, no
// write capabilities on a read-only format, valid levels, unique codecs and
// valid encryption support.
func (fc FormatCapability) Validate() error {
	if !fc.Format.Valid() {
		return fmt.Errorf("%w: invalid format %q", ErrInvalid, fc.Format)
	}
	if !fc.Read && !fc.Write {
		return fmt.Errorf("%w: format %q is neither readable nor writable", ErrInvalid, fc.Format)
	}
	if err := fc.WriteLevels.Validate(); err != nil {
		return fmt.Errorf("format %q write levels: %w", fc.Format, err)
	}
	if !fc.Write && (fc.WriteLevels != 0 || len(fc.WriteCodecs) > 0 || len(fc.WriteEncryption) > 0) {
		return fmt.Errorf("%w: read-only format %q advertises write capabilities", ErrInvalid, fc.Format)
	}
	seenCodecs := make(map[Codec]struct{}, len(fc.WriteCodecs))
	for _, codec := range fc.WriteCodecs {
		if !codec.Valid() {
			return fmt.Errorf("%w: invalid codec %q", ErrInvalid, codec)
		}
		if _, dup := seenCodecs[codec]; dup {
			return fmt.Errorf("%w: duplicate codec %q for %q", ErrInvalid, codec, fc.Format)
		}
		seenCodecs[codec] = struct{}{}
	}
	seenEncryption := make(map[EncryptionMode]struct{}, len(fc.WriteEncryption))
	for _, support := range fc.WriteEncryption {
		if !support.Mode.Valid() || support.Mode == EncryptionNone {
			return fmt.Errorf("%w: invalid encryption mode %q for %q", ErrInvalid, support.Mode, fc.Format)
		}
		if support.HeaderEncryption && support.Mode != EncryptionAES256 {
			return fmt.Errorf("%w: header encryption is not valid for %s", ErrInvalid, support.Mode)
		}
		if _, dup := seenEncryption[support.Mode]; dup {
			return fmt.Errorf("%w: duplicate encryption mode %q for %q", ErrInvalid, support.Mode, fc.Format)
		}
		seenEncryption[support.Mode] = struct{}{}
	}
	return nil
}

// Capabilities is the snapshot of what one engine build, platform and stage can
// actually do. It is the single read-only source callers use to decide what to
// show: a capability that is not listed is not available, and decode support is
// never reported as write support.
type Capabilities struct {
	SnapshotID string             `json:"snapshotId"`
	Build      BuildInfo          `json:"build"`
	Formats    []FormatCapability `json:"formats"`
	// Hashers is the live set of hashers reported by the compiled runtime for
	// this build. It is projected from the worker snapshot, not a static table.
	Hashers []RuntimeHasher `json:"hashers,omitempty"`
	// SupportsSafeExtract reports that the live build can run the verified safe
	// extraction path: the runtime can extract at least one format and both the
	// read and safe-extraction gates are verified. ProjectCapabilities is its
	// only producer; it never depends on write/create capability.
	SupportsSafeExtract bool `json:"supportsSafeExtract"`
}

// Validate checks the snapshot identity, build and per-format invariants.
func (c Capabilities) Validate() error {
	if c.SnapshotID == "" {
		return fmt.Errorf("%w: capability snapshot id is empty", ErrInvalid)
	}
	if err := c.Build.Validate(); err != nil {
		return fmt.Errorf("capability build: %w", err)
	}
	seen := make(map[Format]struct{}, len(c.Formats))
	for _, fc := range c.Formats {
		if err := fc.Validate(); err != nil {
			return err
		}
		if _, dup := seen[fc.Format]; dup {
			return fmt.Errorf("%w: duplicate format %q", ErrInvalid, fc.Format)
		}
		seen[fc.Format] = struct{}{}
	}
	seenHashers := make(map[string]struct{}, len(c.Hashers))
	for _, h := range c.Hashers {
		if !HashName(h.Name).Valid() {
			return fmt.Errorf("%w: invalid hasher name %q", ErrInvalid, h.Name)
		}
		if h.DigestSize == 0 || h.DigestSize > 128 {
			return fmt.Errorf("%w: hasher %q has invalid digest size %d", ErrInvalid, h.Name, h.DigestSize)
		}
		key := strings.ToLower(h.Name)
		if _, dup := seenHashers[key]; dup {
			return fmt.Errorf("%w: duplicate hasher %q", ErrInvalid, h.Name)
		}
		seenHashers[key] = struct{}{}
	}
	return nil
}

// Format returns the capability entry for f, if the build offers f at all.
func (c Capabilities) Format(f Format) (FormatCapability, bool) {
	for _, fc := range c.Formats {
		if fc.Format == f {
			return fc, true
		}
	}
	return FormatCapability{}, false
}

// Operation is the intent a plan resolves. Inspect is not an Operation: it is
// its own read-only method on Engine.
type Operation string

const (
	OperationExtract Operation = "extract"
	OperationTest    Operation = "test"
	OperationCreate  Operation = "create"
	OperationHash    Operation = "hash"
	OperationModify  Operation = "modify"
)

// Valid reports whether o is a known operation.
func (o Operation) Valid() bool {
	switch o {
	case OperationExtract, OperationTest, OperationCreate, OperationHash, OperationModify:
		return true
	}
	return false
}

// ExtractLayout is the placement requested for extraction. Smart decides from
// the archive's top-level content; Here lands entries directly in the target
// root; To places them under a fixed container named after the archive. Plan
// resolves the layout into Target; callers never compute placement themselves.
type ExtractLayout string

const (
	ExtractSmart ExtractLayout = "smart"
	ExtractHere  ExtractLayout = "here"
	ExtractTo    ExtractLayout = "to"
)

// Valid reports whether l is a known extraction layout.
func (l ExtractLayout) Valid() bool {
	switch l {
	case ExtractSmart, ExtractHere, ExtractTo:
		return true
	}
	return false
}

// Target is the resolved destination of a plan. Root is the absolute target
// directory: where extraction lands, or the directory an output archive is
// written into. Name is the single path segment written inside Root: the output
// archive file name for Create, or the container directory for Extract when
// entries do not land directly in Root. Empty Name means entries land directly
// in Root.
type Target struct {
	Root string `json:"root"`
	Name string `json:"name,omitempty"`
	// ExistingIdentity is the stable identity text of an existing regular
	// target observed by Plan for a checksum-file overwrite. It is the pin the
	// user is shown and the identity Request.ExpectedTargetIdentity must repeat
	// when replacing through Plan(OverwriteReplace). It is empty when no regular
	// target existed at Plan time and for every non-hash operation.
	ExistingIdentity string `json:"existingIdentity,omitempty"`
}

// Validate checks that Root is absolute and clean and Name, when set, is one
// path segment.
func (t Target) Validate() error {
	if err := validateAbsPath("target root", t.Root); err != nil {
		return err
	}
	if t.Name != "" {
		if err := validateSegment("target name", t.Name); err != nil {
			return err
		}
	}
	return nil
}

func (t Target) validateFor(op Operation) error {
	if t.ExistingIdentity != "" {
		if op != OperationHash {
			return fmt.Errorf("%w: target existing identity applies only to hash plans", ErrInvalid)
		}
		for _, r := range t.ExistingIdentity {
			if r == 0 || unicode.IsControl(r) {
				return fmt.Errorf("%w: target existing identity contains a control character", ErrInvalid)
			}
		}
	}
	switch op {
	case OperationExtract:
		return t.Validate()
	case OperationCreate:
		if err := t.Validate(); err != nil {
			return err
		}
		if t.Name == "" {
			return fmt.Errorf("%w: create target needs an output archive name", ErrInvalid)
		}
		return nil
	default:
		if t == (Target{}) {
			return nil
		}
		return t.Validate()
	}
}

// Source identifies what a plan reads. Create sets Inputs; read-side operations
// set Archive, and Modify may add Inputs. Fingerprint is an opaque digest of the
// input identities (paths, sizes, mtimes, file IDs, archive header) captured at
// plan time; Run rechecks it and reports stale inputs instead of executing
// against a changed archive or root.
type Source struct {
	Archive     *ArchiveRef `json:"archive,omitempty"`
	Inputs      []string    `json:"inputs,omitempty"`
	Fingerprint string      `json:"fingerprint"`
}

func (s Source) validateFor(op Operation) error {
	if s.Fingerprint == "" {
		return fmt.Errorf("%w: source has no input fingerprint", ErrInvalid)
	}
	switch op {
	case OperationCreate:
		if s.Archive != nil {
			return fmt.Errorf("%w: create takes inputs, not an archive source", ErrInvalid)
		}
		return validateInputs(s.Inputs)
	case OperationExtract, OperationTest:
		if s.Archive == nil {
			return fmt.Errorf("%w: %s needs an archive source", ErrInvalid, op)
		}
		if err := s.Archive.Validate(); err != nil {
			return err
		}
		if len(s.Inputs) > 0 {
			return fmt.Errorf("%w: %s takes only an archive source", ErrInvalid, op)
		}
		return nil
	case OperationHash:
		if s.Archive != nil && len(s.Inputs) > 0 {
			return fmt.Errorf("%w: hash takes an archive file or keyed inputs, not both", ErrInvalid)
		}
		if s.Archive == nil && len(s.Inputs) == 0 {
			return fmt.Errorf("%w: hash needs an archive file or inputs", ErrInvalid)
		}
		if s.Archive != nil {
			if err := s.Archive.Validate(); err != nil {
				return err
			}
			return nil
		}
		return validateInputs(s.Inputs)
	case OperationModify:
		if s.Archive == nil {
			return fmt.Errorf("%w: modify needs an archive source", ErrInvalid)
		}
		if err := s.Archive.Validate(); err != nil {
			return err
		}
		if len(s.Inputs) > 0 {
			return validateInputs(s.Inputs)
		}
		return nil
	default:
		return fmt.Errorf("%w: unknown operation %q", ErrInvalid, op)
	}
}

// ResolvedParameters is the resolved compression and encryption configuration
// of a plan. Callers never assemble engine properties themselves: Properties
// and Omitted know that Auto level omits x, Maximum sends x=7, Ultra sends x=9,
// Auto method omits m, AutoOmit parameters are unsent and AutoSendDefault
// parameters send the schema's default while staying automatic.
type ResolvedParameters struct {
	// Codec is the explicit method; empty means automatic (m is omitted).
	Codec Codec `json:"codec,omitempty"`
	// Level is the compression level choice; the zero value is Auto.
	Level LevelSelection `json:"level"`
	// Encryption is the scheme and filename-encryption choice, never a password.
	Encryption Encryption `json:"encryption"`
	// Parameters lists every applicable schema parameter with its resolved
	// state. A parameter absent from the list is not implicitly omitted.
	Parameters []ParameterValue `json:"parameters,omitempty"`
}

// Validate checks codec, encryption, parameter states and duplicate keys.
func (p ResolvedParameters) Validate() error {
	if p.Codec != "" && !p.Codec.Valid() {
		return fmt.Errorf("%w: invalid codec %q", ErrInvalid, p.Codec)
	}
	if err := p.Encryption.Validate(); err != nil {
		return err
	}
	seen := make(map[string]struct{}, len(p.Parameters))
	for _, param := range p.Parameters {
		if err := param.Validate(); err != nil {
			return err
		}
		key := strings.ToLower(param.Key)
		if _, dup := seen[key]; dup {
			return fmt.Errorf("%w: duplicate parameter %q", ErrInvalid, param.Key)
		}
		seen[key] = struct{}{}
	}
	return nil
}

// Properties returns the engine properties to send, in deterministic order:
// level x when explicit, method m when explicit, then parameter properties in
// slice order. AutoOmit parameters never appear.
func (p ResolvedParameters) Properties() []Property {
	properties := make([]Property, 0, len(p.Parameters)+2)
	if property, ok := p.Level.Property(); ok {
		properties = append(properties, property)
	}
	if p.Codec != "" {
		properties = append(properties, Property{Key: "m", Value: string(p.Codec)})
	}
	for _, param := range p.Parameters {
		if property, ok := param.Property(); ok {
			properties = append(properties, property)
		}
	}
	return properties
}

// Omitted returns the engine property names deliberately not sent, in
// deterministic order: x when the level is Auto, m when the method is Auto, then
// AutoOmit parameter keys in slice order.
func (p ResolvedParameters) Omitted() []string {
	omitted := make([]string, 0, len(p.Parameters)+2)
	if p.Level.IsAuto() {
		omitted = append(omitted, "x")
	}
	if p.Codec == "" {
		omitted = append(omitted, "m")
	}
	for _, param := range p.Parameters {
		if param.State == AutoOmit {
			omitted = append(omitted, param.Key)
		}
	}
	return omitted
}

// OperationPlan is the immutable, serializable resolution of one Request.
// Callers confirm it, tests compare it and Run executes only a plan built
// against the same build and capability snapshot. It contains no password,
// credential, callback or per-item runtime answer. Plan is built once and
// treated as read-only afterwards; helpers return fresh slices.
type OperationPlan struct {
	// PlanID is a stable content digest: the same input and snapshot yield the
	// same ID, and any change to the resolved plan changes it.
	PlanID string `json:"planId"`
	// SnapshotID names the capability snapshot the plan was resolved against.
	SnapshotID string `json:"snapshotId"`
	// Build identifies the engine build; a plan is not runnable on another build.
	Build     BuildInfo `json:"build"`
	Operation Operation `json:"operation"`
	// Format is the detected archive format (read-side) or chosen output format.
	Format Format `json:"format"`
	Source Source `json:"source"`
	// Target is the resolved destination; required for Extract and Create.
	Target Target `json:"target"`
	// Parameters is required for Create and absent for Extract and Test.
	// Modify may carry compression parameters or omit them, and Hash never
	// carries them.
	Parameters *ResolvedParameters `json:"parameters,omitempty"`
	// Hash is the typed hashing selection. It is required for a hash plan that
	// hashes keyed inputs and absent for every other operation; an old
	// archive-source-only hash plan remains valid without it.
	Hash *HashOptions `json:"hash,omitempty"`
	// Update is the frozen archive-internal update specification. Plan always
	// emits it for Modify; an old placeholder Modify plan without it stays
	// structurally valid for compatibility, while Engine.Run rejects it.
	Update    *UpdateSpec     `json:"update,omitempty"`
	Overwrite OverwritePolicy `json:"overwrite"`
	Warnings  []Warning       `json:"warnings,omitempty"`
}

// Validate checks the plan's own invariants without consulting a capability
// snapshot. A valid plan can still be unsupported by a build; ValidateAgainst
// answers that.
func (p OperationPlan) Validate() error {
	if p.PlanID == "" {
		return fmt.Errorf("%w: plan id is empty", ErrInvalid)
	}
	if p.SnapshotID == "" {
		return fmt.Errorf("%w: capability snapshot id is empty", ErrInvalid)
	}
	if err := p.Build.Validate(); err != nil {
		return fmt.Errorf("plan build: %w", err)
	}
	if !p.Operation.Valid() {
		return fmt.Errorf("%w: unknown operation %q", ErrInvalid, p.Operation)
	}
	if (p.Operation != OperationHash || p.Format != "") && !p.Format.Valid() {
		return fmt.Errorf("%w: invalid format %q", ErrInvalid, p.Format)
	}
	if !p.Overwrite.Valid() {
		return fmt.Errorf("%w: unknown overwrite policy %q", ErrInvalid, p.Overwrite)
	}
	if err := p.Source.validateFor(p.Operation); err != nil {
		return err
	}
	if err := p.Target.validateFor(p.Operation); err != nil {
		return err
	}
	for _, warning := range p.Warnings {
		if err := warning.Validate(); err != nil {
			return err
		}
	}
	switch p.Operation {
	case OperationExtract, OperationTest:
		if p.Parameters != nil {
			return fmt.Errorf("%w: %s plan must not carry compression parameters", ErrInvalid, p.Operation)
		}
	case OperationHash:
		if p.Parameters != nil {
			return fmt.Errorf("%w: hash plan must not carry compression parameters", ErrInvalid)
		}
		if p.Hash != nil {
			if err := p.Hash.Validate(); err != nil {
				return err
			}
		}
		if len(p.Source.Inputs) > 0 && p.Hash == nil {
			return fmt.Errorf("%w: hash plan has no typed hash options", ErrInvalid)
		}
	case OperationCreate:
		if p.Parameters == nil {
			return fmt.Errorf("%w: create plan has no resolved parameters", ErrInvalid)
		}
	}
	if p.Operation != OperationHash && p.Hash != nil {
		return fmt.Errorf("%w: %s plan must not carry hash options", ErrInvalid, p.Operation)
	}
	if p.Update != nil {
		if p.Operation != OperationModify {
			return fmt.Errorf("%w: update specification applies only to modify plans", ErrInvalid)
		}
		if err := p.Update.Validate(); err != nil {
			return err
		}
		if p.Target.Root == "" || p.Target.Name == "" {
			return fmt.Errorf("%w: modify plan needs an in-place target root and archive name", ErrInvalid)
		}
	}
	if p.Parameters != nil {
		if err := p.Parameters.Validate(); err != nil {
			return err
		}
	}
	return nil
}

// ValidateAgainst checks a plan against a live capability snapshot: the plan
// must belong to the same snapshot and build, the format must allow the
// operation, and explicit method, level and encryption choices must be allowed
// by that format's write capability. This rejects Maximum or Ultra for a format
// whose level set lacks 7 or 9, rejects methods and encryption modes the format
// does not offer, and rejects create or modify on a read-only format.
func (p OperationPlan) ValidateAgainst(c Capabilities) error {
	if err := p.Validate(); err != nil {
		return err
	}
	if err := c.Validate(); err != nil {
		return fmt.Errorf("capabilities: %w", err)
	}
	if p.SnapshotID != c.SnapshotID {
		return fmt.Errorf("%w: plan snapshot %q does not match capability snapshot %q", ErrUnsupported, p.SnapshotID, c.SnapshotID)
	}
	if p.Build != c.Build {
		return fmt.Errorf("%w: plan build does not match the capability build", ErrUnsupported)
	}
	if p.Operation == OperationHash && p.Hash != nil {
		return validateHashAgainst(*p.Hash, c)
	}
	if p.Operation == OperationModify && p.Update != nil && p.Format != Format7z && p.Format != FormatZip {
		return fmt.Errorf("%w: archive modification is only available for 7z and ZIP in this build", ErrUnsupported)
	}
	fc, ok := c.Format(p.Format)
	if !ok {
		return fmt.Errorf("%w: format %q is not available in this build", ErrUnsupported, p.Format)
	}
	writes := p.Operation == OperationCreate || p.Operation == OperationModify
	if writes {
		if !fc.Write {
			return fmt.Errorf("%w: format %q is read-only", ErrUnsupported, p.Format)
		}
	} else if !fc.Read {
		return fmt.Errorf("%w: format %q cannot be read by this build", ErrUnsupported, p.Format)
	}
	if p.Parameters == nil || !writes {
		return nil
	}
	if p.Parameters.Codec != "" && !slices.Contains(fc.WriteCodecs, p.Parameters.Codec) {
		return fmt.Errorf("%w: method %q is not offered for %q", ErrUnsupported, p.Parameters.Codec, p.Format)
	}
	if err := p.Parameters.Level.Validate(fc.WriteLevels); err != nil {
		return err
	}
	encryption := p.Parameters.Encryption
	if encryption.Mode != EncryptionNone {
		support, found := findEncryptionSupport(fc.WriteEncryption, encryption.Mode)
		if !found {
			return fmt.Errorf("%w: format %q does not support %s encryption", ErrUnsupported, p.Format, encryption.Mode)
		}
		if encryption.EncryptHeaders && !support.HeaderEncryption {
			return fmt.Errorf("%w: format %q cannot encrypt file names with %s", ErrUnsupported, p.Format, encryption.Mode)
		}
	}
	return nil
}

func findEncryptionSupport(supports []EncryptionSupport, mode EncryptionMode) (EncryptionSupport, bool) {
	for _, support := range supports {
		if support.Mode == mode {
			return support, true
		}
	}
	return EncryptionSupport{}, false
}

// Request is the caller's unresolved intent for Plan: what to do, against
// which source, toward which target, with the options selected so far. Plan
// resolves naming, smart-extract placement, defaults and legal combinations;
// callers never compute those themselves. A Request never carries a password.
// Its JSON form validates CustomParameters with NewCustomParameter. A
// rejection names the offending key or position, never the parameter value,
// and UnmarshalJSON leaves the receiver unchanged on failure.
type Request struct {
	Operation  Operation      `json:"operation"`
	Archive    *ArchiveRef    `json:"archive,omitempty"`
	Inputs     []string       `json:"inputs,omitempty"`
	TargetDir  string         `json:"targetDir"`
	OutputName string         `json:"outputName,omitempty"` // optional container or output name; Plan derives one when empty
	Layout     ExtractLayout  `json:"layout,omitempty"`     // Extract only: smart, here or to
	Format     Format         `json:"format,omitempty"`     // Create only: output format
	FormatHint Format         `json:"formatHint,omitempty"` // read-side legacy "Open with type" hint
	Codec      Codec          `json:"codec,omitempty"`      // Create only: explicit method; empty = automatic
	Level      LevelSelection `json:"level"`                // Create only: level; zero = automatic
	// Encryption is the requested scheme and filename-encryption choice; the
	// password itself is never part of a request.
	Encryption Encryption `json:"encryption"`
	// CustomParameters holds explicit overrides only; automatic parameters are
	// absent so Plan resolves their omit or sendDefault behaviour from the schema.
	CustomParameters []Property      `json:"customParameters,omitempty"`
	Overwrite        OverwritePolicy `json:"overwrite"`
	// Hash is the typed hashing selection for OperationHash. It never carries
	// raw engine properties, credentials or a default algorithm.
	Hash *HashOptions `json:"hash,omitempty"`
	// Update is the archive-internal update intent. It is required for
	// OperationModify, carries no credential and is validated by Plan.
	Update *UpdateRequest `json:"update,omitempty"`
	// ExpectedTargetIdentity repeats the Target.ExistingIdentity of the plan
	// the user reviewed. It is required for OperationHash checksum-file
	// generation with OverwriteReplace when an existing regular target is
	// present; only that mode reads it. Other operations keep their existing
	// behaviour and ignore it.
	ExpectedTargetIdentity string `json:"expectedTargetIdentity,omitempty"`
	// ExpectedAbsent states that no target existed when a checksum-file
	// Replace was confirmed. It is required for that mode when the target is
	// absent, and is never valid with Ask. A valid Replace plan with an empty
	// Target.ExistingIdentity therefore came from an explicit ExpectedAbsent.
	ExpectedAbsent bool `json:"expectedAbsent,omitempty"`
}

// validateCustomParameters applies the same rules to request overrides that
// Plan applies to resolved parameters, so a credential channel or an invalid
// value fails before it can travel further.
func validateCustomParameters(parameters []Property) error {
	for i, property := range parameters {
		if _, err := NewCustomParameter(property.Key, property.Value); err != nil {
			return fmt.Errorf("custom parameter %d: %w", i, err)
		}
	}
	return nil
}

// MarshalJSON validates CustomParameters before encoding. A credential channel
// or another invalid override is rejected. Other fields are encoded as-is,
// including unresolved drafts that are not yet valid plans.
func (r Request) MarshalJSON() ([]byte, error) {
	if err := validateCustomParameters(r.CustomParameters); err != nil {
		return nil, err
	}
	type requestJSON Request
	return json.Marshal(requestJSON(r))
}

// UnmarshalJSON decodes the request and then validates CustomParameters with
// NewCustomParameter. On error the receiver keeps its previous value.
func (r *Request) UnmarshalJSON(data []byte) error {
	type requestJSON Request
	var decoded requestJSON
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	if err := validateCustomParameters(decoded.CustomParameters); err != nil {
		return err
	}
	*r = Request(decoded)
	return nil
}

// Entry is one archive item as reported by Inspect. Path is archive-relative
// with forward slashes; LinkTarget is the raw link target for a link entry.
// Nothing here means an entry is safe to extract: path and link safety are
// decided by Run's path guard, not by Inspect.
type Entry struct {
	Path       string `json:"path"`
	Directory  bool   `json:"directory,omitempty"`
	Size       int64  `json:"size,omitempty"`
	PackedSize int64  `json:"packedSize,omitempty"`
	Method     Codec  `json:"method,omitempty"`
	Encrypted  bool   `json:"encrypted,omitempty"`
	LinkTarget string `json:"linkTarget,omitempty"`
}

// ArchiveListing is the read-only result of Inspect: the detected format, the
// entries in archive order and warnings needed for correctness, such as a
// non-UTF-8 name or an encrypted header. Inspect never writes or modifies.
type ArchiveListing struct {
	Format   Format    `json:"format"`
	Entries  []Entry   `json:"entries,omitempty"`
	Warnings []Warning `json:"warnings,omitempty"`
}

// InspectOptions are the read-only options for Inspect. FormatHint is set only
// for the legacy "Open with type" entry; normally Inspect detects the format
// from content.
type InspectOptions struct {
	FormatHint Format `json:"formatHint,omitempty"`
}

// EventKind classifies one observation emitted while a plan runs.
type EventKind string

const (
	EventProgress   EventKind = "progress"
	EventWarning    EventKind = "warning"
	EventItemFailed EventKind = "itemFailed"
)

// Valid reports whether k is a known event kind.
func (k EventKind) Valid() bool {
	switch k {
	case EventProgress, EventWarning, EventItemFailed:
		return true
	}
	return false
}

// Event is one observation from a running operation. Progress is advisory: it
// may be coalesced or dropped, and Total is -1 when the engine cannot determine
// it. Warnings and item failures are delivered and carry a stable Code and safe
// Message. The terminal outcome is the returned RunResult, not an event. No
// event carries a password, credential or archive content.
type Event struct {
	Kind    EventKind `json:"kind"`
	Done    int64     `json:"done,omitempty"`
	Total   int64     `json:"total,omitempty"`
	Path    string    `json:"path,omitempty"`
	Code    string    `json:"code,omitempty"`
	Message string    `json:"message,omitempty"`
}

// ProgressEvent reports cumulative item counts. Pass total -1 when the total is
// unknown.
func ProgressEvent(done, total int64) Event {
	return Event{Kind: EventProgress, Done: done, Total: total}
}

// WarningEvent reports a non-fatal finding; code is stable and machine-readable.
func WarningEvent(code, message string) Event {
	return Event{Kind: EventWarning, Code: code, Message: message}
}

// ItemFailedEvent reports one item that could not be processed.
func ItemFailedEvent(path, code, message string) Event {
	return Event{Kind: EventItemFailed, Path: path, Code: code, Message: message}
}

// Validate checks the event kind and its required fields.
func (e Event) Validate() error {
	if !e.Kind.Valid() {
		return fmt.Errorf("%w: unknown event kind %q", ErrInvalid, e.Kind)
	}
	switch e.Kind {
	case EventProgress:
		if e.Done < 0 {
			return fmt.Errorf("%w: progress done must not be negative", ErrInvalid)
		}
		if e.Total < -1 {
			return fmt.Errorf("%w: progress total must be -1 (unknown) or positive", ErrInvalid)
		}
		if e.Total >= 0 && e.Done > e.Total {
			return fmt.Errorf("%w: progress done %d exceeds total %d", ErrInvalid, e.Done, e.Total)
		}
	case EventWarning:
		if strings.TrimSpace(e.Code) == "" {
			return fmt.Errorf("%w: warning event has no code", ErrInvalid)
		}
	case EventItemFailed:
		if e.Path == "" || strings.TrimSpace(e.Code) == "" {
			return fmt.Errorf("%w: item failure needs a path and a code", ErrInvalid)
		}
	}
	return nil
}

// RunOptions controls one execution of a plan. Cancellation goes through ctx.
// OnEvent receives progress, warnings and item failures; a slow callback must
// not block the run, and progress may be coalesced. Warnings and item failures
// are never dropped.
type RunOptions struct {
	OnEvent func(Event)
}

// RunStatus is the terminal outcome of Run. Cancelled is a normal terminal
// outcome reported in the result; Run returns a non-nil error only when it
// cannot produce a terminal result, such as a stale or invalid plan or an
// engine failure.
type RunStatus string

const (
	RunCompleted             RunStatus = "completed"
	RunCompletedWithFailures RunStatus = "completedWithFailures"
	RunCancelled             RunStatus = "cancelled"
)

// Valid reports whether s is a terminal run status.
func (s RunStatus) Valid() bool {
	switch s {
	case RunCompleted, RunCompletedWithFailures, RunCancelled:
		return true
	}
	return false
}

// ItemFailure is one item that could not be processed. Path is the input or
// archive-relative path the failure concerns; Code is stable and
// machine-readable; Message is safe context. It never contains a password.
type ItemFailure struct {
	Path    string `json:"path"`
	Code    string `json:"code"`
	Message string `json:"message,omitempty"`
}

// Validate checks that the failure identifies the item and its code.
func (f ItemFailure) Validate() error {
	if f.Path == "" {
		return fmt.Errorf("%w: item failure has no path", ErrInvalid)
	}
	if strings.TrimSpace(f.Code) == "" {
		return fmt.Errorf("%w: item failure %q has no code", ErrInvalid, f.Path)
	}
	return nil
}

// RunResult is the structured outcome of executing a plan: what was done, which
// items failed, which artifacts exist and which warnings apply. Artifacts lists
// every successfully produced output in order (all volumes or files), so a
// follow-up share uses exactly the successful set; failed or cancelled outputs
// stay out of it. No result contains a password.
type RunResult struct {
	Status      RunStatus     `json:"status"`
	Files       int           `json:"files,omitempty"`
	Directories int           `json:"directories,omitempty"`
	Bytes       int64         `json:"bytes,omitempty"`
	Failures    []ItemFailure `json:"failures,omitempty"`
	Artifacts   []string      `json:"artifacts,omitempty"`
	Warnings    []Warning     `json:"warnings,omitempty"`
	// Hashes carries typed digest results for hash operations. Checksum is the
	// typed verification report; neither ever contains a password or file bytes.
	Hashes   []FileHash      `json:"hashes,omitempty"`
	Checksum *ChecksumReport `json:"checksum,omitempty"`
}

// Validate checks status/count agreement, failures, warnings and artifact paths.
func (r RunResult) Validate() error {
	if !r.Status.Valid() {
		return fmt.Errorf("%w: unknown run status %q", ErrInvalid, r.Status)
	}
	if r.Files < 0 || r.Directories < 0 || r.Bytes < 0 {
		return fmt.Errorf("%w: run counts must not be negative", ErrInvalid)
	}
	if r.Status == RunCompleted && len(r.Failures) > 0 {
		return fmt.Errorf("%w: completed result lists %d item failures", ErrInvalid, len(r.Failures))
	}
	if r.Status == RunCompletedWithFailures && len(r.Failures) == 0 {
		return fmt.Errorf("%w: completedWithFailures result lists no failure", ErrInvalid)
	}
	for _, failure := range r.Failures {
		if err := failure.Validate(); err != nil {
			return err
		}
	}
	for _, warning := range r.Warnings {
		if err := warning.Validate(); err != nil {
			return err
		}
	}
	for _, h := range r.Hashes {
		if err := h.Validate(); err != nil {
			return err
		}
	}
	if r.Checksum != nil {
		if err := r.Checksum.Validate(); err != nil {
			return err
		}
	}
	seen := make(map[string]struct{}, len(r.Artifacts))
	for _, artifact := range r.Artifacts {
		if err := validateAbsPath("artifact", artifact); err != nil {
			return err
		}
		if _, dup := seen[artifact]; dup {
			return fmt.Errorf("%w: duplicate artifact %q", ErrInvalid, artifact)
		}
		seen[artifact] = struct{}{}
	}
	return nil
}

// Engine is the archive contract shared by callers and the worker adapter.
// Capabilities and Inspect are read-only; Plan never writes files; Run executes
// only a plan made against the same build and capability snapshot. This package
// declares the contract; implementations live behind the worker adapter.
type Engine interface {
	Capabilities(ctx context.Context) (Capabilities, error)
	Inspect(ctx context.Context, source ArchiveRef, opts InspectOptions) (ArchiveListing, error)
	Plan(ctx context.Context, req Request) (OperationPlan, error)
	Run(ctx context.Context, plan OperationPlan, opts RunOptions) (RunResult, error)
}
