//go:build !windows

package integrationwin

import (
	"context"
	"errors"
	"testing"

	"mygozip/internal/integration"
)

func TestNonWindowsNewSystemFailClosed(t *testing.T) {
	ctx := context.Background()
	a, err := NewSystem(SystemOptions{})
	if err != nil {
		t.Fatalf("NewSystem fallback: %v", err)
	}
	info, err := a.Info(ctx)
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	if info.Platform != PlatformName || info.OpenWith.Supported || info.ContextMenu.Supported || info.OpenWith.Blocked != nil || info.ContextMenu.Blocked != nil {
		t.Fatalf("fallback Info = %+v", info)
	}
	snap, err := a.Inspect(ctx)
	if err != nil || len(snap.Items) != 0 {
		t.Fatalf("fallback Inspect = %+v err=%v", snap, err)
	}
	items, err := a.Compile(ctx, integration.Desired{OpenWith: true, ContextMenu: true})
	if err != nil || len(items) != 0 {
		t.Fatalf("fallback Compile = %+v err=%v", items, err)
	}
	err = a.Mutate(ctx, integration.Mutation{Op: integration.MutationCreate, Item: integration.Item{Component: integration.ComponentOpenWith, ID: "x", Value: "y"}})
	if !errors.Is(err, ErrUnsupported) {
		t.Fatalf("fallback Mutate error = %v, want ErrUnsupported", err)
	}
	if _, err := a.Compile(ctx, integration.Desired{OpenWith: true, CommandIDs: []string{"not.a.command"}}); err == nil {
		t.Fatal("fallback Compile must still validate desired configuration")
	}
}
