package enginehost

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"

	"mygozip/internal/safefs"
)

// mapStageReadError converts the safefs Stage read API error contract into the
// stable host error codes. Context cancellation is returned as-is so callers
// can turn it into the RunCancelled/Timeout terminal outcome.
func mapStageReadError(err error, path, what string) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	switch {
	case errors.Is(err, safefs.ErrUnsupported):
		return &Error{Code: CodeUnsupported, Stage: "verify", Path: path, Message: "reading the private staging tree is not supported on this platform", ExitCode: -1}
	case errors.Is(err, safefs.ErrClosed):
		return &Error{Code: CodeStageUnavailable, Stage: "verify", Path: path, Message: "the staging directory is closed or was already cleaned", ExitCode: -1}
	case errors.Is(err, safefs.ErrNotFound):
		return verificationError("verify", path, "the staged entry is missing from the staging tree")
	case errors.Is(err, safefs.ErrPathChanged), errors.Is(err, safefs.ErrStageMismatch), errors.Is(err, safefs.ErrInvalidPath):
		return verificationError("verify", path, "the staged entry failed the safe root-relative read check")
	}
	return &Error{Code: CodeIO, Stage: "verify", Path: path, Message: "can't " + what + " through the safe stage reader", ExitCode: -1}
}

// listStagedTree enumerates the whole private staging tree through the safefs
// Stage read-only API (root-relative, no-follow). Unexpected entry kinds are
// rejected so they can never be published.
type stagedInspect struct {
	Kind     safefs.OutputKind
	Size     int64
	Identity safefs.FileIdentity
}

// inspectStagedEntry inspects one staged entry through the safefs Stage API.
func inspectStagedEntry(stage *safefs.Stage, rel safefs.RelativePath) (stagedInspect, error) {
	if stage == nil {
		return stagedInspect{}, &Error{Code: CodeStageUnavailable, Stage: "verify", Message: "the staging handle is missing", ExitCode: -1}
	}
	entry, err := stage.Inspect(rel)
	if err != nil {
		return stagedInspect{}, mapStageReadError(err, rel.String(), "inspect the staged entry")
	}
	return stagedInspect{Kind: entry.Kind, Size: entry.Size, Identity: entry.Identity}, nil
}

func listStagedTree(ctx context.Context, stage *safefs.Stage) (*stagedTree, error) {
	if stage == nil {
		return nil, &Error{Code: CodeStageUnavailable, Stage: "verify", Message: "the staging handle is missing", ExitCode: -1}
	}
	entries, err := stage.Entries(ctx)
	if err != nil {
		return nil, mapStageReadError(err, "", "list the staged tree")
	}
	tree := &stagedTree{Entries: make(map[string]stagedEntry, len(entries))}
	for _, entry := range entries {
		if entry.Path.IsZero() {
			return nil, verificationError("verify", "", "the staging tree lists an empty entry path")
		}
		path := entry.Path.String()
		if _, dup := tree.Entries[path]; dup {
			return nil, verificationError("verify", path, "the staging tree lists a duplicate entry path")
		}
		switch entry.Kind {
		case safefs.OutputFile:
			tree.Entries[path] = stagedEntry{Path: path, Kind: safefs.OutputFile, Size: entry.Size}
			tree.Files++
		case safefs.OutputDir:
			tree.Entries[path] = stagedEntry{Path: path, Kind: safefs.OutputDir}
			tree.Dirs++
		case safefs.OutputSymlink:
			tree.Entries[path] = stagedEntry{Path: path, Kind: safefs.OutputSymlink, LinkTarget: entry.LinkTarget}
			tree.Links++
		default:
			return nil, verificationError("verify", path, "the staging tree contains an unexpected entry type")
		}
	}
	return tree, nil
}

// digestStagedFile stream-reads one staged regular file through Stage.OpenRead
// and returns its real size, CRC-32 and SHA-256.
func digestStagedFile(ctx context.Context, stage *safefs.Stage, rel safefs.RelativePath) (stagedDigest, error) {
	if stage == nil {
		return stagedDigest{}, &Error{Code: CodeStageUnavailable, Stage: "verify", Message: "the staging handle is missing", ExitCode: -1}
	}
	f, err := stage.OpenRead(rel)
	if err != nil {
		return stagedDigest{}, mapStageReadError(err, rel.String(), "open the staged file")
	}
	defer f.Close()
	digest, derr := digestReader(ctx, f, "the staged file")
	if derr != nil {
		return stagedDigest{}, derr
	}
	if f.Size() != digest.Size {
		return stagedDigest{}, verificationError("verify", rel.String(), "the staged file size changed while it was read")
	}
	return digest, nil
}

// snapshotStagedArchive copies one staged archive through Stage.OpenRead into a
// private 0700 temp snapshot file for the fresh reader client. It never exposes
// the staging path or handle; the returned cleanup removes the snapshot. The
// staged copy costs extra temporary disk space (no byte quota is claimed).
func snapshotStagedArchive(ctx context.Context, stage *safefs.Stage, rel safefs.RelativePath) (string, func(), stagedDigest, error) {
	if stage == nil {
		return "", func() {}, stagedDigest{}, &Error{Code: CodeStageUnavailable, Stage: "verify", Message: "the staging handle is missing", ExitCode: -1}
	}
	f, err := stage.OpenRead(rel)
	if err != nil {
		return "", func() {}, stagedDigest{}, mapStageReadError(err, rel.String(), "open the staged archive")
	}
	defer f.Close()
	wantSize := f.Size()
	dir, derr := os.MkdirTemp("", "mygozip-verify-")
	if derr != nil {
		return "", func() {}, stagedDigest{}, &Error{Code: CodeIO, Stage: "verify", Message: "can't create a private verification snapshot directory", ExitCode: -1}
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	dstPath := filepath.Join(dir, "archive")
	dst, cerr := os.OpenFile(dstPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if cerr != nil {
		cleanup()
		return "", func() {}, stagedDigest{}, &Error{Code: CodeIO, Stage: "verify", Message: "can't create a private verification snapshot", ExitCode: -1}
	}
	hCRC := crc32.NewIEEE()
	hSHA := sha256.New()
	buf := make([]byte, 64*1024)
	var size int64
	fail := func(msg string) (string, func(), stagedDigest, error) {
		_ = dst.Close()
		cleanup()
		return "", func() {}, stagedDigest{}, &Error{Code: CodeIO, Stage: "verify", Message: msg, ExitCode: -1}
	}
	for {
		if err := ctx.Err(); err != nil {
			_ = dst.Close()
			cleanup()
			return "", func() {}, stagedDigest{}, err
		}
		n, rerr := f.Read(buf)
		if n > 0 {
			hCRC.Write(buf[:n])
			hSHA.Write(buf[:n])
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return fail("can't write the private verification snapshot")
			}
			size += int64(n)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return fail("can't read the staged archive for verification")
		}
	}
	if err := dst.Close(); err != nil {
		cleanup()
		return "", func() {}, stagedDigest{}, &Error{Code: CodeIO, Stage: "verify", Message: "can't close the private verification snapshot", ExitCode: -1}
	}
	if size != wantSize {
		cleanup()
		return "", func() {}, stagedDigest{}, verificationError("verify", rel.String(), "the staged archive size changed while it was copied")
	}
	return dstPath, cleanup, stagedDigest{Size: size, CRC32: hCRC.Sum32(), SHA256: hex.EncodeToString(hSHA.Sum(nil))}, nil
}
