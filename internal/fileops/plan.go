package fileops

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"mygozip/internal/safefs"
)

// parseNewName validates one single-component target name. It rejects path
// separators, dot components, reserved device names, and other names safefs
// cannot safely publish.
func parseNewName(name string) (safefs.RelativePath, error) {
	rel, err := safefs.ParseRelativePath(name)
	if err != nil {
		return rel, fmt.Errorf("%w: invalid name %q: %w", ErrInvalidRequest, name, err)
	}
	if rel.String() != name || strings.Contains(rel.String(), "/") {
		return rel, invalidf("name %q must be a single portable path component", name)
	}
	return rel, nil
}

func normalizeRequest(req Request) (Request, error) {
	if req.Op < OpCreateDir || req.Op > OpDeletePermanent {
		return Request{}, invalidf("unknown operation %d", req.Op)
	}
	if req.Conflict > ConflictSkip {
		return Request{}, invalidf("unknown conflict policy %d", req.Conflict)
	}
	out := Request{Op: req.Op, Name: req.Name, Conflict: req.Conflict}
	if req.TargetDir != "" {
		if !filepath.IsAbs(req.TargetDir) {
			return Request{}, invalidf("target directory %q is not absolute", req.TargetDir)
		}
		out.TargetDir = filepath.Clean(req.TargetDir)
	}
	for _, src := range req.Sources {
		if src == "" || !filepath.IsAbs(src) {
			return Request{}, invalidf("source %q is not an absolute path", src)
		}
		out.Sources = append(out.Sources, filepath.Clean(src))
	}
	switch out.Op {
	case OpCreateDir, OpCreateFile:
		if len(out.Sources) != 0 || out.TargetDir == "" || out.Name == "" {
			return Request{}, invalidf("%s needs TargetDir and Name and no Sources", out.Op)
		}
		if _, err := parseNewName(out.Name); err != nil {
			return Request{}, err
		}
	case OpCopy, OpMove:
		if len(out.Sources) == 0 || out.TargetDir == "" || out.Name != "" {
			return Request{}, invalidf("%s needs Sources and TargetDir and no Name", out.Op)
		}
	case OpRename:
		if len(out.Sources) != 1 || out.TargetDir != "" || out.Name == "" {
			return Request{}, invalidf("rename needs exactly one Source and Name and no TargetDir")
		}
		if _, err := parseNewName(out.Name); err != nil {
			return Request{}, err
		}
	case OpTrash, OpDeletePermanent:
		if len(out.Sources) == 0 || out.TargetDir != "" || out.Name != "" {
			return Request{}, invalidf("%s needs Sources and no TargetDir/Name", out.Op)
		}
		if out.Conflict != ConflictAsk {
			return Request{}, invalidf("%s takes no conflict policy", out.Op)
		}
	}
	return out, nil
}

// Plan builds a read-only preflight description of req. It never writes, never
// calls the trash adapter, and never starts external programs. Conflicts are
// reported in Plan.Conflicts; a caller must call Plan.Confirm before Run.
func (s *Service) Plan(ctx context.Context, req Request) (*Plan, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	norm, err := normalizeRequest(req)
	if err != nil {
		return nil, err
	}
	p := &Plan{req: norm}
	switch norm.Op {
	case OpCreateDir, OpCreateFile:
		err = s.planCreate(ctx, p)
	case OpCopy, OpMove:
		err = s.planTransfer(ctx, p)
	case OpRename:
		err = s.planRename(ctx, p)
	case OpTrash:
		if !s.trashAvailable() {
			return nil, unsupportedf("trash adapter is not configured; trash never falls back to permanent deletion")
		}
		err = s.planRemovals(ctx, p)
	case OpDeletePermanent:
		err = s.planRemovals(ctx, p)
	default:
		err = invalidf("unknown operation %d", norm.Op)
	}
	if err != nil {
		return nil, err
	}
	p.id = p.digest()
	return p, nil
}

func (p *Plan) needsTarget() bool {
	switch p.req.Op {
	case OpCreateDir, OpCreateFile, OpCopy, OpMove, OpRename:
		return true
	default:
		return false
	}
}

