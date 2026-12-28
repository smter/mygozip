package enginehost

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"

	"mygozip/internal/archive"
	"mygozip/internal/safefs"
)

const (
	fingerprintVersion = 1
	// fingerprintHeaderBytes bounds the archive-header hash so Plan stays
	// bounded for huge archives while still pinning the format/header bytes.
	fingerprintHeaderBytes = 64 << 10
)

// fingerprintEntry pins one filesystem identity. Server-side Windows source
// files may not expose a dev/inode pair; those entries carry "unknown"
// explicitly instead of inventing an identity. Directory inputs pin only their
// identity so ordinary content changes inside them do not make a Create plan
// stale.
type fingerprintEntry struct {
	Kind   string `json:"kind"` // archive, volume, input-file, input-dir, target-root
	Path   string `json:"path"`
	Size   int64  `json:"size,omitempty"`
	MTime  int64  `json:"mtimeNano,omitempty"`
	ID     string `json:"id"`
	Header string `json:"headerSha256,omitempty"`
}

type fingerprintData struct {
	Version int                `json:"version"`
	Entries []fingerprintEntry `json:"entries"`
}

func (d *fingerprintData) digest() string {
	raw, _ := json.Marshal(d)
	sum := sha256.Sum256(raw)
	return "fp1:sha256:" + hex.EncodeToString(sum[:])
}

// fileID returns a stable "dev:ino" identity from the os.FileInfo stat data
// when the platform exposes those fields, and "unknown" otherwise (for
// example Windows source files; directory roots use safefs.FileIdentity which
// has a volume+fileID form there). This is a runtime fingerprint aid, never a
// security boundary.
func fileID(info os.FileInfo) string {
	if info == nil {
		return "unknown"
	}
	sys := info.Sys()
	if sys == nil {
		return "unknown"
	}
	v := reflect.ValueOf(sys)
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return "unknown"
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return "unknown"
	}
	var dev, ino uint64
	haveDev, haveIno := false, false
	for i := 0; i < v.NumField(); i++ {
		field := v.Type().Field(i)
		if field.PkgPath != "" {
			continue
		}
		switch field.Name {
		case "Dev":
			dev, haveDev = uintField(v.Field(i)), true
		case "Ino":
			ino, haveIno = uintField(v.Field(i)), true
		}
	}
	if !haveDev || !haveIno {
		return "unknown"
	}
	return fmt.Sprintf("%d:%d", dev, ino)
}

func uintField(v reflect.Value) uint64 {
	switch v.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return uint64(v.Int())
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return v.Uint()
	}
	return 0
}

func hashHeader(path string, size int64) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	limit := size
	if limit > fingerprintHeaderBytes {
		limit = fingerprintHeaderBytes
	}
	if limit < 0 {
		limit = 0
	}
	h := sha256.New()
	if _, err := io.CopyN(h, f, limit); err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// targetRootState opens the target root without following a final symlink or
// reparse point. A missing root is allowed at plan time only below an existing
// real parent directory; at Run it is reported as "absent" so an
// absent->present (or present->absent) transition makes the plan stale.
func targetRootState(root string, planning bool) (id string, handle *safefs.Root, err *Error) {
	fail := func(msg string) *Error {
		if planning {
			return &Error{Code: CodeUnsafeTarget, Stage: "target", Path: root, Message: msg, ExitCode: -1}
		}
		return &Error{Code: CodePlanStale, Stage: "run", Path: root, Message: "plan is stale: " + msg + "; re-plan", ExitCode: -1}
	}
	if root == "" {
		return "", nil, fail("target directory is empty")
	}
	if _, lerr := os.Lstat(root); lerr != nil {
		if errors.Is(lerr, os.ErrNotExist) {
			if planning {
				parent := filepath.Dir(root)
				info, perr := os.Stat(parent)
				if perr != nil || !info.IsDir() {
					return "", nil, &Error{Code: CodeUnsafeTarget, Stage: "target", Path: root, Message: "target directory does not exist and its parent is unavailable", ExitCode: -1}
				}
			}
			return "absent", nil, nil
		}
		return "", nil, fail("target directory is unavailable")
	}
	handle, oerr := safefs.OpenRoot(root, safefs.RootOptions{})
	if oerr != nil {
		return "", nil, fail("target root must be an existing real directory, not a symbolic link or reparse point")
	}
	return handle.Identity().String(), handle, nil
}

