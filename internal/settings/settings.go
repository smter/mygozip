// Package settings stores the non-password user preferences of MyGoZip:
// language, appearance, window and column layout, the remembered non-password
// compression choices, the logical resource configuration and the ten
// bookmark slots.
//
// The document is untrusted input at the boundary. Unknown fields, credential
// fields and one-time sensitive choices (encryption, header encryption, SFX,
// volumes, share-after-create, delete-source and batch password reuse) are
// rejected without echoing the input, and the schema simply has no field for
// them. A save validates the whole document, writes a private temporary file
// next to the target and renames it over the old file, so a crash leaves
// either the old or the new document and never a half-written one.
package settings

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"mygozip/internal/archive"
)

// Limits bound an untrusted document and its nested values. They are schema
// limits, not a promise about archive inputs or engine resources.
const (
	maxDocumentBytes = 1 << 20
	maxBookmarkLen   = 4096
	maxColumnCount   = 32
	maxParameterList = 128
	BookmarkSlots    = 10
)

var (
	// ErrInvalid marks a value that violates the settings schema.
	ErrInvalid = errors.New("settings: invalid settings")
	// ErrCredentialField marks a password or credential-like field. The
	// rejected key and value are never echoed.
	ErrCredentialField = errors.New("settings: credential fields are never stored")
	// ErrOneTimeField marks a one-time or unsafe choice that is never
	// remembered across dialogs or sessions. The rejected key is not echoed.
	ErrOneTimeField = errors.New("settings: one-time or unsafe fields are never stored")
	// ErrUnknownField marks a field outside the settings schema. The rejected
	// key is not echoed.
	ErrUnknownField = errors.New("settings: unknown field")
)

// Language is the interface language. LanguageSystem follows the operating
// system until the user picks one of the two supported languages.
type Language string

const (
	LanguageSystem  Language = "system"
	LanguageChinese Language = "zh-Hans"
	LanguageEnglish Language = "en"
)

// Valid reports whether l is a known language choice.
func (l Language) Valid() bool {
	switch l {
	case LanguageSystem, LanguageChinese, LanguageEnglish:
		return true
	}
	return false
}

// Theme is the appearance choice. The product follows the system appearance;
// no custom light/dark or brand theme is stored.
type Theme string

// ThemeSystem follows the operating system appearance.
const ThemeSystem Theme = "system"

// Valid reports whether t is a known theme choice.
func (t Theme) Valid() bool { return t == ThemeSystem }

// Window is the persisted main-window geometry. A zero width and height means
// no remembered geometry; the UI picks its default.
type Window struct {
	X         int  `json:"x,omitempty"`
	Y         int  `json:"y,omitempty"`
	Width     int  `json:"width,omitempty"`
	Height    int  `json:"height,omitempty"`
	Maximized bool `json:"maximized,omitempty"`
}

// Validate checks the window bounds.
func (w Window) Validate() error {
	const limit = 1 << 20
	if w.X < -limit || w.X > limit || w.Y < -limit || w.Y > limit {
		return fmt.Errorf("%w: window position is out of range", ErrInvalid)
	}
	if (w.Width == 0) != (w.Height == 0) {
		return fmt.Errorf("%w: window width and height must both be set or both be zero", ErrInvalid)
	}
	if w.Width < 0 || w.Width > 32768 || w.Height < 0 || w.Height > 32768 {
		return fmt.Errorf("%w: window size is out of range", ErrInvalid)
	}
	return nil
}

// Column is one remembered file-list column. ID is a UI-local stable token;
// the catalog does not define column IDs.
type Column struct {
	ID     string `json:"id"`
	Width  int    `json:"width,omitempty"`
	Hidden bool   `json:"hidden,omitempty"`
}

func validColumnID(id string) bool {
	if id == "" || len(id) > 32 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '-' || c == '.' {
			continue
		}
		return false
	}
	return true
}

