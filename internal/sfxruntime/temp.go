package sfxruntime

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"mygozip/internal/safefs"
)

const markerMaxBytes = 16 << 10

// errPrivateDACL marks a failure of the Windows private security descriptor
// gate (protected owner+SYSTEM DACL). It is mapped to CodeTempInsecure.
var errPrivateDACL = errors.New("private DACL verification failed")

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// newRunID returns 16 random bytes as lowercase hex (32 characters).
func newRunID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

func isRunID(s string) bool {
	if len(s) != 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// tempSession is one private per-run temporary directory.
type tempSession struct {
	root   string
	name   string
	path   string
	id     safefs.FileIdentity
	marker Marker
	lang   string
}

// createTempSession creates the private directory and writes its marker. The
// caller retries with a new run id when the directory already exists.
func createTempSession(root string, self *selfFile, rt *embeddedRuntime, runID string, now time.Time, pid int, procStart, ownerSID, lang string) (*tempSession, error) {
	name := TempPrefix + runID
	id, err := platformCreatePrivateDir(root, name)
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return nil, err
		}
		if errors.Is(err, errPrivateDACL) {
			return nil, newError(CodeTempInsecure, "the private temporary directory does not have a protected owner/SYSTEM DACL", err)
		}
		return nil, newError(CodeTempUnavailable, "can't create the private temporary directory", err)
	}
	path := filepath.Join(root, name)
	marker := Marker{
		Schema:        MarkerSchema,
		RunID:         runID,
		DirName:       name,
		DirIdentity:   id.String(),
		PID:           pid,
		ProcessStart:  procStart,
		OwnerSID:      ownerSID,
		AppVersion:    self.manifest.CreatedBy.AppVersion,
		EngineBuildID: rt.engineBuildID,
		HostArch:      string(self.manifest.TargetArch),
		CreatedAt:     now.UTC().Format(time.RFC3339Nano),
		Generator:     MarkerGenerator,
	}
	data, err := json.MarshalIndent(marker, "", "  ")
	if err != nil {
		_ = platformCleanupDir(path, id)
		return nil, newError(CodeTempUnavailable, "can't encode the temp marker", err)
	}
	data = append(data, '\n')
	markerID, werr := platformWriteFile(path, "marker.json", bytes.NewReader(data), int64(len(data)), sha256Hex(data))
	if werr != nil {
		_ = platformCleanupDir(path, id)
		return nil, newError(CodeTempUnavailable, "can't write the temp marker", werr)
	}
	if verr := platformVerifyFile(path, "marker.json", markerID, int64(len(data)), sha256Hex(data)); verr != nil {
		_ = platformCleanupDir(path, id)
		return nil, newError(CodeTempInsecure, "the temp marker did not verify after writing", verr)
	}
	return &tempSession{root: root, name: name, path: path, id: id, marker: marker, lang: lang}, nil
}

// writeStream writes one file inside the private directory from r, checks its
// exact size and SHA-256, flushes it and re-verifies the written file through
// a fresh no-follow handle (identity, size, hash).
func (t *tempSession) writeStream(name string, r io.Reader, wantSize int64, wantSHA string) (safefs.FileIdentity, error) {
	rel, err := safefs.ParseRelativePath(name)
	if err != nil || rel.String() != name {
		return safefs.FileIdentity{}, newError(CodeTempInsecure, "a runtime file name is not a safe relative path", err)
	}
	id, werr := platformWriteFile(t.path, name, r, wantSize, wantSHA)
	if werr != nil {
		return safefs.FileIdentity{}, newError(CodeTempInsecure, "can't write the private runtime file "+name, werr)
	}
	if verr := platformVerifyFile(t.path, name, id, wantSize, wantSHA); verr != nil {
		return safefs.FileIdentity{}, newError(CodeTempInsecure, "the private runtime file did not verify: "+name, verr)
	}
	return id, nil
}

// verifyExisting re-verifies an already written private file.
func (t *tempSession) verifyExisting(name string, id safefs.FileIdentity, size int64, sha string) error {
	if err := platformVerifyFile(t.path, name, id, size, sha); err != nil {
		return newError(CodeTempInsecure, "the private runtime file did not verify: "+name, err)
	}
	return nil
}

