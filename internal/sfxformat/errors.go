package sfxformat

import "errors"

// Sentinel errors returned wrapped by this package. Error messages are
// intentionally bounded and never include manifest values, credentials or
// raw file bytes.
var (
	ErrMalformed   = errors.New("sfxformat: malformed container")
	ErrBounds      = errors.New("sfxformat: offset or length out of bounds")
	ErrLayout      = errors.New("sfxformat: invalid container layout")
	ErrManifest    = errors.New("sfxformat: invalid manifest")
	ErrCredential  = errors.New("sfxformat: credential fields are not allowed")
	ErrResource    = errors.New("sfxformat: invalid resource metadata")
	ErrHash        = errors.New("sfxformat: digest mismatch")
	ErrArch        = errors.New("sfxformat: architecture mismatch")
	ErrCertificate = errors.New("sfxformat: invalid embedded certificate table")
	ErrLimit       = errors.New("sfxformat: limit exceeded")
	ErrIO          = errors.New("sfxformat: I/O error")
)
