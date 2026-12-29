//go:build windows

package main

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/egoist/mygo"
)

func TestWorkerExecutableAcceptsRegularWindowsFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "engine-worker.exe")
	if err := os.WriteFile(path, []byte("worker"), 0o666); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&0o111 != 0 {
		t.Skipf("test file unexpectedly has execute bits: %v", info.Mode())
	}
	if err := workerExecutable(path); err != nil {
		t.Fatalf("workerExecutable(%q) = %v; want nil for a regular Windows file", path, err)
	}
}

func TestWorkerExecutableRejectsDirectoryOnWindows(t *testing.T) {
	if err := workerExecutable(t.TempDir()); err == nil {
		t.Fatal("workerExecutable(directory) = nil; want error")
	}
}

func TestLocateWorkerAcceptsWindowsExeOverride(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "engine-worker.exe")
	if err := os.WriteFile(bin, []byte("worker"), 0o666); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MYGOZIP_WORKER_BIN", bin)
	t.Setenv("MYGOZIP_WORKER_DIR", "")
	gotBin, gotDir, err := locateWorker()
	if err != nil {
		t.Fatalf("locateWorker() error = %v; want the .exe override", err)
	}
	wantBin, err := filepath.Abs(bin)
	if err != nil {
		t.Fatal(err)
	}
	if gotBin != wantBin || gotDir != filepath.Dir(wantBin) {
		t.Fatalf("locateWorker() = (%q, %q); want (%q, %q)", gotBin, gotDir, wantBin, filepath.Dir(wantBin))
	}
}

func writeWindowsWorker(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("worker"), 0o666); err != nil {
		t.Fatal(err)
	}
}

func setWindowsResources(t *testing.T, resources string) {
	t.Helper()
	t.Setenv("MYGOZIP_WORKER_BIN", "")
	t.Setenv("MYGOZIP_WORKER_DIR", "")
	t.Cleanup(func() { mygo.App.SetPath(mygo.PathResources, "") })
	mygo.App.SetPath(mygo.PathResources, resources)
}

func TestLocateWorkerPrefersPackagedWindowsExe(t *testing.T) {
	resources := t.TempDir()
	platformDir := filepath.Join(resources, runtime.GOOS+"-"+runtime.GOARCH, "bin")
	wantBin := filepath.Join(platformDir, "engine-worker.exe")
	writeWindowsWorker(t, wantBin)
	writeWindowsWorker(t, filepath.Join(platformDir, "engine-worker"))
	writeWindowsWorker(t, filepath.Join(resources, "bin", "engine-worker.exe"))
	setWindowsResources(t, resources)
	gotBin, gotDir, err := locateWorker()
	if err != nil {
		t.Fatalf("locateWorker() error = %v; want packaged .exe", err)
	}
	if gotBin != wantBin || gotDir != platformDir {
		t.Fatalf("locateWorker() = (%q, %q); want (%q, %q)", gotBin, gotDir, wantBin, platformDir)
	}
}

func TestLocateWorkerPackagedWindowsExeFallbackToResourcesBin(t *testing.T) {
	resources := t.TempDir()
	wantBin := filepath.Join(resources, "bin", "engine-worker.exe")
	writeWindowsWorker(t, wantBin)
	setWindowsResources(t, resources)
	gotBin, gotDir, err := locateWorker()
	if err != nil {
		t.Fatalf("locateWorker() error = %v; want resources/bin .exe", err)
	}
	if gotBin != wantBin || gotDir != filepath.Dir(wantBin) {
		t.Fatalf("locateWorker() = (%q, %q); want (%q, %q)", gotBin, gotDir, wantBin, filepath.Dir(wantBin))
	}
}

func TestLocateWorkerKeepsExtensionlessFallbackOnWindows(t *testing.T) {
	resources := t.TempDir()
	platformDir := filepath.Join(resources, runtime.GOOS+"-"+runtime.GOARCH, "bin")
	wantBin := filepath.Join(platformDir, "engine-worker")
	writeWindowsWorker(t, wantBin)
	setWindowsResources(t, resources)
	gotBin, gotDir, err := locateWorker()
	if err != nil {
		t.Fatalf("locateWorker() error = %v; want the extensionless fallback", err)
	}
	if gotBin != wantBin || gotDir != platformDir {
		t.Fatalf("locateWorker() = (%q, %q); want (%q, %q)", gotBin, gotDir, wantBin, platformDir)
	}
}
