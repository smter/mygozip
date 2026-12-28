//go:build darwin || linux

package integration

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"time"

	"golang.org/x/sys/unix"

	"mygozip/internal/safefs"
)

type unixStateDir struct {
	fd     int
	id     safefs.FileIdentity
	path   string
	closed bool
}

func stateErr(op string, err error) error {
	switch {
	case errors.Is(err, unix.ELOOP):
		return fmt.Errorf("%w: %s: symbolic link", ErrStateUnsafe, op)
	case errors.Is(err, unix.ENOTDIR), errors.Is(err, unix.EISDIR):
		return fmt.Errorf("%w: %s: not a directory", ErrStateUnsafe, op)
	default:
		return fmt.Errorf("%s: %w", op, err)
	}
}

func unixFileIdentity(st *unix.Stat_t) safefs.FileIdentity {
	var id safefs.FileIdentity
	id.Volume = uint64(st.Dev)
	binary.BigEndian.PutUint64(id.ID[:8], uint64(st.Ino))
	return id
}

func openStateDir(path string, create bool) (stateDir, bool, error) {
	if create {
		if err := os.MkdirAll(path, 0o700); err != nil {
			return nil, false, fmt.Errorf("prepare state directory: %w", err)
		}
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ENOENT) && !create {
			return nil, false, nil
		}
		return nil, false, stateErr("open state directory", err)
	}
	d := &unixStateDir{fd: fd, path: path}
	if err := d.init(create); err != nil {
		unix.Close(fd)
		return nil, false, err
	}
	if err := d.verifyCanonical(); err != nil {
		unix.Close(fd)
		return nil, false, err
	}
	return d, true, nil
}

func (d *unixStateDir) init(create bool) error {
	var st unix.Stat_t
	if err := unix.Fstat(d.fd, &st); err != nil {
		return stateErr("stat state directory", err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return fmt.Errorf("%w: state path is not a directory", ErrStateUnsafe)
	}
	if create {
		// The state directory is caller-selected and dedicated to private
		// integration state. Enforce 0700 on the opened handle so a pre-existing
		// looser mode cannot expose 0600 state files or the lock. Read-only
		// Inspect/Plan do not modify a caller directory; they still refuse a
		// non-private state file (0600 check in readState/load).
		if err := unix.Fchmod(d.fd, 0o700); err != nil {
			return stateErr("restrict state directory", err)
		}
		if err := unix.Fstat(d.fd, &st); err != nil {
			return stateErr("stat state directory", err)
		}
		if st.Mode&0o077 != 0 { // unreachable after Fchmod, kept as a check
			return fmt.Errorf("%w: state directory must be private (0700)", ErrStateInsecure)
		}
	}
	d.id = unixFileIdentity(&st)
	return nil
}

// verifyCanonical re-opens the configured path without following symlinks
// and proves that it still names the directory this handle refers to. Holding
// an open descriptor is not sufficient: an external rename plus mkdir leaves
// the descriptor valid while writes stop landing in the configured state
// location. Any mismatch or failure to re-open the canonical path is reported
// as ErrStateChanged (with ErrStateUnsafe preserved for link/non-directory
// errors).
func (d *unixStateDir) verifyCanonical() error {
	if d.closed {
		return fmt.Errorf("%w: state directory is closed", ErrStateChanged)
	}
	var handle unix.Stat_t
	if err := unix.Fstat(d.fd, &handle); err != nil {
		return fmt.Errorf("%w: stat state directory handle: %w", ErrStateChanged, err)
	}
	if handle.Mode&unix.S_IFMT != unix.S_IFDIR || unixFileIdentity(&handle) != d.id {
		return fmt.Errorf("%w: state directory handle identity changed", ErrStateChanged)
	}
	fd, err := unix.Open(d.path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrStateChanged, stateErr("verify state directory", err))
	}
	defer unix.Close(fd)
	var current unix.Stat_t
	if err := unix.Fstat(fd, &current); err != nil {
		return fmt.Errorf("%w: stat state directory: %w", ErrStateChanged, err)
	}
	if current.Mode&unix.S_IFMT != unix.S_IFDIR || unixFileIdentity(&current) != d.id {
		return fmt.Errorf("%w: state directory at configured path was replaced", ErrStateChanged)
	}
	return nil
}

func (d *unixStateDir) close() error {
	if d.closed {
		return nil
	}
	d.closed = true
	if err := unix.Close(d.fd); err != nil {
		return fmt.Errorf("close state directory: %w", err)
	}
	return nil
}

