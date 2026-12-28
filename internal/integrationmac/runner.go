package integrationmac

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// CommandKind identifies one fixed system command shape. The adapter never
// builds an arbitrary command line.
type CommandKind string

const (
	CmdPluginkitMatch       CommandKind = "pluginkit.match"
	CmdPluginkitElectUse    CommandKind = "pluginkit.elect.use"
	CmdPluginkitElectIgnore CommandKind = "pluginkit.elect.ignore"
	CmdPluginkitRemove      CommandKind = "pluginkit.remove"
	CmdLSRegisterUnregister CommandKind = "lsregister.unregister"
	CmdCodesignVerify       CommandKind = "codesign.verify"
	CmdCodesignDisplay      CommandKind = "codesign.display"
	CmdCodesignEntitlements CommandKind = "codesign.entitlements"
	CmdPlutilJSON           CommandKind = "plutil.json"
	CmdDefaultsWrite        CommandKind = "defaults.write"
	CmdDefaultsDelete       CommandKind = "defaults.delete"
)

// Command is one fully resolved fixed command.
type Command struct {
	Kind CommandKind
	Path string
	Args []string
}

// CommandResult is the raw result of a fixed command. A non-zero ExitCode is
// reported in the result (not as a runner error) so callers can classify it.
type CommandResult struct {
	ExitCode int
	Stdout   []byte
	Stderr   []byte
}

// Runner executes fixed system commands. Tests inject a fake; production uses
// execRunner, which re-validates the allowlist before starting no shell.
type Runner interface {
	Run(ctx context.Context, command Command) (CommandResult, error)
}

// Builders for the fixed command shapes. Every variable component is validated
// again by validateFixedCommand.
func pluginkitMatchCommand() Command {
	return Command{Kind: CmdPluginkitMatch, Path: pluginkitBinary, Args: []string{"-m", "-A", "-D", "-v", "-i", ExtensionBundleIdentifier}}
}
func pluginkitElectCommand(use bool) Command {
	election := "ignore"
	kind := CmdPluginkitElectIgnore
	if use {
		election = "use"
		kind = CmdPluginkitElectUse
	}
	return Command{Kind: kind, Path: pluginkitBinary, Args: []string{"-e", election, "-i", ExtensionBundleIdentifier}}
}
func pluginkitRemoveCommand(appexPath string) Command {
	return Command{Kind: CmdPluginkitRemove, Path: pluginkitBinary, Args: []string{"-r", appexPath}}
}
func lsregisterUnregisterCommand(appPath string) Command {
	return Command{Kind: CmdLSRegisterUnregister, Path: lsregisterBinary, Args: []string{"-u", appPath}}
}
func codesignVerifyCommand(path string) Command {
	return Command{Kind: CmdCodesignVerify, Path: codesignBinary, Args: []string{"--verify", "--strict", path}}
}
func codesignDisplayCommand(path string) Command {
	return Command{Kind: CmdCodesignDisplay, Path: codesignBinary, Args: []string{"-dv", "--verbose=4", path}}
}
func codesignEntitlementsCommand(path string) Command {
	return Command{Kind: CmdCodesignEntitlements, Path: codesignBinary, Args: []string{"-d", "--entitlements", "-", "--xml", path}}
}
func plutilJSONCommand(plistPath string) Command {
	return Command{Kind: CmdPlutilJSON, Path: plutilBinary, Args: []string{"-convert", "json", "-o", "-", plistPath}}
}
func defaultsWriteCommand(plistPath, key, value string) Command {
	return Command{Kind: CmdDefaultsWrite, Path: defaultsBinary, Args: []string{"write", plistPath, key, "-string", value}}
}
func defaultsDeleteCommand(plistPath, key string) Command {
	return Command{Kind: CmdDefaultsDelete, Path: defaultsBinary, Args: []string{"delete", plistPath, key}}
}

func validBundleArg(path string) bool {
	return validPathText(path) && (strings.HasSuffix(path, ".app") || strings.HasSuffix(path, ".appex"))
}

func validInfoPlistArg(path string) bool {
	if !validPathText(path) || !strings.HasSuffix(path, "/Contents/Info.plist") {
		return false
	}
	return strings.Contains(path, ".app/") || strings.Contains(path, ".appex/")
}

func validGroupPlistArg(path string) bool {
	if !validPathText(path) || !strings.HasSuffix(path, ".plist") {
		return false
	}
	if strings.Contains(path, "..") {
		return false
	}
	return strings.Contains(path, "/Library/Group Containers/") && strings.Contains(path, "/Library/Preferences/")
}

func validDefaultsKey(key string) bool {
	return key == PolicyDefaultsKey || key == SelfMarkerDefaultsKey
}

