package sfxruntime

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"mygozip/internal/enginehost"
)

func TestSecretOpaqueAndWipe(t *testing.T) {
	s := NewSecret([]byte("topsecret-value"))
	if s.IsZero() {
		t.Fatal("NewSecret returned the zero Secret")
	}
	if out := fmt.Sprintf("%v %+v %#v", s, s, s); strings.Contains(out, "topsecret-value") {
		t.Fatalf("Secret formatting leaked bytes: %s", out)
	}
	cp := s.copyBytes()
	if string(cp) != "topsecret-value" {
		t.Fatalf("copyBytes = %q", cp)
	}
	clearBytes(cp)
	if got := s.copyBytes(); string(got) != "topsecret-value" {
		t.Fatalf("clearing a copy changed the Secret: %q", got)
	}
	s.Wipe()
	if !s.IsZero() {
		t.Fatal("Wipe did not clear the Secret")
	}
	if NewSecret(nil).IsZero() {
		t.Fatal("NewSecret(nil) must be a non-zero empty password")
	}
}

func TestPasswordPrompterCachesAndRePrompts(t *testing.T) {
	ui := &fakeUI{passwords: []fakePasswordAnswer{
		{secret: NewSecret([]byte("first-secret"))},
		{secret: NewSecret([]byte("second-secret"))},
	}}
	p := newPasswordPrompter(ui)
	ctx := context.Background()
	if _, err := p.Password(ctx, enginehost.Prompt{Kind: "password"}); err != nil {
		t.Fatalf("first prompt: %v", err)
	}
	if _, err := p.Password(ctx, enginehost.Prompt{Kind: "password"}); err != nil {
		t.Fatalf("cached prompt: %v", err)
	}
	if len(ui.passwordPrompts) != 1 {
		t.Fatalf("cached password prompted %d times, want 1", len(ui.passwordPrompts))
	}
	if ui.passwordPrompts[0].Retry {
		t.Fatal("first prompt marked as retry")
	}
	p.clearCache()
	if _, err := p.Password(ctx, enginehost.Prompt{Kind: "password"}); err != nil {
		t.Fatalf("re-prompt: %v", err)
	}
	if len(ui.passwordPrompts) != 2 {
		t.Fatalf("re-prompt count = %d, want 2", len(ui.passwordPrompts))
	}
	if !ui.passwordPrompts[1].Retry {
		t.Fatal("re-prompt after rejection is not marked as retry")
	}
	p.wipe()
	if _, err := p.Password(ctx, enginehost.Prompt{Kind: "password"}); err == nil {
		t.Fatal("wiped prompter still answered")
	}
}

func TestPasswordPrompterCancel(t *testing.T) {
	ui := &fakeUI{passwords: []fakePasswordAnswer{{err: ErrCancelled}}}
	p := newPasswordPrompter(ui)
	if _, err := p.Password(context.Background(), enginehost.Prompt{Kind: "password"}); err == nil {
		t.Fatal("cancelled prompt returned a password")
	}
	if !p.userCancelled() {
		t.Fatal("prompter did not record the user cancellation")
	}

	ui2 := &fakeUI{passwords: []fakePasswordAnswer{{secret: Secret{}}}}
	p2 := newPasswordPrompter(ui2)
	if _, err := p2.Password(context.Background(), enginehost.Prompt{Kind: "password"}); err == nil {
		t.Fatal("zero Secret returned a password")
	}
	if !p2.userCancelled() {
		t.Fatal("zero Secret did not mark cancellation")
	}
}

func TestPasswordPrompterHonorsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ui := &fakeUI{passwords: []fakePasswordAnswer{{secret: NewSecret([]byte("x"))}}}
	p := newPasswordPrompter(ui)
	if _, err := p.Password(ctx, enginehost.Prompt{Kind: "password"}); err == nil {
		t.Fatal("cancelled context still prompted")
	}
	if len(ui.passwordPrompts) != 0 {
		t.Fatal("UI prompted after context cancellation")
	}
}