func (s *Service) planCreate(ctx context.Context, p *Plan) error {
	root, err := safefs.OpenRoot(p.req.TargetDir, safefs.RootOptions{})
	if err != nil {
		return fmt.Errorf("fileops: open target directory %q: %w", p.req.TargetDir, err)
	}
	defer root.Close()
	if err := ctx.Err(); err != nil {
		return err
	}
	name, err := parseNewName(p.req.Name)
	if err != nil {
		return err
	}
	kind := safefs.OutputDir
	if p.req.Op == OpCreateFile {
		kind = safefs.OutputFile
	}
	targetAbs := filepath.Join(p.req.TargetDir, p.req.Name)
	mapping := []safefs.OutputMappingFile{{Path: name, Kind: kind}}
	if err := safefs.ValidateOutputMapping(mapping); err != nil {
		return fmt.Errorf("%w: target name %q: %w", ErrInvalidRequest, p.req.Name, err)
	}
	item := planItem{
		targetAbs:  targetAbs,
		targetRel:  name.String(),
		targetPath: name,
		kind:       kind,
		mapping:    mapping,
		entries:    1,
	}
	existing, ierr := root.Inspect(name)
	switch {
	case ierr == nil:
		p.conflicts = append(p.conflicts, Conflict{
			Target:      targetAbs,
			Kind:        existing.Kind,
			Identity:    existing.Identity,
			Replaceable: p.req.Op == OpCreateFile && existing.Kind == safefs.OutputFile,
		})
	case errors.Is(ierr, safefs.ErrNotFound):
	default:
		return fmt.Errorf("fileops: inspect target %q: %w", targetAbs, ierr)
	}
	p.rootDir = p.req.TargetDir
	p.rootID = root.Identity()
	p.items = []planItem{item}
	return nil
}

func checkCopyableTree(snap *sourceSnapshot) error {
	for i := range snap.entries {
		if snap.entries[i].kind == safefs.OutputOther {
			return unsupportedf("source entry %q is not a regular file, directory, or symbolic link", snap.absPath(snap.entries[i].rel))
		}
	}
	return nil
}

func (s *Service) planTransfer(ctx context.Context, p *Plan) error {
	root, err := safefs.OpenRoot(p.req.TargetDir, safefs.RootOptions{})
	if err != nil {
		return fmt.Errorf("fileops: open target directory %q: %w", p.req.TargetDir, err)
	}
	defer root.Close()
	targetReal, err := filepath.EvalSymlinks(p.req.TargetDir)
	if err != nil {
		return fmt.Errorf("%w: resolve target directory %q: %w", ErrInvalidRequest, p.req.TargetDir, err)
	}
	items := make([]planItem, 0, len(p.req.Sources))
	snaps := make([]*sourceSnapshot, 0, len(p.req.Sources))
	var allMapping []safefs.OutputMappingFile
	for _, src := range p.req.Sources {
		if err := ctx.Err(); err != nil {
			return err
		}
		snap, err := snapshotSource(ctx, src)
		if err != nil {
			return err
		}
		if err := checkCopyableTree(snap); err != nil {
			return err
		}
		top := &snap.entries[0]
		targetName, err := parseNewName(snap.base)
		if err != nil {
			return err
		}
		targetAbs := filepath.Join(p.req.TargetDir, snap.base)
		targetCanon := filepath.Join(targetReal, snap.base)
		sourceCanon, err := canonicalSourcePath(src)
		if err != nil {
			return fmt.Errorf("%w: resolve source %q: %w", ErrInvalidRequest, src, err)
		}
		same := filepath.Clean(sourceCanon) == filepath.Clean(targetCanon)
		if !same {
			if info, lerr := os.Lstat(targetAbs); lerr == nil && os.SameFile(top.info, info) {
				same = true
			}
		}
		if same {
			return fmt.Errorf("%w: copying or moving %q onto itself is not allowed", ErrSamePath, snap.abs)
		}
		if top.kind == safefs.OutputDir && dirContainsPath(targetReal, top.info) {
			return fmt.Errorf("%w: target directory %q is inside source directory %q", ErrSelfDescend, p.req.TargetDir, snap.abs)
		}
		for _, other := range snaps {
			overlap, oerr := sourcesOverlap(snap, other)
			if oerr != nil {
				return fmt.Errorf("%w: compare source selections: %w", ErrInvalidRequest, oerr)
			}
			if overlap {
				return fmt.Errorf("%w: %q overlaps %q", ErrOverlap, snap.abs, other.abs)
			}
		}
		mapping, err := buildTransferMapping(targetName, snap)
		if err != nil {
			return err
		}
		items = append(items, planItem{
			sourceAbs:  snap.abs,
			targetAbs:  targetAbs,
			targetRel:  targetName.String(),
			targetPath: targetName,
			kind:       top.kind,
			snap:       snap,
			mapping:    mapping,
			entries:    len(snap.entries),
			bytes:      snap.bytes,
		})
		snaps = append(snaps, snap)
		allMapping = append(allMapping, mapping...)
	}
	if err := safefs.ValidateOutputMapping(allMapping); err != nil {
		if errors.Is(err, safefs.ErrPathCollision) {
			return fmt.Errorf("%w: %w", ErrPathCollision, err)
		}
		return fmt.Errorf("%w: validate target paths: %w", ErrInvalidRequest, err)
	}
	for i := range items {
		it := &items[i]
		info, ierr := root.Inspect(it.targetPath)
		switch {
		case ierr == nil:
			replaceable := it.kind == safefs.OutputFile && info.Kind == safefs.OutputFile
			p.conflicts = append(p.conflicts, Conflict{
				Source:      it.sourceAbs,
				Target:      it.targetAbs,
				Kind:        info.Kind,
				Identity:    info.Identity,
				Replaceable: replaceable,
			})
		case errors.Is(ierr, safefs.ErrNotFound):
		default:
			return fmt.Errorf("fileops: inspect target %q: %w", it.targetAbs, ierr)
		}
	}
	p.rootDir = p.req.TargetDir
	p.rootID = root.Identity()
	p.items = items
	return nil
}

