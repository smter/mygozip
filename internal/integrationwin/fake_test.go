package integrationwin

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"unicode/utf16"
)

const (
	testInstallDir     = `C:\Program Files\MyGoZip`
	testPowerShell     = `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`
	testPublisher      = "CN=MyGoZip Test"
	testPackageName    = "MyGoZip.Shell"
	testPackageVersion = "1.2.3.4"
	testAppVersion     = "1.2.3"
	testLegacyCLSID    = "b943b142-32e7-4894-b9d9-e9845d0f31d7"
	testModernCLSID    = "1eb64d24-4892-464e-82b7-fae84ee29b39"
)

func testManifest(exts ...string) GeneratedManifest {
	if len(exts) == 0 {
		exts = []string{"7z", "zip"}
	}
	sorted := append([]string(nil), exts...)
	sort.Strings(sorted)
	return GeneratedManifest{
		ManifestVersion:    "sha256:" + strings.Repeat("a1", 32),
		ReadableExtensions: sorted,
		LegacyCLSID:        testLegacyCLSID,
		ModernCLSID:        testModernCLSID,
	}
}

func testPackageConfig() PackageConfig {
	return PackageConfig{
		IdentityName: testPackageName,
		Publisher:    testPublisher,
		Version:      testPackageVersion,
	}
}

func realManifestBytes(t interface{ Helper() }) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "native", "shell", "generated", "shell-menu.json"))
	if err != nil {
		panic(err)
	}
	return data
}

// ---- fake registry -------------------------------------------------------

type regKeyT struct {
	key  string
	name string
}

type regOp struct {
	op   string
	key  string
	name string
}

type fakeRegistry struct {
	mu   sync.Mutex
	vals map[regKeyT]RegistryValue
	ops  []regOp
	read []regKeyT

	beforeGet    func(ctx context.Context, r *fakeRegistry, key, name string) error
	beforeSet    func(ctx context.Context, r *fakeRegistry, key, name string, v RegistryValue) error
	beforeDelete func(ctx context.Context, r *fakeRegistry, key, name string) error
	beforePrune  func(ctx context.Context, r *fakeRegistry, key string) error
}

func newFakeRegistry() *fakeRegistry {
	return &fakeRegistry{vals: map[regKeyT]RegistryValue{}}
}

func cloneRV(v RegistryValue) RegistryValue {
	return RegistryValue{Type: v.Type, Data: append([]byte(nil), v.Data...)}
}

func (r *fakeRegistry) Get(ctx context.Context, key, name string) (RegistryValue, bool, error) {
	if err := ctx.Err(); err != nil {
		return RegistryValue{}, false, err
	}
	r.mu.Lock()
	hook := r.beforeGet
	r.mu.Unlock()
	if hook != nil {
		if err := hook(ctx, r, key, name); err != nil {
			return RegistryValue{}, false, err
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.read = append(r.read, regKeyT{key: key, name: name})
	v, ok := r.vals[regKeyT{key: key, name: name}]
	if !ok {
		return RegistryValue{}, false, nil
	}
	return cloneRV(v), true, nil
}

func (r *fakeRegistry) Set(ctx context.Context, key, name string, v RegistryValue) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	r.mu.Lock()
	hook := r.beforeSet
	r.mu.Unlock()
	if hook != nil {
		if err := hook(ctx, r, key, name, v); err != nil {
			return err
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.vals[regKeyT{key: key, name: name}] = cloneRV(v)
	r.ops = append(r.ops, regOp{op: "set", key: key, name: name})
	return nil
}

func (r *fakeRegistry) Delete(ctx context.Context, key, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	r.mu.Lock()
	hook := r.beforeDelete
	r.mu.Unlock()
	if hook != nil {
		if err := hook(ctx, r, key, name); err != nil {
			return err
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	k := regKeyT{key: key, name: name}
	if _, ok := r.vals[k]; !ok {
		return fmt.Errorf("value does not exist")
	}
	delete(r.vals, k)
	r.ops = append(r.ops, regOp{op: "delete", key: key, name: name})
	return nil
}

func (r *fakeRegistry) DeleteKeyIfEmpty(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	r.mu.Lock()
	hook := r.beforePrune
	r.mu.Unlock()
	if hook != nil {
		if err := hook(ctx, r, key); err != nil {
			return err
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for k := range r.vals {
		if k.key == key || strings.HasPrefix(k.key, key+"\\") {
			return nil
		}
	}
	r.ops = append(r.ops, regOp{op: "prune", key: key})
	return nil
}

func (r *fakeRegistry) ListValues(ctx context.Context, key string) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if key != markerValuesKey {
		return nil, fmt.Errorf("refusing to enumerate values of non-discovery key")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var names []string
	for k := range r.vals {
		if k.key == key {
			names = append(names, k.name)
		}
	}
	sort.Strings(names)
	return names, nil
}

func (r *fakeRegistry) putRaw(key, name string, v RegistryValue) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.vals[regKeyT{key: key, name: name}] = cloneRV(v)
}

func (r *fakeRegistry) deleteRaw(key, name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.vals, regKeyT{key: key, name: name})
}

func (r *fakeRegistry) getRaw(key, name string) (RegistryValue, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	v, ok := r.vals[regKeyT{key: key, name: name}]
	return cloneRV(v), ok
}

func (r *fakeRegistry) snapshot() map[regKeyT]RegistryValue {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[regKeyT]RegistryValue, len(r.vals))
	for k, v := range r.vals {
		out[k] = cloneRV(v)
	}
	return out
}

func (r *fakeRegistry) opsSnapshot() []regOp {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]regOp(nil), r.ops...)
}

func (r *fakeRegistry) readsSnapshot() []regKeyT {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]regKeyT(nil), r.read...)
}

