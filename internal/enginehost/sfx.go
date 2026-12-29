package enginehost

import (
	"context"
	"path/filepath"
	"runtime"

	"mygozip/internal/archive"
	"mygozip/internal/resourcebudget"
)

// engineMode is the immutable admission mode of one Engine and the Clients it
// spawns. The zero value is the normal product engine. engineModeSFX is only
// constructed by OpenSfxEngine; it is not a gate a caller can set on an
// existing engine and it is never read from a context or a package global.
type engineMode uint8

const (
	engineModeNormal engineMode = iota
	engineModeSFX
)

// SfxEngineOptions configures the Windows SFX-only extract engine.
// WorkerPath and ModuleDir must be absolute and point at the private per-run
// SFX runtime directory. RunPolicy is copied by value at open; nil selects
// resourcebudget.DefaultPolicy(). There is no setter and no context override.
type SfxEngineOptions struct {
	WorkerPath string
	ModuleDir  string
	RunPolicy  *resourcebudget.Policy
}

// OpenSfxEngine opens a read/extract-only Engine for the Windows SFX host.
// It is only available on Windows and only when the real worker handshake
// advertises stageLimits and a readable 7z format with safe extraction. The
// default OpenEngine and the default Client staged-write admission are not
// changed: this mode is per instance and is not reachable through a public
// gate, a context value or a global switch.
func OpenSfxEngine(ctx context.Context, opts SfxEngineOptions) (*Engine, error) {
	if runtime.GOOS != "windows" {
		return nil, &Error{Code: CodeUnsupported, Stage: "start", Message: "the SFX extract engine is available on Windows only", ExitCode: -1}
	}
	if opts.WorkerPath == "" || opts.ModuleDir == "" || !filepath.IsAbs(opts.WorkerPath) || !filepath.IsAbs(opts.ModuleDir) {
		return nil, &Error{Code: CodeInvalidRequest, Stage: "start", Message: "the SFX engine worker and module paths must be absolute", ExitCode: -1}
	}
	e, err := openEngine(ctx, EngineOptions{WorkerPath: opts.WorkerPath, ModuleDir: opts.ModuleDir, RunPolicy: opts.RunPolicy}, engineModeSFX)
	if err != nil {
		return nil, err
	}
	if !e.stageLimits {
		_ = e.Close()
		return nil, stageLimitsUnsupported("start", "")
	}
	if !sfxCapabilitiesUsable(e.caps) {
		_ = e.Close()
		return nil, &Error{Code: CodeUnsupported, Stage: "capabilities", Message: "the SFX extract engine requires a readable 7z format with safe extraction support", ExitCode: -1}
	}
	return e, nil
}

func sfxCapabilitiesUsable(caps archive.Capabilities) bool {
	if !caps.SupportsSafeExtract {
		return false
	}
	for _, fc := range caps.Formats {
		if fc.Format == archive.Format7z && fc.Read {
			return true
		}
	}
	return false
}

// engineGatesForMode returns the effective gates for one engine mode. The SFX
// mode never honors caller write gates: only read and safe extraction exist.
func engineGatesForMode(passed archive.StageGates, mode engineMode) archive.StageGates {
	if mode == engineModeSFX {
		return archive.StageGates{archive.GateRead: true, archive.GateExtractSafe: true}
	}
	return engineGates(passed)
}

func sfxOperationAllowed(op archive.Operation) bool {
	return op == archive.OperationTest || op == archive.OperationExtract
}

func (e *Engine) sfxRejectOperation(stage string, op archive.Operation) *Error {
	if e == nil || e.mode != engineModeSFX || sfxOperationAllowed(op) {
		return nil
	}
	return &Error{Code: CodeUnsupported, Stage: stage, Message: "the SFX extract engine is read/extract-only: " + string(op) + " is unavailable; no files were written", ExitCode: -1}
}
