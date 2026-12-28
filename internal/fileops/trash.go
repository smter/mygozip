package fileops

// Trash moves an entry at an absolute path to the operating system trash or
// recycle bin. The adapter must move the entry itself, not follow a final
// symbolic link, and must return an error without silently falling back to
// permanent deletion when the volume or session cannot trash the entry. It must
// leave the source in place when it returns an error.
// The service revalidates the complete source snapshot after the synchronous
// PhaseTrash progress event and before calling Trash, so a source that changed
// in that window is refused without invoking the adapter.
//
// A platform adapter such as the existing *platform.System Trash method can be
// connected later without changing this package. This unit never calls the OS
// trash directly.
type Trash interface {
	// Trash moves path into the OS trash. path is absolute and clean.
	Trash(path string) error
}

// TrashFunc adapts a function to Trash. A nil TrashFunc reports ErrUnsupported.
type TrashFunc func(path string) error

// Trash implements Trash.
func (f TrashFunc) Trash(path string) error {
	if f == nil {
		return unsupportedf("trash adapter is not configured")
	}
	return f(path)
}

// Config configures a [Service]. Trash is optional at construction; without it,
// OpTrash plans fail with ErrUnsupported instead of falling back to permanent
// deletion.
type Config struct {
	// Trash is the injected OS trash adapter.
	Trash Trash
}

// Service is the entry point of the file operations module. It holds only the
// injected trash adapter and has no package-global mutable state. A Service is
// safe for concurrent Plan and Run calls; a Trash adapter must tolerate
// concurrent calls if callers run trash operations concurrently.
type Service struct {
	trash Trash
}

// New returns a Service using cfg. Trash may be nil to make trash operations
// explicitly unsupported.
func New(cfg Config) *Service {
	return &Service{trash: cfg.Trash}
}

func (s *Service) trashAvailable() bool {
	if s == nil || s.trash == nil {
		return false
	}
	if f, ok := s.trash.(TrashFunc); ok && f == nil {
		return false
	}
	return true
}
