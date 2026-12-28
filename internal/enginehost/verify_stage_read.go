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
	"sort"

	"mygozip/internal/resourcebudget"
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

func listStagedTree(ctx context.Context, stage *safefs.Stage, limits *resourcebudget.ListingLimits) (*stagedTree, error) {
	if stage == nil {
		return nil, &Error{Code: CodeStageUnavailable, Stage: "verify", Message: "the staging handle is missing", ExitCode: -1}
	}
	entries, err := stage.Entries(ctx)
	if err != nil {
		return nil, mapStageReadError(err, "", "list the staged tree")
	}
	meter, merr := newListingMeter(limits)
	if merr != nil {
		return nil, quotaErrorFromBudget("verify", "", merr)
	}
	tree := &stagedTree{Entries: make(map[string]stagedEntry, len(entries))}
	for _, entry := range entries {
		if entry.Path.IsZero() {
			return nil, verificationError("verify", "", "the staging tree lists an empty entry path")
		}
		path := entry.Path.String()
		if meter != nil {
			if err := meter.Add(path, entry.LinkTarget, ""); err != nil {
				return nil, quotaErrorFromBudget("verify", "", err)
			}
		}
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

// listAndDigestStagedTree enumerates a private stage and hashes every regular
// file through the safe stage reader. The returned tree is the captured
// content identity (size, CRC-32, SHA-256) of the bytes read at this moment;
// callers compare that capture instead of re-reading a mutable stage later.
func listAndDigestStagedTree(ctx context.Context, stage *safefs.Stage, limits *resourcebudget.ListingLimits) (*stagedTree, int64, error) {
	tree, lerr := listStagedTree(ctx, stage, limits)
	if lerr != nil {
		return nil, 0, lerr
	}
	paths := make([]string, 0, tree.Files)
	for path, entry := range tree.Entries {
		if entry.Kind == safefs.OutputFile {
			paths = append(paths, path)
		}
	}
	sort.Strings(paths)
	var total int64
	for _, path := range paths {
		rel, perr := safefs.ParseRelativePath(path)
		if perr != nil {
			return nil, 0, verificationError("verify", path, "the staged entry name is not a safe relative path")
		}
		digest, derr := digestStagedFile(ctx, stage, rel)
		if derr != nil {
			return nil, 0, derr
		}
		entry := tree.Entries[path]
		if entry.Size != digest.Size {
			return nil, 0, verificationError("verify", path, "the staged file size changed between listing and reading")
		}
		entry.CRC32 = digest.CRC32
		entry.SHA256 = digest.SHA256
		tree.Entries[path] = entry
		total += digest.Size
	}
	return tree, total, nil
}

// privateVerifyRoot is a host-owned private directory used only to decode the
// actual source or produced archive for content binding. It lives outside the
// target root, has no publish mapping and is removed before any Commit.
type privateVerifyRoot struct {
	dir   string
	root  *safefs.Root
	stage *safefs.Stage
}

// openPrivateVerifyRoot creates a private 0700 temporary root and a staging
// directory below it. The root is never derived from a user-supplied target.
func openPrivateVerifyRoot() (*privateVerifyRoot, *Error) {
	dir, derr := os.MkdirTemp("", "mygozip-verify-")
	if derr != nil {
		return nil, &Error{Code: CodeIO, Stage: "verify", Message: "can't create a private verification directory", ExitCode: -1}
	}
	root, oerr := safefs.OpenRoot(dir, safefs.RootOptions{})
	if oerr != nil {
		e := &Error{Code: CodeIO, Stage: "verify", Message: "can't open the private verification directory", ExitCode: -1}
		if rerr := removeVerifyRootDir(dir); rerr != nil {
			e.CleanupIncomplete = true
			e.Message = appendCleanupSuffix(e.Message, "; private verification directory cleanup failed")
		}
		return nil, e
	}
	stage, serr := root.Stage()
	if serr != nil {
		_ = root.Close()
		e := &Error{Code: CodeIO, Stage: "verify", Message: "can't create a private verification staging directory", ExitCode: -1}
		if rerr := removeVerifyRootDir(dir); rerr != nil {
			e.CleanupIncomplete = true
			e.Message = appendCleanupSuffix(e.Message, "; private verification directory cleanup failed")
		}
		return nil, e
	}
	return &privateVerifyRoot{dir: dir, root: root, stage: stage}, nil
}

// cleanup removes the private verification stage and root. It is idempotent
// and reports the first failure instead of claiming the private data is gone.
func (p *privateVerifyRoot) cleanup() *Error {
	if p == nil {
		return nil
	}
	var first *Error
	if p.root != nil && p.stage != nil {
		if _, cerr := p.root.Cleanup(p.stage); cerr != nil {
			first = &Error{Code: CodeIO, Stage: "verify", Message: "the private verification stage could not be removed", ExitCode: -1, CleanupIncomplete: true}
			_ = p.stage.Close()
		}
		p.stage = nil
	}
	if p.root != nil {
		if cerr := p.root.Close(); cerr != nil && first == nil {
			first = &Error{Code: CodeIO, Stage: "verify", Message: "the private verification root handle could not be closed", ExitCode: -1, CleanupIncomplete: true}
		}
		p.root = nil
	}
	if p.dir != "" {
		if rerr := removeVerifyRootDir(p.dir); rerr != nil && first == nil {
			first = &Error{Code: CodeIO, Stage: "verify", Message: "the private verification directory could not be removed", ExitCode: -1, CleanupIncomplete: true}
		}
		p.dir = ""
	}
	return first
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

// snapshotCloseHook is nil in production. Tests replace it to inject a Close
// failure for the private snapshot file; a hook must still close the file so
// the test does not leak descriptors. A Close failure never counts as proof
// that snapshot cleanup completed.
var snapshotCloseHook func(*os.File) error

func closeSnapshotFile(f *os.File) error {
	if snapshotCloseHook != nil {
		return snapshotCloseHook(f)
	}
	return f.Close()
}

// snapshotStagedArchive copies one staged archive through Stage.OpenRead into a
// private 0700 temp snapshot file for the fresh reader client. It never exposes
// the staging path or handle; the returned cleanup removes the snapshot. The
// staged copy costs extra temporary disk space (no byte quota is claimed).
func snapshotStagedArchive(ctx context.Context, stage *safefs.Stage, rel safefs.RelativePath, maxBytes int64) (string, func() error, stagedDigest, error) {
	noop := func() error { return nil }
	if stage == nil {
		return "", noop, stagedDigest{}, &Error{Code: CodeStageUnavailable, Stage: "verify", Message: "the staging handle is missing", ExitCode: -1}
	}
	f, err := stage.OpenRead(rel)
	if err != nil {
		return "", noop, stagedDigest{}, mapStageReadError(err, rel.String(), "open the staged archive")
	}
	defer f.Close()
	wantSize := f.Size()
	if maxBytes > 0 && wantSize > maxBytes {
		return "", noop, stagedDigest{}, snapshotQuotaError(maxBytes, wantSize)
	}
	dir, derr := os.MkdirTemp("", "mygozip-verify-")
	if derr != nil {
		return "", noop, stagedDigest{}, &Error{Code: CodeIO, Stage: "verify", Message: "can't create a private verification snapshot directory", ExitCode: -1}
	}
	cleanup := func() error { return removeSnapshotDir(dir) }
	dstPath := filepath.Join(dir, "archive")
	dst, cerr := os.OpenFile(dstPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if cerr != nil {
		e := &Error{Code: CodeIO, Stage: "verify", Message: "can't create a private verification snapshot", ExitCode: -1}
		if rerr := cleanup(); rerr != nil {
			e.CleanupIncomplete = true
			e.Message = appendCleanupSuffix(e.Message, "; private verification snapshot cleanup failed")
		}
		return "", noop, stagedDigest{}, e
	}
	hCRC := crc32.NewIEEE()
	hSHA := sha256.New()
	buf := make([]byte, 64*1024)
	var size int64
	fail := func(msg string) (string, func() error, stagedDigest, error) {
		closeErr := closeSnapshotFile(dst)
		e := &Error{Code: CodeIO, Stage: "verify", Message: msg, ExitCode: -1}
		if closeErr != nil {
			e.CleanupIncomplete = true
			e.Message = appendCleanupSuffix(e.Message, "; private verification snapshot close failed")
		}
		if rerr := cleanup(); rerr != nil {
			e.CleanupIncomplete = true
			e.Message = appendCleanupSuffix(e.Message, "; private verification snapshot cleanup failed")
		}
		return "", noop, stagedDigest{}, e
	}
	for {
		if err := ctx.Err(); err != nil {
			closeErr := closeSnapshotFile(dst)
			cleanupErr := cleanup()
			outErr := error(err)
			if cleanupErr != nil {
				outErr = markCleanupIncomplete(outErr, "; private verification snapshot cleanup failed")
			}
			if closeErr != nil {
				outErr = markCleanupIncomplete(outErr, "; private verification snapshot close failed")
			}
			return "", noop, stagedDigest{}, outErr
		}
		n, rerr := f.Read(buf)
		if n > 0 {
			if maxBytes > 0 && (int64(n) > maxBytes || size > maxBytes-int64(n)) {
				value := size + int64(n)
				closeErr := closeSnapshotFile(dst)
				var qerr error = snapshotQuotaError(maxBytes, value)
				if closeErr != nil {
					qerr = markCleanupIncomplete(qerr, "; private verification snapshot close failed")
				}
				if cerr := cleanup(); cerr != nil {
					qerr = markCleanupIncomplete(qerr, "; private verification snapshot cleanup failed")
				}
				return "", noop, stagedDigest{}, qerr
			}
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
	if err := closeSnapshotFile(dst); err != nil {
		e := &Error{Code: CodeIO, Stage: "verify", Message: "can't close the private verification snapshot", ExitCode: -1, CleanupIncomplete: true}
		if rerr := cleanup(); rerr != nil {
			e.Message = appendCleanupSuffix(e.Message, "; private verification snapshot cleanup failed")
		}
		return "", noop, stagedDigest{}, e
	}
	if size != wantSize {
		var verr error = verificationError("verify", rel.String(), "the staged archive size changed while it was copied")
		if rerr := cleanup(); rerr != nil {
			verr = markCleanupIncomplete(verr, "; private verification snapshot cleanup failed")
		}
		return "", noop, stagedDigest{}, verr
	}
	return dstPath, cleanup, stagedDigest{Size: size, CRC32: hCRC.Sum32(), SHA256: hex.EncodeToString(hSHA.Sum(nil))}, nil
}
