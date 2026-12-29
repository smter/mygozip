package sfxruntime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"mygozip/internal/archive"
	"mygozip/internal/enginehost"
	"mygozip/internal/sfxformat"
)

func testHash(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func testArch() sfxformat.Arch {
	switch runtime.GOARCH {
	case "arm64":
		return sfxformat.ArchARM64
	default:
		return sfxformat.ArchAMD64
	}
}

func testMachine(arch sfxformat.Arch) uint16 {
	if arch == sfxformat.ArchARM64 {
		return 0xAA64
	}
	return 0x8664
}

func otherArch(a sfxformat.Arch) sfxformat.Arch {
	if a == sfxformat.ArchARM64 {
		return sfxformat.ArchAMD64
	}
	return sfxformat.ArchARM64
}

// testPE builds a minimal valid unsigned PE32+ executable with two raw
// sections, mirroring the layout accepted by sfxformat.parsePE.
func testPE(machine uint16) []byte {
	const (
		peOff          = 0x40
		optSize        = 240
		sectionCount   = 2
		sizeOfHeaders  = 0x200
		sectionRawSize = 0x200
	)
	data := make([]byte, sizeOfHeaders+sectionCount*sectionRawSize)
	data[0] = 'M'
	data[1] = 'Z'
	binary.LittleEndian.PutUint32(data[0x3c:0x40], peOff)
	copy(data[peOff:peOff+4], []byte{'P', 'E', 0, 0})
	binary.LittleEndian.PutUint16(data[peOff+4:], machine)
	binary.LittleEndian.PutUint16(data[peOff+6:], sectionCount)
	binary.LittleEndian.PutUint16(data[peOff+20:], optSize)
	binary.LittleEndian.PutUint16(data[peOff+22:], 0x0022)
	optOff := peOff + 24
	binary.LittleEndian.PutUint16(data[optOff:], 0x20b)
	binary.LittleEndian.PutUint32(data[optOff+60:], sizeOfHeaders)
	binary.LittleEndian.PutUint32(data[optOff+108:], 16)
	secTable := optOff + optSize
	putSection := func(i int, name string, vaddr, rawPtr uint32, chars uint32) {
		off := secTable + i*40
		copy(data[off:off+8], []byte(name))
		binary.LittleEndian.PutUint32(data[off+8:], sectionRawSize)
		binary.LittleEndian.PutUint32(data[off+12:], vaddr)
		binary.LittleEndian.PutUint32(data[off+16:], sectionRawSize)
		binary.LittleEndian.PutUint32(data[off+20:], rawPtr)
		binary.LittleEndian.PutUint32(data[off+36:], chars)
	}
	putSection(0, ".text", 0x1000, sizeOfHeaders, 0x60000020)
	putSection(1, ".debug", 0x2000, sizeOfHeaders+sectionRawSize, 0x42000040)
	for i := sizeOfHeaders; i < len(data); i++ {
		data[i] = byte(i*37 + 11)
	}
	return data
}

type testSFXBuilder struct {
	name            string
	arch            sfxformat.Arch
	template        []byte
	templateBuildID string
	appVersion      string
	engineBuildID   string
	resources       []sfxformat.Resource
	files           map[string][]byte
	payload         []byte
}

type testSFX struct {
	Path     string
	Manifest sfxformat.Manifest
	Embedded fstest.MapFS
	Payload  []byte
}

func defaultTestResources() []sfxformat.Resource {
	return []sfxformat.Resource{
		{Role: sfxformat.RoleWorker, Name: "engine-worker.exe", Size: 12, SHA256: testHash([]byte("worker-bytes"))},
		{Role: sfxformat.RoleCore, Name: "NanaZip.Core.dll", Size: 10, SHA256: testHash([]byte("core-bytes"))},
		{Role: sfxformat.RoleSupport, Name: "K7Base.dll", Size: 13, SHA256: testHash([]byte("support-bytes"))},
		{Role: sfxformat.RoleLicense, Name: "licenses/NanaZip-License.md", Size: 12, SHA256: testHash([]byte("license-text"))},
		{Role: sfxformat.RoleLicense, Name: "licenses/NanaZip-ReadMe.md", Size: 11, SHA256: testHash([]byte("readme-text"))},
	}
}

func defaultTestFiles(resources []sfxformat.Resource) map[string][]byte {
	contents := map[string][]byte{
		"engine-worker.exe":           []byte("worker-bytes"),
		"NanaZip.Core.dll":            []byte("core-bytes"),
		"K7Base.dll":                  []byte("support-bytes"),
		"licenses/NanaZip-License.md": []byte("license-text"),
		"licenses/NanaZip-ReadMe.md":  []byte("readme-text"),
	}
	files := make(map[string][]byte, len(contents)+1)
	for k, v := range contents {
		files[k] = append([]byte(nil), v...)
	}
	return files
}

func testEngineBuildJSON(arch sfxformat.Arch, resources []sfxformat.Resource) []byte {
	type fileDoc struct {
		Name          string `json:"name"`
		Role          string `json:"role"`
		SHA256        string `json:"sha256"`
		Bytes         int64  `json:"bytes"`
		Version       string `json:"version"`
		VersionSource string `json:"versionSource"`
	}
	type licDoc struct {
		Path   string `json:"path"`
		SHA256 string `json:"sha256"`
		Bytes  int64  `json:"bytes"`
	}
	var originFiles []fileDoc
	licenses := map[string]licDoc{}
	var licenseKeys []string
	for _, r := range resources {
		switch r.Role {
		case sfxformat.RoleCore, sfxformat.RoleSupport:
			originFiles = append(originFiles, fileDoc{Name: r.Name, Role: string(r.Role), SHA256: r.SHA256, Bytes: int64(r.Size), Version: "", VersionSource: "none"})
		case sfxformat.RoleLicense:
			key := "nanazip"
			if strings.Contains(r.Name, "ReadMe") {
				key = "readme"
			}
			licenses[key] = licDoc{Path: r.Name, SHA256: r.SHA256, Bytes: int64(r.Size)}
			licenseKeys = append(licenseKeys, key)
		}
	}
	sort.Strings(licenseKeys)
	doc := map[string]any{
		"schema":          1,
		"builtAt":         "2026-12-29T00:00:00Z",
		"protocolVersion": 1,
		"abiVersion":      2,
		"platform":        map[string]any{"os": "windows", "arch": string(arch)},
		"upstream": map[string]any{
			"repository": "https://github.com/M2Team/NanaZip.git",
			"tag":        ExpectedUpstreamTag,
			"tagObject":  "5a02ab42a74cd9feb9fd25f23f0bf4d8b449447b",
			"commit":     ExpectedUpstreamCommit,
			"version":    ExpectedUpstreamTag,
		},
		"origin": map[string]any{
			"kind": "source-built", "arch": string(arch), "manifestSha256": "445abf3037a6a08a43974b862b5a59890940e012899b25c74cfd2349017b7bed",
			"releasePin": "native/windows/release-pin.json", "version": "", "versionSource": "none",
			"files": originFiles, "source": map[string]any{"winBuildSha256": "124cb9882eeef2b58b5ef460de83720463277c0eaf0faf3802c1500922e15dd1"}, "licenseKeys": licenseKeys,
		},
		"licenses": licenses,
		"adapter": map[string]any{
			"name": "wincom", "readOnly": false,
			"implementedOps": []string{"init", "capabilities", "inspect", "test", "extractApproved", "createToStage"},
			"writeOps":       []string{"extractApproved", "createToStage"},
			"notes":          "test",
		},
	}
	out, _ := json.Marshal(doc)
	return out
}

// buildTestSFX assembles a complete unsigned SFX container in a temp dir.
// mutate may adjust the builder before the manifest/footer are written.
func buildTestSFX(t *testing.T, mutate func(*testSFXBuilder)) testSFX {
	t.Helper()
	arch := testArch()
	resources := defaultTestResources()
	files := defaultTestFiles(resources)
	payload := append([]byte{0x37, 0x7a, 0xbc, 0xaf, 0x27, 0x1c}, []byte("test-payload-data")...)
	b := &testSFXBuilder{
		name:            "report.exe",
		arch:            arch,
		template:        testPE(testMachine(arch)),
		templateBuildID: TemplateBuildID,
		appVersion:      "1.0.0-test",
		resources:       resources,
		files:           files,
		payload:         payload,
	}
	if mutate != nil {
		mutate(b)
	}
	if b.files == nil {
		b.files = map[string][]byte{}
	}
	if _, ok := b.files[EngineBuildFileName]; !ok {
		b.files[EngineBuildFileName] = testFullEngineBuildJSON(b.arch, b.resources)
	}
	if b.engineBuildID == "" {
		b.engineBuildID = RuntimeBuildID(b.resources, b.files[EngineBuildFileName])
	}
	meta := sfxformat.Metadata{
		TargetArch:      b.arch,
		TemplateBuildID: b.templateBuildID,
		AppVersion:      b.appVersion,
		EngineBuildID:   b.engineBuildID,
		Resources:       b.resources,
	}
	var buf bytes.Buffer
	res, err := sfxformat.WriteContainer(&buf, bytes.NewReader(b.template), int64(len(b.template)), bytes.NewReader(b.payload), meta)
	if err != nil {
		t.Fatalf("WriteContainer: %v", err)
	}
	path := filepath.Join(t.TempDir(), b.name)
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	embedded := fstest.MapFS{}
	for name, data := range b.files {
		embedded[name] = &fstest.MapFile{Data: append([]byte(nil), data...)}
	}
	return testSFX{Path: path, Manifest: res.Manifest, Embedded: embedded, Payload: b.payload}
}

// --- fake UI ---

type fakePasswordAnswer struct {
	secret Secret
	err    error
}

type fakeUI struct {
	mu sync.Mutex

	targets      []string
	targetErrors []error
	passwords    []fakePasswordAnswer
	conflicts    []ConflictChoice
	conflictErrs []error

	progress        []ProgressInfo
	results         []ResultInfo
	errors          []ErrorInfo
	targetRequests  []TargetRequest
	passwordPrompts []PasswordPrompt
	conflictInfos   []ConflictInfo
	targetIdx       int
	passwordIdx     int
	conflictIdx     int
}

func (u *fakeUI) ChooseTarget(ctx context.Context, req TargetRequest) (string, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.targetRequests = append(u.targetRequests, req)
	if u.targetIdx < len(u.targetErrors) {
		err := u.targetErrors[u.targetIdx]
		u.targetIdx++
		return "", err
	}
	if u.targetIdx < len(u.targets) {
		t := u.targets[u.targetIdx]
		u.targetIdx++
		return t, nil
	}
	u.targetIdx++
	return req.DefaultDir, nil
}

func (u *fakeUI) Password(ctx context.Context, prompt PasswordPrompt) (Secret, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.passwordPrompts = append(u.passwordPrompts, prompt)
	if u.passwordIdx < len(u.passwords) {
		a := u.passwords[u.passwordIdx]
		u.passwordIdx++
		return a.secret, a.err
	}
	return Secret{}, ErrCancelled
}

func (u *fakeUI) AskConflict(ctx context.Context, info ConflictInfo) (ConflictChoice, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.conflictInfos = append(u.conflictInfos, info)
	if u.conflictIdx < len(u.conflictErrs) {
		err := u.conflictErrs[u.conflictIdx]
		u.conflictIdx++
		return ConflictCancel, err
	}
	if u.conflictIdx < len(u.conflicts) {
		c := u.conflicts[u.conflictIdx]
		u.conflictIdx++
		return c, nil
	}
	u.conflictIdx++
	return ConflictCancel, nil
}

func (u *fakeUI) Progress(p ProgressInfo) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.progress = append(u.progress, p)
}

