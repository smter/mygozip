//go:build windows

package integration

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"mygozip/internal/safefs"
)

// Windows mode bits (0700/0600) do not exist as POSIX permissions. The
// caller-provided state directory carries the user's Windows ACL; this store
// rejects reparse points and swaps, verifies file identities, creates new
// files exclusively, and replaces state with MoveFileEx. Native Windows
// hardening of the directory ACL is handled with the real adapter integration.

type winFileIDInfo struct {
	VolumeSerialNumber uint64
	FileID             [16]byte
}

type winAttrTagInfo struct {
	FileAttributes uint32
	ReparseTag     uint32
}

func winStateIdentity(h windows.Handle) (safefs.FileIdentity, uint32, error) {
	var attr winAttrTagInfo
	if err := windows.GetFileInformationByHandleEx(h, windows.FileAttributeTagInfo,
		(*byte)(unsafe.Pointer(&attr)), uint32(unsafe.Sizeof(attr))); err != nil {
		return safefs.FileIdentity{}, 0, fmt.Errorf("inspect state handle: %w", err)
	}
	var fid winFileIDInfo
	if err := windows.GetFileInformationByHandleEx(h, windows.FileIdInfo,
		(*byte)(unsafe.Pointer(&fid)), uint32(unsafe.Sizeof(fid))); err != nil {
		return safefs.FileIdentity{}, 0, fmt.Errorf("identify state handle: %w", err)
	}
	var id safefs.FileIdentity
	id.Volume = fid.VolumeSerialNumber
	id.ID = fid.FileID
	return id, attr.FileAttributes, nil
}

func winIsMissing(err error) bool {
	return errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND)
}

func openWindowsHandle(path string, access uint32, share uint32, disposition uint32, flags uint32) (windows.Handle, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return windows.InvalidHandle, fmt.Errorf("invalid state path: %w", err)
	}
	h, err := windows.CreateFile(p, access, share, nil, disposition, flags|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return windows.InvalidHandle, err
	}
	return h, nil
}

type windowsStateDir struct {
	path   string
	handle windows.Handle
	id     safefs.FileIdentity
	closed bool
}

func openStateDir(path string, create bool) (stateDir, bool, error) {
	if create {
		if err := os.MkdirAll(path, 0o700); err != nil {
			return nil, false, fmt.Errorf("prepare state directory: %w", err)
		}
	}
	const dirAccess = windows.FILE_LIST_DIRECTORY | windows.FILE_READ_ATTRIBUTES | windows.SYNCHRONIZE
	const share = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE
	h, err := openWindowsHandle(path, dirAccess, share, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS)
	if err != nil {
		if winIsMissing(err) && !create {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("open state directory: %w", err)
	}
	id, attrs, err := winStateIdentity(h)
	if err != nil {
		windows.CloseHandle(h)
		return nil, false, err
	}
	if attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		windows.CloseHandle(h)
		return nil, false, fmt.Errorf("%w: state directory is a reparse point", ErrStateUnsafe)
	}
	if attrs&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		windows.CloseHandle(h)
		return nil, false, fmt.Errorf("%w: state path is not a directory", ErrStateUnsafe)
	}
	d := &windowsStateDir{path: path, handle: h, id: id}
	if err := d.verifyCanonical(); err != nil {
		windows.CloseHandle(h)
		return nil, false, err
	}
	return d, true, nil
}

func (d *windowsStateDir) close() error {
	if d.closed {
		return nil
	}
	d.closed = true
	if err := windows.CloseHandle(d.handle); err != nil {
		return fmt.Errorf("close state directory: %w", err)
	}
	return nil
}

func (d *windowsStateDir) verifyCanonical() error {
	h, err := openWindowsHandle(d.path, windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS)
	if err != nil {
		return fmt.Errorf("%w: state directory unavailable", ErrStateChanged)
	}
	defer windows.CloseHandle(h)
	id, attrs, err := winStateIdentity(h)
	if err != nil {
		return err
	}
	if attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || attrs&windows.FILE_ATTRIBUTE_DIRECTORY == 0 || id != d.id {
		return fmt.Errorf("%w: state directory changed", ErrStateChanged)
	}
	return nil
}

