package enginehost

import (
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"

	"mygozip/internal/safefs"
)

// Error codes for the planner and path guard. They follow the architecture's
// error taxonomy; capability unavailability keeps using CodeUnsupported.
const (
	CodePlanStale    ErrorCode = "PlanStale"
	CodeUnsafePath   ErrorCode = "UnsafePath"
	CodeUnsafeLink   ErrorCode = "UnsafeLink"
	CodePathConflict ErrorCode = "PathConflict"
	CodeUnsafeTarget ErrorCode = "UnsafeTarget"
)

// guardedEntry is one archive item accepted by the path guard, with the
// normalized relative path and output kind SafeFS understands. It is held in
// Engine runtime state only; OperationPlan stays serializable and free of
// handles or per-item runtime answers.
type guardedEntry struct {
	Index      uint32
	Path       safefs.RelativePath
	Kind       safefs.OutputKind
	LinkTarget string
}

// guardResult is the path guard's deterministic preflight of the whole entry
// list. topLevels preserves first-seen archive order; singleDir is true when
// the archive has exactly one top-level node and that node is a directory.
type guardResult struct {
	entries    []guardedEntry
	topLevels  []string
	singleName string
	singleDir  bool
	empty      bool
}

func guardError(code ErrorCode, path, msg string) *Error {
	return &Error{Code: code, Stage: "guard", Path: path, Message: msg, ExitCode: -1}
}

func unsafePathError(code ErrorCode, raw, msg string) *Error {
	return guardError(code, safePathForError(raw), msg)
}