func (u *fakeUI) ShowResult(ctx context.Context, r ResultInfo) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.results = append(u.results, r)
}

func (u *fakeUI) ShowError(ctx context.Context, e ErrorInfo) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.errors = append(u.errors, e)
}

func (u *fakeUI) lastResult() (ResultInfo, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.results) == 0 {
		return ResultInfo{}, false
	}
	return u.results[len(u.results)-1], true
}

func (u *fakeUI) lastError() (ErrorInfo, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.errors) == 0 {
		return ErrorInfo{}, false
	}
	return u.errors[len(u.errors)-1], true
}

// --- fake engine ---

type fakeEngine struct {
	mu sync.Mutex

	caps            archive.Capabilities
	capabilitiesErr error
	listing         archive.ArchiveListing
	inspectErrs     []error
	planErrs        []error
	runErrs         []error
	planWarnings    []archive.Warning
	planWarningsFor func(req archive.Request) []archive.Warning
	runResult       archive.RunResult

	plans      []archive.Request
	runs       []archive.OperationPlan
	inspects   []archive.ArchiveRef
	closed     bool
	planFormat archive.Format
	onInspect  func(ref archive.ArchiveRef)
	onPlan     func(req archive.Request)
	onRun      func(plan archive.OperationPlan)
}

func newFakeEngine() *fakeEngine {
	return &fakeEngine{
		caps: archive.Capabilities{
			SnapshotID:          "snap-test",
			Build:               archive.BuildInfo{UpstreamTag: ExpectedUpstreamTag, UpstreamCommit: ExpectedUpstreamCommit, Protocol: 1},
			Formats:             []archive.FormatCapability{{Format: archive.Format7z, Read: true}},
			SupportsSafeExtract: true,
		},
		listing:   archive.ArchiveListing{Format: archive.Format7z, Entries: []archive.Entry{{Path: "hello.txt", Size: 4, Method: archive.CodecLZMA2}}},
		runResult: archive.RunResult{Status: archive.RunCompleted, Files: 1, Bytes: 4, Artifacts: []string{"hello.txt"}},
	}
}

