package hostcodes

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"mygozip/internal/archive"
	"mygozip/internal/enginehost"
)

// codecsHostCases covers every production-enabled NanaZip.Codecs handler. The
// fixture names are resolved under MYGOZIP_CODECS_FIXTURES. Canonical format
// IDs are the model identifiers expected from FormatForRuntimeName and from
// the live capability projection; read-only means Write must stay false and no
// native write format is claimed.
var codecsHostCases = []struct {
	runtimeName string
	format      archive.Format
	fixture     string
}{
	{".Electron Archive (asar)", archive.Format("asar"), "sample.asar"},
	{".NET Single File Application", archive.Format("dotnet"), "sample.bundle"},
	{"GGUF", archive.Format("gguf"), "sample.gguf"},
	{"Linear Executable (LE)", archive.Format("le"), "sample.le"},
	{"New Executable (NE)", archive.Format("ne"), "ne/hw.exe"},
	{"Package Resource Index (PRI)", archive.Format("pri"), "pri/WinUIEditor.pri"},
	{"ROMFS", archive.Format("romfs"), "sample.romfs"},
	{"SafeTensors", archive.Format("safetensors"), "sample.safetensors"},
	{"UFS", archive.Format("ufs"), "sample-ufs1.ufs"},
	{"WebAssembly (WASM)", archive.Format("wasm"), "sample.wasm"},
	{"Windows Registry Hive", archive.Format("registry"), "registry/windows_values.hive"},
	{"ZFS", archive.Format("zfs"), "zfs/zfs_dir.img"},
	{"ZealFS", archive.Format("zealfs"), "sample.zealfs"},
	{"exFAT", archive.Format("exfat"), "exfat.img"},
	{"littlefs", archive.Format("littlefs"), "sample.littlefs"},
}

func codecsHostEnv(t *testing.T) (worker, moduleDir, fixtures string) {
	t.Helper()
	worker = os.Getenv("MYGOZIP_WORKER_BIN")
	if worker == "" {
		t.Skip("MYGOZIP_WORKER_BIN is not set; this host test needs a built production engine-worker and the Codecs fixtures (see native/codecs-port/README.md)")
	}
	moduleDir = os.Getenv("MYGOZIP_MODULE_DIR")
	if moduleDir == "" {
		moduleDir = filepath.Dir(worker)
	}
	fixtures = os.Getenv("MYGOZIP_CODECS_FIXTURES")
	if fixtures == "" {
		t.Skip("MYGOZIP_CODECS_FIXTURES is not set; this host test needs the Codecs fixture directory and a built production engine-worker (see native/codecs-port/README.md)")
	}
	for _, p := range []string{worker, moduleDir, fixtures} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("missing host test input %s: %v", p, err)
		}
	}
	return worker, moduleDir, fixtures
}

// TestCodecsHostOpenCanonicalMetadataPlanTest opens the real production worker
// through the host engine, then checks for all 15 enabled names:
//   - archive.FormatForRuntimeName maps the runtime handler name to its canonical
//     model format;
//   - Engine.Capabilities projects that format as readable and never writable;
//   - Engine.Inspect opens real fixture bytes through the host path;
//   - Engine.Plan(OperationTest) and Engine.Run produce a host Test result.
func TestCodecsHostOpenCanonicalMetadataPlanTest(t *testing.T) {
	worker, moduleDir, fixtures := codecsHostEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 240*time.Second)
	defer cancel()
	e, err := enginehost.OpenEngine(ctx, enginehost.EngineOptions{
		WorkerPath: worker, ModuleDir: moduleDir,
		Gates: archive.StageGates{archive.GateRead: true},
	})
	if err != nil {
		t.Fatalf("OpenEngine: %v", err)
	}
	t.Cleanup(func() { _ = e.Close() })

	caps, err := e.Capabilities(ctx)
	if err != nil {
		t.Fatalf("Capabilities: %v", err)
	}
	if len(caps.Formats) != 82 {
		t.Fatalf("host capability formats = %d, want 82 (production 67 + 15)", len(caps.Formats))
	}
	if len(caps.Hashers) != 47 {
		t.Fatalf("host capability hashers = %d, want 47 unique names", len(caps.Hashers))
	}
	capByFormat := make(map[archive.Format]archive.FormatCapability, len(caps.Formats))
	for _, fc := range caps.Formats {
		capByFormat[fc.Format] = fc
	}

	for _, tc := range codecsHostCases {
		tc := tc
		t.Run(tc.runtimeName, func(t *testing.T) {
			gotFormat, ok := archive.FormatForRuntimeName(tc.runtimeName)
			if !ok {
				t.Fatalf("FormatForRuntimeName(%q) not ok; canonical alias missing", tc.runtimeName)
			}
			if gotFormat != tc.format {
				t.Fatalf("FormatForRuntimeName(%q) = %q, want %q", tc.runtimeName, gotFormat, tc.format)
			}
			fc, ok := capByFormat[tc.format]
			if !ok {
				t.Fatalf("canonical format %q missing from live capabilities", tc.format)
			}
			if !fc.Read {
				t.Fatalf("canonical format %q is not readable in live capabilities: %+v", tc.format, fc)
			}
			if fc.Write {
				t.Fatalf("read-only Codecs format %q must not be writable: %+v", tc.format, fc)
			}

			fixture := filepath.Join(fixtures, tc.fixture)
			ref := archive.ArchiveRef{Path: fixture}
			listing, err := e.Inspect(ctx, ref, archive.InspectOptions{})
			if err != nil {
				t.Fatalf("host Inspect(%s): %v", tc.fixture, err)
			}
			if listing.Format != tc.format {
				t.Fatalf("host Inspect(%s) format = %q, want %q", tc.fixture, listing.Format, tc.format)
			}

			plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationTest, Archive: &ref})
			if err != nil {
				t.Fatalf("host Plan(Test, %s): %v", tc.fixture, err)
			}
			if plan.Operation != archive.OperationTest {
				t.Fatalf("host plan operation = %q, want %q", plan.Operation, archive.OperationTest)
			}
			if plan.Format != tc.format {
				t.Fatalf("host plan format = %q, want %q", plan.Format, tc.format)
			}
			if plan.Source.Archive == nil || plan.Source.Archive.Path != fixture {
				t.Fatalf("host plan archive source = %+v, want %s", plan.Source.Archive, fixture)
			}
			res, err := e.Run(ctx, plan, archive.RunOptions{})
			if err != nil {
				t.Fatalf("host Run(Test, %s): %v", tc.fixture, err)
			}
			if res.Status != archive.RunCompleted {
				t.Fatalf("host Run(Test, %s) status = %q, want %q (failures=%v)", tc.fixture, res.Status, archive.RunCompleted, res.Failures)
			}
		})
	}
}