// validateFixedCommand enforces the fixed-binary and fixed-argument allowlist.
// It rejects any other executable, relative path, option-shaped path argument,
// extra argument, or unsafe value before anything can be executed.
func validateFixedCommand(cmd Command) error {
	bad := func() error { return fmt.Errorf("%w: command is outside the fixed allowlist", ErrMalformedResult) }
	switch cmd.Kind {
	case CmdPluginkitMatch:
		if cmd.Path != pluginkitBinary || len(cmd.Args) != 6 || cmd.Args[0] != "-m" || cmd.Args[1] != "-A" || cmd.Args[2] != "-D" || cmd.Args[3] != "-v" || cmd.Args[4] != "-i" || cmd.Args[5] != ExtensionBundleIdentifier {
			return bad()
		}
	case CmdPluginkitElectUse, CmdPluginkitElectIgnore:
		want := "use"
		if cmd.Kind == CmdPluginkitElectIgnore {
			want = "ignore"
		}
		if cmd.Path != pluginkitBinary || len(cmd.Args) != 4 || cmd.Args[0] != "-e" || cmd.Args[1] != want || cmd.Args[2] != "-i" || cmd.Args[3] != ExtensionBundleIdentifier {
			return bad()
		}
	case CmdPluginkitRemove:
		if cmd.Path != pluginkitBinary || len(cmd.Args) != 2 || cmd.Args[0] != "-r" || !validBundleArg(cmd.Args[1]) || filepath.Base(cmd.Args[1]) != ExtensionBundleName {
			return bad()
		}
	case CmdLSRegisterUnregister:
		if cmd.Path != lsregisterBinary || len(cmd.Args) != 2 || cmd.Args[0] != "-u" || !validBundleArg(cmd.Args[1]) || !strings.HasSuffix(cmd.Args[1], ".app") {
			return bad()
		}
	case CmdCodesignVerify:
		if cmd.Path != codesignBinary || len(cmd.Args) != 3 || cmd.Args[0] != "--verify" || cmd.Args[1] != "--strict" || !validBundleArg(cmd.Args[2]) {
			return bad()
		}
	case CmdCodesignDisplay:
		if cmd.Path != codesignBinary || len(cmd.Args) != 3 || cmd.Args[0] != "-dv" || cmd.Args[1] != "--verbose=4" || !validBundleArg(cmd.Args[2]) {
			return bad()
		}
	case CmdCodesignEntitlements:
		if cmd.Path != codesignBinary || len(cmd.Args) != 5 || cmd.Args[0] != "-d" || cmd.Args[1] != "--entitlements" || cmd.Args[2] != "-" || cmd.Args[3] != "--xml" || !validBundleArg(cmd.Args[4]) {
			return bad()
		}
	case CmdPlutilJSON:
		if cmd.Path != plutilBinary || len(cmd.Args) != 5 || cmd.Args[0] != "-convert" || cmd.Args[1] != "json" || cmd.Args[2] != "-o" || cmd.Args[3] != "-" || (!validInfoPlistArg(cmd.Args[4]) && !validGroupPlistArg(cmd.Args[4])) {
			return bad()
		}
	case CmdDefaultsWrite:
		if cmd.Path != defaultsBinary || len(cmd.Args) != 5 || cmd.Args[0] != "write" || !validGroupPlistArg(cmd.Args[1]) || !validDefaultsKey(cmd.Args[2]) || cmd.Args[3] != "-string" || len(cmd.Args[4]) > 64*1024 || !utf8.ValidString(cmd.Args[4]) || strings.ContainsRune(cmd.Args[4], 0) {
			return bad()
		}
		if cmd.Args[2] == SelfMarkerDefaultsKey && cmd.Args[4] != SelfMarkerValue {
			return bad()
		}
	case CmdDefaultsDelete:
		if cmd.Path != defaultsBinary || len(cmd.Args) != 3 || cmd.Args[0] != "delete" || !validGroupPlistArg(cmd.Args[1]) || !validDefaultsKey(cmd.Args[2]) {
			return bad()
		}
	default:
		return bad()
	}
	return nil
}

const maxCommandOutput = 1 << 20

// execRunner is the production Runner. It never uses a shell and re-checks the
// fixed allowlist immediately before starting the process.
type execRunner struct{}

func newExecRunner() *execRunner { return &execRunner{} }