func (s *Service) planRename(ctx context.Context, p *Plan) error {
	src := p.req.Sources[0]
	parent := filepath.Dir(src)
	base := filepath.Base(src)
	newName, err := parseNewName(p.req.Name)
	if err != nil {
		return err
	}
	if p.req.Name == base {
		return fmt.Errorf("%w: new name %q equals the current name", ErrSamePath, p.req.Name)
	}
	root, err := safefs.OpenRoot(parent, safefs.RootOptions{})
	if err != nil {
		return fmt.Errorf("fileops: open target directory %q: %w", parent, err)
	}
	defer root.Close()
	if err := ctx.Err(); err != nil {
		return err
	}
	parentReal, err := filepath.EvalSymlinks(parent)
	if err != nil {
		return fmt.Errorf("%w: resolve target directory %q: %w", ErrInvalidRequest, parent, err)
	}
	snap, err := snapshotSource(ctx, src)
	if err != nil {
		return err
	}
	if err := checkCopyableTree(snap); err != nil {
		return err
	}
	top := &snap.entries[0]
	targetAbs := filepath.Join(parent, p.req.Name)
	targetCanon := filepath.Join(parentReal, p.req.Name)
	sourceCanon, err := canonicalSourcePath(src)
	if err != nil {
		return fmt.Errorf("%w: resolve source %q: %w", ErrInvalidRequest, src, err)
	}
	same := filepath.Clean(sourceCanon) == filepath.Clean(targetCanon)
	if !same {
		if info, lerr := os.Lstat(targetAbs); lerr == nil && os.SameFile(top.info, info) {
			same = true
		}
	}
	if same {
		return fmt.Errorf("%w: renaming %q onto itself is not allowed", ErrSamePath, src)
	}
	mapping, err := buildTransferMapping(newName, snap)
	if err != nil {
		return err
	}
	if err := safefs.ValidateOutputMapping(mapping); err != nil {
		if errors.Is(err, safefs.ErrPathCollision) {
			return fmt.Errorf("%w: %w", ErrPathCollision, err)
		}
		return fmt.Errorf("%w: validate target paths: %w", ErrInvalidRequest, err)
	}
	item := planItem{
		sourceAbs:  snap.abs,
		targetAbs:  targetAbs,
		targetRel:  newName.String(),
		targetPath: newName,
		kind:       top.kind,
		snap:       snap,
		mapping:    mapping,
		entries:    len(snap.entries),
		bytes:      snap.bytes,
	}
	info, ierr := root.Inspect(newName)
	switch {
	case ierr == nil:
		replaceable := top.kind == safefs.OutputFile && info.Kind == safefs.OutputFile
		p.conflicts = append(p.conflicts, Conflict{
			Source:      snap.abs,
			Target:      targetAbs,
			Kind:        info.Kind,
			Identity:    info.Identity,
			Replaceable: replaceable,
		})
	case errors.Is(ierr, safefs.ErrNotFound):
	default:
		return fmt.Errorf("fileops: inspect target %q: %w", targetAbs, ierr)
	}
	p.rootDir = parent
	p.rootID = root.Identity()
	p.items = []planItem{item}
	return nil
}

