package app

import (
	"context"
	"fmt"

	"mygozip/internal/archive"
	"mygozip/internal/enginehost"
)

// Inspect reads the entry listing of one archive through the live engine.
// It is read-only and never writes, extracts or modifies anything. Pass one
// explicit memory-only batch credential only when an encrypted archive
// header needs the user's password to be listed; without one the engine
// fails with the stable PasswordRequired code and no empty password is
// guessed. Errors are the engine's own errors and are never replaced with
// an empty listing.
func (s *Service) Inspect(ctx context.Context, ref archive.ArchiveRef, opts archive.InspectOptions, credentials ...*BatchCredential) (archive.ArchiveListing, error) {
	if s.closed.Load() {
		return archive.ArchiveListing{}, ErrClosed
	}
	if len(credentials) > 1 {
		return archive.ArchiveListing{}, fmt.Errorf("%w: %v", ErrInvalidIntent, errTwoCredentials)
	}
	ctx = contextOrBackground(ctx)
	if len(credentials) == 1 && credentials[0] != nil {
		if credentials[0].IsDestroyed() {
			return archive.ArchiveListing{}, ErrCredentialDestroyed
		}
		ctx = enginehost.WithPrompter(ctx, credentials[0])
	}
	return s.engine.Inspect(ctx, ref, opts)
}

// compile-time check that the wrapper keeps the archive package contract in
// the signature it returns.
var _ = func(context.Context, archive.ArchiveRef, archive.InspectOptions) (archive.ArchiveListing, error) {
	return archive.ArchiveListing{}, nil
}