// safePathForError keeps an archive-supplied path readable in a structured
// error without echoing NUL or control characters or an unbounded value.
func safePathForError(raw string) string {
	var b strings.Builder
	for i, r := range raw {
		if i >= 240 {
			break
		}
		if r == 0 || r == utf8.RuneError || unicode.IsControl(r) {
			b.WriteRune('?')
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// normalizeArchivePath accepts the harmless leading "./" prefix such as tar
// tools emit, then applies SafeFS's strict relative-path rules. A raw "..",
// absolute path, drive/UNC prefix, reserved device name, control/NUL, colon,
// trailing dot/space or invalid UTF-8 is rejected; a bare "." root directory
// entry is reported as a root marker so it can be skipped without writing.
func normalizeArchivePath(raw string) (rel string, rootMarker bool, err *Error) {
	if raw == "" {
		return "", false, unsafePathError(CodeUnsafePath, raw, "archive entry path is empty")
	}
	if !utf8.ValidString(raw) {
		return "", false, unsafePathError(CodeUnsafePath, raw, "archive entry path is not valid UTF-8")
	}
	s := strings.ReplaceAll(raw, "\\", "/")
	if strings.HasPrefix(s, "/") || (len(s) >= 2 && s[1] == ':') {
		return "", false, unsafePathError(CodeUnsafePath, raw, "archive entry path is absolute or drive-qualified")
	}
	for strings.HasPrefix(s, "./") {
		s = s[2:]
	}
	if s == "." || s == "" {
		return "", true, nil
	}
	if _, perr := safefs.ParseRelativePath(s); perr != nil {
		msg := "archive entry path is not a safe relative path"
		for _, comp := range strings.Split(s, "/") {
			if comp == ".." {
				msg = "archive entry path contains a parent traversal component"
				break
			}
		}
		return "", false, unsafePathError(CodeUnsafePath, raw, msg)
	}
	return s, false, nil
}

func neutralComponent(comp string) string {
	return norm.NFC.String(cases.Fold().String(norm.NFC.String(comp)))
}

// validateArchiveLink checks a symlink target statically: it must be relative,
// may use "." and ".." only while resolving inside the extraction root, and
// may not contain a backslash, colon, control/NUL, reserved component or an
// empty component. The stored target text is never rewritten.
func validateArchiveLink(linkPath, target string) error {
	if target == "" {
		return errors.New("symbolic link target is empty")
	}
	if !utf8.ValidString(target) {
		return errors.New("symbolic link target is not valid UTF-8")
	}
	for _, r := range target {
		if r == 0 || unicode.IsControl(r) {
			return errors.New("symbolic link target contains a control character")
		}
	}
	if strings.ContainsAny(target, "\\:") {
		return errors.New("symbolic link target contains a backslash or colon")
	}
	if strings.HasPrefix(target, "/") {
		return errors.New("symbolic link target is absolute")
	}
	parts := strings.Split(target, "/")
	linkComps := strings.Split(linkPath, "/")
	stack := append([]string(nil), linkComps[:len(linkComps)-1]...)
	for _, comp := range parts {
		switch comp {
		case "":
			return errors.New("symbolic link target has an empty component")
		case ".":
			continue
		case "..":
			if len(stack) == 0 {
				return errors.New("symbolic link target escapes the extraction root")
			}
			stack = stack[:len(stack)-1]
		default:
			if _, err := safefs.ParseRelativePath(comp); err != nil {
				return errors.New("symbolic link target contains an unsafe path component")
			}
			stack = append(stack, comp)
		}
	}
	return nil
}

// guardEntries validates every archive entry: safe normalized path, link
// target, duplicate/case-fold/Unicode-normalization collision and parent-child
// conflict. It refuses collisions instead of silently merging or overwriting.
func guardEntries(items []IndexedItem) (guardResult, error) {
	var res guardResult
	leaves := make(map[string]string)       // neutral path -> raw path of file/link
	explicitDirs := make(map[string]string) // neutral path -> raw path of explicit dir
	dirSpelling := make(map[string]string)  // neutral dir path -> first original spelling
	conflict := func(raw, msg string) (guardResult, error) {
		return guardResult{}, guardError(CodePathConflict, safePathForError(raw), msg)
	}
	registerDir := func(keys []string, comps []string, raw string) (guardResult, error) {
		for i := 1; i <= len(keys); i++ {
			pk := strings.Join(keys[:i], "/")
			spelling := strings.Join(comps[:i], "/")
			if prev, ok := dirSpelling[pk]; ok {
				if prev != spelling {
					return conflict(raw, "archive contains directory names that collide after case or Unicode normalization")
				}
				continue
			}
			dirSpelling[pk] = spelling
		}
		return guardResult{}, nil
	}
	appendTop := func(name string) {
		for _, top := range res.topLevels {
			if top == name {
				return
			}
		}
		res.topLevels = append(res.topLevels, name)
	}
	for _, item := range items {
		entry := item.Entry
		rel, rootMarker, uerr := normalizeArchivePath(entry.Path)
		if uerr != nil {
			return guardResult{}, uerr
		}
		if rootMarker {
			if entry.Directory && entry.LinkTarget == "" {
				continue
			}
			return guardResult{}, unsafePathError(CodeUnsafePath, entry.Path, "archive root entry is not a directory")
		}
		if entry.Directory && entry.LinkTarget != "" {
			return guardResult{}, unsafePathError(CodeUnsafeLink, entry.Path, "directory entry also carries a link target")
		}
		kind := safefs.OutputFile
		switch {
		case entry.Directory:
			kind = safefs.OutputDir
		case entry.LinkTarget != "":
			kind = safefs.OutputSymlink
			if lerr := validateArchiveLink(rel, entry.LinkTarget); lerr != nil {
				return guardResult{}, unsafePathError(CodeUnsafeLink, entry.Path, lerr.Error())
			}
		}
		parsed, perr := safefs.ParseRelativePath(rel)
		if perr != nil {
			return guardResult{}, unsafePathError(CodeUnsafePath, entry.Path, "archive entry path is not a safe relative path")
		}
		comps := strings.Split(rel, "/")
		keys := make([]string, len(comps))
		for i, comp := range comps {
			keys[i] = neutralComponent(comp)
		}
		key := strings.Join(keys, "/")
		for i := 1; i < len(keys); i++ {
			pk := strings.Join(keys[:i], "/")
			if _, bad := leaves[pk]; bad {
				return conflict(entry.Path, "archive entry path is below another entry that is a file or link")
			}
		}
		if kind == safefs.OutputDir {
			if _, bad := leaves[key]; bad {
				return conflict(entry.Path, "archive contains duplicate or colliding entry paths")
			}
			if _, dup := explicitDirs[key]; dup {
				return conflict(entry.Path, "archive contains duplicate entry paths")
			}
			explicitDirs[key] = entry.Path
			if _, cerr := registerDir(keys[:len(keys)-1], comps[:len(comps)-1], entry.Path); cerr != nil {
				return guardResult{}, cerr
			}
			if _, cerr := registerDir(keys, comps, entry.Path); cerr != nil {
				return guardResult{}, cerr
			}
		} else {
			if _, bad := leaves[key]; bad {
				return conflict(entry.Path, "archive contains duplicate or colliding entry paths")
			}
			if _, bad := explicitDirs[key]; bad {
				return conflict(entry.Path, "archive contains duplicate or colliding entry paths")
			}
			if _, bad := dirSpelling[key]; bad {
				return conflict(entry.Path, "archive entry path is also used as a parent directory by another entry")
			}
			leaves[key] = entry.Path
			if _, cerr := registerDir(keys[:len(keys)-1], comps[:len(comps)-1], entry.Path); cerr != nil {
				return guardResult{}, cerr
			}
		}
		res.entries = append(res.entries, guardedEntry{Index: item.Index, Path: parsed, Kind: kind, LinkTarget: entry.LinkTarget})
		appendTop(comps[0])
	}
	res.empty = len(res.entries) == 0
	if len(res.topLevels) == 1 {
		res.singleName = res.topLevels[0]
		top := res.singleName
		for _, e := range res.entries {
			p := e.Path.String()
			if p == top && e.Kind == safefs.OutputDir {
				res.singleDir = true
			}
			if strings.HasPrefix(p, top+"/") {
				res.singleDir = true
			}
		}
	}
	return res, nil
}

// stripTopLevel removes one single top-level directory from every entry. It
// implements Extract-To's "-spe" behavior: the archive-named container becomes
// the extraction root, so the archive's single root directory is not repeated
// inside it.
func stripTopLevel(g guardResult, top string) guardResult {
	out := guardResult{empty: true}
	prefix := top + "/"
	for _, e := range g.entries {
		p := e.Path.String()
		if p == top {
			continue
		}
		if !strings.HasPrefix(p, prefix) {
			out.entries = append(out.entries, e)
		} else {
			rel, err := safefs.ParseRelativePath(strings.TrimPrefix(p, prefix))
			if err != nil {
				continue
			}
			e.Path = rel
			out.entries = append(out.entries, e)
		}
		out.empty = false
	}
	for _, e := range out.entries {
		first := strings.SplitN(e.Path.String(), "/", 2)[0]
		seen := false
		for _, top := range out.topLevels {
			if top == first {
				seen = true
				break
			}
		}
		if !seen {
			out.topLevels = append(out.topLevels, first)
		}
	}
	return out
}