func (s *Service) planRemovals(ctx context.Context, p *Plan) error {
	items := make([]planItem, 0, len(p.req.Sources))
	var snaps []*sourceSnapshot
	for _, src := range p.req.Sources {
		if err := ctx.Err(); err != nil {
			return err
		}
		snap, err := snapshotSource(ctx, src)
		if err != nil {
			return err
		}
		for _, other := range snaps {
			overlap, oerr := sourcesOverlap(snap, other)
			if oerr != nil {
				return fmt.Errorf("%w: compare source selections: %w", ErrInvalidRequest, oerr)
			}
			if overlap {
				return fmt.Errorf("%w: %q overlaps %q", ErrOverlap, snap.abs, other.abs)
			}
		}
		snaps = append(snaps, snap)
		items = append(items, planItem{
			sourceAbs: snap.abs,
			kind:      snap.entries[0].kind,
			snap:      snap,
			entries:   len(snap.entries),
			bytes:     snap.bytes,
		})
	}
	p.items = items
	return nil
}

// buildTransferMapping converts a source snapshot into the safefs output
// mapping rooted at targetName. Every symbolic link is validated inside the
// target root before any write; absolute or escaping links are refused.
func buildTransferMapping(targetName safefs.RelativePath, snap *sourceSnapshot) ([]safefs.OutputMappingFile, error) {
	out := make([]safefs.OutputMappingFile, 0, len(snap.entries))
	for i := range snap.entries {
		e := &snap.entries[i]
		suffix := strings.TrimPrefix(e.rel, snap.base)
		targetRel := targetName.String() + suffix
		rel, err := safefs.ParseRelativePath(targetRel)
		if err != nil {
			return nil, fmt.Errorf("%w: target path for %q is invalid: %w", ErrInvalidRequest, snap.absPath(e.rel), err)
		}
		m := safefs.OutputMappingFile{Path: rel, Kind: e.kind}
		switch e.kind {
		case safefs.OutputFile, safefs.OutputDir:
		case safefs.OutputSymlink:
			m.LinkTarget = e.linkTarget
			if err := safefs.ValidateOutputMapping([]safefs.OutputMappingFile{m}); err != nil {
				return nil, fmt.Errorf("%w: source link %q -> %q cannot be published inside the target root: %w", ErrUnsafeLink, snap.absPath(e.rel), e.linkTarget, err)
			}
		default:
			return nil, unsupportedf("source entry %q is not a regular file, directory, or symbolic link", snap.absPath(e.rel))
		}
		out = append(out, m)
	}
	return out, nil
}

