//go:build !darwin && !linux && !windows

package safefs

import "context"

// StageEntry describes one entry below a staging directory as observed through
// the stage handle without following links. This build has no staging read
// support and every read returns [ErrUnsupported].
type StageEntry struct {
	Path       RelativePath
	Kind       OutputKind
	Size       int64
	Identity   FileIdentity
	LinkTarget string
}

// StageReadFile is the unsupported-platform placeholder for an open staged
// file.
type StageReadFile struct{}

func (s *Stage) Inspect(RelativePath) (StageEntry, error) {
	return StageEntry{}, unsupported("inspect stage")
}

func (s *Stage) Entries(context.Context) ([]StageEntry, error) {
	return nil, unsupported("list stage")
}

func (s *Stage) OpenRead(RelativePath) (*StageReadFile, error) {
	return nil, unsupported("open read stage")
}

func (f *StageReadFile) Read([]byte) (int, error)       { return 0, unsupported("read stage file") }
func (f *StageReadFile) Seek(int64, int) (int64, error) { return 0, unsupported("seek stage file") }
func (f *StageReadFile) Close() error                   { return unsupported("close stage file") }
func (f *StageReadFile) Size() int64                    { return 0 }
func (f *StageReadFile) Identity() FileIdentity         { return FileIdentity{} }
