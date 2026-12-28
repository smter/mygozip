package archive

import (
	"fmt"
	"strings"
)

// Stable reasons reported for runtime read-format extension normalization.
// Only syntactically invalid / unverified simple tokens are rejected: valid
// tokens shared by several handlers stay in the metadata as a candidate set
// registered once by MyGoZip, because the host can probe multiple handlers
// and the final application decides the actual format.
const (
	RuntimeExtensionReasonInvalidSimpleToken = "invalid-simple-token"
	RuntimeFormatReasonRegistrationExcluded  = "registration-excluded"
	RuntimeFormatReasonHashHandler           = "hash-handler-not-format"
	RuntimeFormatReasonNotExtractable        = "not-extractable"
)

// maxRuntimeExtensionTokenLength bounds one simple extension token.
const maxRuntimeExtensionTokenLength = 16

// runtimeRegistrationExcludedFormatNames lists handlers that are deliberately
// compiled out of the production registration because they are fixture-
// unverified or platform-only. They are recognized so a snapshot containing
// them is reported as registration-excluded instead of being guessed into an
// association format.
var runtimeRegistrationExcludedFormatNames = map[string]bool{
	"windows overlay filter":     true,
	"windows storage spaces":     true,
	"windows side-by-side (sxs)": true,
	"windows side-by-side":       true,
	"wof":                        true,
	"storage spaces":             true,
	"sxs":                        true,
}

// RuntimeExtensionRejection names one raw extension token that was not
// eligible for association metadata and the stable reason it was rejected.
type RuntimeExtensionRejection struct {
	Extension string
	Reason    string
}

// RuntimeExtensionCandidate records a valid simple extension claimed by more
// than one association format. The candidate set is preserved for runtime
// probing; the token itself is registered once by MyGoZip (in the static
// alias owner when one exists, otherwise in the shared extension document
// type). No candidate is selected as the definitive format hint.
type RuntimeExtensionCandidate struct {
	Extension        string
	CandidateFormats []Format
	StaticOwner      Format
}

// RuntimeFormatReadExtension is one runtime-reported format normalized into
// the catalog's canonical format identifier. Readable means the format is a
// production read handler that may be registered for read/Open With
// metadata. It is derived from the worker's CanExtract flag, which reports
// read/open handler support (CreateInArchive on macOS, every registered Core
// handler on Windows) rather than probing a specific archive; it is not a
// promise that a particular extraction succeeds. The handler profile of this
// metadata is read-only: a runtime canUpdate flag is never turned into a
// write association claim.
type RuntimeFormatReadExtension struct {
	RuntimeName          string
	Format               Format
	AssociationFormat    Format
	Readable             bool
	RegistrationExcluded bool
	RejectionReason      string
	Extensions           []string // isolated valid simple extensions contributed by this handler
	SharedExtensions     []string // valid simple extensions shared with other handlers (candidates)
	Rejected             []RuntimeExtensionRejection
}

// RuntimeExtensionGroup is one association-format bucket after static alias
// and runtime extension merging. RAR5 shares the RAR bucket (and its .rar/.r00
// extensions) instead of creating a duplicate document type. Extensions are
// isolated registration tokens owned by this format; SharedExtensions lists
// candidate tokens claimed by this format that are registered elsewhere
// (shared document type or static alias owner).
type RuntimeExtensionGroup struct {
	Format           Format
	RuntimeNames     []string
	StaticCatalog    bool
	Extensions       []string
	SharedExtensions []string
}

// RuntimeExtensionSummary reports complete coverage of the snapshot: every
// format record is represented in Formats even when it is rejected, so a
// smaller association set can never be passed off as the whole runtime.
type RuntimeExtensionSummary struct {
	TotalFormats        int
	MappedFormats       int
	ReadableFormats     int
	ExcludedFormats     int
	AssociationFormats  int
	DocumentTypeFormats int
	SharedDocumentTypes int
	IsolatedExtensions  int
	SharedExtensions    int
	EligibleExtensions  int
	RejectedExtensions  int
}

// RuntimeExtensionCatalog is the normalized runtime read-format metadata.
type RuntimeExtensionCatalog struct {
	Formats []RuntimeFormatReadExtension
	Groups  []RuntimeExtensionGroup
	Shared  []RuntimeExtensionCandidate
	Summary RuntimeExtensionSummary
}

