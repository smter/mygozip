package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"mygozip/internal/app"
	"mygozip/internal/integration"
	"mygozip/internal/integrationmac"
	"mygozip/internal/integrationwin"
	"mygozip/internal/shellbridge"
	shellgenerated "mygozip/native/shell/generated"
)

func testMacToken(t *testing.T, path string) string {
	t.Helper()
	token, err := macShellCodec.Encode(shellbridge.Request{
		Version: shellbridge.Version,
		Surface: shellbridge.SurfaceMacFinder,
		Command: "archive.hash.sha256",
		Paths:   []string{path},
	})
	if err != nil {
		t.Fatalf("encode macOS token: %v", err)
	}
	return token
}

func testWinToken(t *testing.T, surface shellbridge.Surface, path string) string {
	t.Helper()
	token, err := windowsShellCodec.Encode(shellbridge.Request{
		Version: shellbridge.Version,
		Surface: surface,
		Command: "archive.hash.sha256",
		Paths:   []string{path},
	})
	if err != nil {
		t.Fatalf("encode Windows token: %v", err)
	}
	return token
}

func testRawToken(t *testing.T, payload map[string]any) string {
	t.Helper()
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal raw token payload: %v", err)
	}
	return base64.RawURLEncoding.EncodeToString(data)
}

func testMacURL(token string) string {
	return shellURLArgPrefix + "run?t=" + token
}

type recordedDelivery struct {
	kind    string
	surface shellbridge.Surface
	token   string
	paths   []string
}

type fakeSink struct {
	mu         sync.Mutex
	deliveries []recordedDelivery
}

func (f *fakeSink) HandleShellToken(surface shellbridge.Surface, token string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deliveries = append(f.deliveries, recordedDelivery{kind: "token", surface: surface, token: token})
	return nil
}

func (f *fakeSink) HandleOpenFiles(paths []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deliveries = append(f.deliveries, recordedDelivery{kind: "files", paths: append([]string(nil), paths...)})
}

func (f *fakeSink) snapshot() []recordedDelivery {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]recordedDelivery(nil), f.deliveries...)
}

func assertNoLeak(t *testing.T, err error, secrets ...string) {
	t.Helper()
	if err == nil {
		return
	}
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("error leaks a token, URL, or path: %v", err)
		}
	}
}

func TestParseShellURLStrict(t *testing.T) {
	token := testMacToken(t, "/tmp/example.zip")
	event, err := parseShellURL(testMacURL(token))
	if err != nil {
		t.Fatalf("parseShellURL(valid): %v", err)
	}
	if event.isPaths || event.surface != shellbridge.SurfaceMacFinder || event.token != token {
		t.Fatalf("parseShellURL(valid) = %+v; want macOS token event", event)
	}
	winToken := testWinToken(t, shellbridge.SurfaceWin10Legacy, `C:\work\example.zip`)
	nfd := testRawToken(t, map[string]any{
		"v":       1,
		"surface": "mac.finder",
		"command": "archive.hash.sha256",
		"paths":   []string{"/tmp/cafe\u0301.zip"},
	})
	cases := []struct {
		name string
		raw  string
	}{
		{"empty token", shellURLArgPrefix + "run?t="},
		{"wrong host", shellURLArgPrefix + "other?t=" + token},
		{"wrong scheme", "http://run?t=" + token},
		{"path segment", shellURLArgPrefix + "run/x?t=" + token},
		{"trailing slash", shellURLArgPrefix + "run/?t=" + token},
		{"fragment", testMacURL(token) + "#frag"},
		{"empty fragment", testMacURL(token) + "#"},
		{"missing t", shellURLArgPrefix + "run?x=" + token},
		{"extra query", testMacURL(token) + "&x=1"},
		{"duplicate t", testMacURL(token) + "&t=" + token},
		{"trailing amp", testMacURL(token) + "&"},
		{"second question", testMacURL(token) + "?x"},
		{"wrong surface", testMacURL(winToken)},
		{"non NFC", testMacURL(nfd)},
		{"bad base64", shellURLArgPrefix + "run?t=not-base64!"},
		{"oversized", shellURLArgPrefix + "run?t=" + strings.Repeat("A", shellbridge.MaxTokenASCII+1)},
		{"newline", testMacURL(token) + "\n"},
		{"host case", shellURLArgPrefix + "RUN?t=" + token},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseShellURL(tc.raw)
			if !errors.Is(err, errInvalidShellURL) {
				t.Fatalf("parseShellURL(%q) err = %v; want errInvalidShellURL", tc.name, err)
			}
			assertNoLeak(t, err, token, winToken, nfd, "/tmp/example.zip", "C:\\work\\example.zip")
		})
	}
}