// buildFingerprint computes the concrete source/target identity data for an
// operation. Read-side sources pin size/mtime/fileID and a header SHA-256;
// Create inputs pin file metadata (or only the identity for directory roots);
// Extract/Create also pin the target root identity. At run time every missing
// or unreadable source becomes a stale plan, not a fresh run.
func buildFingerprint(op archive.Operation, ref *archive.ArchiveRef, inputs []string, targetRoot, targetID string, run bool) (*fingerprintData, *Error) {
	data := &fingerprintData{Version: fingerprintVersion}
	fail := func(path, what string) *Error {
		if run {
			return &Error{Code: CodePlanStale, Stage: "run", Path: path, Message: "plan is stale: " + what + " changed or disappeared (SourceChanged); re-plan", ExitCode: -1}
		}
		return &Error{Code: CodeSourceUnavailable, Stage: "source", Path: path, Message: what + " is unavailable", ExitCode: -1}
	}
	if ref != nil {
		paths := []string{ref.Path}
		kinds := []string{"archive"}
		if len(ref.Volumes) > 0 {
			paths = append([]string(nil), ref.Volumes...)
			kinds = make([]string, len(paths))
			for i := range kinds {
				kinds[i] = "volume"
			}
		}
		for i, path := range paths {
			info, err := os.Stat(path)
			if err != nil || !info.Mode().IsRegular() {
				return nil, fail(path, "archive source")
			}
			header, herr := hashHeader(path, info.Size())
			if herr != nil {
				return nil, fail(path, "archive source")
			}
			data.Entries = append(data.Entries, fingerprintEntry{
				Kind: kinds[i], Path: path, Size: info.Size(), MTime: info.ModTime().UnixNano(), ID: fileID(info), Header: header,
			})
		}
	}
	for _, path := range inputs {
		info, err := os.Stat(path)
		if err != nil {
			return nil, fail(path, "input")
		}
		switch {
		case info.IsDir():
			data.Entries = append(data.Entries, fingerprintEntry{Kind: "input-dir", Path: path, ID: fileID(info)})
		case info.Mode().IsRegular():
			data.Entries = append(data.Entries, fingerprintEntry{Kind: "input-file", Path: path, Size: info.Size(), MTime: info.ModTime().UnixNano(), ID: fileID(info)})
		default:
			return nil, fail(path, "input")
		}
	}
	if (op == archive.OperationExtract || op == archive.OperationCreate) && targetRoot != "" {
		data.Entries = append(data.Entries, fingerprintEntry{Kind: "target-root", Path: targetRoot, ID: targetID})
	}
	return data, nil
}

func firstSourcePath(plan archive.OperationPlan) string {
	if plan.Source.Archive != nil {
		return plan.Source.Archive.Path
	}
	if len(plan.Source.Inputs) > 0 {
		return plan.Source.Inputs[0]
	}
	return plan.Target.Root
}

func firstFingerprintDifference(old, cur *fingerprintData) string {
	if old == nil || cur == nil {
		return ""
	}
	n := len(old.Entries)
	if len(cur.Entries) > n {
		n = len(cur.Entries)
	}
	for i := 0; i < n; i++ {
		if i >= len(old.Entries) {
			return cur.Entries[i].Path
		}
		if i >= len(cur.Entries) {
			return old.Entries[i].Path
		}
		if old.Entries[i] != cur.Entries[i] {
			return cur.Entries[i].Path
		}
	}
	return ""
}

