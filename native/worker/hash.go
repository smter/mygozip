package main

import (
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Hashing runs inside the worker process. The native hashers are resolved
// dynamically from the loaded modules' IHashers through the platform backend;
// this file only walks inputs, reads bytes safely, and formats raw digests the
// same way NanaZip's HashHexToString does: digests up to 8 bytes are shown as
// an uppercase big-endian number (raw bytes reversed), larger digests as
// lowercase bytes in their original order.

var (
	errHashInvalid     = errors.New("invalid hash request")
	errHashUnsupported = errors.New("hash algorithm is not available in the loaded modules")
)

type hashAlgorithm struct {
	Name       string
	DigestSize uint32
}

// hashFileResult is one hashed regular file. Path is the absolute filesystem
// path; digests follow the request order.
type hashFileResult struct {
	Path    string             `json:"path"`
	Size    int64              `json:"size"`
	Digests []hashDigestResult `json:"digests"`
}

type hashDigestResult struct {
	Algorithm  string `json:"algorithm"`
	DigestSize uint32 `json:"digestSize"`
	Hex        string `json:"hex"`
}

// hashFailure reports one input that could not be hashed. It never carries
// file bytes, passwords or raw frame values.
type hashFailure struct {
	Path    string `json:"path"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// resolveHashAlgorithms intersects the requested names with the runtime
// hashers (case-insensitive), preserving request order. No default is chosen.
func resolveHashAlgorithms(caps Capabilities, requested []string) ([]hashAlgorithm, error) {
	if len(requested) == 0 {
		return nil, errHashInvalid
	}
	byName := make(map[string]hasherInfo, len(caps.Hashers))
	for _, h := range caps.Hashers {
		byName[strings.ToLower(h.Name)] = h
	}
	out := make([]hashAlgorithm, 0, len(requested))
	seen := make(map[string]struct{}, len(requested))
	for _, raw := range requested {
		if raw == "" {
			return nil, errHashInvalid
		}
		key := strings.ToLower(raw)
		if _, dup := seen[key]; dup {
			return nil, errHashInvalid
		}
		seen[key] = struct{}{}
		h, ok := byName[key]
		if !ok || h.Name == "" || h.DigestSize == 0 {
			return nil, errHashUnsupported
		}
		out = append(out, hashAlgorithm{Name: h.Name, DigestSize: h.DigestSize})
	}
	return out, nil
}

// hashDisplayHex mirrors NanaZip's HashHexToString.
func hashDisplayHex(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	if len(raw) <= 8 {
		const upper = "0123456789ABCDEF"
		var b strings.Builder
		b.Grow(len(raw) * 2)
		for i := len(raw) - 1; i >= 0; i-- {
			b.WriteByte(upper[raw[i]>>4])
			b.WriteByte(upper[raw[i]&0x0f])
		}
		return b.String()
	}
	return hex.EncodeToString(raw)
}

type hashFileEntry struct {
	Path string
}

// nativeHasher is the platform-native IHasher binding used inside the worker.
type nativeHasher interface {
	Update(p []byte) error
	Final() ([]byte, error)
	Close()
}

// hashProgress throttles progress frames. A slow host still applies
// backpressure through the synchronous frame writer.
type hashProgress struct {
	se     *session
	total  uint64
	done   uint64
	last   time.Time
	lastAt uint64
}

func newHashProgress(se *session) *hashProgress { return &hashProgress{se: se} }

func (p *hashProgress) report(path string, force bool) bool {
	if p.se == nil {
		return true
	}
	if p.se.cancelled() {
		return false
	}
	if !force && time.Since(p.last) < 100*time.Millisecond && p.done-p.lastAt < 8<<20 {
		return true
	}
	if !p.se.Progress(p.done, p.total, path) {
		return false
	}
	p.last = time.Now()
	p.lastAt = p.done
	return true
}

// HashFiles walks inputs without following symbolic links, hashes every
// regular file with all algorithms, and returns typed results plus per-item
// failures. Identity, size and mtime are checked before and after each read;
// any change discards that file's digests and reports sourceChanged. A nil or
// unsupported algorithm never silently falls back to another one.
func HashFiles(inputs []string, recursive bool, algorithms []hashAlgorithm, se *session) ([]hashFileResult, []hashFailure, bool) {
	var entries []hashFileEntry
	var failures []hashFailure
	if se != nil && se.cancelled() {
		return nil, nil, true
	}
	for _, input := range inputs {
		if se != nil && se.cancelled() {
			return nil, nil, true
		}
		info, err := os.Lstat(input)
		if err != nil {
			failures = append(failures, hashFailure{Path: input, Code: "sourceChanged", Message: "input is unavailable"})
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			failures = append(failures, hashFailure{Path: input, Code: "unsafePath", Message: "symbolic links are not hashed"})
			continue
		}
		switch {
		case info.Mode().IsRegular():
			entries = append(entries, hashFileEntry{Path: input})
		case info.IsDir():
			if !recursive {
				failures = append(failures, hashFailure{Path: input, Code: "invalidInput", Message: "a directory input requires recursive hashing"})
				continue
			}
			if !collectHashEntries(input, &entries, &failures, se) {
				return nil, nil, true
			}
		default:
			failures = append(failures, hashFailure{Path: input, Code: "notRegular", Message: "input is not a regular file or directory"})
		}
	}

	progress := newHashProgress(se)
	for _, ent := range entries {
		if info, err := os.Lstat(ent.Path); err == nil && info.Mode().IsRegular() {
			progress.total += uint64(info.Size())
		}
	}

	results := make([]hashFileResult, 0, len(entries))
	for _, ent := range entries {
		if se != nil && se.cancelled() {
			return nil, nil, true
		}
		result, failure, cancelled := hashOneFile(ent.Path, algorithms, se, progress)
		if cancelled {
			return nil, nil, true
		}
		if failure != nil {
			failures = append(failures, *failure)
			continue
		}
		results = append(results, *result)
	}
	return results, failures, false
}

// collectHashEntries walks a real directory in sorted order. Symbolic links,
// sockets, devices and other non-regular entries are reported and skipped,
// never followed.
func collectHashEntries(dir string, entries *[]hashFileEntry, failures *[]hashFailure, se *session) bool {
	children, err := os.ReadDir(dir)
	if err != nil {
		*failures = append(*failures, hashFailure{Path: dir, Code: "sourceChanged", Message: "directory could not be read"})
		return true
	}
	for _, child := range children {
		if se != nil && se.cancelled() {
			return false
		}
		path := filepath.Join(dir, child.Name())
		info, err := child.Info()
		if err != nil {
			*failures = append(*failures, hashFailure{Path: path, Code: "sourceChanged", Message: "directory entry changed while scanning"})
			continue
		}
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			*failures = append(*failures, hashFailure{Path: path, Code: "unsafePath", Message: "symbolic links are not hashed"})
		case info.IsDir():
			if !collectHashEntries(path, entries, failures, se) {
				return false
			}
		case info.Mode().IsRegular():
			*entries = append(*entries, hashFileEntry{Path: path})
		default:
			*failures = append(*failures, hashFailure{Path: path, Code: "notRegular", Message: "entry is not a regular file"})
		}
	}
	return true
}

func hashOneFile(path string, algorithms []hashAlgorithm, se *session, progress *hashProgress) (*hashFileResult, *hashFailure, bool) {
	fail := func(code, message string) (*hashFileResult, *hashFailure, bool) {
		return nil, &hashFailure{Path: path, Code: code, Message: message}, false
	}
	before, err := os.Lstat(path)
	if err != nil {
		return fail("sourceChanged", "file is unavailable")
	}
	if before.Mode()&os.ModeSymlink != 0 {
		return fail("unsafePath", "symbolic links are not hashed")
	}
	if !before.Mode().IsRegular() {
		return fail("notRegular", "entry is not a regular file")
	}
	file, err := openHashFile(path)
	if err != nil {
		return fail("sourceChanged", "file could not be opened")
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(before, opened) || opened.Size() != before.Size() || !opened.ModTime().Equal(before.ModTime()) {
		return fail("sourceChanged", "file identity changed before reading")
	}

	hashers := make([]nativeHasher, len(algorithms))
	defer func() {
		for _, h := range hashers {
			if h != nil {
				h.Close()
			}
		}
	}()
	for i, alg := range algorithms {
		h, herr := newNativeHasher(alg.Name, alg.DigestSize)
		if herr != nil {
			return fail("unsupportedAlgorithm", "hash algorithm could not be created")
		}
		hashers[i] = h
	}

	buf := make([]byte, 64<<10)
	var readBytes int64
	for {
		if se != nil && se.cancelled() {
			return nil, nil, true
		}
		n, rerr := file.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			for _, h := range hashers {
				if uerr := h.Update(chunk); uerr != nil {
					return fail("io", "hash update failed")
				}
			}
			readBytes += int64(n)
			progress.done += uint64(n)
			if !progress.report(path, false) {
				return nil, nil, true
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return fail("io", "file could not be read")
		}
		if n == 0 {
			continue
		}
	}

	after, err := file.Stat()
	if err != nil || !os.SameFile(opened, after) || after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) || readBytes != before.Size() {
		return fail("sourceChanged", "file changed while it was being hashed")
	}
	pathAfter, err := os.Lstat(path)
	if err != nil || pathAfter.Mode()&os.ModeSymlink != 0 || !pathAfter.Mode().IsRegular() || !os.SameFile(before, pathAfter) {
		return fail("sourceChanged", "file path changed while it was being hashed")
	}

	digests := make([]hashDigestResult, 0, len(algorithms))
	for i, h := range hashers {
		raw, ferr := h.Final()
		if ferr != nil || uint32(len(raw)) != algorithms[i].DigestSize {
			return fail("io", "hash finalization failed")
		}
		digests = append(digests, hashDigestResult{Algorithm: algorithms[i].Name, DigestSize: algorithms[i].DigestSize, Hex: hashDisplayHex(raw)})
	}
	return &hashFileResult{Path: path, Size: before.Size(), Digests: digests}, nil, false
}

// handleHash validates one hash request and replies with typed per-file results
// and per-item failures. Unknown algorithms reject the request; no default
// algorithm is substituted.
func (s *server) handleHash(se *session, m *hashMsg) {
	if len(m.Inputs) == 0 {
		s.reject(m.ID, "invalidRequest", "hash requires at least one input")
		return
	}
	seen := make(map[string]struct{}, len(m.Inputs))
	for _, in := range m.Inputs {
		if msg := absolutePathError("inputs", in); msg != "" {
			s.reject(m.ID, "invalidRequest", msg)
			return
		}
		if _, dup := seen[in]; dup {
			s.reject(m.ID, "invalidRequest", "duplicate input path")
			return
		}
		seen[in] = struct{}{}
	}
	algos, err := resolveHashAlgorithms(s.caps, m.Algorithms)
	if err != nil {
		if errors.Is(err, errHashInvalid) {
			s.reject(m.ID, "invalidRequest", "algorithms must be a non-empty list of unique names")
		} else {
			s.reject(m.ID, "unsupported", "hash algorithm is not available in the loaded modules")
		}
		return
	}
	if se.cancelled() {
		s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "cancelled"})
		return
	}
	files, failures, cancelled := HashFiles(m.Inputs, m.Recursive, algos, se)
	if cancelled {
		s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "cancelled"})
		return
	}
	s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "ok", Hashes: files, HashFailures: failures})
}
