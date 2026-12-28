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