func (e *fakeEngine) Capabilities(ctx context.Context) (archive.Capabilities, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.capabilitiesErr != nil {
		return archive.Capabilities{}, e.capabilitiesErr
	}
	return e.caps, nil
}

func (e *fakeEngine) Inspect(ctx context.Context, source archive.ArchiveRef, opts archive.InspectOptions) (archive.ArchiveListing, error) {
	e.mu.Lock()
	e.inspects = append(e.inspects, source)
	on := e.onInspect
	var err error
	if len(e.inspectErrs) > 0 {
		err = e.inspectErrs[0]
		e.inspectErrs = e.inspectErrs[1:]
	}
	listing := e.listing
	e.mu.Unlock()
	if on != nil {
		on(source)
	}
	if err != nil {
		return archive.ArchiveListing{}, err
	}
	return listing, nil
}

func (e *fakeEngine) Plan(ctx context.Context, req archive.Request) (archive.OperationPlan, error) {
	e.mu.Lock()
	e.plans = append(e.plans, req)
	on := e.onPlan
	var err error
	if len(e.planErrs) > 0 {
		err = e.planErrs[0]
		e.planErrs = e.planErrs[1:]
	}
	fmt7z := archive.Format7z
	if e.planFormat != "" {
		fmt7z = e.planFormat
	}
	warnings := append([]archive.Warning(nil), e.planWarnings...)
	warnFn := e.planWarningsFor
	caps := e.caps
	e.mu.Unlock()
	if warnFn != nil {
		warnings = append([]archive.Warning(nil), warnFn(req)...)
	}
	if on != nil {
		on(req)
	}
	if err != nil {
		return archive.OperationPlan{}, err
	}
	plan := archive.OperationPlan{
		PlanID: "plan-test", SnapshotID: caps.SnapshotID, Build: caps.Build,
		Operation: archive.OperationExtract, Format: fmt7z,
		Source:    archive.Source{Archive: req.Archive, Fingerprint: "fp"},
		Target:    archive.Target{Root: req.TargetDir},
		Overwrite: req.Overwrite,
		Warnings:  warnings,
	}
	return plan, nil
}