func TestParseInvocationWindows(t *testing.T) {
	token := testWinToken(t, shellbridge.SurfaceWin10Legacy, `C:\work\a.zip`)
	token2 := testWinToken(t, shellbridge.SurfaceWin11Modern, `C:\work\b.zip`)
	macToken := testMacToken(t, "/tmp/a.zip")
	nfd := testRawToken(t, map[string]any{
		"v":       1,
		"surface": "win10.legacy",
		"command": "archive.hash.sha256",
		"paths":   []string{"C:\\work\\cafe\u0301.zip"},
	})
	oversized := strings.Repeat("A", shellbridge.MaxTokenASCII+1)
	url := testMacURL(macToken)

	inv, err := parseInvocation("windows", []string{shellTokenArgPrefix + token})
	if err != nil {
		t.Fatalf("parseInvocation(token): %v", err)
	}
	if len(inv.files) != 0 || len(inv.events) != 1 || inv.events[0].surface != shellbridge.SurfaceWin10Legacy || inv.events[0].token != token {
		t.Fatalf("parseInvocation(token) = %+v; want one Windows token event", inv)
	}

	inv, err = parseInvocation("windows", []string{"--unknown", shellTokenArgPrefix + token, "-x"})
	if err != nil {
		t.Fatalf("parseInvocation(token + unknown options): %v", err)
	}
	if len(inv.files) != 0 || len(inv.events) != 1 {
		t.Fatalf("parseInvocation(token + unknown options) = %+v; unknown options must be ignored", inv)
	}

	inv, err = parseInvocation("windows", []string{`C:\work\a.zip`, `C:\work\b.zip`})
	if err != nil {
		t.Fatalf("parseInvocation(files): %v", err)
	}
	if !reflect.DeepEqual(inv.files, []string{`C:\work\a.zip`, `C:\work\b.zip`}) || len(inv.events) != 0 {
		t.Fatalf("parseInvocation(files) = %+v; want two verbatim files", inv)
	}

	inv, err = parseInvocation("windows", []string{"--unknown", "-x", ""})
	if err != nil || len(inv.files) != 0 || len(inv.events) != 0 {
		t.Fatalf("parseInvocation(unknown options) = %+v, %v; want ignored options", inv, err)
	}

	cases := []struct {
		name string
		args []string
		want error
	}{
		{"token plus file", []string{shellTokenArgPrefix + token, `C:\work\a.zip`}, errInvalidShellCombination},
		{"two tokens", []string{shellTokenArgPrefix + token, shellTokenArgPrefix + token2}, errInvalidShellCombination},
		{"URL on Windows", []string{url}, errUnsupportedShellURL},
		{"macOS token on Windows", []string{shellTokenArgPrefix + macToken}, errInvalidShellToken},
		{"empty token", []string{shellTokenArgPrefix}, errInvalidShellToken},
		{"non NFC token", []string{shellTokenArgPrefix + nfd}, errInvalidShellToken},
		{"oversized token", []string{shellTokenArgPrefix + oversized}, errInvalidShellToken},
		{"uninstall flag", []string{uninstallIntegrationFlag}, errInvalidCommandLine},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseInvocation("windows", tc.args)
			if !errors.Is(err, tc.want) {
				t.Fatalf("parseInvocation(%s) err = %v; want %v", tc.name, err, tc.want)
			}
			assertNoLeak(t, err, token, token2, macToken, nfd, oversized, `C:\work\a.zip`, "/tmp/a.zip", url)
		})
	}
}

func TestParseInvocationDarwin(t *testing.T) {
	token := testMacToken(t, "/tmp/example.zip")
	token2 := testMacToken(t, "/tmp/example2.zip")
	url := testMacURL(token)
	url2 := testMacURL(token2)
	winToken := testWinToken(t, shellbridge.SurfaceWin10Legacy, `C:\work\a.zip`)

	inv, err := parseInvocation("darwin", []string{url})
	if err != nil {
		t.Fatalf("parseInvocation(URL): %v", err)
	}
	if len(inv.files) != 0 || len(inv.events) != 1 || inv.events[0].surface != shellbridge.SurfaceMacFinder || inv.events[0].token != token {
		t.Fatalf("parseInvocation(URL) = %+v; want one macOS token event", inv)
	}

	inv, err = parseInvocation("darwin", []string{"/tmp/a.zip", url, "--unknown", "/tmp/b.zip", url2})
	if err != nil {
		t.Fatalf("parseInvocation(files + URLs): %v", err)
	}
	if !reflect.DeepEqual(inv.files, []string{"/tmp/a.zip", "/tmp/b.zip"}) {
		t.Fatalf("parseInvocation(files + URLs) files = %v; want both files", inv.files)
	}
	if len(inv.events) != 2 || inv.events[0].token != token || inv.events[1].token != token2 {
		t.Fatalf("parseInvocation(files + URLs) events = %+v; want both URLs in order", inv.events)
	}

	inv, err = parseInvocation("darwin", []string{"--unknown", "-x", "/tmp/a.zip"})
	if err != nil || !reflect.DeepEqual(inv.files, []string{"/tmp/a.zip"}) || len(inv.events) != 0 {
		t.Fatalf("parseInvocation(unknown + file) = %+v, %v", inv, err)
	}

	cases := []struct {
		name string
		args []string
		want error
	}{
		{"shell token on macOS", []string{shellTokenArgPrefix + winToken}, errUnsupportedShellToken},
		{"shell token on macOS mac token", []string{shellTokenArgPrefix + token}, errUnsupportedShellToken},
		{"invalid URL", []string{testMacURL("bad")}, errInvalidShellURL},
		{"uninstall flag", []string{uninstallIntegrationFlag}, errInvalidCommandLine},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseInvocation("darwin", tc.args)
			if !errors.Is(err, tc.want) {
				t.Fatalf("parseInvocation(%s) err = %v; want %v", tc.name, err, tc.want)
			}
			assertNoLeak(t, err, token, winToken, url, "/tmp/example.zip")
		})
	}
}

func TestParseSecondInstanceMac(t *testing.T) {
	token := testMacToken(t, "/tmp/a.zip")
	url := testMacURL(token)
	var reports []string
	report := func(message string) { reports = append(reports, message) }

	events := parseSecondInstance("darwin", []string{"/tmp/a.zip", "sub/b.zip", url, "--unknown", shellTokenArgPrefix + "whatever"}, "/tmp/work", report)
	if len(events) != 1 || !events[0].isPaths {
		t.Fatalf("parseSecondInstance(mac) events = %+v; want one paths event", events)
	}
	wantFiles := []string{"/tmp/a.zip", filepath.Join("/tmp/work", "sub/b.zip")}
	if !reflect.DeepEqual(events[0].paths, wantFiles) {
		t.Fatalf("parseSecondInstance(mac) paths = %v; want %v", events[0].paths, wantFiles)
	}
	if !reflect.DeepEqual(reports, []string{errUnsupportedShellToken.Error()}) {
		t.Fatalf("parseSecondInstance(mac) reports = %v; want unsupported token only (URL skipped)", reports)
	}

	reports = nil
	events = parseSecondInstance("darwin", []string{testMacURL("bad")}, "/tmp/work", report)
	if len(events) != 0 || !reflect.DeepEqual(reports, []string{errInvalidShellURL.Error()}) {
		t.Fatalf("parseSecondInstance(invalid URL) = %+v, %v; want invalid URL diagnostic only", events, reports)
	}

	reports = nil
	events = parseSecondInstance("darwin", []string{url}, "/tmp/work", report)
	if len(events) != 0 || len(reports) != 0 {
		t.Fatalf("parseSecondInstance(valid URL) = %+v, %v; want skipped silently", events, reports)
	}
}

