package safefs

import "strings"

type mappingNode struct {
	exact    string
	kind     OutputKind
	explicit bool
}

// ValidateOutputMapping checks every entry and rejects case-folded or
// Unicode-normalized collisions, including collisions between a path and an
// implicit parent directory, and any file or link used as a parent path.
func ValidateOutputMapping(files []OutputMappingFile) error {
	nodes := make(map[string]*mappingNode, len(files)*2)
	for i := range files {
		m := files[i]
		if err := m.Path.validate(); err != nil {
			return fail("validate mapping", m.Path.String(), nil, err)
		}
		switch m.Kind {
		case OutputFile, OutputDir, OutputSymlink:
		default:
			return failf("validate mapping", m.Path.String(), ErrInvalidMapping, "invalid output kind %d", m.Kind)
		}
		if m.Overwrite.allowsReplace() && m.Overwrite.expectedIdentity().isZero() {
			return failf("validate mapping", m.Path.String(), ErrInvalidIdentity, "confirmed overwrite requires a non-zero identity")
		}
		if m.Kind != OutputFile && m.Overwrite != (OverwriteIntent{}) {
			return failf("validate mapping", m.Path.String(), ErrInvalidMapping, "overwrite applies only to regular files")
		}
		if m.Kind == OutputSymlink {
			if err := validateLinkTarget(m.Path, m.LinkTarget); err != nil {
				return err
			}
		} else if m.LinkTarget != "" {
			return failf("validate mapping", m.Path.String(), ErrInvalidMapping, "link target is set on a non-symlink entry")
		}

		comps := m.Path.components()
		for n := 1; n < len(comps); n++ {
			prefixExact := strings.Join(comps[:n], "/")
			prefixKey := neutralJoin(comps[:n])
			existing, ok := nodes[prefixKey]
			if !ok {
				nodes[prefixKey] = &mappingNode{exact: prefixExact, kind: OutputDir}
				continue
			}
			if existing.exact != prefixExact {
				return failf("validate mapping", m.Path.String(), ErrPathCollision, "collides with %q under case folding or Unicode normalization", existing.exact)
			}
			if existing.kind != OutputDir {
				return failf("validate mapping", m.Path.String(), ErrPathCollision, "uses %q as a parent but it is a %s entry", existing.exact, existing.kind)
			}
		}

		fullExact := m.Path.String()
		fullKey := collisionKey(m.Path)
		if existing, ok := nodes[fullKey]; ok {
			if !existing.explicit && existing.exact == fullExact && m.Kind == OutputDir {
				existing.explicit = true
				continue
			}
			return failf("validate mapping", m.Path.String(), ErrPathCollision, "collides with %q", existing.exact)
		}
		nodes[fullKey] = &mappingNode{exact: fullExact, kind: m.Kind, explicit: true}
	}
	return nil
}