func (e *fakeEngine) Run(ctx context.Context, plan archive.OperationPlan, opts archive.RunOptions) (archive.RunResult, error) {
	e.mu.Lock()
	e.runs = append(e.runs, plan)
	on := e.onRun
	var err error
	if len(e.runErrs) > 0 {
		err = e.runErrs[0]
		e.runErrs = e.runErrs[1:]
	}
	res := e.runResult
	e.mu.Unlock()
	if on != nil {
		on(plan)
	}
	if err != nil {
		return archive.RunResult{}, err
	}
	return res, nil
}

func (e *fakeEngine) Close() error {
	e.mu.Lock()
	e.closed = true
	e.mu.Unlock()
	return nil
}

func (e *fakeEngine) counts() (plans, runs, inspects int, closed bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.plans), len(e.runs), len(e.inspects), e.closed
}

func wrongPasswordErr() error {
	return &enginehost.Error{Code: enginehost.CodeWrongPassword, Stage: "inspect", Message: "the worker rejected the password", ExitCode: -1}
}

func conflictErr() error {
	return &enginehost.Error{Code: enginehost.CodeConflict, Stage: "commit", Message: "the target already exists; it was not overwritten", ExitCode: -1}
}

func newTestRunner(t *testing.T, sfx testSFX, ui *fakeUI, eng *fakeEngine, mutate func(*Options)) (Result, error, Options) {
	t.Helper()
	installTestPrivateSecurity(t)
	tempRoot := t.TempDir()
	opts := Options{
		SelfPath: sfx.Path,
		Embedded: sfx.Embedded,
		UI:       ui,
		TempRoot: tempRoot,
		Language: "en",
		OpenEngine: func(ctx context.Context, workerPath, moduleDir string) (Engine, error) {
			if workerPath == "" || moduleDir == "" {
				return nil, fmt.Errorf("empty engine paths")
			}
			return eng, nil
		},
	}
	if mutate != nil {
		mutate(&opts)
	}
	res, err := Run(context.Background(), opts)
	return res, err, opts
}

