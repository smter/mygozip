package main

import (
	"errors"
	"fmt"
	"sort"
	"sync/atomic"

	"mygozip/internal/safefs"
)

// approvedEntry is one validated index -> staging path mapping. Entries are
// keyed by archive index, so the engine's actual item index, kind and link
// target are checked against this map on every begin_item call.
type approvedEntry struct {
	index      uint32
	path       safefs.RelativePath
	kind       safefs.OutputKind
	linkTarget string
}

func parseApprovedEntries(entries []approvedEntryMsg) (map[uint32]*approvedEntry, []uint32, error) {
	mapping := make(map[uint32]*approvedEntry, len(entries))
	files := make([]safefs.OutputMappingFile, 0, len(entries))
	for _, e := range entries {
		if _, exists := mapping[e.Index]; exists {
			return nil, nil, fmt.Errorf("duplicate approved index %d", e.Index)
		}
		rel, err := safefs.ParseRelativePath(e.Path)
		if err != nil {
			return nil, nil, fmt.Errorf("approved index %d path: %w", e.Index, err)
		}
		var kind safefs.OutputKind
		switch e.Kind {
		case "file":
			kind = safefs.OutputFile
		case "dir":
			kind = safefs.OutputDir
		case "symlink":
			kind = safefs.OutputSymlink
		default:
			return nil, nil, fmt.Errorf("approved index %d has unknown kind %q", e.Index, e.Kind)
		}
		if kind != safefs.OutputSymlink && e.LinkTarget != "" {
			return nil, nil, fmt.Errorf("approved index %d is not a symlink but has a link target", e.Index)
		}
		mapping[e.Index] = &approvedEntry{index: e.Index, path: rel, kind: kind, linkTarget: e.LinkTarget}
		files = append(files, safefs.OutputMappingFile{
			Path:       rel,
			Kind:       kind,
			LinkTarget: e.LinkTarget,
			Overwrite:  safefs.NoOverwrite(),
		})
	}
	if err := safefs.ValidateOutputMapping(files); err != nil {
		return nil, nil, err
	}
	indices := make([]uint32, 0, len(mapping))
	for index := range mapping {
		indices = append(indices, index)
	}
	sort.Slice(indices, func(i, j int) bool { return indices[i] < indices[j] })
	return mapping, indices, nil
}

func kindFromWire(kind uint32) (safefs.OutputKind, bool) {
	switch OutputKind(kind) {
	case OutputKindFile:
		return safefs.OutputFile, true
	case OutputKindDirectory:
		return safefs.OutputDir, true
	case OutputKindSymlink:
		return safefs.OutputSymlink, true
	default:
		return 0, false
	}
}

// stageOutput is the OutputBridge implementation. It validates every engine
// begin_item call against the approved map and validates the link target the
// engine reports; only then does it create anything, through the safefs stage
// handle. Directories and symlinks are created in EndItem so a failed item
// leaves no staged entry behind.
type stageOutput struct {
	stage     *safefs.Stage
	entries   map[uint32]*approvedEntry
	visited   map[uint32]bool
	completed map[uint32]bool
	current   *safefs.StageFile
	entry     *approvedEntry
	active    bool
}

func newStageOutput(stage *safefs.Stage, entries map[uint32]*approvedEntry) *stageOutput {
	return &stageOutput{
		stage:     stage,
		entries:   entries,
		visited:   make(map[uint32]bool, len(entries)),
		completed: make(map[uint32]bool, len(entries)),
	}
}

func (o *stageOutput) BeginItem(index uint32, kind OutputKind, linkTarget string) error {
	if o.active {
		return fmt.Errorf("item %d started while item %d is still open", index, o.entry.index)
	}
	e := o.entries[index]
	if e == nil {
		return fmt.Errorf("archive item %d is not in the approved mapping", index)
	}
	wireKind, ok := kindFromWire(uint32(kind))
	if !ok {
		return fmt.Errorf("archive item %d has unsupported kind %d", index, kind)
	}
	if wireKind != e.kind {
		return fmt.Errorf("archive item %d kind %s does not match approved kind %s", index, wireKind, e.kind)
	}
	if e.kind == safefs.OutputSymlink {
		if linkTarget != e.linkTarget {
			return fmt.Errorf("archive item %d link target does not match the approved mapping", index)
		}
	} else if linkTarget != "" {
		return fmt.Errorf("archive item %d unexpectedly reported a link target", index)
	}
	if o.visited[index] {
		return fmt.Errorf("archive item %d was visited twice", index)
	}
	o.visited[index] = true
	o.entry = e
	o.active = true
	if e.kind == safefs.OutputFile {
		f, err := o.stage.OpenWrite(e.path)
		if err != nil {
			o.active = false
			o.entry = nil
			return err
		}
		o.current = f
	}
	return nil
}