// ValidateColumns checks column IDs, widths and duplicates.
func ValidateColumns(columns []Column) error {
	if len(columns) > maxColumnCount {
		return fmt.Errorf("%w: too many columns", ErrInvalid)
	}
	seen := make(map[string]struct{}, len(columns))
	for _, column := range columns {
		if !validColumnID(column.ID) {
			return fmt.Errorf("%w: invalid column id", ErrInvalid)
		}
		if _, dup := seen[column.ID]; dup {
			return fmt.Errorf("%w: duplicate column id %q", ErrInvalid, column.ID)
		}
		seen[column.ID] = struct{}{}
		if column.Width < 0 || column.Width > 4096 {
			return fmt.Errorf("%w: column %q width is out of range", ErrInvalid, column.ID)
		}
	}
	return nil
}

// Compression is the remembered non-password compression configuration: the
// format, the level (Auto or explicit), the method (empty means Auto) and the
// explicit parameter overrides. Encryption mode, header encryption, SFX,
// volumes, share-after-create, delete-source and batch reuse are one-time
// choices and have no field here.
type Compression struct {
	Format     archive.Format         `json:"format"`
	Level      archive.LevelSelection `json:"level"`
	Method     archive.Codec          `json:"method,omitempty"`
	Parameters []archive.Property     `json:"parameters,omitempty"`
}

// Validate checks the selection through the catalog, the single source of
// truth for formats, methods, levels, parameter schema and credential-key
// rejection. Errors classify the failure without echoing untrusted values.
func (c Compression) Validate() error {
	if c.Format == "" {
		return fmt.Errorf("%w: compression format is empty", ErrInvalid)
	}
	if !c.Format.Valid() {
		return fmt.Errorf("%w: compression format is not valid", ErrInvalid)
	}
	if c.Method != "" && !c.Method.Valid() {
		return fmt.Errorf("%w: compression method is not valid", ErrInvalid)
	}
	if len(c.Parameters) > maxParameterList {
		return fmt.Errorf("%w: too many compression parameters", ErrInvalid)
	}
	_, err := archive.DefaultCatalog().Resolve(archive.Choice{
		Format: c.Format,
		Codec:  c.Method,
		Level:  c.Level,
		Values: c.Parameters,
	})
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, archive.ErrCredentialParameter):
		return fmt.Errorf("%w: compression parameters must not contain credential channels", ErrInvalid)
	case errors.Is(err, archive.ErrUnsupported):
		return fmt.Errorf("%w: compression selection is not supported by the catalog", ErrInvalid)
	default:
		return fmt.Errorf("%w: compression selection is invalid for the catalog", ErrInvalid)
	}
}

// Clone returns a copy whose slices cannot mutate the receiver.
func (c Compression) Clone() Compression {
	out := c
	out.Parameters = append([]archive.Property(nil), c.Parameters...)
	return out
}

// DefaultCompression is the first-run create choice confirmed by Q15: 7z,
// Normal (5), automatic method (LZMA2 for 7z) and automatic parameters.
func DefaultCompression() Compression {
	level, err := archive.ExplicitLevel(archive.LevelNormal)
	if err != nil {
		panic(err)
	}
	return Compression{Format: archive.Format7z, Level: level}
}

// Bookmarks is the fixed ten bookmark slots (0..9) of non-sensitive local
// paths. An empty string is an empty slot. A slot is a clean absolute path;
// it never holds a password, archive content or a network location.
type Bookmarks [BookmarkSlots]string

// Validate checks every filled slot.
func (b Bookmarks) Validate() error {
	for i, raw := range b {
		if raw == "" {
			continue
		}
		if len(raw) > maxBookmarkLen {
			return fmt.Errorf("%w: bookmark slot %d is too long", ErrInvalid, i)
		}
		if strings.ContainsRune(raw, 0) || strings.TrimSpace(raw) != raw {
			return fmt.Errorf("%w: bookmark slot %d is not a valid path", ErrInvalid, i)
		}
		if !filepath.IsAbs(raw) || filepath.Clean(raw) != raw {
			return fmt.Errorf("%w: bookmark slot %d must be a clean absolute path", ErrInvalid, i)
		}
	}
	return nil
}