func (r *execRunner) Run(ctx context.Context, command Command) (CommandResult, error) {
	if err := ctx.Err(); err != nil {
		return CommandResult{}, err
	}
	if err := validateFixedCommand(command); err != nil {
		return CommandResult{}, err
	}
	stdout := newLimitedBuffer(maxCommandOutput)
	stderr := newLimitedBuffer(maxCommandOutput)
	cmd := exec.CommandContext(ctx, command.Path, command.Args...)
	cmd.Stdin = nil
	cmd.Env = os.Environ()
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	err := cmd.Run()
	if err == nil {
		return CommandResult{ExitCode: 0, Stdout: stdout.Bytes(), Stderr: stderr.Bytes()}, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return CommandResult{ExitCode: exitErr.ExitCode(), Stdout: stdout.Bytes(), Stderr: stderr.Bytes()}, nil
	}
	return CommandResult{}, fmt.Errorf("%w: %s could not be started: %v", ErrFixedCommand, command.Kind, err)
}

type limitedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func newLimitedBuffer(limit int) *limitedBuffer { return &limitedBuffer{limit: limit} }

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.buf.Len()+len(p) > b.limit {
		return 0, fmt.Errorf("output exceeds %d bytes", b.limit)
	}
	return b.buf.Write(p)
}

func (b *limitedBuffer) Bytes() []byte { return b.buf.Bytes() }

func commandFailed(kind CommandKind, result CommandResult) error {
	if result.ExitCode == 0 {
		return nil
	}
	return fmt.Errorf("%w: %s exited with status %d", ErrFixedCommand, kind, result.ExitCode)
}

// runFixed runs one fixed command and turns non-zero exits into an error.
func runFixed(ctx context.Context, runner Runner, cmd Command) error {
	result, err := runner.Run(ctx, cmd)
	if err != nil {
		return fmt.Errorf("%w: %s: %w", ErrFixedCommand, cmd.Kind, err)
	}
	return commandFailed(cmd.Kind, result)
}

// validateSelfCommand adds the per-adapter self-target constraint to the fixed
// allowlist: -r and codesign may only name the configured self appex/bundle,
// lsregister only the self bundle, plutil only the two Info.plist files or the
// self group-container preferences plist, and defaults only that same group
// preferences plist. Foreign bundle/appex paths are rejected before execution.
func validateSelfCommand(cmd Command, bundlePath, appexPath, home, appGroup string) error {
	if err := validateFixedCommand(cmd); err != nil {
		return err
	}
	bundleInfo := filepath.Join(bundlePath, "Contents", "Info.plist")
	appexInfo := filepath.Join(appexPath, "Contents", "Info.plist")
	groupPlist := ""
	if appGroup != "" {
		var err error
		groupPlist, err = containerPreferencesPath(home, appGroup)
		if err != nil {
			return fmt.Errorf("%w: app group preferences path is invalid", ErrMalformedResult)
		}
	}
	ok := func(target string, allowed ...string) bool {
		for _, candidate := range allowed {
			if candidate != "" && target == candidate {
				return true
			}
		}
		return false
	}
	switch cmd.Kind {
	case CmdPluginkitRemove:
		if !ok(cmd.Args[1], appexPath) {
			return fmt.Errorf("%w: removal target is not the self extension", ErrMalformedResult)
		}
	case CmdLSRegisterUnregister:
		if !ok(cmd.Args[1], bundlePath) {
			return fmt.Errorf("%w: unregister target is not the self app", ErrMalformedResult)
		}
	case CmdCodesignVerify, CmdCodesignDisplay, CmdCodesignEntitlements:
		if !ok(cmd.Args[len(cmd.Args)-1], bundlePath, appexPath) {
			return fmt.Errorf("%w: codesign target is not the self bundle or extension", ErrMalformedResult)
		}
	case CmdPlutilJSON:
		if !ok(cmd.Args[4], bundleInfo, appexInfo, groupPlist) {
			return fmt.Errorf("%w: plutil target is not a self plist", ErrMalformedResult)
		}
	case CmdDefaultsWrite, CmdDefaultsDelete:
		if !ok(cmd.Args[1], groupPlist) {
			return fmt.Errorf("%w: defaults target is not the self group preferences plist", ErrMalformedResult)
		}
	}
	return nil
}

// selfGuardedRunner wraps every injected Runner so the adapter can only send
// fixed commands whose variable paths name this adapter's own bundle, appex,
// or group-container preferences plist.
type selfGuardedRunner struct {
	inner      Runner
	bundlePath string
	appexPath  string
	home       string
	appGroup   string
}

func (r *selfGuardedRunner) Run(ctx context.Context, cmd Command) (CommandResult, error) {
	if err := validateSelfCommand(cmd, r.bundlePath, r.appexPath, r.home, r.appGroup); err != nil {
		return CommandResult{}, err
	}
	return r.inner.Run(ctx, cmd)
}
