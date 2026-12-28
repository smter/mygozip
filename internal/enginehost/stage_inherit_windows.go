//go:build windows

package enginehost

import (
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

// stagedWriteSupported is false on Windows: the pinned Windows worker only
// implements the read backend, so staged write requests must fail with
// Unsupported instead of reporting a success the backend cannot produce.
func stagedWriteSupported() bool { return false }

// attachInheritedStage adds the stage HANDLE to the child's inherited handles
// and returns its value for stageFd. Windows keeps the handle value in the
// child; the worker duplicates it for each request and never takes over the
// caller's handle.
func attachInheritedStage(cmd *exec.Cmd, f *os.File) (int, *Error) {
	if cmd == nil || f == nil {
		return 0, fmtError(CodeStageUnavailable, "start", "stage", "the inherited stage handle is missing")
	}
	h := syscall.Handle(f.Fd())
	if h == 0 || h == syscall.InvalidHandle {
		return 0, fmtError(CodeStageUnavailable, "start", "stage", "the inherited stage handle is invalid")
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.AdditionalInheritedHandles = append(cmd.SysProcAttr.AdditionalInheritedHandles, h)
	return int(h), nil
}

// dupInheritedFile duplicates f into an inheritable handle owned by the
// caller. It never closes or takes over f.
func dupInheritedFile(f *os.File) (*os.File, error) {
	current := windows.CurrentProcess()
	var dup windows.Handle
	if err := windows.DuplicateHandle(current, windows.Handle(f.Fd()), current, &dup, 0, true, windows.DUPLICATE_SAME_ACCESS); err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(dup), f.Name()), nil
}