func (d *windowsStateDir) readState() ([]byte, bool, safefs.FileIdentity, error) {
	if err := d.verifyCanonical(); err != nil {
		return nil, false, safefs.FileIdentity{}, err
	}
	target := filepath.Join(d.path, stateFileName)
	h, err := openWindowsHandle(target, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS)
	if err != nil {
		if winIsMissing(err) {
			if verr := d.verifyCanonical(); verr != nil {
				return nil, false, safefs.FileIdentity{}, verr
			}
			return nil, false, safefs.FileIdentity{}, nil
		}
		return nil, false, safefs.FileIdentity{}, fmt.Errorf("open ownership state: %w", err)
	}
	id, attrs, err := winStateIdentity(h)
	if err != nil {
		windows.CloseHandle(h)
		return nil, false, safefs.FileIdentity{}, err
	}
	if attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || attrs&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		windows.CloseHandle(h)
		return nil, false, safefs.FileIdentity{}, fmt.Errorf("%w: ownership state is not a regular file", ErrStateUnsafe)
	}
	f := os.NewFile(uintptr(h), target)
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, MaxStateBytes+1))
	if err != nil {
		return nil, false, safefs.FileIdentity{}, fmt.Errorf("read ownership state: %w", err)
	}
	if len(data) > MaxStateBytes {
		return nil, false, safefs.FileIdentity{}, ErrStateTooLarge
	}
	if err := d.verifyCanonical(); err != nil {
		return nil, false, safefs.FileIdentity{}, err
	}
	return data, true, id, nil
}

func (d *windowsStateDir) saveState(data []byte, expectedExists bool, expectedID safefs.FileIdentity) error {
	if len(data) > MaxStateBytes {
		return ErrStateTooLarge
	}
	if err := d.verifyCanonical(); err != nil {
		return err
	}
	var suffix string
	for attempt := 0; attempt < 16; attempt++ {
		var raw [12]byte
		if _, err := rand.Read(raw[:]); err != nil {
			return fmt.Errorf("prepare ownership state: %w", err)
		}
		suffix = hex.EncodeToString(raw[:])
		if _, err := os.Lstat(filepath.Join(d.path, ".integration-state-"+suffix+".tmp")); errors.Is(err, os.ErrNotExist) {
			break
		}
		if attempt == 15 {
			return fmt.Errorf("create temporary ownership state: unique name not found")
		}
	}
	tmpName := ".integration-state-" + suffix + ".tmp"
	tmpPath := filepath.Join(d.path, tmpName)
	targetPath := filepath.Join(d.path, stateFileName)
	tmpPtr, err := windows.UTF16PtrFromString(tmpPath)
	if err != nil {
		return fmt.Errorf("invalid state path: %w", err)
	}
	h, err := windows.CreateFile(tmpPtr, windows.GENERIC_WRITE, 0, nil, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return fmt.Errorf("create temporary ownership state: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = windows.DeleteFile(tmpPtr)
		}
	}()
	createdID, attrs, ierr := winStateIdentity(h)
	if ierr != nil {
		windows.CloseHandle(h)
		return ierr
	}
	if attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || attrs&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		windows.CloseHandle(h)
		return fmt.Errorf("%w: temporary ownership state is not a regular file", ErrStateUnsafe)
	}
	f := os.NewFile(uintptr(h), tmpPath)
	if _, werr := f.Write(data); werr != nil {
		f.Close()
		return fmt.Errorf("write temporary ownership state: %w", werr)
	}
	if serr := f.Sync(); serr != nil {
		f.Close()
		return fmt.Errorf("flush temporary ownership state: %w", serr)
	}
	if cerr := f.Close(); cerr != nil {
		return fmt.Errorf("close temporary ownership state: %w", cerr)
	}
	checkH, err := openWindowsHandle(tmpPath, windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS)
	if err != nil {
		return fmt.Errorf("%w: temporary ownership state disappeared", ErrStateChanged)
	}
	tmpID, tmpAttrs, ierr := winStateIdentity(checkH)
	windows.CloseHandle(checkH)
	if ierr != nil {
		return ierr
	}
	if tmpAttrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || tmpAttrs&windows.FILE_ATTRIBUTE_DIRECTORY != 0 || tmpID != createdID {
		return fmt.Errorf("%w: temporary ownership state identity changed", ErrStateChanged)
	}
	targetH, terr := openWindowsHandle(targetPath, windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS)
	switch {
	case terr == nil:
		curID, curAttrs, ierr := winStateIdentity(targetH)
		windows.CloseHandle(targetH)
		if ierr != nil {
			return ierr
		}
		if curAttrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || curAttrs&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
			return fmt.Errorf("%w: ownership state target is not a regular file", ErrStateUnsafe)
		}
		if !expectedExists {
			return fmt.Errorf("%w: ownership state appeared", ErrStateChanged)
		}
		if curID != expectedID {
			return fmt.Errorf("%w: ownership state identity changed", ErrStateChanged)
		}
	case winIsMissing(terr):
		if expectedExists {
			return fmt.Errorf("%w: ownership state disappeared", ErrStateChanged)
		}
	default:
		return fmt.Errorf("verify ownership state: %w", terr)
	}
	if err := d.verifyCanonical(); err != nil {
		return err
	}
	targetPtr, err := windows.UTF16PtrFromString(targetPath)
	if err != nil {
		return fmt.Errorf("invalid state path: %w", err)
	}
	flags := uint32(windows.MOVEFILE_WRITE_THROUGH)
	if expectedExists {
		flags |= windows.MOVEFILE_REPLACE_EXISTING
	}
	if err := windows.MoveFileEx(tmpPtr, targetPtr, flags); err != nil {
		return fmt.Errorf("replace ownership state: %w", err)
	}
	committed = true
	finalH, ferr := openWindowsHandle(targetPath, windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS)
	if ferr != nil {
		return fmt.Errorf("%w: ownership state missing after replace", ErrStateChanged)
	}
	_, finalAttrs, ierr := winStateIdentity(finalH)
	windows.CloseHandle(finalH)
	if ierr != nil {
		return ierr
	}
	if finalAttrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || finalAttrs&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		return fmt.Errorf("%w: ownership state after replace is not a regular file", ErrStateUnsafe)
	}
	if err := d.verifyCanonical(); err != nil {
		return err
	}
	return nil
}