type fstestMapFile = fstest.MapFile
type fstestMapFS = fstest.MapFS

func cloneMapFS(in fstest.MapFS) fstest.MapFS {
	out := make(fstest.MapFS, len(in))
	for k, v := range in {
		out[k] = &fstest.MapFile{Data: append([]byte(nil), v.Data...)}
	}
	return out
}

func testFullEngineBuildJSON(arch sfxformat.Arch, resources []sfxformat.Resource) []byte {
	var base map[string]any
	if err := json.Unmarshal(testEngineBuildJSON(arch, resources), &base); err != nil {
		panic(err)
	}
	artifacts := map[string]any{}
	for _, r := range resources {
		artifacts["runtime/"+r.Name] = map[string]any{"sha256": r.SHA256, "bytes": r.Size}
	}
	base["source"] = map[string]any{
		"preparedTreeCommit": ExpectedUpstreamCommit, "fileCount": 4220,
		"patchOverallSha256": ExpectedPatchOverallSHA256, "mileMobilityCommit": ExpectedMileMobilityCommit,
	}
	base["patches"] = []map[string]any{{"file": "patches/0001.patch", "sha256": strings.Repeat("c", 64)}}
	base["artifacts"] = artifacts
	base["capabilities"] = map[string]any{
		"formats": []map[string]any{{"name": "7z", "extensions": []string{"7z"}, "canExtract": true}},
		"codecs":  []any{}, "hashers": []any{},
	}
	out, err := json.Marshal(base)
	if err != nil {
		panic(err)
	}
	return out
}

func archiveListing(f archive.Format, methods ...string) archive.ArchiveListing {
	l := archive.ArchiveListing{Format: f}
	for i, m := range methods {
		l.Entries = append(l.Entries, archive.Entry{Path: fmt.Sprintf("e%d", i), Method: archive.Codec(m)})
	}
	return l
}

func assertTempEmpty(t *testing.T, root string) {
	t.Helper()
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), TempPrefix) {
			t.Fatalf("temp directory left behind: %s", e.Name())
		}
	}
}
