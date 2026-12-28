package main

import (
	"path/filepath"
	"strings"

	"mygozip/internal/safefs"
)

// handleRawEntryDecode decodes selected old item payloads into approved regular
// files inside the inherited stage. It uses the same password role prompts as
// updateToStage (never a password field) and fails closed on output or guard
// errors. Completed raw files stay in the stage for host inspection/cleanup.
func (s *server) handleRawEntryDecode(se *session, m *rawEntryDecodeMsg) {
	reject := func(code, message string) { s.reject(m.ID, code, message) }
	if !supportsRawEntryDecode() {
		reject("unsupported", "raw entry decoding is not available on this platform backend")
		return
	}
	if !validInheritedStageHandle(m.StageFD) {
		reject("invalidRequest", "stageFd must be an inherited descriptor >= 3")
		return
	}
	if m.StageIdentity == "" {
		reject("invalidRequest", "stageIdentity is required")
		return
	}
	if m.Source == "" || !filepath.IsAbs(m.Source) {
		reject("invalidRequest", "source must be an absolute path")
		return
	}
	format, ok := rebuildFormatName(m.Format)
	if !ok {
		reject("invalidRequest", "format must be 7z or zip")
		return
	}
	if len(m.Entries) == 0 {
		reject("invalidRequest", "entries must not be empty")
		return
	}
	if len(m.Entries) > updateMaxOps {
		reject("invalidRequest", "too many raw entries")
		return
	}
	if m.SourceFingerprint == nil {
		reject("invalidRequest", "sourceFingerprint is required")
		return
	}
	header, ok := updateHexSHA256(m.SourceFingerprint.HeaderSHA256)
	if !ok || m.SourceFingerprint.Size < 0 {
		reject("invalidRequest", "sourceFingerprint is malformed")
		return
	}
	fp := &updateFingerprintMsg{Size: m.SourceFingerprint.Size, MTimeNano: m.SourceFingerprint.MTimeNano, HeaderSHA256: header}
	approved := make([]approvedEntryMsg, 0, len(m.Entries))
	for _, e := range m.Entries {
		rel, err := safefs.ParseRelativePath(e.Path)
		if err != nil {
			reject("invalidApprovedMap", "raw entry path: "+err.Error())
			return
		}
		if strings.HasPrefix(strings.ToLower(rel.String()), rebuildSpoolPrefix+"-") {
			reject("invalidApprovedMap", "raw entry path must not use the internal rebuild spool prefix")
			return
		}
		approved = append(approved, approvedEntryMsg{Index: e.Index, Path: rel.String(), Kind: "file"})
	}
	mapping, indices, err := parseApprovedEntries(approved)
	if err != nil {
		reject("invalidApprovedMap", err.Error())
		return
	}
	ledger, lerr := newStageLedger(m.Limits)
	if lerr != nil {
		reject("invalidRequest", "stage byte limits are invalid")
		return
	}
	guard, rerr := openUpdateSource(m.Source, fp)
	if rerr != nil {
		reject(rerr.code, rerr.message)
		return
	}
	defer guard.Close()
	bridge := &rebuildBridge{se: se}
	if m.NeedsSourcePassword {
		pw, ok := se.askPasswordRole("The old archive is encrypted. Provide its password to decode its entries.", updateSourcePasswordKind)
		if !ok {
			s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "cancelled"})
			return
		}
		bridge.sourcePassword = &pw
	}
	if se.cancelled() {
		s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "cancelled"})
		return
	}
	info, ierr := platformBackend.inspect(m.Source, bridge)
	if ierr != nil {
		if bridge.aborted {
			s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "cancelled"})
			return
		}
		s.respondOpenError(se, m.ID, ierr)
		return
	}
	if !strings.EqualFold(info.Format, format) {
		reject("unsupported", "the source archive format does not match the requested format")
		return
	}
	for _, idx := range indices {
		if int(idx) >= len(info.Items) {
			reject("invalidRequest", "a raw entry index is out of range")
			return
		}
		if info.Items[idx].IsDirectory {
			reject("invalidRequest", "directory items have no raw payload")
			return
		}
	}
	if rerr := guard.verify(); rerr != nil {
		reject(rerr.code, rerr.message)
		return
	}
	if se.cancelled() {
		s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "cancelled"})
		return
	}
	stage, serr := openInheritedStage(m.StageFD, m.StageIdentity)
	if serr != nil {
		reject("stageUnavailable", serr.Error())
		return
	}
	defer stage.Close()
	out := newStageOutput(stage, mapping, ledger)
	res, derr := DecodeRawEntries(m.Source, format, indices, bridge, out)
	completedAll, _ := out.Finish()
	if code, msg := outputFailureCode(out.Failure()); code != "" {
		reject(code, msg)
		return
	}
	if derr != nil {
		if bridge.aborted {
			s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "cancelled"})
			return
		}
		s.respondOpenError(se, m.ID, derr)
		return
	}
	if res.Status != StatusOK {
		if bridge.aborted {
			res.Status = StatusCancelled
		}
		s.finishResult(se, m.ID, res, "", "")
		return
	}
	if !completedAll {
		res.Status = StatusFailed
		res.FailureCount++
		se.Failure(m.Source, "not all raw entries were decoded")
		s.finishResult(se, m.ID, res, "", "")
		return
	}
	if rerr := guard.verify(); rerr != nil {
		se.Failure(m.Source, "the source archive changed during raw entry decoding")
		res.Status = StatusFailed
		res.FailureCount++
		s.finishResult(se, m.ID, res, "", "")
		return
	}
	s.finishResult(se, m.ID, res, "", "")
}