func TestParseSecondInstanceWindows(t *testing.T) {
	token := testWinToken(t, shellbridge.SurfaceWin10Legacy, `C:\work\a.zip`)
	token2 := testWinToken(t, shellbridge.SurfaceWin11Modern, `C:\work\b.zip`)
	var reports []string
	report := func(message string) { reports = append(reports, message) }

	events := parseSecondInstance("windows", []string{shellTokenArgPrefix + token}, "", report)
	if len(events) != 1 || events[0].isPaths || events[0].token != token || events[0].surface != shellbridge.SurfaceWin10Legacy || len(reports) != 0 {
		t.Fatalf("parseSecondInstance(token) = %+v, %v; want one token event", events, reports)
	}

	reports = nil
	events = parseSecondInstance("windows", []string{shellTokenArgPrefix + token, "sub/file.zip"}, "/tmp/work", report)
	if len(events) != 1 || !events[0].isPaths || !reflect.DeepEqual(events[0].paths, []string{filepath.Join("/tmp/work", "sub/file.zip")}) {
		t.Fatalf("parseSecondInstance(token + file) events = %+v; want files only", events)
	}
	if !reflect.DeepEqual(reports, []string{errInvalidShellCombination.Error()}) {
		t.Fatalf("parseSecondInstance(token + file) reports = %v; want combination diagnostic", reports)
	}

	reports = nil
	events = parseSecondInstance("windows", []string{shellTokenArgPrefix + token, shellTokenArgPrefix + token2}, "", report)
	if len(events) != 0 || !reflect.DeepEqual(reports, []string{errInvalidShellCombination.Error()}) {
		t.Fatalf("parseSecondInstance(two tokens) = %+v, %v; want dropped tokens with combination diagnostic", events, reports)
	}

	reports = nil
	events = parseSecondInstance("windows", []string{shellTokenArgPrefix + "bad", "sub/file.zip"}, "/tmp/work", report)
	if len(events) != 1 || !events[0].isPaths || !reflect.DeepEqual(events[0].paths, []string{filepath.Join("/tmp/work", "sub/file.zip")}) {
		t.Fatalf("parseSecondInstance(invalid token + file) events = %+v; want file event", events)
	}
	if !reflect.DeepEqual(reports, []string{errInvalidShellToken.Error()}) {
		t.Fatalf("parseSecondInstance(invalid token + file) reports = %v; want invalid token diagnostic", reports)
	}

	reports = nil
	events = parseSecondInstance("windows", []string{"sub/file.zip"}, "/tmp/work", report)
	if len(events) != 1 || !events[0].isPaths || !reflect.DeepEqual(events[0].paths, []string{filepath.Join("/tmp/work", "sub/file.zip")}) || len(reports) != 0 {
		t.Fatalf("parseSecondInstance(relative file) = %+v, %v; want resolved file event", events, reports)
	}
}

func TestEventQueueDeliversInArrivalOrderAndDropsAfterClose(t *testing.T) {
	queue := newEventQueue()
	sink := &fakeSink{}
	tokenA := testWinToken(t, shellbridge.SurfaceWin10Legacy, `C:\work\a.zip`)
	tokenB := testWinToken(t, shellbridge.SurfaceWin11Modern, `C:\work\b.zip`)
	queue.enqueue(shellEvent{surface: shellbridge.SurfaceWin10Legacy, token: tokenA})
	queue.enqueue(shellEvent{isPaths: true, paths: []string{"/tmp/a"}})
	queue.enqueue(shellEvent{surface: shellbridge.SurfaceWin11Modern, token: tokenB})
	if len(sink.snapshot()) != 0 {
		t.Fatalf("events were delivered before attach")
	}
	queue.attach(sink)
	got := sink.snapshot()
	if len(got) != 3 || got[0].kind != "token" || got[0].token != tokenA || got[1].kind != "files" || !reflect.DeepEqual(got[1].paths, []string{"/tmp/a"}) || got[2].kind != "token" || got[2].token != tokenB {
		t.Fatalf("deliveries = %+v; want token, files, token in arrival order", got)
	}
	queue.enqueue(shellEvent{isPaths: true, paths: []string{"/tmp/b"}})
	if len(sink.snapshot()) != 4 {
		t.Fatalf("deliveries after attach = %d; want 4", len(sink.snapshot()))
	}
	queue.close()
	queue.enqueue(shellEvent{surface: shellbridge.SurfaceWin10Legacy, token: tokenA})
	if len(sink.snapshot()) != 4 {
		t.Fatalf("closed queue delivered an event")
	}
	other := &fakeSink{}
	queue.attach(other)
	if len(other.snapshot()) != 0 {
		t.Fatalf("closed queue attached a sink")
	}
}

func TestEventQueueCloseDropsPendingAndAttachOnlyOnce(t *testing.T) {
	queue := newEventQueue()
	token := testMacToken(t, "/tmp/a.zip")
	queue.enqueue(shellEvent{surface: shellbridge.SurfaceMacFinder, token: token})
	queue.close()
	sink := &fakeSink{}
	queue.attach(sink)
	queue.enqueue(shellEvent{surface: shellbridge.SurfaceMacFinder, token: token})
	if len(sink.snapshot()) != 0 {
		t.Fatalf("closed queue delivered pending or new events")
	}

	queue = newEventQueue()
	sink = &fakeSink{}
	second := &fakeSink{}
	queue.attach(sink)
	queue.attach(second)
	queue.enqueue(shellEvent{surface: shellbridge.SurfaceMacFinder, token: token})
	if len(sink.snapshot()) != 1 || len(second.snapshot()) != 0 {
		t.Fatalf("attach called twice replaced or duplicated the sink")
	}
}