// cleanup verifies the directory identity and marker, removes only this run's
// directory, and reports any cleanup failure as a localized warning instead of
// pretending success.
func (t *tempSession) cleanup() []string {
	if t == nil {
		return nil
	}
	var warnings []string
	markerData, err := platformReadFileBounded(t.path, "marker.json", markerMaxBytes)
	switch {
	case err == nil:
		var m Marker
		if jerr := json.Unmarshal(markerData, &m); jerr != nil {
			return []string{text(t.lang, "error.CleanupIncomplete") + ": " + text(t.lang, "sweep.reason.invalid")}
		}
		if verr := validateMarker(m, t.name, t.id, t.marker.OwnerSID); verr != nil {
			return []string{text(t.lang, "error.CleanupIncomplete") + ": " + text(t.lang, "sweep.reason.invalid")}
		}
	case errors.Is(err, fs.ErrNotExist):
		// We hold the identity from creation; a missing marker does not stop
		// cleaning our own directory, but the identity must still match.
	default:
		return []string{text(t.lang, "error.CleanupIncomplete") + ": " + text(t.lang, "sweep.reason.invalid")}
	}
	id, ierr := platformIdentityOfDir(t.path)
	if ierr != nil || id != t.id {
		return []string{text(t.lang, "error.CleanupIncomplete") + ": " + text(t.lang, "sweep.reason.identity")}
	}
	if cerr := platformCleanupDir(t.path, t.id); cerr != nil {
		warnings = append(warnings, text(t.lang, "error.CleanupIncomplete")+": "+text(t.lang, "sweep.reason.cleanup"))
	}
	return warnings
}

// validateMarker checks the marker schema, run id/name agreement, directory
// identity, owner, process fields and version facts. It never contains or
// validates a password, target path or archive content.
func validateMarker(m Marker, dirName string, dirID safefs.FileIdentity, ownerSID string) error {
	if m.Schema != MarkerSchema || m.Generator != MarkerGenerator {
		return errors.New("marker schema or generator mismatch")
	}
	if !isRunID(m.RunID) || m.DirName != TempPrefix+m.RunID || m.DirName != dirName {
		return errors.New("marker run id or directory name mismatch")
	}
	if m.DirIdentity != dirID.String() {
		return errors.New("marker directory identity mismatch")
	}
	if m.PID <= 0 || m.ProcessStart == "" {
		return errors.New("marker process facts are missing")
	}
	if m.OwnerSID == "" || m.OwnerSID != ownerSID {
		return errors.New("marker owner mismatch")
	}
	if m.AppVersion == "" || len(m.AppVersion) > 128 || m.EngineBuildID == "" || len(m.EngineBuildID) > 128 {
		return errors.New("marker version facts are invalid")
	}
	if m.HostArch != runtime.GOARCH {
		return errors.New("marker host architecture mismatch")
	}
	if _, err := time.Parse(time.RFC3339Nano, m.CreatedAt); err != nil {
		return errors.New("marker timestamp is invalid")
	}
	return nil
}

// sweepStale scans root for MyGoZipSFX-* directories and removes only those
// whose marker is valid, whose owner matches, whose directory identity matches
// the marker, whose directory is not a reparse point and whose recorded process
// is no longer alive. Anything that cannot be proven is preserved and reported.
func sweepStale(root, ownerSID, skipName string, alive func(pid int, start string) (bool, error), lang string) []string {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var notes []string
	cleaned := 0
	for _, ent := range entries {
		name := ent.Name()
		if !strings.HasPrefix(name, TempPrefix) || name == skipName {
			continue
		}
		path := filepath.Join(root, name)
		preserve := func(reason string) {
			notes = append(notes, text(lang, "sweep.preserved", name, text(lang, reason)))
		}
		if !ent.IsDir() {
			preserve("sweep.reason.invalid")
			continue
		}
		id, ierr := platformIdentityOfDir(path)
		if ierr != nil {
			preserve("sweep.reason.reparse")
			continue
		}
		markerData, rerr := platformReadFileBounded(path, "marker.json", markerMaxBytes)
		if rerr != nil {
			preserve("sweep.reason.noMarker")
			continue
		}
		var m Marker
		if jerr := json.Unmarshal(markerData, &m); jerr != nil {
			preserve("sweep.reason.invalid")
			continue
		}
		if verr := validateMarker(m, name, id, ownerSID); verr != nil {
			if strings.Contains(verr.Error(), "owner") {
				preserve("sweep.reason.owner")
			} else if strings.Contains(verr.Error(), "identity") {
				preserve("sweep.reason.identity")
			} else {
				preserve("sweep.reason.invalid")
			}
			continue
		}
		if alive != nil {
			isAlive, aerr := alive(m.PID, m.ProcessStart)
			if aerr != nil || isAlive {
				preserve("sweep.reason.alive")
				continue
			}
		}
		if cerr := platformCleanupDir(path, id); cerr != nil {
			preserve("sweep.reason.cleanup")
			continue
		}
		cleaned++
	}
	if cleaned > 0 {
		notes = append([]string{text(lang, "sweep.cleaned", cleaned)}, notes...)
	}
	return notes
}

// singletonKey derives a stable per-SFX mutex key from the executable path and
// payload digest. It is only an instance guard, not authentication.
func singletonKey(self *selfFile) string {
	sum := sha256.Sum256([]byte("mygozip-sfx-singleton-v1\x00" + strings.ToLower(self.path) + "\x00" + self.manifest.Payload.SHA256))
	return hex.EncodeToString(sum[:])
}

// absInside returns an absolute cleaned path and reports whether it stays
// inside root. It is used to assert the private worker/module paths.
func absInside(root, p string) (string, bool) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", false
	}
	rel, err := filepath.Rel(root, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", false
	}
	return abs, true
}
