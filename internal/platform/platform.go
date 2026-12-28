// Package platform is the small operating-system adapter under the app core.
// It validates paths at this boundary, presents the system share sheet through
// a real MyGo window, and uses MyGo's native shell integration for reveal,
// trash and opening a path. No operation is driven through a shell command
// string, and trash never falls back to permanent deletion.
package platform

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/egoist/mygo"

	"mygozip/internal/command"
)

// Error is an actionable platform failure. Reason is one of the existing
// command reason codes so the UI can map it to a localized message; Message
// is safe context and never contains a password.
type Error struct {
	Reason  command.Reason
	Message string
}

func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}
	if e.Reason == "" {
		return "platform: " + e.Message
	}
	return "platform(" + string(e.Reason) + "): " + e.Message
}

// ReasonOf returns the stable reason code of a platform error, or "" when
// err is nil or came from elsewhere.
func ReasonOf(err error) command.Reason {
	var pe *Error
	if errors.As(err, &pe) {
		return pe.Reason
	}
	return ""
}

var (
	// ErrWindowUnavailable reports that no live window can show the share
	// sheet. It maps to shareUnavailable and is never a fake success.
	ErrWindowUnavailable = &Error{Reason: command.ReasonShareUnavailable, Message: "the system share sheet is unavailable: no window is ready"}
	// ErrShareFailed reports that the window or the OS refused to show the share
	// sheet. The artifacts stay where they are.
	ErrShareFailed = &Error{Reason: command.ReasonShareUnavailable, Message: "the system share sheet could not be shown"}
	// ErrUnsupported reports an operation this platform does not provide.
	ErrUnsupported = &Error{Reason: command.ReasonPlatform, Message: "this operation is not supported on this platform"}
	// ErrFailed reports an operating-system failure while performing a user action.
	ErrFailed = &Error{Reason: command.ReasonPlatform, Message: "the operation failed"}
	// ErrInvalidPath reports a path that is empty, relative or not clean.
	ErrInvalidPath = &Error{Reason: command.ReasonSelection, Message: "path must be a clean absolute path"}
	// ErrMissing reports an item that does not exist (or was removed just before).
	ErrMissing = &Error{Reason: command.ReasonSelection, Message: "the item is no longer available"}
	// ErrNotRegular reports a share item that is not a regular file.
	ErrNotRegular = &Error{Reason: command.ReasonSelection, Message: "a share item is not a regular file"}
	// ErrNoFiles reports a share request with no successful output.
	ErrNoFiles = &Error{Reason: command.ReasonSelection, Message: "there is no successful output to share"}
	// ErrDuplicateFile reports a repeated path in one share request.
	ErrDuplicateFile = &Error{Reason: command.ReasonSelection, Message: "the share list repeats a file"}
	// ErrInvalidTitle reports a title that cannot name the share panel safely.
	ErrInvalidTitle = &Error{Reason: command.ReasonSelection, Message: "the share title is not valid"}
)

// CheckPath accepts only a non-empty clean absolute path without NUL. It is
// the shared boundary check for explicit user actions and share files.
func CheckPath(path string) (string, error) {
	if path == "" || strings.ContainsRune(path, 0) {
		return "", fmt.Errorf("%w: path is empty or contains NUL", ErrInvalidPath)
	}
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return "", fmt.Errorf("%w: %q", ErrInvalidPath, path)
	}
	return path, nil
}

func existingPath(path string) (string, error) {
	abs, err := CheckPath(path)
	if err != nil {
		return "", err
	}
	if _, err := os.Lstat(abs); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("%w: %q", ErrMissing, abs)
		}
		return "", &Error{Reason: command.ReasonSelection, Message: "the item can't be inspected: " + err.Error()}
	}
	return abs, nil
}

// ShareFile is one absolute, existing regular file that a fully successful
// task produced. Its unexported path is only built by NewShareFile, so a
// relative path, a missing file, a failed or a cancelled output never reaches
// the share sheet through the typed boundary.
type ShareFile struct {
	path string
}

// NewShareFile validates one share artifact. The caller is responsible for
// passing only artifacts of a fully completed task; the platform boundary
// additionally proves the file exists and is a regular file right now.
func NewShareFile(path string) (ShareFile, error) {
	abs, err := CheckPath(path)
	if err != nil {
		return ShareFile{}, err
	}
	info, err := os.Stat(abs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ShareFile{}, fmt.Errorf("%w: %q", ErrMissing, abs)
		}
		return ShareFile{}, &Error{Reason: command.ReasonSelection, Message: "the share file can't be inspected: " + err.Error()}
	}
	if !info.Mode().IsRegular() {
		return ShareFile{}, fmt.Errorf("%w: %q", ErrNotRegular, abs)
	}
	return ShareFile{path: abs}, nil
}