func TestEventQueueConcurrentEnqueueAndAttach(t *testing.T) {
	queue := newEventQueue()
	sink := &fakeSink{}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			queue.enqueue(shellEvent{isPaths: true, paths: []string{"/tmp/x"}})
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		queue.attach(sink)
	}()
	wg.Wait()
	if got := len(sink.snapshot()); got != 20 {
		t.Fatalf("concurrent deliveries = %d; want 20", got)
	}
}

type stubAdapter struct {
	info       integration.PlatformInfo
	snapshot   integration.Snapshot
	infoErr    error
	inspectErr error
	mutateErr  error
}

func stubAdapterFor(platform string) *stubAdapter {
	return &stubAdapter{info: integration.PlatformInfo{
		Platform:        platform,
		ManifestVersion: "sha256:" + strings.Repeat("a", 64),
		OpenWith:        integration.ComponentInfo{Supported: false},
		ContextMenu:     integration.ComponentInfo{Supported: false},
	}}
}

func (a *stubAdapter) Info(ctx context.Context) (integration.PlatformInfo, error) {
	if a.infoErr != nil {
		return integration.PlatformInfo{}, a.infoErr
	}
	return a.info, nil
}

func (a *stubAdapter) Inspect(ctx context.Context) (integration.Snapshot, error) {
	if a.inspectErr != nil {
		return integration.Snapshot{}, a.inspectErr
	}
	return a.snapshot, nil
}

func (a *stubAdapter) Compile(ctx context.Context, _ integration.Desired) ([]integration.Item, error) {
	return nil, nil
}

func (a *stubAdapter) Mutate(ctx context.Context, _ integration.Mutation) error {
	if a.mutateErr != nil {
		return a.mutateErr
	}
	return errors.New("unexpected mutate")
}

func TestBuildIntegrationAdapterMac(t *testing.T) {
	t.Run("missing bundle", func(t *testing.T) {
		build := buildIntegrationAdapter(adapterConfig{platform: "darwin", exePath: "/tmp/bin/MyGoZip", manifest: []byte("{}")})
		if build.real || build.reason != "bundleUnavailable" || build.adapter != nil {
			t.Fatalf("build = %+v; want unavailable bundle", build)
		}
	})
	t.Run("missing manifest", func(t *testing.T) {
		build := buildIntegrationAdapter(adapterConfig{platform: "darwin", exePath: "/tmp/MyGoZip.app/Contents/MacOS/MyGoZip"})
		if build.real || build.reason != "manifestUnavailable" {
			t.Fatalf("build = %+v; want unavailable manifest", build)
		}
	})
	t.Run("constructor failure", func(t *testing.T) {
		build := buildIntegrationAdapter(adapterConfig{
			platform: "darwin",
			exePath:  "/tmp/MyGoZip.app/Contents/MacOS/MyGoZip",
			manifest: []byte("{}"),
			newMac: func(integrationmac.Config, integrationmac.Deps) (integration.Adapter, error) {
				return nil, errors.New("constructor failed")
			},
		})
		if build.real || build.reason != "adapterUnavailable" {
			t.Fatalf("build = %+v; want unavailable adapter", build)
		}
	})
	t.Run("blocked identity still constructs the real adapter", func(t *testing.T) {
		var got integrationmac.Config
		build := buildIntegrationAdapter(adapterConfig{
			platform: "darwin",
			exePath:  "/tmp/MyGoZip.app/Contents/MacOS/MyGoZip",
			manifest: []byte("manifest"),
			newMac: func(cfg integrationmac.Config, _ integrationmac.Deps) (integration.Adapter, error) {
				got = cfg
				return stubAdapterFor("darwin"), nil
			},
		})
		if !build.real || build.adapter == nil {
			t.Fatalf("build = %+v; want real adapter even with empty Team/App Group", build)
		}
		if got.BundlePath != "/tmp/MyGoZip.app" || got.AppGroup != "" || got.ExpectedTeamID != "" || string(got.Manifest) != "manifest" {
			t.Fatalf("mac config = %+v; want derived bundle and empty identity", got)
		}
	})
	t.Run("real constructor accepts embedded manifest", func(t *testing.T) {
		bundle := filepath.Join(t.TempDir(), "MyGoZip.app")
		build := buildIntegrationAdapter(adapterConfig{
			platform: "darwin",
			exePath:  filepath.Join(bundle, "Contents", "MacOS", "MyGoZip"),
			manifest: shellgenerated.ShellMenuJSON(),
		})
		if !build.real || build.adapter == nil {
			t.Fatalf("build = %+v; want real mac adapter from embedded manifest", build)
		}
	})
}

