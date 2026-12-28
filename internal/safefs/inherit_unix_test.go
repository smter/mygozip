//go:build darwin || linux

package safefs

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestInheritedChildHelper(t *testing.T) {
	mode := os.Getenv("SAFEFS_CHILD_MODE")
	if mode == "" {
		t.Skip("helper process for TestInheritedHandlesAcrossChild")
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
	rootOS := os.NewFile(3, "root")
	stageOS := os.NewFile(4, "stage")
	childRoot, err := RootFromInheritedHandle(rootOS.Fd(), rootID)
	if err != nil {
		t.Fatalf("RootFromInheritedHandle: %v", err)
	}
	childStage, err := StageFromInheritedHandle(stageOS.Fd(), stageID)
	if err != nil {
		t.Fatalf("StageFromInheritedHandle: %v", err)
	}
	// Closing the inherited wrappers must not close the duplicates held by
	// Root and Stage.
	if err := rootOS.Close(); err != nil {
		t.Fatalf("close root wrapper: %v", err)
	}
	if err := stageOS.Close(); err != nil {
		t.Fatalf("close stage wrapper: %v", err)
	}
	info, err := childRoot.Inspect(mustParsePath(t, "existing.txt"))
	if err != nil || info.Kind != OutputFile {
		t.Fatalf("child Inspect = %+v, %v", info, err)
	}
	f, err := childStage.OpenWrite(mustParsePath(t, "child.txt"))
	if err != nil {
		t.Fatalf("child OpenWrite: %v", err)
	}
	if _, err := f.Write([]byte("from-child")); err != nil {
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
	fmt.Println("CHILD_OK")
}

func TestInheritedHandlesAcrossChild(t *testing.T) {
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
	cmd := exec.Command(os.Args[0], "-test.run=^TestInheritedChildHelper$", "-test.v")
	cmd.Env = append(os.Environ(),
		"SAFEFS_CHILD_MODE=write",
		"SAFEFS_ROOT_ID="+root.Identity().String(),
		"SAFEFS_STAGE_ID="+stage.Identity().String(),
	)
	cmd.ExtraFiles = []*os.File{rootFile, stageFile}
	out, runErr := cmd.CombinedOutput()
	rootFile.Close()
	stageFile.Close()
	if runErr != nil {
		t.Fatalf("child helper failed: %v\n%s", runErr, out)
	}
	files := []OutputMappingFile{mapFile(t, "host.txt"), mapFile(t, "child.txt")}
	if _, err := root.Commit(stage, files); err != nil {
		t.Fatalf("Commit after child: %v", err)
	}
	if got := readHost(t, filepath.Join(dir, "child.txt")); got != "from-child" {
		t.Fatalf("child.txt = %q", got)
	}
	if got := readHost(t, filepath.Join(dir, "existing.txt")); got != "E" {
		t.Fatalf("existing.txt = %q", got)
	}
	if _, err := root.Cleanup(stage); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, stage.name)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("staging remains: %v", err)
	}
}
