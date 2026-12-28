//go:build darwin || linux || windows

package safefs

import (
	"errors"
	"strings"
)

const (
	// maxPlannedLinkDepth bounds planned links expanded along one resolution path.
	// The lowest supported OS symlink limit is 32; 31 nested planned links
	// leaves room for the final resolution and keeps accepted chains resolvable.
	maxPlannedLinkDepth = 31
	// maxPlannedLinkExpansions bounds planned-link expansions while resolving one link.
	maxPlannedLinkExpansions = 1024
	// maxLinkBatchExpansions bounds planned-link expansions over one commit batch.
	maxLinkBatchExpansions = 65536
)

// plannedEntry is one immutable entry of the approved output mapping. Keys are
// neutralComponent-joined paths so a target that addresses a planned entry with
// different case or Unicode normalization resolves it the same way on
// case-insensitive and normalization-insensitive filesystems.
type plannedEntry struct {
	key      string
	exact    string
	kind     OutputKind
	explicit bool
	path     RelativePath
	target   string
	parts    []string
}

type linkBatch struct {
	byKey map[string]*plannedEntry
	links []*plannedEntry
	root  dirHandle
}

// buildLinkBatch indexes every approved mapping entry and every implicit parent
// directory once. It rejects neutral-key collisions defensively; callers run
// ValidateOutputMapping first.
func buildLinkBatch(root dirHandle, files []OutputMappingFile) (*linkBatch, error) {
	b := &linkBatch{byKey: make(map[string]*plannedEntry, len(files)*2), root: root}
	for i := range files {
		m := files[i]
		comps := m.Path.components()
		for n := 1; n < len(comps); n++ {
			key := neutralJoin(comps[:n])
			exact := strings.Join(comps[:n], "/")
			if e, ok := b.byKey[key]; ok {
				if e.kind != OutputDir || e.exact != exact {
					return nil, failf("validate planned links", m.Path.String(), ErrPathCollision, "implicit parent %q collides with %s entry %q", exact, e.kind, e.exact)
				}
				continue
			}
			b.byKey[key] = &plannedEntry{key: key, exact: exact, kind: OutputDir}
		}
		key := collisionKey(m.Path)
		exact := m.Path.String()
		if e, ok := b.byKey[key]; ok {
			if e.kind == OutputDir && !e.explicit && m.Kind == OutputDir && e.exact == exact {
				e.explicit = true
				continue
			}
			return nil, failf("validate planned links", exact, ErrPathCollision, "collides with %s entry %q", e.kind, e.exact)
		}
		e := &plannedEntry{key: key, exact: exact, kind: m.Kind, explicit: true, path: m.Path}
		if m.Kind == OutputSymlink {
			parts, err := linkTargetComponents(m.Path, m.LinkTarget)
			if err != nil {
				return nil, err
			}
			e.target = m.LinkTarget
			e.parts = parts
			b.links = append(b.links, e)
		}
		b.byKey[key] = e
	}
	return b, nil
}

type walkFrameKind uint8

const (
	frameExisting walkFrameKind = iota
	frameWillCreate
	frameMissing
)

type linkFrame struct {
	kind walkFrameKind
	dir  dirHandle
}

// linkWalk validates one approved link target in OS traversal order against
// the existing tree plus the immutable planned index. Frames track where the
// unresolved path currently is: an opened real directory, a missing directory
// that commit will create as a real directory, or an unknown missing component.
type linkWalk struct {
	batch  *linkBatch
	path   string
	stack  []string
	frames []linkFrame
}

func newLinkWalk(batch *linkBatch, p RelativePath) *linkWalk {
	return &linkWalk{
		batch:  batch,
		path:   p.String(),
		frames: []linkFrame{{kind: frameExisting, dir: batch.root}},
	}
}

func (w *linkWalk) close() {
	for i := 1; i < len(w.frames); i++ {
		if d := w.frames[i].dir; d != nil {
			d.close()
		}
	}
	w.frames = nil
}

func neutralChild(stack []string, comp string) string {
	parts := make([]string, 0, len(stack)+1)
	parts = append(parts, stack...)
	parts = append(parts, comp)
	return neutralJoin(parts)
}

func (w *linkWalk) pushExisting(d dirHandle, comp string) {
	w.stack = append(w.stack, comp)
	w.frames = append(w.frames, linkFrame{kind: frameExisting, dir: d})
}