func (d *unixStateDir) readState() ([]byte, bool, safefs.FileIdentity, error) {
	if err := d.verifyCanonical(); err != nil {
		return nil, false, safefs.FileIdentity{}, err
	}
	fd, err := unix.Openat(d.fd, stateFileName, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			if verr := d.verifyCanonical(); verr != nil {
				return nil, false, safefs.FileIdentity{}, verr
			}
			return nil, false, safefs.FileIdentity{}, nil
		}
		return nil, false, safefs.FileIdentity{}, stateErr("open ownership state", err)
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return nil, false, safefs.FileIdentity{}, stateErr("stat ownership state", err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		return nil, false, safefs.FileIdentity{}, fmt.Errorf("%w: ownership state is not a regular file", ErrStateUnsafe)
	}
	if st.Mode&0o077 != 0 {
		return nil, false, safefs.FileIdentity{}, fmt.Errorf("%w: ownership state must be private (0600)", ErrStateInsecure)
	}
	if st.Size > MaxStateBytes {
		return nil, false, safefs.FileIdentity{}, ErrStateTooLarge
	}
	id := unixFileIdentity(&st)
	buf := make([]byte, 0, st.Size)
	chunk := make([]byte, 32*1024)
	for {
		n, rerr := unix.Read(fd, chunk)
		if n > 0 {
			if len(buf)+n > MaxStateBytes {
				return nil, false, safefs.FileIdentity{}, ErrStateTooLarge
			}
			buf = append(buf, chunk[:n]...)
		}
		if rerr != nil {
			if errors.Is(rerr, unix.EINTR) {
				continue
			}
			return nil, false, safefs.FileIdentity{}, stateErr("read ownership state", rerr)
		}
		if n == 0 {
			break
		}
	}
	if err := d.verifyCanonical(); err != nil {
		return nil, false, safefs.FileIdentity{}, err
	}
	return buf, true, id, nil
}

