package integrationwin

import "context"

// Registry is the narrow per-user registry abstraction used by the adapter.
// All paths are relative to HKEY_CURRENT_USER; the production implementation
// never opens HKEY_LOCAL_MACHINE or HKEY_CLASSES_ROOT and never enumerates
// subkeys or values.
//
// Get returns ok=false only when the value is absent. A missing parent key is
// also an absent value. Set creates the key path and writes exactly one value
// with the given type and raw data. Delete removes exactly one named value and
// returns an error when the value is absent. DeleteKeyIfEmpty removes only a
// key that has no values and no subkeys; a missing or non-empty key is a no-op
// (nil). ListValues returns the value names of exactly the fixed own discovery
// marker key (Software\MyGoZip\Integration\OpenWith); every other key path is
// rejected so the adapter can never enumerate values of a foreign or shared
// key, and it never enumerates subkeys.
type Registry interface {
	Get(ctx context.Context, keyPath, valueName string) (RegistryValue, bool, error)
	Set(ctx context.Context, keyPath, valueName string, value RegistryValue) error
	Delete(ctx context.Context, keyPath, valueName string) error
	DeleteKeyIfEmpty(ctx context.Context, keyPath string) error
	ListValues(ctx context.Context, keyPath string) ([]string, error)
}

// RegistryValue is one raw registry value. Type uses the Windows REG_* numbers
// (REG_NONE = 0, REG_SZ = 1). Data is the raw bytes of the value (UTF-16LE for
// REG_SZ, including the terminating NUL as stored).
type RegistryValue struct {
	Type uint32
	Data []byte
}

// Command is one fixed, shell-free process invocation. The adapter never
// builds Exe or Args from user input: Exe is the absolute system PowerShell
// path and Args are constants plus a constant encoded script. Stdin carries
// the request JSON; the script reads it and never evaluates it as code.
type Command struct {
	Exe       string
	Args      []string
	Stdin     []byte
	MaxStdout int
	MaxStderr int
}

// CommandResult is the captured result of a Command. A non-zero ExitCode is
// returned through ExitCode with a nil error; a non-nil error means the
// process could not be started or could not be observed.
type CommandResult struct {
	ExitCode int
	Stdout   []byte
	Stderr   []byte
}

// ProcessRunner runs one fixed Command without a shell. The production
// implementation uses os/exec directly with an absolute executable path and
// bounded stdout/stderr capture.
type ProcessRunner interface {
	Run(ctx context.Context, cmd Command) (CommandResult, error)
}

// FileStat is the subset of file metadata needed by the adapter.
type FileStat struct {
	Size  int64
	IsDir bool
}

// Files is the narrow read-only file abstraction used for the shell DLL PE
// header and for checking that the signed MSIX artifact exists. The adapter
// never writes or deletes files.
type Files interface {
	Stat(ctx context.Context, path string) (FileStat, error)
	ReadAt(ctx context.Context, path string, offset int64, length int) ([]byte, error)
}

// SystemInfo reports read-only facts about the Windows host. NativeArch is
// the native Explorer/kernel architecture (not the architecture this process
// happens to be emulated under).
type SystemInfo interface {
	OSBuild(ctx context.Context) (int, error)
	NativeArch(ctx context.Context) (Arch, error)
}