func (d *windowsStateDir) lock(ctx context.Context) (func(), error) {
	if err := d.verifyCanonical(); err != nil {
		return nil, err
	}
	lockPath := filepath.Join(d.path, lockFileName)
	p, err := windows.UTF16PtrFromString(lockPath)
	if err != nil {
		return nil, fmt.Errorf("invalid state lock path: %w", err)
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ|windows.GENERIC_WRITE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_ALWAYS, windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, fmt.Errorf("open state lock: %w", err)
	}
	_, attrs, ierr := winStateIdentity(h)
	if ierr != nil {
		windows.CloseHandle(h)
		return nil, ierr
	}
	if attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || attrs&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		windows.CloseHandle(h)
		return nil, fmt.Errorf("%w: state lock is not a regular file", ErrStateUnsafe)
	}
	var overlapped windows.Overlapped
	backoff := 5 * time.Millisecond
	for {
		err := windows.LockFileEx(h, windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &overlapped)
		if err == nil {
			break
		}
		if !errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			windows.CloseHandle(h)
			return nil, fmt.Errorf("acquire state lock: %w", err)
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			windows.CloseHandle(h)
			return nil, fmt.Errorf("acquire state lock: %w", ctx.Err())
		case <-timer.C:
		}
		if backoff < 50*time.Millisecond {
			backoff *= 2
			if backoff > 50*time.Millisecond {
				backoff = 50 * time.Millisecond
			}
		}
	}
	if err := d.verifyCanonical(); err != nil {
		_ = windows.UnlockFileEx(h, 0, 1, 0, &overlapped)
		_ = windows.CloseHandle(h)
		return nil, err
	}
	released := false
	release := func() {
		if released {
			return
		}
		released = true
		_ = windows.UnlockFileEx(h, 0, 1, 0, &overlapped)
		_ = windows.CloseHandle(h)
	}
	return release, nil
}
