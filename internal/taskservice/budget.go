package taskservice

import (
	"strconv"
	"strings"

	"mygozip/internal/archive"
	"mygozip/internal/resourcebudget"
)

// heavyWriteMemoryBytes is the source-derived threshold at which a staging
// Create/Modify run is admitted exclusively (it asks for every concurrency
// slot). The estimate below is an engineering heuristic built only from
// catalog-known memory-related fields; it is not a measurement of worker RSS,
// physical memory or disk use. 64 MiB matches the smallest known 64 MiB PPMd
// memory default and the 128/256 MiB LZMA2 dictionary defaults at levels 7/9.
const heavyWriteMemoryBytes int64 = 64 << 20

// stagingOperation reports whether op writes through a host staging area and
// therefore reserves a shared budget ceiling and concurrency slot before it
// starts. Test/Hash and file operations never take a staging lease.
func stagingOperation(op archive.Operation) bool {
	switch op {
	case archive.OperationExtract, archive.OperationCreate, archive.OperationModify:
		return true
	default:
		return false
	}
}

// heavyMemoryKeys lists the only parameter keys that are treated as evidence
// of a large encoder allocation for codec. BZip2 block sizes, Deflate's fixed
// 32 KiB window, memuse percentages, thread counts and solid block sizes are
// deliberately not memory estimates. Zstd's window key is d; its b job size is
// not a dictionary and is not used here.
func heavyMemoryKeys(codec archive.Codec) []string {
	switch codec {
	case archive.CodecLZMA, archive.CodecLZMA2:
		return []string{"d"}
	case archive.CodecPPMd:
		return []string{"mem"}
	case archive.CodecZstd:
		return []string{"d"}
	default:
		return nil
	}
}

// exclusiveWritePlan reports whether a staging write plan asks for exclusive
// admission under the 64 MiB heuristic. Only Create/Modify with resolved
// parameters qualify; Extract/Test/Hash and Auto/unknown plans never do.
// Explicit Custom or AutoSendDefault byte values of d/mem win over level
// defaults; an AutoOmit parameter at an explicit level may use the catalog's
// source-derived known default. Anything unknown is treated as "not known to
// be heavy" rather than guessed, and no value here is a measured RSS.
func exclusiveWritePlan(plan archive.OperationPlan) bool {
	if plan.Operation != archive.OperationCreate && plan.Operation != archive.OperationModify {
		return false
	}
	if plan.Parameters == nil {
		return false
	}
	catalog := archive.DefaultCatalog()
	codec := plan.Parameters.Codec
	if codec == "" {
		profile, ok := catalog.FormatProfile(plan.Format)
		if !ok {
			return false
		}
		codec = profile.AutoMethod
	}
	for _, key := range heavyMemoryKeys(codec) {
		if estimate, ok := plannedMemoryBytes(catalog, plan, codec, key); ok && estimate >= heavyWriteMemoryBytes {
			return true
		}
	}
	return false
}

// plannedMemoryBytes returns the source-derived byte estimate for key in one
// resolved plan. A parameter absent from the list is unknown (not implicitly
// omitted). A Custom/AutoSendDefault value that does not parse stays unknown
// instead of falling back to a level default.
func plannedMemoryBytes(catalog *archive.Catalog, plan archive.OperationPlan, codec archive.Codec, key string) (int64, bool) {
	for _, param := range plan.Parameters.Parameters {
		if param.Key != key {
			continue
		}
		switch param.State {
		case archive.Custom, archive.AutoSendDefault:
			return parseNormalizedBytes(param.Value)
		case archive.AutoOmit:
			level, explicit := plan.Parameters.Level.Level()
			if !explicit {
				return 0, false
			}
			for _, known := range catalog.KnownDefaults(plan.Format, codec, level) {
				if known.Key == key && known.Unit == archive.UnitBytes {
					return parseNormalizedBytes(known.Value)
				}
			}
			return 0, false
		default:
			return 0, false
		}
	}
	return 0, false
}

// parseNormalizedBytes accepts the catalog's canonical byte value form: a
// decimal byte count followed by 'b' (for example 67108864b). Percentages,
// other units and malformed values are unknown, never guessed.
func parseNormalizedBytes(raw string) (int64, bool) {
	if len(raw) < 2 || !strings.HasSuffix(raw, "b") {
		return 0, false
	}
	value, err := strconv.ParseInt(raw[:len(raw)-1], 10, 64)
	if err != nil || value <= 0 {
		return 0, false
	}
	return value, true
}

// tryAdmitStagingLocked attempts one non-blocking shared-budget admission for
// a queued staging archive task. It never waits and never calls Acquire, so
// holding the service mutex cannot deadlock a finishing run that needs the
// same mutex to settle its lease. A nil budget is the legacy direct-test path:
// no admission is performed and nil, true is returned. Only the caller may
// attach the returned lease to the task after the start transition succeeds.
func (s *Service) tryAdmitStagingLocked(rec *taskRecord) (*resourcebudget.Lease, bool) {
	if s.budget == nil {
		return nil, true
	}
	policy := s.budget.Policy()
	result, err := s.budget.TryAdmit(policy.RunAdmission(rec.id, exclusiveWritePlan(rec.plan)))
	if err != nil || result.Status != resourcebudget.AdmissionGranted || result.Lease == nil {
		return nil, false
	}
	return result.Lease, true
}

// settleLeaseLocked settles one task's admission lease exactly once when the
// task reaches a terminal state. The caller must hold s.mu. Cleanup failure
// (decided only from structured engine signals via
// enginehost.CleanupIncomplete, never from message text) retains the whole
// run ceiling while releasing slots; otherwise the lease is released. A
// retained lease is never passed CleanupProven here: this unit has no proof
// that the leftover temporary data was removed, so its bytes stay charged
// until the process exits.
func (s *Service) settleLeaseLocked(rec *taskRecord, cleanupIncomplete bool) {
	lease := rec.lease
	if lease == nil {
		return
	}
	rec.lease = nil
	if cleanupIncomplete {
		_ = lease.Retain()
		return
	}
	_ = lease.Release()
}
