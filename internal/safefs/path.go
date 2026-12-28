package safefs

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// RelativePath is a portable path below a root or staging handle. The zero
// value is invalid; construct one with [ParseRelativePath].
type RelativePath struct {
	raw string
}

// ParseRelativePath validates and canonicalizes a relative path.
//
// Backslashes are treated as separators and become '/'. The input must be
// valid UTF-8 and must not be empty, absolute, or contain empty components,
// '.' or '..' components, control characters, colons, trailing dots or spaces,
// or Windows reserved device names in any component.
func ParseRelativePath(raw string) (RelativePath, error) {
	if raw == "" {
		return RelativePath{}, failf("parse path", raw, ErrInvalidPath, "empty path")
	}
	if !utf8.ValidString(raw) {
		return RelativePath{}, failf("parse path", raw, ErrInvalidPath, "path is not valid UTF-8")
	}
	for _, r := range raw {
		if r == 0 || unicode.IsControl(r) {
			return RelativePath{}, failf("parse path", raw, ErrInvalidPath, "path contains a control character")
		}
	}
	slashed := strings.ReplaceAll(raw, "\\", "/")
	parts := strings.Split(slashed, "/")
	for _, part := range parts {
		if err := validateComponent(part); err != nil {
			return RelativePath{}, err
		}
	}
	return RelativePath{raw: strings.Join(parts, "/")}, nil
}

// String returns the canonical slash-separated path.
func (p RelativePath) String() string { return p.raw }

// IsZero reports whether p is the invalid zero value.
func (p RelativePath) IsZero() bool { return p.raw == "" }

func (p RelativePath) validate() error {
	if p.raw == "" {
		return failf("parse path", "", ErrInvalidPath, "empty path")
	}
	parsed, err := ParseRelativePath(p.raw)
	if err != nil {
		return err
	}
	if parsed.raw != p.raw {
		return failf("parse path", p.raw, ErrInvalidPath, "path is not in canonical form")
	}
	return nil
}

func (p RelativePath) components() []string {
	if p.raw == "" {
		return nil
	}
	return strings.Split(p.raw, "/")
}

func validateComponent(comp string) error {
	switch {
	case comp == "":
		return failf("parse path", comp, ErrInvalidPath, "empty component")
	case comp == "." || comp == "..":
		return failf("parse path", comp, ErrInvalidPath, "dot component %q", comp)
	case strings.HasSuffix(comp, ".") || strings.HasSuffix(comp, " "):
		return failf("parse path", comp, ErrInvalidPath, "component has a trailing dot or space")
	case strings.ContainsRune(comp, ':'):
		return failf("parse path", comp, ErrInvalidPath, "component contains a colon")
	case isReservedName(comp):
		return failf("parse path", comp, ErrInvalidPath, "component is a reserved device name")
	}
	return nil
}

func isReservedName(comp string) bool {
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

func neutralComponent(comp string) string {
	return norm.NFC.String(cases.Fold().String(norm.NFC.String(comp)))
}

func neutralJoin(components []string) string {
	parts := make([]string, len(components))
	for i, comp := range components {
		parts[i] = neutralComponent(comp)
	}
	return strings.Join(parts, "/")
}

func collisionKey(p RelativePath) string {
	return neutralJoin(p.components())
}

// validateLinkTarget checks that a symbolic link at linkPath may point at
// target without escaping the root. The target is interpreted relative to the
// link's parent directory and may contain '..' only while it stays inside the
// root. The stored target text is not rewritten.
func validateLinkTarget(linkPath RelativePath, target string) error {
	_, err := resolveLinkTarget(linkPath, target)
	return err
}

// linkTargetComponents validates a raw link target and returns its components
// in traversal order, keeping "." and ".." at their position.
func linkTargetComponents(linkPath RelativePath, target string) ([]string, error) {
	if target == "" {
		return nil, failf("validate link target", linkPath.String(), ErrInvalidPath, "empty link target")
	}
	if !utf8.ValidString(target) {
		return nil, failf("validate link target", linkPath.String(), ErrInvalidPath, "link target is not valid UTF-8")
	}
	for _, r := range target {
		if r == 0 || unicode.IsControl(r) {
			return nil, failf("validate link target", linkPath.String(), ErrInvalidPath, "link target contains a control character")
		}
	}
	if strings.ContainsAny(target, "\\:") {
		return nil, failf("validate link target", linkPath.String(), ErrInvalidPath, "link target contains a backslash or colon")
	}
	if strings.HasPrefix(target, "/") {
		return nil, failf("validate link target", linkPath.String(), ErrInvalidPath, "link target is absolute")
	}
	if len(linkPath.components()) == 0 {
		return nil, failf("validate link target", linkPath.String(), ErrInvalidPath, "link path is empty")
	}
	parts := strings.Split(target, "/")
	for _, comp := range parts {
		if comp == "" {
			return nil, failf("validate link target", linkPath.String(), ErrInvalidPath, "link target has an empty component")
		}
		if comp == "." || comp == ".." {
			continue
		}
		if strings.HasSuffix(comp, ".") || strings.HasSuffix(comp, " ") {
			return nil, failf("validate link target", linkPath.String(), ErrInvalidPath, "link target has a trailing dot or space")
		}
		if err := validateComponent(comp); err != nil {
			return nil, failf("validate link target", linkPath.String(), ErrInvalidPath, "link target component %q is invalid", comp)
		}
	}
	return parts, nil
}

// resolveLinkTarget returns the canonical component stack the target resolves
// to purely lexically, relative to the root. An empty stack means the root
// directory itself. It is the static safety check; commit also walks the raw
// target against the current target tree.
func resolveLinkTarget(linkPath RelativePath, target string) ([]string, error) {
	parts, err := linkTargetComponents(linkPath, target)
	if err != nil {
		return nil, err
	}
	linkComps := linkPath.components()
	stack := make([]string, 0, len(linkComps))
	stack = append(stack, linkComps[:len(linkComps)-1]...)
	for _, comp := range parts {
		switch comp {
		case ".":
			continue
		case "..":
			if len(stack) == 0 {
				return nil, failf("validate link target", linkPath.String(), ErrInvalidPath, "link target escapes the root")
			}
			stack = stack[:len(stack)-1]
		default:
			stack = append(stack, comp)
		}
	}
	return stack, nil
}