// MarshalJSON always encodes exactly ten slots.
func (b Bookmarks) MarshalJSON() ([]byte, error) {
	return json.Marshal([BookmarkSlots]string(b))
}

// UnmarshalJSON accepts an array of at most ten strings; extra slots are
// rejected rather than silently dropped. Errors never echo input.
func (b *Bookmarks) UnmarshalJSON(data []byte) error {
	var raw []string
	if err := json.Unmarshal(data, &raw); err != nil {
		return fmt.Errorf("%w: bookmarks must be an array of at most ten strings", ErrInvalid)
	}
	if len(raw) > BookmarkSlots {
		return fmt.Errorf("%w: bookmarks has %d slots, at most ten are allowed", ErrInvalid, len(raw))
	}
	var next Bookmarks
	copy(next[:], raw)
	*b = next
	return nil
}

// Settings is the complete persisted non-password preferences document.
type Settings struct {
	Language    Language    `json:"language"`
	Theme       Theme       `json:"theme"`
	Window      Window      `json:"window"`
	Columns     []Column    `json:"columns,omitempty"`
	Compression Compression `json:"compression"`
	Bookmarks   Bookmarks   `json:"bookmarks"`
	Resources   Resources   `json:"resources"`
}

// Default returns first-run settings: system language and appearance, no
// remembered geometry or columns, the Q15 create default, empty bookmarks and
// the automatic resource configuration.
func Default() Settings {
	return Settings{
		Language:    LanguageSystem,
		Theme:       ThemeSystem,
		Compression: DefaultCompression(),
		Resources:   DefaultResources(),
	}
}

// Clone returns a deep copy.
func (s Settings) Clone() Settings {
	out := s
	out.Columns = append([]Column(nil), s.Columns...)
	out.Compression = s.Compression.Clone()
	return out
}

// Validate checks the whole document, including the catalog-backed
// compression selection and bookmark paths.
func (s Settings) Validate() error {
	if !s.Language.Valid() {
		return fmt.Errorf("%w: language is not supported", ErrInvalid)
	}
	if !s.Theme.Valid() {
		return fmt.Errorf("%w: theme is not supported", ErrInvalid)
	}
	if err := s.Window.Validate(); err != nil {
		return err
	}
	if err := ValidateColumns(s.Columns); err != nil {
		return err
	}
	if err := s.Compression.Validate(); err != nil {
		return err
	}
	if err := s.Bookmarks.Validate(); err != nil {
		return err
	}
	if err := s.Resources.Validate(); err != nil {
		return err
	}
	return nil
}

// isCredentialField recognizes password-like top-level keys, including CLI
// style -p<secret> tokens. It classifies the field only; nothing is echoed.
func isCredentialField(key string) bool {
	lower := strings.ToLower(key)
	switch lower {
	case "p", "pass", "password", "passwd", "pwd", "secret", "credential", "credentials", "passphrase", "passcode", "token":
		return true
	}
	for _, needle := range []string{"password", "passwd", "passphrase", "passcode", "secret", "credential", "pwd"} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return strings.HasPrefix(lower, "-p")
}

// isOneTimeField recognizes one-time or destructive choices that the product
// never remembers. They have no schema field; a document carrying them is
// rejected rather than silently ignored.
func isOneTimeField(key string) bool {
	lower := strings.ToLower(key)
	for _, needle := range []string{"sfx", "share", "delete", "volume", "split", "encrypt", "header", "reuse", "batch"} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

func decodeStrict(raw json.RawMessage, dst any, field string) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("%w: field %q is not valid for the schema", ErrInvalid, field)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return fmt.Errorf("%w: field %q has trailing data", ErrInvalid, field)
	}
	return nil
}