// NewShareFiles validates a complete artifact list for one share call.
func NewShareFiles(paths []string) ([]ShareFile, error) {
	if len(paths) == 0 {
		return nil, ErrNoFiles
	}
	out := make([]ShareFile, 0, len(paths))
	seen := make(map[string]struct{}, len(paths))
	for _, path := range paths {
		file, err := NewShareFile(path)
		if err != nil {
			return nil, err
		}
		if _, dup := seen[file.path]; dup {
			return nil, fmt.Errorf("%w: %q", ErrDuplicateFile, file.path)
		}
		seen[file.path] = struct{}{}
		out = append(out, file)
	}
	return out, nil
}

// Path returns the validated absolute path.
func (f ShareFile) Path() string { return f.path }

func validShareTitle(title string) bool {
	if utf8.RuneCountInString(title) > 256 {
		return false
	}
	for _, r := range title {
		if r == 0 || r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// RealMyGoWindow presents the system share sheet through one MyGo window.
// A nil or closed window is unavailable: Share returns ErrWindowUnavailable
// and never reports a fake success. The UI injects its window after the shell
// starts. Share passes only Files and Title: there is no mail, MAPI, SMTP,
// account, text or URL channel. A nil return means only that the sheet was
// shown; it does not mean the user sent or completed anything, and the
// artifacts are never deleted or moved here.
type RealMyGoWindow struct {
	mu     sync.RWMutex
	window *mygo.Window
}

// NewRealMyGoWindow wraps window; a nil window keeps Share unavailable.
func NewRealMyGoWindow(window *mygo.Window) *RealMyGoWindow {
	return &RealMyGoWindow{window: window}
}

// SetWindow injects or replaces the window that will present the share sheet.
// Passing nil makes Share unavailable again.
func (a *RealMyGoWindow) SetWindow(window *mygo.Window) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.window = window
	a.mu.Unlock()
}

// Share shows the system share sheet for files. It returns nil only when the
// sheet was shown; the caller must not describe that as sent or completed and
// must not delete or move the files.
func (a *RealMyGoWindow) Share(files []ShareFile, title string) error {
	if len(files) == 0 {
		return ErrNoFiles
	}
	if !validShareTitle(title) {
		return ErrInvalidTitle
	}
	if a == nil {
		return ErrWindowUnavailable
	}
	a.mu.RLock()
	window := a.window
	a.mu.RUnlock()
	if window == nil || window.IsDestroyed() {
		return ErrWindowUnavailable
	}
	paths := make([]string, len(files))
	for i, file := range files {
		paths[i] = file.path
	}
	if err := window.Share(mygo.ShareOptions{Files: paths, Title: title}); err != nil {
		if errors.Is(err, mygo.ErrNoWindow) || errors.Is(err, errors.ErrUnsupported) {
			return fmt.Errorf("%w: %v", ErrWindowUnavailable, err)
		}
		return fmt.Errorf("%w: %v", ErrShareFailed, err)
	}
	return nil
}

// System is the production platform adapter. Its zero value is usable: the
// share window is unavailable until SetWindow is called. Reveal, Trash and
// OpenExternal call MyGo's native shell integration only for an existing
// absolute path on an explicit user action; Trash never falls back to
// permanent deletion, and no shell command string is built anywhere.
type System struct {
	// ShareWindow is the MyGo-window share adapter the UI injects a window into.
	ShareWindow RealMyGoWindow
}

// NewSystem returns a System whose share window is not ready yet.
func NewSystem() *System { return &System{} }

// SetWindow injects the MyGo window used for the system share sheet.
func (s *System) SetWindow(window *mygo.Window) {
	if s == nil {
		return
	}
	s.ShareWindow.SetWindow(window)
}

// Share presents the system share sheet for validated successful artifacts.
func (s *System) Share(files []ShareFile, title string) error {
	if s == nil {
		return ErrWindowUnavailable
	}
	return s.ShareWindow.Share(files, title)
}

// Reveal asks the file manager to select path. It never opens a shell.
func (s *System) Reveal(path string) error {
	abs, err := existingPath(path)
	if err != nil {
		return err
	}
	if err := mygo.Shell.RevealItem(abs); err != nil {
		return shellFailure("reveal", err)
	}
	return nil
}

// Trash moves path to the system trash (recycle bin on Windows). It fails and
// leaves the item where it is when the OS cannot trash it; there is no
// permanent-delete fallback.
func (s *System) Trash(path string) error {
	abs, err := existingPath(path)
	if err != nil {
		return err
	}
	if err := mygo.Shell.TrashItem(abs); err != nil {
		return shellFailure("trash", err)
	}
	return nil
}

// OpenExternal opens an existing path with the OS default application on an
// explicit user action. It never builds a shell command string and never runs
// an arbitrary program.
func (s *System) OpenExternal(path string) error {
	abs, err := existingPath(path)
	if err != nil {
		return err
	}
	if err := mygo.Shell.OpenPath(abs); err != nil {
		return shellFailure("open", err)
	}
	return nil
}

func shellFailure(op string, err error) error {
	if errors.Is(err, errors.ErrUnsupported) {
		return fmt.Errorf("%w: %s is not supported on this platform", ErrUnsupported, op)
	}
	return fmt.Errorf("%w: %s: %v", ErrFailed, op, err)
}
