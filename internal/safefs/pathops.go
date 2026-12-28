//go:build darwin || linux || windows

package safefs

import (
	"errors"
	"os"
)

// openParentRead returns an owned handle to the immediate parent of p and the
// final component. It duplicates base when p has no parent components.
func openParentRead(base dirHandle, p RelativePath) (dirHandle, string, error) {
	comps := p.components()
	if len(comps) == 0 {
		return nil, "", failf("open parent", "", ErrInvalidPath, "empty path")
	}
	cur := base
	owned := false
	for _, comp := range comps[:len(comps)-1] {
		next, err := cur.openDir(comp)
		if err != nil {
			if owned {
				cur.close()
			}
			return nil, "", err
		}
		if owned {
			cur.close()
		}
		cur = next
		owned = true
	}
	if !owned {
		dup, err := base.dupDir()
		if err != nil {
			return nil, "", err
		}
		cur = dup
	}
	return cur, comps[len(comps)-1], nil
}

// openParentWrite is openParentRead with creation of missing parent
// directories. It reports how many directories it created.
func openParentWrite(base dirHandle, p RelativePath) (dirHandle, string, int, error) {
	comps := p.components()
	if len(comps) == 0 {
		return nil, "", 0, failf("open parent", "", ErrInvalidPath, "empty path")
	}
	cur := base
	owned := false
	created := 0
	for _, comp := range comps[:len(comps)-1] {
		next, wasCreated, err := openOrCreateDir(cur, comp, 0o755)
		if err != nil {
			if owned {
				cur.close()
			}
			return nil, "", created, err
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
	if !owned {
		dup, err := base.dupDir()
		if err != nil {
			return nil, "", created, err
		}
		cur = dup
	}
	return cur, comps[len(comps)-1], created, nil
}

func openOrCreateDir(parent dirHandle, name string, mode os.FileMode) (dirHandle, bool, error) {
	d, err := parent.openDir(name)
	if err == nil {
		return d, false, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return nil, false, err
	}
	if err := parent.mkdir(name, mode); err != nil {
		if !errors.Is(err, ErrExists) {
			return nil, false, err
		}
		d, err = parent.openDir(name)
		if err != nil {
			return nil, false, err
		}
		return d, false, nil
	}
	d, err = parent.openDir(name)
	if err != nil {
		return nil, false, err
	}
	return d, true, nil
}

func openDirRel(base dirHandle, p RelativePath) (dirHandle, error) {
	parent, name, err := openParentRead(base, p)
	if err != nil {
		return nil, err
	}
	child, err := parent.openDir(name)
	cerr := parent.close()
	if err != nil {
		return nil, err
	}
	if cerr != nil {
		child.close()
		return nil, cerr
	}
	return child, nil
}

func inspectPath(base dirHandle, p RelativePath) (Existing, error) {
	parent, name, err := openParentRead(base, p)
	if err != nil {
		return Existing{}, err
	}
	info, ierr := parent.inspect(name)
	cerr := parent.close()
	if ierr != nil {
		return Existing{}, ierr
	}
	if cerr != nil {
		return Existing{}, cerr
	}
	return info, nil
}