// ---- fake files ----------------------------------------------------------

type fakeFiles struct {
	mu    sync.Mutex
	files map[string][]byte
	dirs  map[string]bool
	read  []string
}

func newFakeFiles() *fakeFiles {
	return &fakeFiles{files: map[string][]byte{}, dirs: map[string]bool{}}
}

func (f *fakeFiles) Stat(ctx context.Context, path string) (FileStat, error) {
	if err := ctx.Err(); err != nil {
		return FileStat{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.dirs[path] {
		return FileStat{IsDir: true}, nil
	}
	data, ok := f.files[path]
	if !ok {
		return FileStat{}, errors.New("file does not exist")
	}
	return FileStat{Size: int64(len(data))}, nil
}

func (f *fakeFiles) ReadAt(ctx context.Context, path string, offset int64, length int) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	data, ok := f.files[path]
	if !ok {
		return nil, errors.New("file does not exist")
	}
	if offset < 0 || offset > int64(len(data)) {
		return nil, errors.New("offset out of range")
	}
	end := int(offset) + length
	if end > len(data) {
		end = len(data)
	}
	f.read = append(f.read, path)
	return append([]byte(nil), data[int(offset):end]...), nil
}

func (f *fakeFiles) put(path string, data []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files[path] = append([]byte(nil), data...)
}

func peDLL(machine uint16) []byte {
	data := make([]byte, 0x100)
	data[0] = 'M'
	data[1] = 'Z'
	binary.LittleEndian.PutUint32(data[0x3c:0x40], 0x80)
	copy(data[0x80:], []byte{'P', 'E', 0, 0})
	binary.LittleEndian.PutUint16(data[0x84:0x86], machine)
	return data
}

// ---- fake system ---------------------------------------------------------

type fakeSystem struct {
	mu       sync.Mutex
	build    int
	buildErr error
	arch     Arch
	archErr  error
}

func (s *fakeSystem) OSBuild(ctx context.Context) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.build, s.buildErr
}

func (s *fakeSystem) NativeArch(ctx context.Context) (Arch, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.arch, s.archErr
}

// ---- fake PowerShell runner ---------------------------------------------

type fakeProcesses struct {
	mu    sync.Mutex
	cmds  []Command
	rows  []packageRow
	sig   signatureResult
	flags struct {
		queryFail  bool
		sigFail    bool
		addFail    bool
		removeFail bool
	}
	addHook    func(req addPackageRequest)
	removeHook func(req removePackageRequest)
	queryHook  func()
	runHook    func(ctx context.Context, cmd Command) (CommandResult, error)
}

func newFakeProcesses() *fakeProcesses {
	return &fakeProcesses{sig: signatureResult{Status: "Valid", Subject: testPublisher}}
}

func (p *fakeProcesses) setRows(rows ...packageRow) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.rows = append([]packageRow(nil), rows...)
}

func (p *fakeProcesses) rowsSnapshot() []packageRow {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]packageRow(nil), p.rows...)
}

func (p *fakeProcesses) commands() []Command {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]Command(nil), p.cmds...)
}

func (p *fakeProcesses) Run(ctx context.Context, cmd Command) (CommandResult, error) {
	if err := ctx.Err(); err != nil {
		return CommandResult{}, err
	}
	p.mu.Lock()
	p.cmds = append(p.cmds, cmd)
	runHook := p.runHook
	p.mu.Unlock()
	if runHook != nil {
		return runHook(ctx, cmd)
	}
	if len(cmd.Args) != 5 || cmd.Args[3] != "-EncodedCommand" {
		return CommandResult{}, errors.New("unexpected fake command shape")
	}
	script, err := decodePowerShellForTest(cmd.Args[4])
	if err != nil {
		return CommandResult{}, err
	}
	switch script {
	case powerShellQueryPackage:
		return p.handleQuery(cmd.Stdin)
	case powerShellSignature:
		return p.handleSignature(cmd.Stdin)
	case powerShellAddPackage:
		return p.handleAdd(cmd.Stdin)
	case powerShellRemovePackage:
		return p.handleRemove(cmd.Stdin)
	default:
		return CommandResult{}, errors.New("unknown script")
	}
}

