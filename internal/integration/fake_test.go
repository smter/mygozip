package integration

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
)

type fakeMutation struct {
	Op     MutationOp
	Item   Item
	Expect Precondition
}

// fakeAdapter is an in-memory Adapter used only by tests. It performs strict
// compare-and-set mutations and never touches the operating system.
type fakeAdapter struct {
	mu   sync.Mutex
	info PlatformInfo

	items map[itemKey]Item

	appPath       string
	openWithExts  []string
	policyVersion string

	infoCalls    int
	inspectCalls int
	compileCalls int
	mutations    []fakeMutation

	compileErr error
	inspectErr error
	infoErr    error

	// liveOverride and compileOverride let tests exercise malformed adapter
	// replies without changing the normal compare-and-set behavior.
	liveOverride       *Snapshot
	compileOverride    []Item
	compileOverrideSet bool

	// Hooks run outside the adapter lock. beforeMutate may inspect or change
	// live items via the helper methods and may return an error to fail the
	// mutation without changing anything. afterMutate runs after the mutation
	// has been applied and may cancel the context or block.
	beforeMutate func(ctx context.Context, a *fakeAdapter, m Mutation) error
	afterMutate  func(ctx context.Context, a *fakeAdapter, m Mutation) error
}

func newFakeAdapter() *fakeAdapter {
	return &fakeAdapter{
		info: PlatformInfo{
			Platform:        "testos",
			ManifestVersion: "manifest-1",
			OpenWith:        ComponentInfo{Supported: true, Mode: "fake-openwith"},
			ContextMenu:     ComponentInfo{Supported: true, Mode: "fake-context-menu"},
		},
		items:         map[itemKey]Item{},
		appPath:       "C:\\Apps\\MyGoZip\\MyGoZip.exe",
		openWithExts:  []string{"zip", "7z"},
		policyVersion: "policy-1",
	}
}

func (a *fakeAdapter) Info(ctx context.Context) (PlatformInfo, error) {
	if err := ctx.Err(); err != nil {
		return PlatformInfo{}, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.infoCalls++
	if a.infoErr != nil {
		return PlatformInfo{}, a.infoErr
	}
	return a.info, nil
}

func (a *fakeAdapter) Inspect(ctx context.Context) (Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return Snapshot{}, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.inspectCalls++
	if a.inspectErr != nil {
		return Snapshot{}, a.inspectErr
	}
	if a.liveOverride != nil {
		return Snapshot{Items: append([]Item(nil), a.liveOverride.Items...)}, nil
	}
	items := make([]Item, 0, len(a.items))
	for _, item := range a.items {
		items = append(items, item)
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Component != items[j].Component {
			return componentRank(items[i].Component) < componentRank(items[j].Component)
		}
		return items[i].ID < items[j].ID
	})
	return Snapshot{Items: items}, nil
}

func boolText(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func (a *fakeAdapter) Compile(ctx context.Context, desired Desired) ([]Item, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.compileCalls++
	if a.compileErr != nil {
		return nil, a.compileErr
	}
	if a.compileOverrideSet {
		return append([]Item(nil), a.compileOverride...), nil
	}
	var out []Item
	openInfo := a.info.OpenWith
	menuInfo := a.info.ContextMenu
	if desired.OpenWith && openInfo.Supported && !openInfo.ReadOnly && openInfo.Blocked == nil {
		for _, ext := range a.openWithExts {
			out = append(out, Item{
				Component: ComponentOpenWith,
				ID:        ItemID("openwith:progid:" + ext),
				Value:     "progid=com.mygozip.app." + ext + ";app=" + a.appPath,
			})
			out = append(out, Item{
				Component: ComponentOpenWith,
				ID:        ItemID("openwith:value:" + ext),
				Value:     "REG_NONE",
			})
		}
	}
	if desired.ContextMenu && menuInfo.Supported && !menuInfo.ReadOnly && menuInfo.Blocked == nil {
		out = append(out,
			Item{
				Component: ComponentContextMenu,
				ID:        "menu:policy",
				Value:     "commands=" + strings.Join(desired.CommandIDs, ",") + ";legacy=" + boolText(desired.LegacyExtras) + ";lang=" + string(desired.Language) + ";v=" + a.policyVersion,
			},
			Item{
				Component: ComponentContextMenu,
				ID:        "menu:clsid",
				Value:     "clsid={11111111-2222-3333-4444-555555555555};dll=" + a.appPath,
			},
			Item{
				Component: ComponentContextMenu,
				ID:        "menu:handler:files",
				Value:     "{11111111-2222-3333-4444-555555555555}",
			},
			Item{
				Component: ComponentContextMenu,
				ID:        "menu:handler:directory",
				Value:     "{11111111-2222-3333-4444-555555555555}",
			},
		)
	}
	return out, nil
}

func fakePrecondition(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrPrecondition, fmt.Sprintf(format, args...))
}