// Parse validates an untrusted settings document. Unknown, credential and
// one-time fields are rejected without echoing the key or value; a JSON
// decode error is reduced to the schema failure so raw input never surfaces.
func Parse(data []byte) (Settings, error) {
	if len(data) > maxDocumentBytes {
		return Settings{}, fmt.Errorf("%w: settings document is too large", ErrInvalid)
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return Settings{}, fmt.Errorf("%w: settings document must be a JSON object", ErrInvalid)
	}
	var fields map[string]json.RawMessage
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	if err := dec.Decode(&fields); err != nil {
		return Settings{}, fmt.Errorf("%w: settings document is not valid JSON", ErrInvalid)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return Settings{}, fmt.Errorf("%w: settings document has trailing data", ErrInvalid)
	}
	known := map[string]bool{"language": true, "theme": true, "window": true, "columns": true, "compression": true, "bookmarks": true, "resources": true}
	keys := make([]string, 0, len(fields))
	for key := range fields {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if known[key] {
			continue
		}
		switch {
		case isCredentialField(key):
			return Settings{}, ErrCredentialField
		case isOneTimeField(key):
			return Settings{}, ErrOneTimeField
		default:
			return Settings{}, ErrUnknownField
		}
	}

	out := Default()
	for _, key := range keys {
		raw := fields[key]
		switch key {
		case "language":
			if err := decodeStrict(raw, &out.Language, key); err != nil {
				return Settings{}, err
			}
		case "theme":
			if err := decodeStrict(raw, &out.Theme, key); err != nil {
				return Settings{}, err
			}
		case "window":
			if err := decodeStrict(raw, &out.Window, key); err != nil {
				return Settings{}, err
			}
		case "columns":
			if err := decodeStrict(raw, &out.Columns, key); err != nil {
				return Settings{}, err
			}
		case "compression":
			out.Compression = Compression{}
			if err := decodeStrict(raw, &out.Compression, key); err != nil {
				return Settings{}, err
			}
		case "bookmarks":
			if err := decodeStrict(raw, &out.Bookmarks, key); err != nil {
				return Settings{}, err
			}
		case "resources":
			out.Resources = Resources{}
			if err := decodeStrict(raw, &out.Resources, key); err != nil {
				return Settings{}, err
			}
		}
	}
	if err := out.Validate(); err != nil {
		return Settings{}, err
	}
	return out, nil
}

// Store serializes access to one settings file. The in-memory value changes
// only after a save succeeds, so a failed write leaves the previous settings
// in effect.
type Store struct {
	mu      sync.Mutex
	path    string
	current Settings
}

// Open reads path or returns first-run defaults when it does not exist. A
// corrupt or invalid document is an error and is never overwritten silently.
func Open(path string) (*Store, error) {
	if path == "" {
		return nil, fmt.Errorf("%w: settings path is empty", ErrInvalid)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &Store{path: path, current: Default()}, nil
		}
		return nil, fmt.Errorf("settings: can't read the settings file: %w", err)
	}
	current, perr := Parse(data)
	if perr != nil {
		return nil, perr
	}
	return &Store{path: path, current: current}, nil
}

// Path returns the settings file path.
func (s *Store) Path() string { return s.path }

// Get returns a deep copy of the current settings.
func (s *Store) Get() Settings {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current.Clone()
}

// Set validates next, writes it atomically and only then makes it current.
// The file is private to the user; the document never contains a password.
func (s *Store) Set(next Settings) error {
	if err := next.Validate(); err != nil {
		return err
	}
	data, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return fmt.Errorf("%w: settings can't be encoded", ErrInvalid)
	}
	data = append(data, '\n')
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := writeAtomic(s.path, data); err != nil {
		return err
	}
	s.current = next.Clone()
	return nil
}

func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("settings: can't create the settings folder: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".mygozip-settings-*.tmp")
	if err != nil {
		return fmt.Errorf("settings: can't create a temporary settings file: %w", err)
	}
	name := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = os.Remove(name)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("settings: can't restrict the temporary settings file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("settings: can't write the settings file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("settings: can't flush the settings file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("settings: can't close the settings file: %w", err)
	}
	if err := os.Rename(name, path); err != nil {
		return fmt.Errorf("settings: can't replace the settings file: %w", err)
	}
	committed = true
	if dirHandle, derr := os.Open(dir); derr == nil {
		_ = dirHandle.Sync()
		_ = dirHandle.Close()
	}
	return nil
}