func (w *linkWalk) pushMissing(comp string, kind walkFrameKind) {
	w.stack = append(w.stack, comp)
	w.frames = append(w.frames, linkFrame{kind: kind})
}

func (w *linkWalk) popParent() error {
	if len(w.frames) == 1 {
		return failf("validate link target path", w.path, ErrPathChanged, "link target escapes the root after resolving planned links")
	}
	last := w.frames[len(w.frames)-1]
	if last.kind == frameMissing {
		return failf("validate link target path", w.path, ErrPathChanged, "link target has a parent step after an unverified missing component")
	}
	w.frames = w.frames[:len(w.frames)-1]
	w.stack = w.stack[:len(w.stack)-1]
	if last.dir != nil {
		if err := last.dir.close(); err != nil {
			return fail("validate link target path", w.path, nil, err)
		}
	}
	return nil
}

// openLinkParents checks that a planned link's parent path can only resolve to
// real directories or directories commit will create, and that the link path
// itself is currently free. Existing symlinks, reparse points, files in a
// parent position, and any entry at the link path reject the batch.
func (w *linkWalk) openLinkParents(link *plannedEntry) error {
	comps := link.path.components()
	for _, comp := range comps[:len(comps)-1] {
		key := neutralChild(w.stack, comp)
		if entry := w.batch.byKey[key]; entry != nil && entry.kind != OutputDir {
			return failf("validate planned links", w.path, ErrPathChanged, "link parent %q is a planned %s, not a directory", entry.exact, entry.kind)
		}
		parent := w.frames[len(w.frames)-1]
		if parent.kind == frameExisting {
			d, err := parent.dir.openDir(comp)
			if err == nil {
				w.pushExisting(d, comp)
				continue
			}
			if !errors.Is(err, ErrNotFound) {
				return fail("validate planned links", w.path, ErrPathChanged, err)
			}
		} else if parent.kind == frameMissing {
			return failf("validate planned links", w.path, ErrPathChanged, "link parent %q is below an unverified missing directory", comp)
		}
		w.pushMissing(comp, frameWillCreate)
	}
	if parent := w.frames[len(w.frames)-1]; parent.kind == frameExisting {
		if _, err := parent.dir.inspect(comps[len(comps)-1]); err == nil {
			return failf("validate planned links", w.path, ErrExists, "planned link path already exists")
		} else if !errors.Is(err, ErrNotFound) {
			return fail("validate planned links", w.path, nil, err)
		}
	}
	return nil
}

