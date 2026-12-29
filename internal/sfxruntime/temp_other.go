//go:build !windows

package sfxruntime

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"mygozip/internal/safefs"
)

// This file implements the private temp primitives for non-Windows hosts so
// the container, resource, state-machine and cleanup logic can be tested on a
// macOS host. The product SFX host is Windows-only; these Unix primitives are
// not a substitute for the Windows protected DACL implementation.

func unixIdentity(fi os.FileInfo) (safefs.FileIdentity, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return safefs.FileIdentity{}, false
	}
	var id safefs.FileIdentity
	id.Volume = uint64(st.Dev)
	binary.BigEndian.PutUint64(id.ID[8:], uint64(st.Ino))
	return id, true
}

func platformCreatePrivateDir(root, name string) (safefs.FileIdentity, error) {
	path := filepath.Join(root, name)
	if err := os.Mkdir(path, 0o700); err != nil {
		return safefs.FileIdentity{}, err
	}
	_ = os.Chmod(path, 0o700)
	fi, err := os.Lstat(path)
	if err != nil {
		return safefs.FileIdentity{}, err
	}
	id, ok := unixIdentity(fi)
	if !ok {
		return safefs.FileIdentity{}, errors.New("can't read the directory identity")
	}
	return id, nil
}

func platformIdentityOfDir(path string) (safefs.FileIdentity, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return safefs.FileIdentity{}, err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return safefs.FileIdentity{}, errors.New("directory is a symbolic link")
	}
	if !fi.IsDir() {
		return safefs.FileIdentity{}, errors.New("entry is not a directory")
	}
	f, err := os.Open(path)
	if err != nil {
		return safefs.FileIdentity{}, err
	}
	defer f.Close()
	sfi, err := f.Stat()
	if err != nil {
		return safefs.FileIdentity{}, err
	}
	id1, ok1 := unixIdentity(fi)
	id2, ok2 := unixIdentity(sfi)
	if !ok1 || !ok2 || id1 != id2 {
		return safefs.FileIdentity{}, errors.New("directory identity changed while opening")
	}
	return id2, nil
}

// checkParentsNoFollow verifies every parent component below dirPath is a real
// directory and not a symbolic link. It returns the final path.
func checkParentsNoFollow(dirPath, rel string) (string, error) {
	relp, err := safefs.ParseRelativePath(rel)
	if err != nil || relp.String() != rel {
		return "", errors.New("unsafe relative path")
	}
	comps := strings.Split(rel, "/")
	cur := dirPath
	for i := 0; i < len(comps)-1; i++ {
		cur = filepath.Join(cur, comps[i])
		fi, err := os.Lstat(cur)
		if err != nil {
			return "", err
		}
		if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
			return "", errors.New("a parent component is not a real directory")
		}
	}
	return filepath.Join(cur, comps[len(comps)-1]), nil
}

func platformWriteFile(dirPath, rel string, r io.Reader, wantSize int64, wantSHA string) (safefs.FileIdentity, error) {
	relp, err := safefs.ParseRelativePath(rel)
	if err != nil || relp.String() != rel {
		return safefs.FileIdentity{}, errors.New("unsafe relative path")
	}
	comps := strings.Split(rel, "/")
	cur := dirPath
	for i := 0; i < len(comps)-1; i++ {
		cur = filepath.Join(cur, comps[i])
		fi, lerr := os.Lstat(cur)
		switch {
		case errors.Is(lerr, fs.ErrNotExist):
			if merr := os.Mkdir(cur, 0o700); merr != nil {
				return safefs.FileIdentity{}, merr
			}
		case lerr != nil:
			return safefs.FileIdentity{}, lerr
		case fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir():
			return safefs.FileIdentity{}, errors.New("a parent component is not a real directory")
		}
	}
	final := filepath.Join(cur, comps[len(comps)-1])
	f, err := os.OpenFile(final, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return safefs.FileIdentity{}, err
	}
	h := sha256.New()
	n, cerr := io.Copy(io.MultiWriter(f, h), r)
	if cerr == nil {
		cerr = f.Sync()
	}
	fi, serr := f.Stat()
	closeErr := f.Close()
	if cerr != nil || serr != nil || closeErr != nil {
		_ = os.Remove(final)
		return safefs.FileIdentity{}, errors.Join(cerr, serr, closeErr)
	}
	if n != wantSize || (wantSHA != "" && hex.EncodeToString(h.Sum(nil)) != wantSHA) {
		_ = os.Remove(final)
		return safefs.FileIdentity{}, fmt.Errorf("written file mismatch: size %d want %d", n, wantSize)
	}
	id, ok := unixIdentity(fi)
	if !ok {
		return safefs.FileIdentity{}, errors.New("can't read the file identity")
	}
	return id, nil
}

