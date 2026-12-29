package sfxruntime

import (
	"context"
	"sync"

	"mygozip/internal/enginehost"
)

// secretBox keeps password bytes only in closure captures. Its fields are
// function values, so fmt reflection over a Secret never reaches the bytes.
type secretBox struct {
	read func() []byte
	wipe func()
}

// Secret carries a password from a UI to one worker answer. It exposes no
// String, JSON or byte accessor. The zero Secret means the prompt was
// cancelled; use NewSecret(nil) for an empty password.
type Secret struct {
	box *secretBox
}

// NewSecret copies value into an opaque Secret. The caller keeps ownership of
// value and should clear it after the call.
func NewSecret(value []byte) Secret {
	cp := append([]byte(nil), value...)
	return Secret{box: &secretBox{
		read: func() []byte { return cp },
		wipe: func() { clearBytes(cp); cp = nil },
	}}
}

// Wipe clears the password bytes and releases the box. It is idempotent.
func (s *Secret) Wipe() {
	if s == nil || s.box == nil {
		return
	}
	s.box.wipe()
	s.box = nil
}

// IsZero reports whether the Secret is the cancelled zero value.
func (s Secret) IsZero() bool { return s.box == nil }

// copyBytes returns a fresh copy of the password bytes; the caller must clear
// it after use. The copy is never exposed by the public API.
func (s Secret) copyBytes() []byte {
	if s.box == nil {
		return nil
	}
	return append([]byte(nil), s.box.read()...)
}

func clearBytes(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

// passwordPrompter implements enginehost.Prompter for one SFX run. It keeps
// the first accepted password in an opaque closure box and reuses it for the
// remaining prompts of the same run (inspect, plan, extract, verify). The box
// is wiped when the run ends or when the password is rejected; it is never
// shared across runs, archives, plans, logs, argv, environment or disk.
type passwordPrompter struct {
	ui        UI
	mu        sync.Mutex
	cached    *secretBox
	attempts  int
	cancelled bool
}

func newPasswordPrompter(ui UI) *passwordPrompter {
	return &passwordPrompter{ui: ui}
}

func (p *passwordPrompter) Password(ctx context.Context, prompt enginehost.Prompt) (enginehost.Secret, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return enginehost.Secret{}, err
		}
	}
	p.mu.Lock()
	if p.cached != nil {
		raw := append([]byte(nil), p.cached.read()...)
		p.mu.Unlock()
		es := enginehost.NewSecret(raw)
		clearBytes(raw)
		return es, nil
	}
	retry := p.attempts > 0
	p.attempts++
	ui := p.ui
	p.mu.Unlock()
	if ui == nil {
		return enginehost.Secret{}, ErrCancelled
	}
	secret, err := ui.Password(ctx, PasswordPrompt{Message: prompt.Message, Retry: retry})
	if err != nil {
		if IsCancelled(err) {
			p.markUserCancelled()
		}
		return enginehost.Secret{}, err
	}
	if secret.box == nil {
		p.markUserCancelled()
		return enginehost.Secret{}, ErrCancelled
	}
	raw := secret.copyBytes()
	defer clearBytes(raw)
	p.mu.Lock()
	if p.cached == nil {
		cp := append([]byte(nil), raw...)
		p.cached = &secretBox{
			read: func() []byte { return cp },
			wipe: func() { clearBytes(cp); cp = nil },
		}
	}
	p.mu.Unlock()
	return enginehost.NewSecret(raw), nil
}

func (p *passwordPrompter) markUserCancelled() {
	p.mu.Lock()
	p.cancelled = true
	p.mu.Unlock()
}

// userCancelled reports whether the UI cancelled a password prompt.
func (p *passwordPrompter) userCancelled() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.cancelled
}

// clearCache forgets the current password so the next prompt asks again. It is
// called when the worker rejects the password.
func (p *passwordPrompter) clearCache() {
	p.mu.Lock()
	if p.cached != nil {
		p.cached.wipe()
		p.cached = nil
	}
	p.mu.Unlock()
}

// wipe clears the cached password and detaches the UI. Called when the run ends.
func (p *passwordPrompter) wipe() {
	p.mu.Lock()
	if p.cached != nil {
		p.cached.wipe()
		p.cached = nil
	}
	p.ui = nil
	p.mu.Unlock()
}