func TestBuildIntegrationAdapterWindows(t *testing.T) {
	manifest := []byte("manifest")
	parseOK := func([]byte) (integrationwin.GeneratedManifest, error) {
		return integrationwin.GeneratedManifest{ManifestVersion: "sha256:" + strings.Repeat("a", 64)}, nil
	}
	base := adapterConfig{
		platform:      "windows",
		installDir:    `C:\Program Files\MyGoZip`,
		appVersion:    "0.1.0",
		manifest:      manifest,
		msixIdentity:  "MyGoZip",
		msixPublisher: "CN=Test Publisher",
		msixVersion:   "1.2.3.0",
		parseManifest: parseOK,
	}

	t.Run("manifest parse failure", func(t *testing.T) {
		called := false
		cfg := base
		cfg.parseManifest = func([]byte) (integrationwin.GeneratedManifest, error) {
			return integrationwin.GeneratedManifest{}, errors.New("bad manifest")
		}
		cfg.newWindows = func(integrationwin.SystemOptions) (integration.Adapter, error) {
			called = true
			return stubAdapterFor("windows"), nil
		}
		build := buildIntegrationAdapter(cfg)
		if build.real || build.reason != "manifestUnavailable" || called {
			t.Fatalf("build = %+v, called = %v; want unavailable manifest without constructor", build, called)
		}
	})
	for _, tc := range []struct {
		name string
		mut  func(*adapterConfig)
	}{
		{"missing identity", func(cfg *adapterConfig) { cfg.msixIdentity = "" }},
		{"missing publisher", func(cfg *adapterConfig) { cfg.msixPublisher = "" }},
		{"missing version", func(cfg *adapterConfig) { cfg.msixVersion = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			cfg := base
			tc.mut(&cfg)
			cfg.newWindows = func(integrationwin.SystemOptions) (integration.Adapter, error) {
				called = true
				return stubAdapterFor("windows"), nil
			}
			build := buildIntegrationAdapter(cfg)
			if build.real || build.reason != "identityUnavailable" || called {
				t.Fatalf("build = %+v, called = %v; want unavailable identity without constructor", build, called)
			}
		})
	}
	t.Run("constructor failure", func(t *testing.T) {
		cfg := base
		cfg.newWindows = func(integrationwin.SystemOptions) (integration.Adapter, error) {
			return nil, errors.New("constructor failed")
		}
		build := buildIntegrationAdapter(cfg)
		if build.real || build.reason != "adapterUnavailable" {
			t.Fatalf("build = %+v; want unavailable adapter", build)
		}
	})
	t.Run("missing install dir", func(t *testing.T) {
		called := false
		cfg := base
		cfg.installDir = ""
		cfg.newWindows = func(integrationwin.SystemOptions) (integration.Adapter, error) {
			called = true
			return stubAdapterFor("windows"), nil
		}
		build := buildIntegrationAdapter(cfg)
		if build.real || build.reason != "installDirUnavailable" || called {
			t.Fatalf("build = %+v, called = %v; want unavailable install dir", build, called)
		}
	})
	t.Run("success", func(t *testing.T) {
		var got integrationwin.SystemOptions
		cfg := base
		cfg.newWindows = func(opts integrationwin.SystemOptions) (integration.Adapter, error) {
			got = opts
			return stubAdapterFor("windows"), nil
		}
		build := buildIntegrationAdapter(cfg)
		if !build.real || build.adapter == nil {
			t.Fatalf("build = %+v; want real adapter", build)
		}
		if got.InstallDir != `C:\Program Files\MyGoZip` || got.AppVersion != "0.1.0" || got.Manifest.ManifestVersion != "sha256:"+strings.Repeat("a", 64) || got.Package.IdentityName != "MyGoZip" || got.Package.Publisher != "CN=Test Publisher" || got.Package.Version != "1.2.3.0" {
			t.Fatalf("SystemOptions = %+v; want install dir, version, manifest, and package identity", got)
		}
	})
	t.Run("unsupported platform", func(t *testing.T) {
		build := buildIntegrationAdapter(adapterConfig{platform: "linux"})
		if build.real || build.reason != "unsupportedPlatform" {
			t.Fatalf("build = %+v; want unsupported platform", build)
		}
	})
}

func TestUnavailableAdapterIsFailClosed(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		platform string
		name     string
	}{{"darwin", "darwin"}, {"windows", "windows"}} {
		t.Run(tc.name, func(t *testing.T) {
			adapter := newUnavailableAdapter(tc.platform, "bundleUnavailable")
			info, err := adapter.Info(ctx)
			if err != nil {
				t.Fatalf("Info: %v", err)
			}
			if info.Platform != tc.platform || info.OpenWith.Supported || info.ContextMenu.Supported || info.OpenWith.Blocked != nil || info.ContextMenu.Blocked != nil {
				t.Fatalf("Info = %+v; want unsupported components without Blocked", info)
			}
			if len(info.OpenWith.Notes) != 1 || info.OpenWith.Notes[0].Code != "bundleUnavailable" {
				t.Fatalf("Info notes = %+v; want fixed reason note", info.OpenWith.Notes)
			}
			snapshot, err := adapter.Inspect(ctx)
			if err != nil || len(snapshot.Items) != 0 {
				t.Fatalf("Inspect = %+v, %v; want empty", snapshot, err)
			}
			items, err := adapter.Compile(ctx, integration.Desired{})
			if err != nil || len(items) != 0 {
				t.Fatalf("Compile = %+v, %v; want empty", items, err)
			}
			if err := adapter.Mutate(ctx, integration.Mutation{}); !errors.Is(err, errIntegrationUnavailable) {
				t.Fatalf("Mutate err = %v; want errIntegrationUnavailable", err)
			}
			stateDir := filepath.Join(t.TempDir(), "state")
			facade, err := app.NewIntegration(adapter, app.IntegrationOptions{StateDir: stateDir, AppVersion: "0.1.0"})
			if err != nil {
				t.Fatalf("NewIntegration: %v", err)
			}
			state, err := facade.Inspect(ctx)
			if err != nil {
				t.Fatalf("facade.Inspect: %v", err)
			}
			if state.Supported || state.Enabled || state.OpenWith.Status != integration.StatusUnsupported || state.ContextMenu.Status != integration.StatusUnsupported {
				t.Fatalf("state = %+v; want unsupported, not off/applied", state)
			}
			foundReason := false
			for _, reason := range state.Reasons {
				if reason.Code == "bundleUnavailable" {
					foundReason = true
				}
			}
			if !foundReason {
				t.Fatalf("state reasons = %+v; want fixed reason", state.Reasons)
			}
			if _, err := os.Stat(stateDir); !os.IsNotExist(err) {
				t.Fatalf("Inspect created the state directory: %v", err)
			}
			plan, err := facade.PlanCleanup(ctx)
			if err != nil || len(plan.Steps) != 0 {
				t.Fatalf("PlanCleanup = %+v, %v; want empty plan", plan, err)
			}
		})
	}
}

