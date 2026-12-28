//go:build darwin || linux || windows

package safefs

import (
	"errors"
)

// Commit validates the staged tree against files and publishes each entry into
// the target root with handle-relative operations. On error it stops before
// the failing entry; earlier entries remain published and the result counts
// them. Commit does not remove the staging directory; call [Root.Cleanup]
// afterwards, including after an error or cancellation.
func (r *Root) Commit(stage *Stage, files []OutputMappingFile) (CommitResult, error) {
	var res CommitResult
	if stage == nil {
		return res, failf("commit", "", ErrNotOwner, "nil stage")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.dir == nil {
		return res, fail("commit", "", ErrClosed, nil)
	}
	stage.mu.Lock()
	defer stage.mu.Unlock()
	if stage.root != r {
		return res, fail("commit", "", ErrNotOwner, nil)
	}
	if stage.cleaned {
		return res, fail("commit", stage.name, ErrClosed, nil)
	}
	if stage.closed || stage.dir == nil {
		return res, fail("commit", stage.name, ErrClosed, nil)
	}
	if err := ValidateOutputMapping(files); err != nil {
		return res, err
	}
	for _, m := range files {
		if m.Kind == OutputSymlink && symlinkUnsupported() {
			return res, fail("commit", m.Path.String(), ErrUnsupported, nil)
		}
	}

	rid, err := r.dir.identity()
	if err != nil {
		return res, fail("commit", "", nil, err)
	}
	if rid != r.id {
		return res, fail("commit", "", ErrPathChanged, errors.New("root directory identity changed"))
	}
	sid, err := stage.dir.identity()
	if err != nil {
		return res, fail("commit", stage.name, nil, err)
	}
	if sid != stage.id {
		return res, fail("commit", stage.name, ErrPathChanged, errors.New("stage directory identity changed"))
	}

	if err := verifyStage(stage.dir, files); err != nil {
		return res, err
	}

	for _, m := range files {
		if m.Kind != OutputDir {
			continue
		}
		created, cerr := ensureTargetDir(r.dir, m.Path)
		res.Dirs += created
		if cerr != nil {
			return res, fail("commit", m.Path.String(), nil, cerr)
		}
	}
	for _, m := range files {
		if m.Kind != OutputFile {
			continue
		}
		created, cerr := commitFile(r.dir, stage.dir, m)
		res.Dirs += created
		if cerr != nil {
			return res, cerr
		}
		res.Files++
	}
	for _, m := range files {
		if m.Kind != OutputSymlink {
			continue
		}
		created, cerr := commitLink(r.dir, stage.dir, m)
		res.Dirs += created
		if cerr != nil {
			return res, cerr
		}
		res.Links++
	}
	return res, nil
}

func ensureTargetDir(rootDir dirHandle, p RelativePath) (int, error) {
	cur := rootDir
	owned := false
	created := 0
	for _, comp := range p.components() {
		next, wasCreated, err := openOrCreateDir(cur, comp, 0o755)
		if err != nil {
			if owned {
				cur.close()
			}
			return created, err
		}
		if wasCreated {
			created++
		}
		if owned {
			cur.close()
		}
		cur = next
		owned = true
	}
	if owned {
		if err := cur.close(); err != nil {
			return created, err
		}
	}
	return created, nil
}

func commitFile(rootDir, stageDir dirHandle, m OutputMappingFile) (int, error) {
	path := m.Path.String()
	parent, name, created, err := openParentWrite(rootDir, m.Path)
	if err != nil {
		return created, fail("commit", path, nil, err)
	}
	defer parent.close()

	replace := m.Overwrite.allowsReplace()
	info, ierr := parent.inspect(name)
	switch {
	case ierr == nil:
		if !replace {
			return created, failf("commit", path, ErrExists, "target exists as %s", info.Kind)
		}
		if info.Kind != OutputFile {
			return created, failf("commit", path, ErrPathChanged, "confirmed target is now %s, not a regular file", info.Kind)
		}
		if info.Identity != m.Overwrite.expectedIdentity() {
			return created, failf("commit", path, ErrPathChanged, "target identity differs from the confirmed file")
		}
	case errors.Is(ierr, ErrNotFound):
		if replace {
			return created, failf("commit", path, ErrPathChanged, "confirmed target no longer exists")
		}
	default:
		return created, fail("commit", path, nil, ierr)
	}

	stageParent, stageName, serr := openParentRead(stageDir, m.Path)
	if serr != nil {
		return created, fail("commit", path, ErrStageMismatch, serr)
	}
	sinfo, ierr := stageParent.inspect(stageName)
	if ierr != nil {
		stageParent.close()
		if errors.Is(ierr, ErrNotFound) {
			return created, fail("commit", path, ErrNotStaged, ierr)
		}
		return created, fail("commit", path, ErrStageMismatch, ierr)
	}
	if sinfo.Kind != OutputFile {
		stageParent.close()
		return created, failf("commit", path, ErrStageMismatch, "staged entry is %s, not a regular file", sinfo.Kind)
	}
	rerr := stageParent.rename(stageName, parent, name, replace)
	cerr := stageParent.close()
	if rerr != nil {
		return created, fail("commit", path, nil, rerr)
	}
	if cerr != nil {
		return created, fail("commit", path, nil, cerr)
	}
	return created, nil
}

func commitLink(rootDir, stageDir dirHandle, m OutputMappingFile) (int, error) {
	path := m.Path.String()
	stageParent, stageName, serr := openParentRead(stageDir, m.Path)
	if serr != nil {
		return 0, fail("commit", path, ErrStageMismatch, serr)
	}
	target, lerr := stageParent.readLink(stageName)
	cerr := stageParent.close()
	if lerr != nil {
		if errors.Is(lerr, ErrNotFound) {
			return 0, fail("commit", path, ErrNotStaged, lerr)
		}
		return 0, fail("commit", path, ErrStageMismatch, lerr)
	}
	if cerr != nil {
		return 0, fail("commit", path, nil, cerr)
	}
	if target != m.LinkTarget {
		return 0, failf("commit", path, ErrStageMismatch, "staged link target %q differs from approved %q", target, m.LinkTarget)
	}
	if err := ensureLinkTargetPath(rootDir, m.Path, m.LinkTarget); err != nil {
		return 0, err
	}

	parent, name, created, oerr := openParentWrite(rootDir, m.Path)
	if oerr != nil {
		return created, fail("commit", path, nil, oerr)
	}
	defer parent.close()
	info, ierr := parent.inspect(name)
	if ierr == nil {
		return created, failf("commit", path, ErrExists, "target exists as %s", info.Kind)
	}
	if !errors.Is(ierr, ErrNotFound) {
		return created, fail("commit", path, nil, ierr)
	}
	if err := symlinkAt(parent, name, m.LinkTarget); err != nil {
		return created, fail("commit", path, nil, err)
	}
	return created, nil
}

// ensureLinkTargetPath rejects a safe-looking relative link target when the
// existing target tree would resolve it through or to a link or reparse point.
// A target whose parent path does not exist is a dangling link and is safe
// because no current component can redirect it outside the root.
func ensureLinkTargetPath(rootDir dirHandle, linkPath RelativePath, target string) error {
	comps, err := resolveLinkTarget(linkPath, target)
	if err != nil {
		return err
	}
	if len(comps) == 0 {
		return nil
	}
	cur := rootDir
	owned := false
	for _, comp := range comps[:len(comps)-1] {
		next, oerr := cur.openDir(comp)
		if oerr != nil {
			if owned {
				cur.close()
			}
			if errors.Is(oerr, ErrNotFound) {
				return nil
			}
			return fail("validate link target path", linkPath.String(), ErrPathChanged, oerr)
		}
		if owned {
			cur.close()
		}
		cur = next
		owned = true
	}
	info, ierr := cur.inspect(comps[len(comps)-1])
	if owned {
		cur.close()
	}
	if ierr != nil {
		if errors.Is(ierr, ErrNotFound) {
			return nil
		}
		return fail("validate link target path", linkPath.String(), nil, ierr)
	}
	if info.Kind == OutputSymlink || info.Kind == OutputOther {
		return failf("validate link target path", linkPath.String(), ErrPathChanged, "link target resolves through or to a link or reparse entry")
	}
	return nil
}