func (a *fakeAdapter) Mutate(ctx context.Context, m Mutation) error {
	if a.beforeMutate != nil {
		if err := a.beforeMutate(ctx, a, m); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	a.mu.Lock()
	key := m.Item.key()
	cur, present := a.items[key]
	switch {
	case m.Expect.Present:
		if !present {
			a.mu.Unlock()
			return fakePrecondition("item %s is absent", key.id)
		}
		if cur.Value != m.Expect.Value {
			a.mu.Unlock()
			return fakePrecondition("item %s has a different value", key.id)
		}
	case present:
		a.mu.Unlock()
		return fakePrecondition("item %s unexpectedly exists", key.id)
	}
	switch m.Op {
	case MutationCreate, MutationUpdate:
		if m.Op == MutationUpdate && !m.Expect.Present {
			a.mu.Unlock()
			return fakePrecondition("update needs a present expectation")
		}
		if m.Op == MutationCreate && m.Expect.Present {
			a.mu.Unlock()
			return fakePrecondition("create needs an absent expectation")
		}
		a.items[key] = m.Item
	case MutationDelete:
		if !m.Expect.Present {
			a.mu.Unlock()
			return fakePrecondition("delete needs a present expectation")
		}
		delete(a.items, key)
	default:
		a.mu.Unlock()
		return fakePrecondition("unknown op")
	}
	a.mutations = append(a.mutations, fakeMutation{Op: m.Op, Item: m.Item, Expect: m.Expect})
	a.mu.Unlock()
	if a.afterMutate != nil {
		if err := a.afterMutate(ctx, a, m); err != nil {
			return err
		}
	}
	return nil
}

func (a *fakeAdapter) setItem(item Item) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.items[item.key()] = item
}

func (a *fakeAdapter) removeItem(component Component, id ItemID) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.items, itemKey{component: component, id: id})
}

func (a *fakeAdapter) liveItem(component Component, id ItemID) (Item, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	item, ok := a.items[itemKey{component: component, id: id}]
	return item, ok
}

func (a *fakeAdapter) snapshot() Snapshot {
	a.mu.Lock()
	defer a.mu.Unlock()
	items := make([]Item, 0, len(a.items))
	for _, item := range a.items {
		items = append(items, item)
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Component != items[j].Component {
			return componentRank(items[i].Component) < componentRank(items[j].Component)
		}
		return items[i].ID < items[j].ID
	})
	return Snapshot{Items: items}
}

func (a *fakeAdapter) setInfo(fn func(*PlatformInfo)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	fn(&a.info)
}

func (a *fakeAdapter) setPolicyVersion(v string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.policyVersion = v
}

func (a *fakeAdapter) setOpenWithExts(exts ...string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.openWithExts = append([]string(nil), exts...)
}

func (a *fakeAdapter) setCompileOverride(items ...Item) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.compileOverride = append([]Item(nil), items...)
	a.compileOverrideSet = true
}

func (a *fakeAdapter) setLiveOverride(items ...Item) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.liveOverride = &Snapshot{Items: append([]Item(nil), items...)}
}

func (a *fakeAdapter) mutationLog() []fakeMutation {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]fakeMutation(nil), a.mutations...)
}

func (a *fakeAdapter) resetLog() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.mutations = nil
}

func (a *fakeAdapter) counts() (info, inspect, compile, mutations int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.infoCalls, a.inspectCalls, a.compileCalls, len(a.mutations)
}

// newTestManager creates a Manager with a private t.TempDir state directory.
func newTestManager(t *testing.T, a Adapter) (*Manager, string) {
	t.Helper()
	dir := t.TempDir()
	m, err := New(a, Options{StateDir: dir, AppVersion: "1.2.3"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return m, dir
}

func confirmFor(p Plan) Confirmation {
	return Confirmation{Explicit: true, PlanDigest: p.Digest}
}