func TestNewIntegrationForStartupWrapsUnavailableAdapter(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")
	for _, platform := range []string{"darwin", "windows"} {
		facade, err := newIntegrationForStartup(platform, adapterConfig{platform: platform}, stateDir, "0.1.0")
		if err != nil {
			t.Fatalf("%s: newIntegrationForStartup: %v", platform, err)
		}
		if facade == nil {
			t.Fatalf("%s: nil facade", platform)
		}
		state, err := facade.Inspect(context.Background())
		if err != nil {
			t.Fatalf("%s: Inspect: %v", platform, err)
		}
		if state.Supported || state.OpenWith.Status != integration.StatusUnsupported || state.ContextMenu.Status != integration.StatusUnsupported {
			t.Fatalf("%s: state = %+v; want unsupported", platform, state)
		}
	}
}

type fakeFacade struct {
	plan           integration.Plan
	planErr        error
	cleanupResult  integration.Result
	cleanupErr     error
	cleanupConfirm integration.Confirmation
	cleanupCalled  bool
	cleanupHook    func()
	regPlan        app.RegistrationCleanupPlan
	regPlanErr     error
	regResult      app.RegistrationCleanupResult
	regErr         error
	regConfirm     integration.Confirmation
	regCalled      bool
}

func (f *fakeFacade) PlanCleanup(ctx context.Context) (integration.Plan, error) {
	return f.plan, f.planErr
}

func (f *fakeFacade) Cleanup(ctx context.Context, plan integration.Plan, confirm integration.Confirmation) (integration.Result, error) {
	f.cleanupCalled = true
	f.cleanupConfirm = confirm
	if f.cleanupHook != nil {
		f.cleanupHook()
	}
	return f.cleanupResult, f.cleanupErr
}

func (f *fakeFacade) PlanRegistrationCleanup(ctx context.Context) (app.RegistrationCleanupPlan, error) {
	return f.regPlan, f.regPlanErr
}

func (f *fakeFacade) RemoveOwnedRegistration(ctx context.Context, plan app.RegistrationCleanupPlan, confirm integration.Confirmation) (app.RegistrationCleanupResult, error) {
	f.regCalled = true
	f.regConfirm = confirm
	return f.regResult, f.regErr
}

func fakeCleanupPlan() integration.Plan {
	return integration.Plan{
		Kind:   integration.PlanCleanup,
		Steps:  []integration.Step{{Op: integration.StepDelete}},
		Digest: "sha256:plan",
	}
}

func fakeRegistrationPlan() app.RegistrationCleanupPlan {
	return app.RegistrationCleanupPlan{
		Steps:    []app.RegistrationCleanupStep{{Op: integrationmac.RegistrationCleanupStepPluginkitRemove}},
		Warnings: []string{"warning"},
		Digest:   "sha256:reg",
	}
}

