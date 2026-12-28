//go:build windows

package integrationwin

import (
	"context"
	"fmt"
	"io"
	"os"
)

// osFiles is the read-only production Files implementation. The paths come
// only from the trusted install root (shell DLL, signed MSIX); the files are
// opened read-only and never modified. A final symlink/reparse name is
// rejected instead of followed.
type osFiles struct{}

func newOSFiles() Files { return osFiles{} }

func (osFiles) Stat(ctx context.Context, path string) (FileStat, error) {
	if err := ctx.Err(); err != nil {
		return FileStat{}, err
	}
	fi, err := os.Lstat(path)
	if err != nil {
		return FileStat{}, fmt.Errorf("stat read-only install file: %w", err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return FileStat{}, fmt.Errorf("read-only install file is a symlink/reparse point")
	}
	return FileStat{Size: fi.Size(), IsDir: fi.IsDir()}, nil
}

func (osFiles) ReadAt(ctx context.Context, path string, offset int64, length int) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if offset < 0 || length <= 0 || length > 1<<20 {
		return nil, fmt.Errorf("read-only file read bounds are invalid")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open read-only install file: %w", err)
	}
	defer f.Close()
	buf := make([]byte, length)
	n, err := f.ReadAt(buf, offset)
	if err != nil && err != io.EOF {
		return nil, fmt.Errorf("read read-only install file: %w", err)
	}
	return buf[:n], nil
}