func decodePowerShellForTest(encoded string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(raw)%2 != 0 {
		return "", errors.New("bad encoded command")
	}
	units := make([]uint16, len(raw)/2)
	for i := range units {
		units[i] = binary.LittleEndian.Uint16(raw[i*2:])
	}
	return string(utf16.Decode(units)), nil
}

func (p *fakeProcesses) handleQuery(stdin []byte) (CommandResult, error) {
	var req packageQueryRequest
	if err := json.Unmarshal(stdin, &req); err != nil {
		return CommandResult{}, err
	}
	p.mu.Lock()
	hook := p.queryHook
	fail := p.flags.queryFail
	var rows []packageRow
	for _, row := range p.rows {
		if row.Name == req.Name {
			rows = append(rows, row)
		}
	}
	p.mu.Unlock()
	if hook != nil {
		hook()
	}
	if fail {
		return CommandResult{ExitCode: 1}, nil
	}
	if rows == nil {
		rows = []packageRow{}
	}
	out, err := json.Marshal(rows)
	if err != nil {
		return CommandResult{}, err
	}
	return CommandResult{ExitCode: 0, Stdout: out}, nil
}

func (p *fakeProcesses) handleSignature(stdin []byte) (CommandResult, error) {
	var req signatureQueryRequest
	if err := json.Unmarshal(stdin, &req); err != nil {
		return CommandResult{}, err
	}
	p.mu.Lock()
	sig := p.sig
	fail := p.flags.sigFail
	p.mu.Unlock()
	if fail {
		return CommandResult{ExitCode: 1}, nil
	}
	out, err := json.Marshal(sig)
	if err != nil {
		return CommandResult{}, err
	}
	return CommandResult{ExitCode: 0, Stdout: out}, nil
}

func (p *fakeProcesses) handleAdd(stdin []byte) (CommandResult, error) {
	var req addPackageRequest
	if err := json.Unmarshal(stdin, &req); err != nil {
		return CommandResult{}, err
	}
	p.mu.Lock()
	fail := p.flags.addFail
	hook := p.addHook
	p.mu.Unlock()
	if hook != nil {
		hook(req)
	}
	if fail {
		return CommandResult{ExitCode: 1}, nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	replaced := false
	for i := range p.rows {
		if p.rows[i].Name == req.Name {
			p.rows[i] = packageRow{
				Name: req.Name, Publisher: req.Publisher, Version: req.Version,
				Architecture: "Neutral", InstallLocation: req.ExternalLocation,
				Status: "Ok", SignatureKind: "Developer",
				PackageFullName: req.Name + "_" + req.Version + "_neutral__" + req.Publisher,
			}
			replaced = true
		}
	}
	if !replaced {
		p.rows = append(p.rows, packageRow{
			Name: req.Name, Publisher: req.Publisher, Version: req.Version,
			Architecture: "Neutral", InstallLocation: req.ExternalLocation,
			Status: "Ok", SignatureKind: "Developer",
			PackageFullName: req.Name + "_" + req.Version + "_neutral__" + req.Publisher,
		})
	}
	return CommandResult{ExitCode: 0, Stdout: []byte(`{"ok":true}`)}, nil
}

func (p *fakeProcesses) handleRemove(stdin []byte) (CommandResult, error) {
	var req removePackageRequest
	if err := json.Unmarshal(stdin, &req); err != nil {
		return CommandResult{}, err
	}
	p.mu.Lock()
	fail := p.flags.removeFail
	hook := p.removeHook
	p.mu.Unlock()
	if hook != nil {
		hook(req)
	}
	if fail {
		return CommandResult{ExitCode: 1}, nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	kept := p.rows[:0]
	for _, row := range p.rows {
		if row.Name == req.Name && row.Publisher == req.Publisher && row.Version == req.Version &&
			windowsPathsEqual(row.InstallLocation, req.ExternalLocation) {
			continue
		}
		kept = append(kept, row)
	}
	p.rows = kept
	return CommandResult{ExitCode: 0, Stdout: []byte(`{"ok":true}`)}, nil
}

func matchingRow(name, publisher, version, installLocation string) packageRow {
	return packageRow{
		Name: name, Publisher: publisher, Version: version, Architecture: "Neutral",
		InstallLocation: installLocation, Status: "Ok", SignatureKind: "Developer",
		PackageFullName: name + "_" + version + "_neutral__" + publisher,
	}
}