func (o *stageOutput) WriteItem(data []byte) error {
	if !o.active || o.current == nil {
		return errors.New("no staged file is open for writing")
	}
	_, err := o.current.Write(data)
	return err
}

func (o *stageOutput) EndItem(index uint32) error {
	if !o.active || o.entry == nil || o.entry.index != index {
		return fmt.Errorf("end_item %d does not match the open item", index)
	}
	e := o.entry
	file := o.current
	o.active = false
	o.entry = nil
	o.current = nil
	var err error
	switch e.kind {
	case safefs.OutputFile:
		if file == nil {
			return fmt.Errorf("item %d has no staged file handle", index)
		}
		err = file.Close()
	case safefs.OutputDir:
		err = o.stage.Mkdir(e.path)
	case safefs.OutputSymlink:
		err = o.stage.Symlink(e.path, e.linkTarget)
	default:
		err = fmt.Errorf("item %d has unsupported approved kind %s", index, e.kind)
	}
	if err != nil {
		return err
	}
	o.completed[index] = true
	return nil
}

func (o *stageOutput) AbortItem(index uint32) {
	if !o.active || o.entry == nil || o.entry.index != index {
		return
	}
	if o.current != nil {
		o.current.Abort()
	}
	o.active = false
	o.entry = nil
	o.current = nil
}

// Finish aborts any item still open and reports whether every approved entry
// was both visited and completed.
func (o *stageOutput) Finish() (completedAll bool, activeAborted bool) {
	if o.active && o.entry != nil {
		o.AbortItem(o.entry.index)
		activeAborted = true
	}
	return len(o.visited) == len(o.entries) && len(o.completed) == len(o.entries), activeAborted
}

// OutputKind mirrors NZItemKind from the engine C ABI.
type OutputKind uint32

const (
	OutputKindFile      OutputKind = 0
	OutputKindDirectory OutputKind = 1
	OutputKindSymlink   OutputKind = 2
)

// OutputBridge is the staging output seam behind the approved output C ABI.
// The engine calls begin/write/end/abort; the worker validates the approved
// map and writes only through its handle-relative safefs stage. Keeping this
// seam separate from Bridge leaves the password/progress contract untouched
// and keeps nativeBackend at its existing seven methods.
type OutputBridge interface {
	BeginItem(index uint32, kind OutputKind, linkTarget string) error
	WriteItem(data []byte) error
	EndItem(index uint32) error
	AbortItem(index uint32)
}

// OutputSeeker and OutputTruncater are optional output capabilities. Archive
// creation needs them because 7z rewrites the header through a seekable
// stream; extraction never asks for them.
type OutputSeeker interface {
	SeekItem(offset int64, whence int) (int64, error)
}

type OutputTruncater interface {
	TruncateItem(size int64) error
}

type outputHolder struct{ Output OutputBridge }

var activeOutput atomic.Pointer[outputHolder]

func setActiveOutput(o OutputBridge) {
	if o == nil {
		activeOutput.Store(nil)
		return
	}
	activeOutput.Store(&outputHolder{Output: o})
}

func loadOutput() OutputBridge {
	h := activeOutput.Load()
	if h == nil {
		return nil
	}
	return h.Output
}

// approvedExtractor is an optional platform capability. Only a backend that
// implements it can write through the safe output callbacks; the seven-method
// nativeBackend interface stays unchanged for the Windows adapter.
type approvedExtractor interface {
	extractApproved(path string, indices []uint32, bridge Bridge, output OutputBridge) (Result, error)
}

var errApprovedExtractorUnavailable = errors.New("this engine backend does not support staged output")