func randomStateSuffix() (string, error) {
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

func writeAllUnix(fd int, data []byte) error {
	for len(data) > 0 {
		n, err := unix.Write(fd, data)
		if n > 0 {
			data = data[n:]
		}
		if err != nil {
			if errors.Is(err, unix.EINTR) {
				continue
			}
			return err
		}
		if n == 0 {
			return fmt.Errorf("short write")
		}
	}
	return nil
}

func (d *unixStateDir) saveState(data []byte, expectedExists bool, expectedID safefs.FileIdentity) error {
	if len(data) > MaxStateBytes {
		return ErrStateTooLarge
	}
	if err := d.verifyCanonical(); err != nil {
		return err
	}
	var tmpName string
	var tmpFD int
	var err error
	for attempt := 0; attempt < 16; attempt++ {
		suffix, rerr := randomStateSuffix()
		if rerr != nil {
			return fmt.Errorf("prepare ownership state: %w", rerr)
		}
		tmpName = ".integration-state-" + suffix + ".tmp"
		tmpFD, err = unix.Openat(d.fd, tmpName, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
		if err == nil {
			break
		}
		if !errors.Is(err, unix.EEXIST) {
			return stateErr("create temporary ownership state", err)
		}
	}
	if err != nil {
		return fmt.Errorf("create temporary ownership state: unique name not found")
	}
	tmpClosed := false
	renamed := false
	defer func() {
		if !tmpClosed {
			unix.Close(tmpFD)
		}
		if !renamed {
			unix.Unlinkat(d.fd, tmpName, 0)
		}
	}()
	if err := unix.Fchmod(tmpFD, 0o600); err != nil {
		return stateErr("restrict temporary ownership state", err)
	}
	var createdStat unix.Stat_t
	if err := unix.Fstat(tmpFD, &createdStat); err != nil {
		return stateErr("stat temporary ownership state", err)
	}
	if createdStat.Mode&unix.S_IFMT != unix.S_IFREG || createdStat.Mode&0o077 != 0 {
		return fmt.Errorf("%w: temporary ownership state is not a private regular file", ErrStateUnsafe)
	}
	createdID := unixFileIdentity(&createdStat)
	if err := writeAllUnix(tmpFD, data); err != nil {
		return stateErr("write temporary ownership state", err)
	}
	if err := unix.Fsync(tmpFD); err != nil {
		return stateErr("flush temporary ownership state", err)
	}
	if err := unix.Close(tmpFD); err != nil {
		tmpClosed = true
		return stateErr("close temporary ownership state", err)
	}
	tmpClosed = true
	var tmpStat unix.Stat_t
	if err := unix.Fstatat(d.fd, tmpName, &tmpStat, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return stateErr("verify temporary ownership state", err)
	}
	if tmpStat.Mode&unix.S_IFMT != unix.S_IFREG || unixFileIdentity(&tmpStat) != createdID {
		return fmt.Errorf("%w: temporary ownership state identity changed", ErrStateChanged)
	}
	var cur unix.Stat_t
	cerr := unix.Fstatat(d.fd, stateFileName, &cur, unix.AT_SYMLINK_NOFOLLOW)
	switch {
	case errors.Is(cerr, unix.ENOENT):
		if expectedExists {
			return fmt.Errorf("%w: ownership state disappeared", ErrStateChanged)
		}
	case cerr != nil:
		return stateErr("verify ownership state", cerr)
	default:
		if cur.Mode&unix.S_IFMT != unix.S_IFREG {
			return fmt.Errorf("%w: ownership state target is not a regular file", ErrStateUnsafe)
		}
		if cur.Mode&0o077 != 0 {
			return fmt.Errorf("%w: existing ownership state is not private", ErrStateInsecure)
		}
		if !expectedExists {
			return fmt.Errorf("%w: ownership state appeared", ErrStateChanged)
		}
		if unixFileIdentity(&cur) != expectedID {
			return fmt.Errorf("%w: ownership state identity changed", ErrStateChanged)
		}
	}
	if err := d.verifyCanonical(); err != nil {
		return err
	}
	if expectedExists {
		// Replace only after verifying the existing target identity above.
		if err := unix.Renameat(d.fd, tmpName, d.fd, stateFileName); err != nil {
			return stateErr("replace ownership state", err)
		}
		renamed = true
	} else {
		// Publishing a new state file uses a no-replace hard link so a file
		// that appears after the check cannot be overwritten. The deferred
		// cleanup removes the temporary name only.
		if err := unix.Linkat(d.fd, tmpName, d.fd, stateFileName, 0); err != nil {
			if errors.Is(err, unix.EEXIST) {
				return fmt.Errorf("%w: ownership state appeared", ErrStateChanged)
			}
			return stateErr("publish ownership state", err)
		}
	}
	if err := unix.Fsync(d.fd); err != nil {
		return stateErr("flush state directory", err)
	}
	var finalStat unix.Stat_t
	if err := unix.Fstatat(d.fd, stateFileName, &finalStat, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return stateErr("verify ownership state after replace", err)
	}
	if finalStat.Mode&unix.S_IFMT != unix.S_IFREG || finalStat.Mode&0o077 != 0 {
		return fmt.Errorf("%w: ownership state after replace is not a private regular file", ErrStateUnsafe)
	}
	// A swap during the write is still detectable after publishing: the data
	// went to the directory handle we opened, which may no longer be the
	// configured directory. Report it so the caller rolls back and never
	// treats the write as recorded in the canonical state directory.
	if err := d.verifyCanonical(); err != nil {
		return err
	}
	return nil
}

func (d *unixStateDir) lock(ctx context.Context) (func(), error) {
	if err := d.verifyCanonical(); err != nil {
		return nil, err
	}
	fd, err := unix.Openat(d.fd, lockFileName, unix.O_RDWR|unix.O_CREAT|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, stateErr("open state lock", err)
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		unix.Close(fd)
		return nil, stateErr("stat state lock", err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		unix.Close(fd)
		return nil, fmt.Errorf("%w: state lock is not a regular file", ErrStateUnsafe)
	}
	if st.Mode&0o077 != 0 {
		if err := unix.Fchmod(fd, 0o600); err != nil {
			unix.Close(fd)
			return nil, stateErr("restrict state lock", err)
		}
	}
	backoff := 5 * time.Millisecond
	for {
		err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EAGAIN) {
			unix.Close(fd)
			return nil, stateErr("acquire state lock", err)
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			unix.Close(fd)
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
		_ = unix.Flock(fd, unix.LOCK_UN)
		_ = unix.Close(fd)
		return nil, err
	}
	released := false
	release := func() {
		if released {
			return
		}
		released = true
		_ = unix.Flock(fd, unix.LOCK_UN)
		_ = unix.Close(fd)
	}
	return release, nil
}