// validate rejects zero, forged, or structurally incomplete plans. A valid plan
// has a normalized request, a target root and items matching its operation, and
// a digest that still binds every planned field. Confirm and Run call it;
// read-only getters never do.
func (p *Plan) validate() error {
	if p == nil {
		return invalidf("nil plan")
	}
	norm, err := normalizeRequest(p.req)
	if err != nil {
		return err
	}
	if norm.Op != p.req.Op || norm.Name != p.req.Name || norm.Conflict != p.req.Conflict || norm.TargetDir != p.req.TargetDir || len(norm.Sources) != len(p.req.Sources) {
		return invalidf("plan request is not normalized")
	}
	for i := range norm.Sources {
		if norm.Sources[i] != p.req.Sources[i] {
			return invalidf("plan request is not normalized")
		}
	}
	if p.needsTarget() {
		if p.rootDir == "" || !filepath.IsAbs(p.rootDir) || p.rootID == (safefs.FileIdentity{}) {
			return invalidf("plan has no valid target root")
		}
		wantRoot := p.req.TargetDir
		if p.req.Op == OpRename {
			wantRoot = filepath.Dir(p.req.Sources[0])
		}
		if p.rootDir != wantRoot {
			return invalidf("plan target root %q does not match request root %q", p.rootDir, wantRoot)
		}
	} else if p.rootDir != "" || p.rootID != (safefs.FileIdentity{}) {
		return invalidf("plan has an unexpected target root")
	}
	switch p.req.Op {
	case OpCreateDir, OpCreateFile, OpRename:
		if len(p.items) != 1 {
			return invalidf("plan for %s must have exactly one item", p.req.Op)
		}
	default:
		if len(p.items) == 0 {
			return invalidf("plan has no items")
		}
		if len(p.items) != len(p.req.Sources) {
			return invalidf("plan item count %d does not match %d sources", len(p.items), len(p.req.Sources))
		}
	}
	for i := range p.items {
		if err := p.validateItem(i); err != nil {
			return err
		}
		switch p.req.Op {
		case OpCopy, OpMove, OpTrash, OpDeletePermanent:
			if p.items[i].sourceAbs != p.req.Sources[i] {
				return invalidf("plan item %d source %q does not match request source %q", i, p.items[i].sourceAbs, p.req.Sources[i])
			}
		case OpRename:
			if p.items[i].sourceAbs != p.req.Sources[0] {
				return invalidf("plan item source %q does not match request source %q", p.items[i].sourceAbs, p.req.Sources[0])
			}
		}
	}
	seen := make(map[string]bool, len(p.conflicts))
	for i := range p.conflicts {
		c := &p.conflicts[i]
		if c.Target == "" || !filepath.IsAbs(c.Target) || c.Identity == (safefs.FileIdentity{}) {
			return invalidf("plan conflict %d has no valid target identity", i)
		}
		if seen[c.Target] {
			return invalidf("plan has duplicate conflict for %q", c.Target)
		}
		seen[c.Target] = true
		switch c.Kind {
		case safefs.OutputFile, safefs.OutputDir, safefs.OutputSymlink, safefs.OutputOther:
		default:
			return invalidf("plan conflict %q has invalid kind %d", c.Target, c.Kind)
		}
		var item *planItem
		for j := range p.items {
			if p.items[j].targetAbs == c.Target {
				item = &p.items[j]
				break
			}
		}
		if item == nil {
			return invalidf("plan conflict target %q is not a planned item", c.Target)
		}
		if c.Source != item.sourceAbs {
			return invalidf("plan conflict source %q does not match item source %q", c.Source, item.sourceAbs)
		}
		replaceableOp := p.req.Op == OpCreateFile || p.req.Op == OpCopy || p.req.Op == OpMove || p.req.Op == OpRename
		wantReplaceable := replaceableOp && c.Kind == safefs.OutputFile && item.kind == safefs.OutputFile
		if c.Replaceable != wantReplaceable {
			return invalidf("plan conflict %q has inconsistent replaceable flag", c.Target)
		}
	}
	if p.id != p.digest() {
		return invalidf("plan digest does not match its contents")
	}
	return nil
}

func (p *Plan) validateItem(i int) error {
	it := &p.items[i]
	invalid := func(format string, args ...any) error {
		return invalidf("plan item %d: %s", i, fmt.Sprintf(format, args...))
	}
	switch p.req.Op {
	case OpCreateDir, OpCreateFile:
		if it.sourceAbs != "" || it.snap != nil {
			return invalid("create item must not carry a source")
		}
		if _, err := parseNewName(p.req.Name); err != nil {
			return err
		}
		wantKind := safefs.OutputDir
		if p.req.Op == OpCreateFile {
			wantKind = safefs.OutputFile
		}
		if it.kind != wantKind || it.targetRel != p.req.Name || it.targetPath.String() != it.targetRel || it.targetAbs != filepath.Join(p.req.TargetDir, p.req.Name) || it.entries != 1 || it.bytes != 0 {
			return invalid("create item does not match the request")
		}
		if len(it.mapping) != 1 || it.mapping[0].Path.String() != it.targetRel || it.mapping[0].Kind != wantKind || it.mapping[0].LinkTarget != "" {
			return invalid("create item mapping does not match the request")
		}
	case OpCopy, OpMove, OpRename:
		snap := it.snap
		if snap == nil || len(snap.entries) == 0 || snap.entries[0].rel != snap.base || it.sourceAbs == "" || it.sourceAbs != snap.abs {
			return invalid("transfer item has no valid source snapshot")
		}
		if err := validateSnapshotEntries(snap, false); err != nil {
			return invalid("%v", err)
		}
		if it.kind != snap.entries[0].kind || it.entries != len(snap.entries) || it.bytes != snap.bytes {
			return invalid("transfer item does not match its source snapshot")
		}
		var wantTargetAbs, wantTargetRel string
		if p.req.Op == OpRename {
			if snap.parent != filepath.Dir(it.sourceAbs) || snap.base != filepath.Base(it.sourceAbs) {
				return invalid("rename snapshot parent/base mismatch")
			}
			wantTargetRel = p.req.Name
			wantTargetAbs = filepath.Join(filepath.Dir(it.sourceAbs), p.req.Name)
		} else {
			wantTargetRel = snap.base
			wantTargetAbs = filepath.Join(p.req.TargetDir, snap.base)
		}
		if it.targetRel != wantTargetRel || it.targetAbs != wantTargetAbs || it.targetPath.String() != it.targetRel {
			return invalid("transfer item target does not match the request")
		}
		if len(it.mapping) != len(snap.entries) || it.mapping[0].Path.String() != it.targetRel || it.mapping[0].Kind != it.kind || it.mapping[0].LinkTarget != snap.entries[0].linkTarget {
			return invalid("transfer item mapping does not match the target")
		}
	case OpTrash, OpDeletePermanent:
		snap := it.snap
		if snap == nil || len(snap.entries) == 0 || snap.entries[0].rel != snap.base || it.sourceAbs == "" || it.sourceAbs != snap.abs || snap.parent != filepath.Dir(it.sourceAbs) || snap.base != filepath.Base(it.sourceAbs) {
			return invalid("removal item has no valid source snapshot")
		}
		if err := validateSnapshotEntries(snap, true); err != nil {
			return invalid("%v", err)
		}
		if it.kind != snap.entries[0].kind || it.entries != len(snap.entries) || it.bytes != snap.bytes {
			return invalid("removal item does not match its source snapshot")
		}
		if it.targetAbs != "" || it.targetRel != "" || it.targetPath.String() != "" || len(it.mapping) != 0 {
			return invalid("removal item must not carry a target")
		}
	default:
		return invalidf("unknown operation %d", p.req.Op)
	}
	return nil
}