// buildHashFingerprint pins every regular file a hash plan will read, plus each
// walked directory identity and (for checksum file generation) the target root
// identity. File content is bound by size, mtime and file identity; the worker
// re-checks identity/size/mtime before and after reading each file. A changed
// file set makes the plan stale instead of silently hashing different bytes.
func buildHashFingerprint(h *archive.HashOptions, inputs []string, targetRoot, targetID string, run bool) (*fingerprintData, *Error) {
	data := &fingerprintData{Version: fingerprintVersion}
	fail := func(path, what string) *Error {
		if run {
			return &Error{Code: CodePlanStale, Stage: "run", Path: path, Message: "plan is stale: " + what + " changed or disappeared (SourceChanged); re-plan", ExitCode: -1}
		}
		return &Error{Code: CodeSourceUnavailable, Stage: "source", Path: path, Message: what + " is unavailable", ExitCode: -1}
	}
	addFile := func(path string, info os.FileInfo) {
		data.Entries = append(data.Entries, fingerprintEntry{Kind: "hash-file", Path: path, Size: info.Size(), MTime: info.ModTime().UnixNano(), ID: fileID(info)})
	}
	var walk func(dir string) *Error
	walk = func(dir string) *Error {
		info, err := os.Lstat(dir)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fail(dir, "hash input directory")
		}
		data.Entries = append(data.Entries, fingerprintEntry{Kind: "hash-dir", Path: dir, ID: fileID(info)})
		children, rerr := os.ReadDir(dir)
		if rerr != nil {
			return fail(dir, "hash input directory")
		}
		for _, child := range children {
			path := filepath.Join(dir, child.Name())
			ci, ierr := child.Info()
			if ierr != nil {
				return fail(path, "hash input")
			}
			switch {
			case ci.Mode()&os.ModeSymlink != 0:
				// Never followed; the worker reports it as an unsafe item instead.
			case ci.IsDir():
				if e := walk(path); e != nil {
					return e
				}
			case ci.Mode().IsRegular():
				addFile(path, ci)
			default:
				// Special files are reported and skipped by the worker.
			}
		}
		return nil
	}
	for _, path := range inputs {
		info, err := os.Lstat(path)
		if err != nil {
			return nil, fail(path, "hash input")
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, fail(path, "hash input")
		}
		switch {
		case info.Mode().IsRegular():
			addFile(path, info)
		case info.IsDir():
			if h == nil || h.Mode != archive.HashModeDigest || !h.Recursive {
				return nil, fail(path, "hash input directory")
			}
			if e := walk(path); e != nil {
				return nil, e
			}
		default:
			return nil, fail(path, "hash input")
		}
	}
	if h != nil && h.Mode == archive.HashModeChecksumFile && targetRoot != "" {
		data.Entries = append(data.Entries, fingerprintEntry{Kind: "target-root", Path: targetRoot, ID: targetID})
	}
	return data, nil
}

// verifyPlanFingerprint recomputes every source/target identity from the plan
// and rejects a mismatch as PlanStale before any operation is attempted. It
// uses the plan's own Source/Target, so a plan from another Engine instance
// with the same build/snapshot is still checked.
func verifyPlanFingerprint(e *Engine, plan archive.OperationPlan) *Error {
	var targetID string
	switch {
	case plan.Operation == archive.OperationExtract || plan.Operation == archive.OperationCreate:
		id, handle, terr := targetRootState(plan.Target.Root, false)
		if handle != nil {
			_ = handle.Close()
		}
		if terr != nil {
			return terr
		}
		targetID = id
	case plan.Operation == archive.OperationHash && plan.Hash != nil && plan.Hash.Mode == archive.HashModeChecksumFile:
		id, handle, terr := targetRootState(plan.Target.Root, false)
		if handle != nil {
			_ = handle.Close()
		}
		if terr != nil {
			return terr
		}
		targetID = id
	}
	var actual *fingerprintData
	var ferr *Error
	if plan.Operation == archive.OperationHash && plan.Hash != nil {
		hashInputs := plan.Source.Inputs
		if plan.Source.Archive != nil {
			hashInputs = []string{plan.Source.Archive.Path}
		}
		actual, ferr = buildHashFingerprint(plan.Hash, hashInputs, plan.Target.Root, targetID, true)
	} else {
		actual, ferr = buildFingerprint(plan.Operation, plan.Source.Archive, plan.Source.Inputs, plan.Target.Root, targetID, true)
	}
	if ferr != nil {
		return ferr
	}
	if actual.digest() == plan.Source.Fingerprint {
		return nil
	}
	changed := ""
	if st := e.planState(plan.PlanID); st != nil && st.fp != nil {
		changed = firstFingerprintDifference(st.fp, actual)
	}
	if changed == "" {
		changed = firstSourcePath(plan)
	}
	return &Error{Code: CodePlanStale, Stage: "run", Path: changed, Message: "plan is stale: source or target identity changed (SourceChanged); re-plan before running", ExitCode: -1}
}
