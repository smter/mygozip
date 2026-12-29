package sfxruntime

import (
	"errors"
	"strings"
	"unicode/utf8"
)

// Windows reserved device names. The A1 manifest check covers COM0-9/LPT0-9;
// Win32 also treats the superscript forms COM¹/²/³ and LPT¹/²/³ as device
// names (with or without an extension). The SFX runtime applies this superset
// before writing any resource or trusting an archive entry path.
var windowsReservedBase = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"CLOCK$": true, "CONIN$": true, "CONOUT$": true,
}

func isWindowsDeviceBase(base string) bool {
	upper := strings.ToUpper(base)
	if windowsReservedBase[upper] {
		return true
	}
	runes := []rune(upper)
	if len(runes) == 4 && (string(runes[:3]) == "COM" || string(runes[:3]) == "LPT") {
		switch runes[3] {
		case '0', '1', '2', '3', '4', '5', '6', '7', '8', '9',
			'\u00B9', '\u00B2', '\u00B3': // superscript 1, 2, 3
			return true
		}
	}
	return false
}

// validateWindowsComponent rejects a single path component that is not a safe
// portable Windows name: empty, dot/dot-dot, invalid UTF-8, control characters,
// Windows-forbidden characters, a trailing dot or space, or a reserved device
// name (including COM¹/²/³ and LPT¹/²/³, case-insensitive, with any extension).
// Ordinary Unicode names stay valid.
func validateWindowsComponent(comp string) error {
	if comp == "" || comp == "." || comp == ".." {
		return errors.New("empty or dot component")
	}
	if !utf8.ValidString(comp) {
		return errors.New("component is not valid UTF-8")
	}
	for _, r := range comp {
		if r < 0x20 || r == 0x7f {
			return errors.New("component contains a control character")
		}
		if strings.ContainsRune("<>:\"|?*", r) {
			return errors.New("component contains a Windows-forbidden character")
		}
	}
	if strings.HasSuffix(comp, ".") || strings.HasSuffix(comp, " ") {
		return errors.New("component has a trailing dot or space")
	}
	base := comp
	if i := strings.IndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}
	base = strings.TrimRight(base, " .")
	if isWindowsDeviceBase(base) {
		return errors.New("component is a Windows reserved device name")
	}
	return nil
}

// validateWindowsRelativePath validates every component of a slash- or
// backslash-separated relative path. Absolute paths, drive/colon names, empty
// components and trailing separators are rejected.
func validateWindowsRelativePath(p string) error {
	if p == "" {
		return errors.New("empty path")
	}
	if !utf8.ValidString(p) {
		return errors.New("path is not valid UTF-8")
	}
	if strings.HasPrefix(p, "/") || strings.HasPrefix(p, "\\") {
		return errors.New("absolute path")
	}
	start := 0
	for i := 0; i <= len(p); i++ {
		if i == len(p) || p[i] == '/' || p[i] == '\\' {
			if err := validateWindowsComponent(p[start:i]); err != nil {
				return err
			}
			start = i + 1
		}
	}
	return nil
}
