//go:build windows

package safefs

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
)

func TestInheritedChildHelperWindows(t *testing.T) {
	mode := os.Getenv("SAFEFS_CHILD_MODE")
	if mode == "" {
		t.Skip("helper process for TestInheritedHandlesAcrossChildWindows")
	}
	if mode != "write" {
		t.Fatalf("unknown helper mode %q", mode)
	}
	rootID, err := ParseFileIdentity(os.Getenv("SAFEFS_ROOT_ID"))
	if err != nil {
		t.Fatalf("parse root identity: %v", err)
	}
	stageID, err := ParseFileIdentity(os.Getenv("SAFEFS_STAGE_ID"))
	if err != nil {
		t.Fatalf("parse stage identity: %v", err)
	}
	rh, err := strconv.ParseUint(os.Getenv("SAFEFS_ROOT_HANDLE"), 10, 64)
	if err != nil {
		t.Fatalf("parse root handle: %v", err)
	}
	sh, err := strconv.ParseUint(os.Getenv("SAFEFS_STAGE_HANDLE"), 10, 64)
	if err != nil {
		t.Fatalf("parse stage handle: %v", err)
	}
	childRoot, err := RootFromInheritedHandle(uintptr(rh), rootID)
	if err != nil {
		t.Fatalf("RootFromInheritedHandle: %v", err)
	}
	childStage, err := StageFromInheritedHandle(uintptr(sh), stageID)
	if err != nil {
		t.Fatalf("StageFromInheritedHandle: %v", err)
	}
	info, err := childRoot.Inspect(mustParsePath(t, "existing.txt"))
	if err != nil || info.Kind != OutputFile {
		t.Fatalf("child Inspect = %+v, %v", info, err)
	}
	f, err := childStage.OpenWrite(mustParsePath(t, "win-child.txt"))
	if err != nil {
		t.Fatalf("child OpenWrite: %v", err)
	}
	if _, err := f.Write([]byte("from-win-child")); err != nil {
		t.Fatalf("child Write: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("child Close: %v", err)
	}
	if err := childStage.Close(); err != nil {
		t.Fatalf("child stage Close: %v", err)
	}
	if err := childRoot.Close(); err != nil {
		t.Fatalf("child root Close: %v", err)
	}
	fmt.Println("WIN_CHILD_OK")
}

func TestInheritedHandlesAcrossChildWindows(t *testing.T) {
	root, dir := newRoot(t)
	if err := os.WriteFile(filepath.Join(dir, "existing.txt"), []byte("E"), 0o644); err != nil {
		t.Fatal(err)
	}
	stage := newStage(t, root)
	writeStaged(t, stage, "host.txt", "H")
	rootFile, err := root.InheritHandle()
	if err != nil {
		t.Fatal(err)
	}
	stageFile, err := stage.InheritHandle()
	if err != nil {
		t.Fatal(err)
	}
	rh := rootFile.Fd()
	sh := stageFile.Fd()
	cmd := exec.Command(os.Args[0], "-test.run=^TestInheritedChildHelperWindows$", "-test.v")
	cmd.Env = append(os.Environ(),
		"SAFEFS_CHILD_MODE=write",
		"SAFEFS_ROOT_ID="+root.Identity().String(),
		"SAFEFS_STAGE_ID="+stage.Identity().String(),
		fmt.Sprintf("SAFEFS_ROOT_HANDLE=%d", rh),
		fmt.Sprintf("SAFEFS_STAGE_HANDLE=%d", sh),
	)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		AdditionalInheritedHandles: []syscall.Handle{syscall.Handle(rh), syscall.Handle(sh)},
	}
	out, runErr := cmd.CombinedOutput()
	rootFile.Close()
	stageFile.Close()
	if runErr != nil {
		t.Fatalf("child helper failed: %v\n%s", runErr, out)
	}
	files := []OutputMappingFile{mapFile(t, "host.txt"), mapFile(t, "win-child.txt")}
	if _, err := root.Commit(stage, files); err != nil {
		t.Fatalf("Commit after child: %v", err)
	}
	if got := readHost(t, filepath.Join(dir, "win-child.txt")); got != "from-win-child" {
		t.Fatalf("win-child.txt = %q", got)
	}
	if _, err := root.Cleanup(stage); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
}