func runtimeSimpleExtension(ext string) bool {
	if ext == "" || len(ext) > maxRuntimeExtensionTokenLength {
		return false
	}
	for i := 0; i < len(ext); i++ {
		c := ext[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}

func runtimeFormatNameValid(name string) bool {
	if name == "" || len(name) > 128 || strings.TrimSpace(name) != name {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c < 0x20 || c == 0x7f {
			return false
		}
	}
	return true
}

func runtimeAssocFormat(format Format) Format {
	if format == FormatRar5 {
		return FormatRar
	}
	return format
}

type runtimeRawToken struct {
	text  string
	valid bool
}

// BuildRuntimeExtensionCatalog normalizes RuntimeFormat.Extensions from a
// runtime capability snapshot. Only snapshot.Formats can contribute formats:
// codec and hasher records are never converted into archive formats. Unknown
// descriptive format names and duplicate format names are errors; known
// unregistered handlers (WOF/Windows Storage Spaces/SxS) are reported as
// registration-excluded and never become association metadata.
func BuildRuntimeExtensionCatalog(snapshot RuntimeSnapshot) (RuntimeExtensionCatalog, error) {
	type groupBuilder struct {
		format        Format
		static        bool
		runtimeNames  []string
		staticExts    []string
		runtimeTokens []string
		tokenSeen     map[string]bool
	}
	groupIndex := map[Format]int{}
	staticOwner := map[string]Format{}
	var builders []*groupBuilder
	for _, group := range simpleFormatExtensions {
		if _, dup := groupIndex[group.Format]; dup {
			return RuntimeExtensionCatalog{}, fmt.Errorf("static extension table repeats format %q", group.Format)
		}
		for _, ext := range group.Extensions {
			if owner, dup := staticOwner[ext]; dup {
				return RuntimeExtensionCatalog{}, fmt.Errorf("static extension %q is owned by both %q and %q", ext, owner, group.Format)
			}
			staticOwner[ext] = group.Format
		}
	}
	// Static groups keep their catalog order so the original 20 aliases
	// remain the stable prefix of every generated extension list.
	for _, group := range simpleFormatExtensions {
		builders = append(builders, &groupBuilder{
			format:     group.Format,
			static:     true,
			staticExts: append([]string(nil), group.Extensions...),
			tokenSeen:  map[string]bool{},
		})
		groupIndex[group.Format] = len(builders) - 1
	}
	type recordState struct {
		entry  RuntimeFormatReadExtension
		tokens []runtimeRawToken
	}
	states := make([]*recordState, len(snapshot.Formats))
	seenNames := make(map[string]bool, len(snapshot.Formats))
	for i, rf := range snapshot.Formats {
		if !runtimeFormatNameValid(rf.Name) {
			return RuntimeExtensionCatalog{}, fmt.Errorf("runtime format name %q is invalid", rf.Name)
		}
		key := strings.ToLower(rf.Name)
		if seenNames[key] {
			return RuntimeExtensionCatalog{}, fmt.Errorf("duplicate runtime format name %q", rf.Name)
		}
		seenNames[key] = true
		st := &recordState{entry: RuntimeFormatReadExtension{RuntimeName: rf.Name}}
		states[i] = st
		if runtimeRegistrationExcludedFormatNames[strings.ToLower(rf.Name)] {
			st.entry.RegistrationExcluded = true
			st.entry.RejectionReason = RuntimeFormatReasonRegistrationExcluded
			continue
		}
		format, ok := FormatForRuntimeName(rf.Name)
		if !ok {
			return RuntimeExtensionCatalog{}, fmt.Errorf("unmapped runtime format name %q", rf.Name)
		}
		assoc := runtimeAssocFormat(format)
		st.entry.Format = format
		st.entry.AssociationFormat = assoc
		if rf.IsHashHandler {
			st.entry.RejectionReason = RuntimeFormatReasonHashHandler
			continue
		}
		if !rf.CanExtract {
			st.entry.RejectionReason = RuntimeFormatReasonNotExtractable
			continue
		}
		st.entry.Readable = true
		index, ok := groupIndex[assoc]
		if !ok {
			builders = append(builders, &groupBuilder{format: assoc, tokenSeen: map[string]bool{}})
			index = len(builders) - 1
			groupIndex[assoc] = index
		}
		gb := builders[index]
		gb.runtimeNames = append(gb.runtimeNames, rf.Name)
		seenRaw := make(map[string]bool, len(rf.Extensions))
		for _, raw := range rf.Extensions {
			if seenRaw[raw] {
				continue
			}
			seenRaw[raw] = true
			valid := runtimeSimpleExtension(raw)
			st.tokens = append(st.tokens, runtimeRawToken{text: raw, valid: valid})
			if !valid {
				continue
			}
			if !gb.tokenSeen[raw] {
				gb.tokenSeen[raw] = true
				gb.runtimeTokens = append(gb.runtimeTokens, raw)
			}
		}
	}
	claims := make(map[string]map[Format]bool)
	addClaim := func(ext string, f Format) {
		if claims[ext] == nil {
			claims[ext] = make(map[Format]bool)
		}
		claims[ext][f] = true
	}
	for _, gb := range builders {
		for _, ext := range gb.staticExts {
			addClaim(ext, gb.format)
		}
		for _, ext := range gb.runtimeTokens {
			addClaim(ext, gb.format)
		}
	}
	// Candidate sets preserve every claiming association format in group order.
	sharedCandidates := map[string]*RuntimeExtensionCandidate{}
	var sharedOrder []string
	for _, gb := range builders {
		for _, ext := range gb.runtimeTokens {
			if len(claims[ext]) <= 1 {
				continue
			}
			if _, ok := sharedCandidates[ext]; !ok {
				sharedOrder = append(sharedOrder, ext)
				sharedCandidates[ext] = &RuntimeExtensionCandidate{Extension: ext}
			}
		}
	}
	for _, gb := range builders {
		for _, ext := range gb.staticExts {
			if len(claims[ext]) <= 1 {
				continue
			}
			if _, ok := sharedCandidates[ext]; !ok {
				sharedOrder = append(sharedOrder, ext)
				sharedCandidates[ext] = &RuntimeExtensionCandidate{Extension: ext}
			}
		}
	}
	for _, gb := range builders {
		for _, ext := range sharedOrder {
			if !claims[ext][gb.format] {
				continue
			}
			candidate := sharedCandidates[ext]
			candidate.CandidateFormats = append(candidate.CandidateFormats, gb.format)
			if owner, ok := staticOwner[ext]; ok {
				candidate.StaticOwner = owner
			}
		}
	}
	shared := make([]RuntimeExtensionCandidate, 0, len(sharedOrder))
	for _, ext := range sharedOrder {
		shared = append(shared, *sharedCandidates[ext])
	}
	groupClass := make([]map[string]string, len(builders)) // token -> "isolated"|"shared"
	groups := make([]RuntimeExtensionGroup, len(builders))
	for i, gb := range builders {
		class := make(map[string]string, len(gb.runtimeTokens))
		exts := append([]string(nil), gb.staticExts...)
		inFinal := make(map[string]bool, len(exts))
		for _, ext := range exts {
			inFinal[ext] = true
		}
		var sharedExts []string
		inShared := make(map[string]bool)
		for _, ext := range gb.runtimeTokens {
			if len(claims[ext]) > 1 {
				class[ext] = "shared"
				if !inShared[ext] {
					inShared[ext] = true
					sharedExts = append(sharedExts, ext)
				}
				if owner, ok := staticOwner[ext]; ok && owner == gb.format {
					// The static alias stays registered under its static owner;
					// the candidate set is still reported for every handler.
					continue
				}
				continue
			}
			class[ext] = "isolated"
			if !inFinal[ext] {
				inFinal[ext] = true
				exts = append(exts, ext)
			}
		}
		for _, ext := range gb.staticExts {
			if len(claims[ext]) > 1 {
				class[ext] = "shared"
				if !inShared[ext] {
					inShared[ext] = true
					sharedExts = append(sharedExts, ext)
				}
			}
		}
		groupClass[i] = class
		groups[i] = RuntimeExtensionGroup{
			Format:           gb.format,
			RuntimeNames:     append([]string(nil), gb.runtimeNames...),
			StaticCatalog:    gb.static,
			Extensions:       exts,
			SharedExtensions: sharedExts,
		}
	}
	catalog := RuntimeExtensionCatalog{Formats: make([]RuntimeFormatReadExtension, 0, len(snapshot.Formats)), Groups: groups, Shared: shared}
	for _, st := range states {
		if st.entry.Readable {
			class := groupClass[groupIndex[st.entry.AssociationFormat]]
			seenEligible := map[string]bool{}
			seenShared := map[string]bool{}
			for _, token := range st.tokens {
				if !token.valid {
					st.entry.Rejected = append(st.entry.Rejected, RuntimeExtensionRejection{Extension: token.text, Reason: RuntimeExtensionReasonInvalidSimpleToken})
					continue
				}
				if class[token.text] == "shared" {
					if !seenShared[token.text] {
						seenShared[token.text] = true
						st.entry.SharedExtensions = append(st.entry.SharedExtensions, token.text)
					}
					continue
				}
				if !seenEligible[token.text] {
					seenEligible[token.text] = true
					st.entry.Extensions = append(st.entry.Extensions, token.text)
				}
			}
		}
		catalog.Formats = append(catalog.Formats, st.entry)
	}
	summary := RuntimeExtensionSummary{TotalFormats: len(snapshot.Formats)}
	for _, entry := range catalog.Formats {
		if entry.Format != "" {
			summary.MappedFormats++
		}
		if entry.Readable {
			summary.ReadableFormats++
		}
		if entry.RegistrationExcluded {
			summary.ExcludedFormats++
		}
		summary.RejectedExtensions += len(entry.Rejected)
	}
	summary.AssociationFormats = len(groups)
	for _, group := range groups {
		if len(group.Extensions) > 0 {
			summary.DocumentTypeFormats++
		}
		summary.IsolatedExtensions += len(group.Extensions)
	}
	if len(shared) > 0 {
		summary.SharedExtensions = len(shared)
		for _, candidate := range shared {
			if candidate.StaticOwner == "" {
				summary.SharedDocumentTypes = 1
				break
			}
		}
	}
	summary.EligibleExtensions = summary.IsolatedExtensions + summary.SharedExtensions
	// A shared extension registered under an explicit static alias owner is
	// already counted in IsolatedExtensions; do not double count it.
	for _, candidate := range shared {
		if candidate.StaticOwner != "" {
			summary.EligibleExtensions--
		}
	}
	catalog.Summary = summary
	return catalog, nil
}
