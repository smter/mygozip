//go:build windows

package integrationwin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// execProcessRunner is the production ProcessRunner. It executes only the
// fixed system PowerShell with the exact fixed argument vector
// (-NoLogo -NoProfile -NonInteractive -EncodedCommand <base64 script>); there
// is no shell, no command string, no ExecutionPolicy argument, and no
// certificate command. Stdin carries strict request JSON only.
type execProcessRunner struct{}

func newExecProcessRunner() ProcessRunner { return execProcessRunner{} }

func (execProcessRunner) Run(ctx context.Context, cmd Command) (CommandResult, error) {
	if err := ctx.Err(); err != nil {
		return CommandResult{}, err
	}
	if err := validatePowerShellExe(cmd.Exe); err != nil {
		return CommandResult{}, fmt.Errorf("fixed system PowerShell path required: %w", err)
	}
	if len(cmd.Args) != 5 || cmd.Args[0] != "-NoLogo" || cmd.Args[1] != "-NoProfile" || cmd.Args[2] != "-NonInteractive" || cmd.Args[3] != "-EncodedCommand" || cmd.Args[4] == "" {
		return CommandResult{}, fmt.Errorf("fixed PowerShell argument vector required")
	}
	if strings.ContainsAny(cmd.Args[4], " \t\r\n") {
		return CommandResult{}, fmt.Errorf("encoded script must be one base64 argument")
	}
	maxOut := cmd.MaxStdout
	if maxOut <= 0 || maxOut > maxPSOutputBytes+1 {
		maxOut = maxPSOutputBytes + 1
	}
	maxErr := cmd.MaxStderr
	if maxErr <= 0 || maxErr > maxPSErrorBytes+1 {
		maxErr = maxPSErrorBytes + 1
	}
	stdout := &boundedBuffer{limit: maxOut}
	stderr := &boundedBuffer{limit: maxErr}
	c := exec.CommandContext(ctx, cmd.Exe, cmd.Args...)
	c.Stdin = bytes.NewReader(cmd.Stdin)
	c.Stdout = stdout
	c.Stderr = stderr
	err := c.Run()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return CommandResult{ExitCode: exitErr.ExitCode(), Stdout: stdout.bytes(), Stderr: stderr.bytes()}, nil
		}
		return CommandResult{}, fmt.Errorf("run fixed PowerShell process: %w", err)
	}
	return CommandResult{ExitCode: 0, Stdout: stdout.bytes(), Stderr: stderr.bytes()}, nil
}

// boundedBuffer keeps at most limit bytes and silently drops the rest. The
// caller detects overflow by the returned length exceeding its declared bound.
type boundedBuffer struct {
	limit int
	buf   bytes.Buffer
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	original := len(p)
	if b.buf.Len() < b.limit {
		room := b.limit - b.buf.Len()
		if len(p) > room {
			p = p[:room]
		}
		_, _ = b.buf.Write(p)
	}
	return original, nil
}

func (b *boundedBuffer) bytes() []byte {
	return append([]byte(nil), b.buf.Bytes()...)
}
