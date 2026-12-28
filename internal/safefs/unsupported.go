//go:build !darwin && !linux && !windows

package safefs

import (
	"context"
	"io"
	"os"
)

// RootOptions configures [OpenRoot].
type RootOptions struct {
	Create bool
}

// Root is the unsupported-platform placeholder.
type Root struct{}

// Stage is the unsupported-platform placeholder.
type Stage struct{}

// StageFile is the unsupported-platform placeholder.
type StageFile struct{}

func unsupported(op string) error {
	return fail(op, "", ErrUnsupported, nil)
}

func OpenRoot(string, RootOptions) (*Root, error) { return nil, unsupported("open root") }
func RootFromInheritedHandle(uintptr, FileIdentity) (*Root, error) {
	return nil, unsupported("open inherited root")
}
func StageFromInheritedHandle(uintptr, FileIdentity) (*Stage, error) {
	return nil, unsupported("open inherited stage")
}
func (r *Root) Identity() FileIdentity { return FileIdentity{} }
func (r *Root) InheritHandle() (*os.File, error) {
	return nil, unsupported("inherit root")
}
func (r *Root) Stage() (*Stage, error) { return nil, unsupported("create stage") }
func (r *Root) Inspect(RelativePath) (Existing, error) {
	return Existing{}, unsupported("inspect")
}
func (r *Root) Close() error { return nil }
func (r *Root) Commit(*Stage, []OutputMappingFile) (CommitResult, error) {
	return CommitResult{}, unsupported("commit")
}
func (r *Root) Cleanup(*Stage) (Cleanup, error) { return Cleanup{}, unsupported("cleanup") }
func (s *Stage) Identity() FileIdentity         { return FileIdentity{} }
func (s *Stage) InheritHandle() (*os.File, error) {
	return nil, unsupported("inherit stage")
}
func (s *Stage) OpenWrite(RelativePath) (*StageFile, error) {
	return nil, unsupported("open write")
}
func (s *Stage) Write(context.Context, RelativePath, io.Reader) (int64, error) {
	return 0, unsupported("write")
}
func (s *Stage) Mkdir(RelativePath) error           { return unsupported("mkdir") }
func (s *Stage) Symlink(RelativePath, string) error { return unsupported("symlink") }
func (s *Stage) Close() error                       { return nil }
func (f *StageFile) Write([]byte) (int, error)      { return 0, unsupported("write stage file") }
func (f *StageFile) Seek(int64, int) (int64, error) { return 0, unsupported("seek stage file") }
func (f *StageFile) Truncate(int64) error           { return unsupported("truncate stage file") }
func (f *StageFile) Close() error                   { return unsupported("close stage file") }
func (f *StageFile) Abort() error                   { return unsupported("abort stage file") }
