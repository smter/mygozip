//go:build darwin

package safefs

import "golang.org/x/sys/unix"

func renameNoReplace(srcFD int, srcName string, dstFD int, dstName string) error {
	return unix.RenameatxNp(srcFD, srcName, dstFD, dstName, unix.RENAME_EXCL)
}
