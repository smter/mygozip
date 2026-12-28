//go:build windows

package integrationwin

import (
	"context"
	"fmt"
	"os"
	"strings"

	"golang.org/x/sys/windows"

	"mygozip/internal/integration"
)

type windowsSystem struct{}

func newWindowsSystem() SystemInfo { return windowsSystem{} }

// OSBuild returns the real Windows build number through RtlGetVersion, which
// is not subject to manifest-based version lies.
func (windowsSystem) OSBuild(ctx context.Context) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	info := windows.RtlGetVersion()
	if info == nil {
		return 0, fmt.Errorf("RtlGetVersion unavailable")
	}
	return int(info.BuildNumber), nil
}

// NativeArch reports the native kernel/Explorer architecture, not the
// architecture this process may be emulated under. On ARM64 Windows an x64
// process must still see ArchARM64 so an x64 shell DLL is rejected.
func (windowsSystem) NativeArch(ctx context.Context) (Arch, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	var processMachine, nativeMachine uint16
	if err := windows.IsWow64Process2(windows.CurrentProcess(), &processMachine, &nativeMachine); err == nil {
		switch nativeMachine {
		case peMachineAMD64:
			return ArchAMD64, nil
		case peMachineARM64:
			return ArchARM64, nil
		default:
			return "", fmt.Errorf("unsupported native architecture 0x%04x", nativeMachine)
		}
	}
	// Fallback for hosts where IsWow64Process2 is unavailable: the environment
	// reports the native architecture in PROCESSOR_ARCHITEW6432 when this
	// process is emulated, otherwise in PROCESSOR_ARCHITECTURE.
	v := os.Getenv("PROCESSOR_ARCHITEW6432")
	if v == "" {
		v = os.Getenv("PROCESSOR_ARCHITECTURE")
	}
	switch strings.ToUpper(v) {
	case "AMD64":
		return ArchAMD64, nil
	case "ARM64":
		return ArchARM64, nil
	}
	return "", fmt.Errorf("native architecture unavailable")
}

func resolvePowerShellExe() (string, error) {
	root := os.Getenv("SystemRoot")
	if err := validateWindowsAbsPath(root, 200, false); err != nil {
		return "", fmt.Errorf("%w: SystemRoot is unavailable", ErrInvalidConfig)
	}
	exe := root + `\System32\WindowsPowerShell\v1.0\powershell.exe`
	if err := validatePowerShellExe(exe); err != nil {
		return "", err
	}
	return exe, nil
}

// NewSystem constructs the real Windows adapter. It reads only the trusted
// install root configuration; no user profile, certificate, package, or
// registry value is touched until a caller explicitly confirms a plan and
// invokes Mutate.
func NewSystem(opts SystemOptions) (integration.Adapter, error) {
	ps, err := resolvePowerShellExe()
	if err != nil {
		return nil, err
	}
	a, err := New(Options{
		InstallDir:    opts.InstallDir,
		AppVersion:    opts.AppVersion,
		PowerShellExe: ps,
		Manifest:      opts.Manifest,
		Package:       opts.Package,
		Deps: Deps{
			Registry:  newWindowsRegistry(),
			Processes: newExecProcessRunner(),
			Files:     newOSFiles(),
			System:    newWindowsSystem(),
		},
	})
	if err != nil {
		return nil, err
	}
	return a, nil
}