func platformVerifyFile(dirPath, rel string, wantID safefs.FileIdentity, wantSize int64, wantSHA string) error {
	final, err := checkParentsNoFollow(dirPath, rel)
	if err != nil {
		return err
	}
	fi, err := os.Lstat(final)
	if err != nil {
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return errors.New("entry is not a regular file")
	}
	id, ok := unixIdentity(fi)
	if !ok || id != wantID {
		return errors.New("file identity changed")
	}
	f, err := os.Open(final)
	if err != nil {
		return err
	}
	defer f.Close()
	sfi, err := f.Stat()
	if err != nil {
		return err
	}
	sid, ok := unixIdentity(sfi)
	if !ok || sid != wantID {
		return errors.New("file identity changed while opening")
	}
	if sfi.Size() != wantSize {
		return fmt.Errorf("file size mismatch: %d want %d", sfi.Size(), wantSize)
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, wantSize+1))
	if err != nil {
		return err
	}
	if n != wantSize {
		return fmt.Errorf("file size mismatch: %d want %d", n, wantSize)
	}
	if wantSHA != "" && hex.EncodeToString(h.Sum(nil)) != wantSHA {
		return errors.New("file digest mismatch")
	}
	return nil
}

func platformReadFileBounded(dirPath, rel string, max int64) ([]byte, error) {
	final, err := checkParentsNoFollow(dirPath, rel)
	if err != nil {
		return nil, err
	}
	fi, err := os.Lstat(final)
	if err != nil {
		return nil, err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return nil, errors.New("entry is not a regular file")
	}
	f, err := os.Open(final)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sfi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	id1, ok1 := unixIdentity(fi)
	id2, ok2 := unixIdentity(sfi)
	if !ok1 || !ok2 || id1 != id2 {
		return nil, errors.New("file identity changed while opening")
	}
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > max {
		return nil, errors.New("file exceeds the bounded read limit")
	}
	return data, nil
}

func removeTreeNoFollow(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return os.Remove(path)
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	names, rerr := f.Readdirnames(-1)
	_ = f.Close()
	if rerr != nil {
		return rerr
	}
	for _, n := range names {
		if err := removeTreeNoFollow(filepath.Join(path, n)); err != nil {
			return err
		}
	}
	return os.Remove(path)
}

func platformCleanupDir(path string, expected safefs.FileIdentity) error {
	fi, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return errors.New("the temp path is not a real directory")
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	sfi, err := f.Stat()
	_ = f.Close()
	if err != nil {
		return err
	}
	id, ok := unixIdentity(sfi)
	if !ok || id != expected {
		return errors.New("the temp directory identity changed")
	}
	return removeTreeNoFollow(path)
}

func platformTempRoot() (string, error) { return os.TempDir(), nil }

func platformCurrentUserSID() (string, error) {
	return fmt.Sprintf("uid:%d", os.Getuid()), nil
}

func platformProcessStart(pid int) (string, error) {
	if pid <= 0 {
		return "", errors.New("invalid pid")
	}
	return fmt.Sprintf("unix-pid:%d", pid), nil
}

func platformProcessAlive(pid int, start string) (bool, error) {
	if pid <= 0 {
		return false, nil
	}
	err := syscall.Kill(pid, 0)
	switch {
	case err == nil || errors.Is(err, syscall.EPERM):
		return true, nil
	case errors.Is(err, syscall.ESRCH):
		return false, nil
	default:
		return true, err
	}
}

func platformAcquireSingleton(key string) (func(), error) {
	return func() {}, nil
}