func TestRunUninstallIntegration(t *testing.T) {
	stateDir := "/private/secret/state"
	noStateFile := func(string) (bool, error) { return false, nil }
	withStateFile := func(string) (bool, error) { return true, nil }

	t.Run("windows success prints digest before cleanup", func(t *testing.T) {
		var out, errOut bytes.Buffer
		facade := &fakeFacade{plan: fakeCleanupPlan(), cleanupResult: integration.Result{Kind: integration.PlanCleanup, Complete: true, Steps: []integration.StepOutcome{}}}
		facade.cleanupHook = func() {
			if !strings.Contains(out.String(), "digest sha256:plan") {
				t.Errorf("plan digest was not printed before Cleanup: %q", out.String())
			}
		}
		code := runUninstallIntegration(context.Background(), uninstallDeps{platform: "windows", stateDir: stateDir, facade: facade, stdout: &out, stderr: &errOut, stateFileExists: noStateFile})
		if code != 0 {
			t.Fatalf("code = %d; want 0 (stderr %q)", code, errOut.String())
		}
		if !facade.cleanupCalled || !facade.cleanupConfirm.Explicit || facade.cleanupConfirm.PlanDigest != "sha256:plan" {
			t.Fatalf("cleanup confirmation = %+v, called=%v; want explicit digest-bound", facade.cleanupConfirm, facade.cleanupCalled)
		}
		if facade.regCalled {
			t.Fatalf("Windows ran registration cleanup")
		}
		if errOut.Len() != 0 {
			t.Fatalf("unexpected stderr: %q", errOut.String())
		}
		if strings.Contains(out.String()+errOut.String(), stateDir) {
			t.Fatalf("output leaked the state directory: %q", out.String()+errOut.String())
		}
	})

	t.Run("plan error", func(t *testing.T) {
		var out, errOut bytes.Buffer
		facade := &fakeFacade{planErr: errors.New("boom")}
		code := runUninstallIntegration(context.Background(), uninstallDeps{platform: "windows", stateDir: stateDir, facade: facade, stdout: &out, stderr: &errOut, stateFileExists: noStateFile})
		if code != 1 || errOut.String() != uninstallPlanFailed+"\n" || facade.cleanupCalled {
			t.Fatalf("code=%d stderr=%q cleanupCalled=%v; want plan failure", code, errOut.String(), facade.cleanupCalled)
		}
		if strings.Contains(out.String()+errOut.String(), "boom") || strings.Contains(out.String()+errOut.String(), stateDir) {
			t.Fatalf("diagnostic leaked raw error or path: %q", out.String()+errOut.String())
		}
	})

	t.Run("cleanup error", func(t *testing.T) {
		var out, errOut bytes.Buffer
		facade := &fakeFacade{plan: fakeCleanupPlan(), cleanupErr: errors.New("boom")}
		code := runUninstallIntegration(context.Background(), uninstallDeps{platform: "windows", stateDir: stateDir, facade: facade, stdout: &out, stderr: &errOut, stateFileExists: noStateFile})
		if code != 1 || errOut.String() != uninstallCleanupFailed+"\n" || !strings.Contains(out.String(), "digest sha256:plan") {
			t.Fatalf("code=%d stdout=%q stderr=%q; want cleanup failure after plan summary", code, out.String(), errOut.String())
		}
	})

	t.Run("cleanup incomplete", func(t *testing.T) {
		var out, errOut bytes.Buffer
		facade := &fakeFacade{plan: fakeCleanupPlan(), cleanupResult: integration.Result{Kind: integration.PlanCleanup, Complete: false}}
		code := runUninstallIntegration(context.Background(), uninstallDeps{platform: "windows", stateDir: stateDir, facade: facade, stdout: &out, stderr: &errOut, stateFileExists: noStateFile})
		if code != 1 || errOut.String() != uninstallCleanupIncomplete+"\n" {
			t.Fatalf("code=%d stderr=%q; want incomplete", code, errOut.String())
		}
	})

	t.Run("nil facade", func(t *testing.T) {
		var out, errOut bytes.Buffer
		code := runUninstallIntegration(context.Background(), uninstallDeps{platform: "windows", stateDir: stateDir, stdout: &out, stderr: &errOut})
		if code != 1 || errOut.String() != uninstallAdapterUnavailable+"\n" {
			t.Fatalf("code=%d stderr=%q; want adapter unavailable", code, errOut.String())
		}
	})

	t.Run("empty state directory", func(t *testing.T) {
		var out, errOut bytes.Buffer
		facade := &fakeFacade{plan: fakeCleanupPlan()}
		code := runUninstallIntegration(context.Background(), uninstallDeps{platform: "windows", facade: facade, stdout: &out, stderr: &errOut})
		if code != 1 || errOut.String() != uninstallStateUnavailable+"\n" || facade.cleanupCalled {
			t.Fatalf("code=%d stderr=%q; want state unavailable", code, errOut.String())
		}
	})

	t.Run("macOS no ownership log exits 0", func(t *testing.T) {
		var out, errOut bytes.Buffer
		facade := &fakeFacade{plan: fakeCleanupPlan(), cleanupResult: integration.Result{Kind: integration.PlanCleanup, Complete: true}}
		code := runUninstallIntegration(context.Background(), uninstallDeps{platform: "darwin", stateDir: stateDir, facade: facade, stdout: &out, stderr: &errOut, stateFileExists: noStateFile})
		if code != 0 || facade.regCalled || !strings.Contains(out.String(), "no owned registration") {
			t.Fatalf("code=%d out=%q regCalled=%v; want clean exit without registration cleanup", code, out.String(), facade.regCalled)
		}
	})

	t.Run("macOS state check error", func(t *testing.T) {
		var out, errOut bytes.Buffer
		facade := &fakeFacade{plan: fakeCleanupPlan(), cleanupResult: integration.Result{Kind: integration.PlanCleanup, Complete: true}}
		code := runUninstallIntegration(context.Background(), uninstallDeps{platform: "darwin", stateDir: stateDir, facade: facade, stdout: &out, stderr: &errOut, stateFileExists: func(string) (bool, error) { return false, errors.New("boom") }})
		if code != 1 || errOut.String() != uninstallStateCheckFailed+"\n" || facade.regCalled {
			t.Fatalf("code=%d stderr=%q regCalled=%v; want state check failure", code, errOut.String(), facade.regCalled)
		}
	})

	t.Run("macOS registration plan error", func(t *testing.T) {
		var out, errOut bytes.Buffer
		facade := &fakeFacade{plan: fakeCleanupPlan(), cleanupResult: integration.Result{Kind: integration.PlanCleanup, Complete: true}, regPlanErr: errors.New("boom")}
		code := runUninstallIntegration(context.Background(), uninstallDeps{platform: "darwin", stateDir: stateDir, facade: facade, stdout: &out, stderr: &errOut, stateFileExists: withStateFile})
		if code != 1 || errOut.String() != uninstallRegistrationPlanFailed+"\n" || facade.regCalled {
			t.Fatalf("code=%d stderr=%q regCalled=%v; want registration plan failure", code, errOut.String(), facade.regCalled)
		}
	})

	t.Run("macOS registration success", func(t *testing.T) {
		var out, errOut bytes.Buffer
		facade := &fakeFacade{
			plan:          fakeCleanupPlan(),
			cleanupResult: integration.Result{Kind: integration.PlanCleanup, Complete: true},
			regPlan:       fakeRegistrationPlan(),
			regResult:     app.RegistrationCleanupResult{Complete: true},
		}
		code := runUninstallIntegration(context.Background(), uninstallDeps{platform: "darwin", stateDir: stateDir, facade: facade, stdout: &out, stderr: &errOut, stateFileExists: withStateFile})
		if code != 0 || errOut.Len() != 0 {
			t.Fatalf("code=%d stderr=%q; want success", code, errOut.String())
		}
		if !facade.cleanupCalled || !facade.regCalled || !facade.regConfirm.Explicit || facade.regConfirm.PlanDigest != "sha256:reg" {
			t.Fatalf("registration confirmation = %+v; want explicit digest-bound", facade.regConfirm)
		}
		if !strings.Contains(out.String(), "digest sha256:reg") || !strings.Contains(out.String(), "registration cleanup complete") {
			t.Fatalf("output = %q; want registration digest summary and completion", out.String())
		}
		if strings.Contains(out.String()+errOut.String(), stateDir) {
			t.Fatalf("output leaked the state directory")
		}
	})

	t.Run("macOS registration cleanup error", func(t *testing.T) {
		var out, errOut bytes.Buffer
		facade := &fakeFacade{plan: fakeCleanupPlan(), cleanupResult: integration.Result{Kind: integration.PlanCleanup, Complete: true}, regPlan: fakeRegistrationPlan(), regErr: errors.New("boom")}
		code := runUninstallIntegration(context.Background(), uninstallDeps{platform: "darwin", stateDir: stateDir, facade: facade, stdout: &out, stderr: &errOut, stateFileExists: withStateFile})
		if code != 1 || errOut.String() != uninstallRegistrationCleanupFailed+"\n" {
			t.Fatalf("code=%d stderr=%q; want registration cleanup failure", code, errOut.String())
		}
	})

	t.Run("macOS registration incomplete", func(t *testing.T) {
		var out, errOut bytes.Buffer
		facade := &fakeFacade{plan: fakeCleanupPlan(), cleanupResult: integration.Result{Kind: integration.PlanCleanup, Complete: true}, regPlan: fakeRegistrationPlan(), regResult: app.RegistrationCleanupResult{Complete: false}}
		code := runUninstallIntegration(context.Background(), uninstallDeps{platform: "darwin", stateDir: stateDir, facade: facade, stdout: &out, stderr: &errOut, stateFileExists: withStateFile})
		if code != 1 || errOut.String() != uninstallRegistrationIncomplete+"\n" {
			t.Fatalf("code=%d stderr=%q; want registration incomplete", code, errOut.String())
		}
	})

	t.Run("macOS core cleanup incomplete skips registration cleanup", func(t *testing.T) {
		var out, errOut bytes.Buffer
		facade := &fakeFacade{plan: fakeCleanupPlan(), cleanupResult: integration.Result{Kind: integration.PlanCleanup, Complete: false}}
		code := runUninstallIntegration(context.Background(), uninstallDeps{platform: "darwin", stateDir: stateDir, facade: facade, stdout: &out, stderr: &errOut, stateFileExists: func(string) (bool, error) {
			t.Errorf("state file checked after incomplete core cleanup")
			return true, nil
		}})
		if code != 1 || facade.regCalled {
			t.Fatalf("code=%d regCalled=%v; want incomplete core cleanup without registration cleanup", code, facade.regCalled)
		}
	})
}

