//go:build darwin || linux

package safefs

import "os"

func platformSymlink(target, link string, dir bool) error {
	return os.Symlink(target, link)
}
