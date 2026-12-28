//go:build !windows

package enginehost

import (
	"os"
	"os/exec"
	"runtime"

	"golang.org/x/sys/unix"
)

// stagedWriteSupported reports whether this platform's worker implements the
// approved staged write requests. Only the macOS worker has the real staged
// output callbacks; every other platform fails closed.
func stagedWriteSupported() bool { return runtime.GOOS == "darwin" }

// attachInheritedStage passes f to the child through ExtraFiles, where the
// first entry is fd 3, and returns the descriptor number sent in stageFd.
func attachInheritedStage(cmd *exec.Cmd, f *os.File) (int, *Error) {
	if cmd == nil || f == nil {
		return 0, fmtError(CodeStageUnavailable, "start", "stage", "the inherited stage handle is missing")
	}
	cmd.ExtraFiles = append(cmd.ExtraFiles, f)
	return 2 + len(cmd.ExtraFiles), nil
}

// dupInheritedFile duplicates f into a close-on-exec descriptor owned by the
// caller. It never closes or takes over f.
func dupInheritedFile(f *os.File) (*os.File, error) {
	fd, err := unix.Dup(int(f.Fd()))
	if err != nil {
		return nil, err
	}
	unix.CloseOnExec(fd)
	return os.NewFile(uintptr(fd), f.Name()), nil
}