func TestRunUninstallWithAdapterConstruction(t *testing.T) {
	manifest := shellgenerated.ShellMenuJSON()

	t.Run("macOS missing bundle fails", func(t *testing.T) {
		var out, errOut bytes.Buffer
		code := runUninstall("darwin", adapterConfig{platform: "darwin", exePath: "/tmp/bin/MyGoZip", manifest: manifest}, t.TempDir(), &out, &errOut)
		if code != 1 || errOut.String() != uninstallAdapterUnavailable+"\n" {
			t.Fatalf("code=%d stderr=%q; want adapter unavailable", code, errOut.String())
		}
	})

	t.Run("windows missing identity fails", func(t *testing.T) {
		var out, errOut bytes.Buffer
		cfg := adapterConfig{
			platform:   "windows",
			installDir: `C:\Program Files\MyGoZip`,
			appVersion: "0.1.0",
			manifest:   []byte("manifest"),
			parseManifest: func([]byte) (integrationwin.GeneratedManifest, error) {
				return integrationwin.GeneratedManifest{ManifestVersion: "sha256:" + strings.Repeat("a", 64)}, nil
			},
			newWindows: func(integrationwin.SystemOptions) (integration.Adapter, error) {
				t.Fatalf("Windows constructor called without identity")
				return nil, nil
			},
		}
		code := runUninstall("windows", cfg, t.TempDir(), &out, &errOut)
		if code != 1 || errOut.String() != uninstallAdapterUnavailable+"\n" {
			t.Fatalf("code=%d stderr=%q; want adapter unavailable", code, errOut.String())
		}
	})

	t.Run("constructor failure fails", func(t *testing.T) {
		var out, errOut bytes.Buffer
		cfg := adapterConfig{
			platform: "darwin",
			exePath:  filepath.Join(t.TempDir(), "MyGoZip.app", "Contents", "MacOS", "MyGoZip"),
			manifest: []byte("manifest"),
			newMac: func(integrationmac.Config, integrationmac.Deps) (integration.Adapter, error) {
				return nil, errors.New("constructor failed")
			},
		}
		code := runUninstall("darwin", cfg, t.TempDir(), &out, &errOut)
		if code != 1 || errOut.String() != uninstallAdapterUnavailable+"\n" {
			t.Fatalf("code=%d stderr=%q; want adapter unavailable", code, errOut.String())
		}
	})

	t.Run("real adapter with no owned items exits 0", func(t *testing.T) {
		var out, errOut bytes.Buffer
		cfg := adapterConfig{
			platform: "darwin",
			exePath:  filepath.Join(t.TempDir(), "MyGoZip.app", "Contents", "MacOS", "MyGoZip"),
			manifest: []byte("manifest"),
			newMac: func(integrationmac.Config, integrationmac.Deps) (integration.Adapter, error) {
				return stubAdapterFor("darwin"), nil
			},
		}
		code := runUninstall("darwin", cfg, t.TempDir(), &out, &errOut)
		if code != 0 || errOut.Len() != 0 {
			t.Fatalf("code=%d stderr=%q; want clean exit with no owned items", code, errOut.String())
		}
		if !strings.Contains(out.String(), "digest sha256:") || !strings.Contains(out.String(), "no owned registration") {
			t.Fatalf("output = %q; want digest summary and no-owned-registration note", out.String())
		}
	})

	t.Run("empty state directory fails", func(t *testing.T) {
		var out, errOut bytes.Buffer
		code := runUninstall("darwin", adapterConfig{platform: "darwin"}, "", &out, &errOut)
		if code != 1 || errOut.String() != uninstallStateUnavailable+"\n" {
			t.Fatalf("code=%d stderr=%q; want state unavailable", code, errOut.String())
		}
	})
}