func validateSnapshotEntries(snap *sourceSnapshot, allowOther bool) error {
	for i := range snap.entries {
		e := &snap.entries[i]
		if e.rel == "" || e.info == nil {
			return fmt.Errorf("source snapshot entry %d is incomplete", i)
		}
		switch e.kind {
		case safefs.OutputFile, safefs.OutputDir, safefs.OutputSymlink:
		case safefs.OutputOther:
			if !allowOther {
				return fmt.Errorf("source snapshot entry %q cannot be transferred", e.rel)
			}
		default:
			return fmt.Errorf("source snapshot entry %q has invalid kind %d", e.rel, e.kind)
		}
	}
	return nil
}

// digest binds a Confirmation to the complete planned effect, including source
// snapshots, target root identity, mappings, and conflict identities.
func (p *Plan) digest() [32]byte {
	h := sha256.New()
	fmt.Fprintf(h, "fileops-plan-v1\x00op=%d\x00policy=%d\x00", p.req.Op, p.req.Conflict)
	fmt.Fprintf(h, "target=%q\x00name=%q\x00root=%q\x00rootid=%s\x00", p.req.TargetDir, p.req.Name, p.rootDir, p.rootID.String())
	for i := range p.req.Sources {
		fmt.Fprintf(h, "source=%q\x00", p.req.Sources[i])
	}
	for i := range p.items {
		it := &p.items[i]
		fmt.Fprintf(h, "item=%d\x00src=%q\x00dst=%q\x00rel=%q\x00kind=%d\x00entries=%d\x00bytes=%d\x00", i, it.sourceAbs, it.targetAbs, it.targetRel, it.kind, it.entries, it.bytes)
		if it.snap != nil {
			fmt.Fprintf(h, "parent=%q\x00base=%q\x00", it.snap.parent, it.snap.base)
			for j := range it.snap.entries {
				e := &it.snap.entries[j]
				fmt.Fprintf(h, "e=%q\x00k=%d\x00s=%d\x00m=%d\x00l=%q\x00", e.rel, e.kind, e.size, e.info.ModTime().UnixNano(), e.linkTarget)
			}
		}
		for j := range it.mapping {
			m := it.mapping[j]
			fmt.Fprintf(h, "m=%q\x00k=%d\x00l=%q\x00", m.Path.String(), m.Kind, m.LinkTarget)
		}
	}
	for i := range p.conflicts {
		c := p.conflicts[i]
		fmt.Fprintf(h, "c=%q\x00src=%q\x00k=%d\x00id=%s\x00r=%t\x00", c.Target, c.Source, c.Kind, c.Identity.String(), c.Replaceable)
	}
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out
}
