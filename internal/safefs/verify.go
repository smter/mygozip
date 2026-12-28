//go:build darwin || linux || windows

package safefs

import (
	"errors"
	"strings"
)

// verifyStage proves that the staging tree contains exactly the approved
// entries plus the directories needed to hold them, with matching kinds and
// link targets. It never follows a staged link.
func verifyStage(stageDir dirHandle, files []OutputMappingFile) error {
	leaves := make(map[string]OutputMappingFile, len(files))
	dirs := make(map[string]string, len(files)*2)
	for _, m := range files {
		key := collisionKey(m.Path)
		if m.Kind == OutputDir {
			dirs[key] = m.Path.String()
		} else {
			leaves[key] = m
		}
		comps := m.Path.components()
		for n := 1; n < len(comps); n++ {
			dirs[neutralJoin(comps[:n])] = strings.Join(comps[:n], "/")
		}
	}

	for _, m := range files {
		path := m.Path.String()
		switch m.Kind {
		case OutputDir:
			d, err := openDirRel(stageDir, m.Path)
			if err != nil {
				if errors.Is(err, ErrNotFound) {
					return fail("verify stage", path, ErrNotStaged, err)
				}
				return fail("verify stage", path, ErrStageMismatch, err)
			}
			if err := d.close(); err != nil {
				return fail("verify stage", path, nil, err)
			}
		case OutputFile:
			parent, name, err := openParentRead(stageDir, m.Path)
			if err != nil {
				if errors.Is(err, ErrNotFound) {
					return fail("verify stage", path, ErrNotStaged, err)
				}
				return fail("verify stage", path, ErrStageMismatch, err)
			}
			info, ierr := parent.inspect(name)
			cerr := parent.close()
			if ierr != nil {
				if errors.Is(ierr, ErrNotFound) {
					return fail("verify stage", path, ErrNotStaged, ierr)
				}
				return fail("verify stage", path, ErrStageMismatch, ierr)
			}
			if cerr != nil {
				return fail("verify stage", path, nil, cerr)
			}
			if info.Kind != OutputFile {
				return failf("verify stage", path, ErrStageMismatch, "staged entry is %s, not a regular file", info.Kind)
			}
		case OutputSymlink:
			parent, name, err := openParentRead(stageDir, m.Path)
			if err != nil {
				if errors.Is(err, ErrNotFound) {
					return fail("verify stage", path, ErrNotStaged, err)
				}
				return fail("verify stage", path, ErrStageMismatch, err)
			}
			target, lerr := parent.readLink(name)
			cerr := parent.close()
			if lerr != nil {
				if errors.Is(lerr, ErrNotFound) {
					return fail("verify stage", path, ErrNotStaged, lerr)
				}
				if errors.Is(lerr, ErrUnsupported) {
					return fail("verify stage", path, ErrUnsupported, lerr)
				}
				return fail("verify stage", path, ErrStageMismatch, lerr)
			}
			if cerr != nil {
				return fail("verify stage", path, nil, cerr)
			}
			if target != m.LinkTarget {
				return failf("verify stage", path, ErrStageMismatch, "staged link target %q differs from approved %q", target, m.LinkTarget)
			}
		}
	}

	return scanStage(stageDir, nil, leaves, dirs)
}

func scanStage(d dirHandle, prefix []string, leaves map[string]OutputMappingFile, dirs map[string]string) error {
	names, err := d.entries()
	if err != nil {
		return fail("scan stage", strings.Join(prefix, "/"), nil, err)
	}
	for _, name := range names {
		parts := append(append([]string{}, prefix...), name)
		rel := strings.Join(parts, "/")
		p, perr := ParseRelativePath(rel)
		if perr != nil {
			return fail("scan stage", rel, ErrStageMismatch, perr)
		}
		if p.String() != rel {
			return failf("scan stage", rel, ErrStageMismatch, "staged name is not in canonical form %q", p.String())
		}
		key := collisionKey(p)
		if leaf, ok := leaves[key]; ok {
			if leaf.Path.String() != rel {
				return failf("scan stage", rel, ErrStageMismatch, "staged entry differs in case or normalization from approved %q", leaf.Path.String())
			}
			continue
		}
		if expected, ok := dirs[key]; ok {
			if expected != rel {
				return failf("scan stage", rel, ErrStageMismatch, "staged directory differs in case or normalization from approved %q", expected)
			}
			child, oerr := d.openDir(name)
			if oerr != nil {
				if errors.Is(oerr, ErrPathChanged) || errors.Is(oerr, ErrNotFound) {
					return fail("scan stage", rel, ErrStageMismatch, oerr)
				}
				return fail("scan stage", rel, nil, oerr)
			}
			serr := scanStage(child, parts, leaves, dirs)
			cerr := child.close()
			if serr != nil {
				return serr
			}
			if cerr != nil {
				return fail("scan stage", rel, nil, cerr)
			}
			continue
		}
		return failf("scan stage", rel, ErrStageMismatch, "staging contains an unapproved entry")
	}
	return nil
}