// resolveParts walks parts in OS order. following reports whether components
// after this sequence still need the resolved location to be a directory, and
// suffixHasParent reports whether a ".." occurs anywhere after this sequence.
// When a planned link is met, its raw target is resolved from the link's parent
// state and the caller's remaining components then continue from the result.
func (w *linkWalk) resolveParts(parts []string, following, suffixHasParent bool, owner *plannedEntry, active map[string]bool, budget, total *int, deps map[string]map[string]bool) error {
	laterParent := make([]bool, len(parts))
	seen := suffixHasParent
	for i := len(parts) - 1; i >= 0; i-- {
		laterParent[i] = seen
		if parts[i] == ".." {
			seen = true
		}
	}
	for i, comp := range parts {
		switch comp {
		case ".":
			continue
		case "..":
			if err := w.popParent(); err != nil {
				return err
			}
			continue
		}
		final := i == len(parts)-1 && !following
		top := w.frames[len(w.frames)-1]
		key := neutralChild(w.stack, comp)
		if top.kind == frameExisting {
			info, err := top.dir.inspect(comp)
			if err == nil {
				switch info.Kind {
				case OutputDir:
					if final {
						return nil
					}
					next, oerr := top.dir.openDir(comp)
					if oerr != nil {
						return fail("validate link target path", w.path, ErrPathChanged, oerr)
					}
					w.pushExisting(next, comp)
					continue
				case OutputFile:
					if final {
						return nil
					}
					return failf("validate link target path", w.path, ErrPathChanged, "link target traverses existing file %q as a directory", comp)
				default:
					return failf("validate link target path", w.path, ErrPathChanged, "link target resolves through or to existing %s %q", info.Kind, comp)
				}
			}
			if !errors.Is(err, ErrNotFound) {
				return fail("validate link target path", w.path, nil, err)
			}
		}
		entry := w.batch.byKey[key]
		if top.kind == frameMissing && entry != nil {
			return failf("validate link target path", w.path, ErrPathChanged, "planned %s %q is below an unverified missing component", entry.kind, entry.exact)
		}
		if entry == nil {
			if laterParent[i] {
				return failf("validate link target path", w.path, ErrPathChanged, "link target has a parent step after missing component %q; cannot verify it stays inside the root", comp)
			}
			if final {
				return nil
			}
			w.pushMissing(comp, frameMissing)
			continue
		}
		switch entry.kind {
		case OutputDir:
			if final {
				return nil
			}
			w.pushMissing(comp, frameWillCreate)
		case OutputFile:
			if final {
				return nil
			}
			return failf("validate link target path", w.path, ErrPathChanged, "link target traverses planned file %q as a directory", entry.exact)
		case OutputSymlink:
			if active[entry.key] {
				return failf("validate link target path", w.path, ErrPathChanged, "planned link cycle detected at %q", entry.exact)
			}
			if len(active) >= maxPlannedLinkDepth {
				return failf("validate link target path", w.path, ErrPathChanged, "planned link chain exceeds depth %d through %q", maxPlannedLinkDepth, entry.exact)
			}
			if deps[owner.key] == nil {
				deps[owner.key] = make(map[string]bool)
			}
			deps[owner.key][entry.key] = true
			*budget++
			if *budget > maxPlannedLinkExpansions {
				return failf("validate link target path", w.path, ErrPathChanged, "planned link expansions exceed %d", maxPlannedLinkExpansions)
			}
			*total++
			if *total > maxLinkBatchExpansions {
				return failf("validate link target path", w.path, ErrPathChanged, "planned link batch expansions exceed %d", maxLinkBatchExpansions)
			}
			active[entry.key] = true
			err := w.resolveParts(entry.parts, i < len(parts)-1 || following, laterParent[i], owner, active, budget, total, deps)
			delete(active, entry.key)
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// publishOrder returns the approved links with every dependency before the
// links that resolve through it, preserving mapping order among ready entries.
func (b *linkBatch) publishOrder(deps map[string]map[string]bool) ([]*plannedEntry, error) {
	n := len(b.links)
	indeg := make(map[string]int, n)
	for _, l := range b.links {
		indeg[l.key] = len(deps[l.key])
	}
	dependents := make(map[string][]string, n)
	for dependent, set := range deps {
		for dep := range set {
			dependents[dep] = append(dependents[dep], dependent)
		}
	}
	done := make(map[string]bool, n)
	order := make([]*plannedEntry, 0, n)
	for len(order) < n {
		progressed := false
		for _, l := range b.links {
			if done[l.key] || indeg[l.key] != 0 {
				continue
			}
			done[l.key] = true
			order = append(order, l)
			for _, next := range dependents[l.key] {
				indeg[next]--
			}
			progressed = true
		}
		if !progressed {
			return nil, failf("validate planned links", "", ErrPathChanged, "planned link dependency cycle detected")
		}
	}
	return order, nil
}

// validatePlannedLinks validates the whole approved link batch against the
// existing target tree and the immutable planned index before any link is
// published. Existing directories and files may be present; existing links,
// reparse points, invalid parents, occupied planned link paths, cycles, and
// excessive depth reject the batch.
func validatePlannedLinks(root dirHandle, files []OutputMappingFile) ([]*plannedEntry, error) {
	b, err := buildLinkBatch(root, files)
	if err != nil {
		return nil, err
	}
	if len(b.links) == 0 {
		return nil, nil
	}
	for _, l := range b.links {
		w := newLinkWalk(b, l.path)
		err := w.openLinkParents(l)
		w.close()
		if err != nil {
			return nil, err
		}
	}
	deps := make(map[string]map[string]bool, len(b.links))
	total := 0
	for _, l := range b.links {
		w := newLinkWalk(b, l.path)
		if err := w.openLinkParents(l); err != nil {
			w.close()
			return nil, err
		}
		active := map[string]bool{l.key: true}
		budget := 0
		err := w.resolveParts(l.parts, false, false, l, active, &budget, &total, deps)
		w.close()
		if err != nil {
			return nil, err
		}
	}
	return b.publishOrder(deps)
}