// ExtractApproved runs the approved extraction ABI when the platform backend
// implements it. A backend without it fails closed.
func ExtractApproved(path string, indices []uint32, bridge Bridge, output OutputBridge) (Result, error) {
	be, ok := platformBackend.(approvedExtractor)
	if !ok {
		return Result{}, errApprovedExtractorUnavailable
	}
	return be.extractApproved(path, indices, bridge, output)
}

// stagedCreator is the optional creation counterpart of approvedExtractor.
// The engine writes a new archive through the same OutputBridge callbacks that
// approved extraction uses; the worker opens the destination inside its
// inherited stage and the host publishes it through Root.Commit.
type stagedCreator interface {
	createToStage(archiveName string, opts CreateOptions, bridge Bridge, output OutputBridge) (Result, error)
}

var errStagedCreatorUnavailable = errors.New("this engine backend does not support staged creation")

// CreateToStage streams a new archive through approved output callbacks when
// the platform backend implements it.
func CreateToStage(archiveName string, opts CreateOptions, bridge Bridge, output OutputBridge) (Result, error) {
	be, ok := platformBackend.(stagedCreator)
	if !ok {
		return Result{}, errStagedCreatorUnavailable
	}
	return be.createToStage(archiveName, opts, bridge, output)
}

// stageArchiveOutput adapts the single-archive create stream to a StageFile.
// The engine sees one file item (index 0); BeginItem opens the approved path
// through the stage, WriteItem appends archive bytes, EndItem closes it for
// commit, and AbortItem removes the partial file.
type stageArchiveOutput struct {
	stage   *safefs.Stage
	path    safefs.RelativePath
	file    *safefs.StageFile
	started bool
	closed  bool
}

func newStageArchiveOutput(stage *safefs.Stage, path safefs.RelativePath) *stageArchiveOutput {
	return &stageArchiveOutput{stage: stage, path: path}
}

func (o *stageArchiveOutput) BeginItem(index uint32, kind OutputKind, linkTarget string) error {
	if o.started || o.closed {
		return errors.New("archive output is already open or finished")
	}
	if index != 0 || kind != OutputKindFile || linkTarget != "" {
		return fmt.Errorf("archive output must be one regular-file item (index 0), got index %d kind %d", index, kind)
	}
	f, err := o.stage.OpenWrite(o.path)
	if err != nil {
		return err
	}
	o.file = f
	o.started = true
	return nil
}

func (o *stageArchiveOutput) WriteItem(data []byte) error {
	if o.file == nil {
		return errors.New("archive output is not open")
	}
	_, err := o.file.Write(data)
	return err
}

func (o *stageArchiveOutput) EndItem(index uint32) error {
	if index != 0 || o.file == nil {
		return errors.New("archive output is not open")
	}
	f := o.file
	o.file = nil
	if err := f.Close(); err != nil {
		return err
	}
	o.closed = true
	return nil
}

// SeekItem moves the staged archive handle; whence uses the stream constants
// 0=start, 1=current, 2=end, which match io.SeekStart/SeekCurrent/SeekEnd.
func (o *stageArchiveOutput) SeekItem(offset int64, whence int) (int64, error) {
	if o.file == nil {
		return 0, errors.New("archive output is not open")
	}
	if whence < 0 || whence > 2 {
		return 0, fmt.Errorf("invalid seek origin %d", whence)
	}
	return o.file.Seek(offset, whence)
}

func (o *stageArchiveOutput) TruncateItem(size int64) error {
	if o.file == nil {
		return errors.New("archive output is not open")
	}
	if size < 0 {
		return errors.New("archive output size must not be negative")
	}
	return o.file.Truncate(size)
}

func (o *stageArchiveOutput) AbortItem(index uint32) {
	if o.file != nil {
		_ = o.file.Abort()
		o.file = nil
	}
}

// Finish reports whether EndItem closed the staged archive for commit.
func (o *stageArchiveOutput) Finish() bool { return o.closed }

// Abort removes an unfinished archive file after an engine or protocol error.
func (o *stageArchiveOutput) Abort() {
	if o.file != nil {
		_ = o.file.Abort()
		o.file = nil
	}
}
