package enginehost

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mygozip/internal/archive"
	"mygozip/internal/safefs"
)

// writeWorkerPaths returns the worker binary and module directory for staged
// write tests. It uses this unit's own runtime snapshot by default so it never
// touches the verifier snapshots of tasks 69/70.
func writeWorkerPaths(t *testing.T) (string, string) {
	t.Helper()
	bin := os.Getenv("MYGOZIP_WORKER_BIN")
	if bin == "" {
		bin = filepath.Join(repoRoot(t), "tmp", "host-safe-write-client", "runtime", "bin", "engine-worker")
	}
	abs, err := filepath.Abs(bin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(abs); err != nil {
		t.Skipf("write runtime not built at %s; run tmp/host-safe-write-client/run-tests.sh or set MYGOZIP_WORKER_BIN", abs)
	}
	return abs, filepath.Dir(abs)
}

func writeCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	t.Cleanup(cancel)
	return ctx
}

type writeEnv struct {
	worker    string
	moduleDir string
	target    string
	root      *safefs.Root
	stage     *safefs.Stage
}

func newWriteStageOnly(t *testing.T) (target string, root *safefs.Root, stage *safefs.Stage) {
	t.Helper()
	target = filepath.Join(t.TempDir(), "target")
	root, err := safefs.OpenRoot(target, safefs.RootOptions{Create: true})
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	stage, err = root.Stage()
	if err != nil {
		_ = root.Close()
		t.Fatalf("Stage: %v", err)
	}
	t.Cleanup(func() {
		_, _ = root.Cleanup(stage)
		_ = root.Close()
	})
	return target, root, stage
}

func newWriteEnv(t *testing.T) *writeEnv {
	t.Helper()
	worker, moduleDir := writeWorkerPaths(t)
	target, root, stage := newWriteStageOnly(t)
	return &writeEnv{worker: worker, moduleDir: moduleDir, target: target, root: root, stage: stage}
}

func (e *writeEnv) start(t *testing.T) *Client {
	t.Helper()
	c, err := StartWithStage(e.worker, e.moduleDir, e.stage)
	if err != nil {
		t.Fatalf("StartWithStage: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if _, err := c.Hello(writeCtx(t)); err != nil {
		t.Fatalf("Hello: %v", err)
	}
	return c
}

func writeOracleTry(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(oracle7zz(t), args...)
	if dir != "" {
		cmd.Dir = dir
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func writeOracleExtract(t *testing.T, archive, outDir, password string) {
	t.Helper()
	args := []string{"x", "-y", "-o" + outDir}
	if password != "" {
		args = append(args, "-p"+password)
	}
	args = append(args, archive)
	runOracle(t, "", args...)
}

func writeOracleListing(t *testing.T, archive, password string) string {
	t.Helper()
	args := []string{"l", "-slt"}
	if password != "" {
		args = append(args, "-p"+password)
	}
	args = append(args, archive)
	return runOracleCapture(t, "", args...)
}

func runOracleCapture(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command(oracle7zz(t), args...)
	if dir != "" {
		cmd.Dir = dir
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("oracle %v failed: %v\n%s", args, err, out)
	}
	return string(out)
}

type writeTreeEntry struct {
	Kind   string
	SHA256 string
	Target string
}

func writeSnapshot(t *testing.T, root string) map[string]writeTreeEntry {
	t.Helper()
	out := map[string]writeTreeEntry{}
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return rerr
		}
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		info, ierr := os.Lstat(p)
		if ierr != nil {
			return ierr
		}
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			target, lerr := os.Readlink(p)
			if lerr != nil {
				return lerr
			}
			out[rel] = writeTreeEntry{Kind: "symlink", Target: target}
		case info.IsDir():
			out[rel] = writeTreeEntry{Kind: "dir"}
		case info.Mode().IsRegular():
			data, rerr := os.ReadFile(p)
			if rerr != nil {
				return rerr
			}
			sum := sha256.Sum256(data)
			out[rel] = writeTreeEntry{Kind: "file", SHA256: hex.EncodeToString(sum[:])}
		default:
			out[rel] = writeTreeEntry{Kind: "other"}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot %s: %v", root, err)
	}
	return out
}

func writeAssertTrees(t *testing.T, label string, want, got map[string]writeTreeEntry) {
	t.Helper()
	var problems []string
	for rel, w := range want {
		g, ok := got[rel]
		if !ok {
			problems = append(problems, "missing "+rel+" ("+w.Kind+")")
		} else if g != w {
			problems = append(problems, fmt.Sprintf("%s: want %+v got %+v", rel, w, g))
		}
	}
	for rel, g := range got {
		if _, ok := want[rel]; !ok {
			problems = append(problems, "extra "+rel+" ("+g.Kind+")")
		}
	}
	sort.Strings(problems)
	if len(problems) > 0 {
		t.Fatalf("%s tree mismatch:\n%s", label, strings.Join(problems, "\n"))
	}
}

func writeRel(t *testing.T, raw string) safefs.RelativePath {
	t.Helper()
	rel, err := safefs.ParseRelativePath(raw)
	if err != nil {
		t.Fatalf("ParseRelativePath(%q): %v", raw, err)
	}
	return rel
}

func writeExplicitLevel(t *testing.T, level archive.CompressionLevel) archive.LevelSelection {
	t.Helper()
	selection, err := archive.ExplicitLevel(level)
	if err != nil {
		t.Fatalf("ExplicitLevel(%d): %v", level, err)
	}
	return selection
}

func writeResolve(t *testing.T, choice archive.Choice) archive.ResolvedSelection {
	t.Helper()
	sel, err := archive.DefaultCatalog().Resolve(choice)
	if err != nil {
		t.Fatalf("catalog Resolve(%+v): %v", choice, err)
	}
	return sel
}

func writeCreateInput(t *testing.T) (parent, inDir string) {
	t.Helper()
	parent, inDir = writeSampleTree(t)
	if err := os.MkdirAll(filepath.Join(inDir, "empty_dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	return parent, inDir
}

func TestRealCreateToStageOracle(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged write output is only implemented on macOS")
	}
	_, inDir := writeCreateInput(t)
	inSnap := writeSnapshot(t, inDir)

	const (
		pw7z  = `7z-密碼-🔐-Q"uote\Back`
		pwZip = `Zip-"Quo\te"-5!`
	)
	plainCheck := func(t *testing.T, archivePath, password string) {
		t.Helper()
		writeOracleTry(t, "", "t", archivePath)
	}
	encryptedCheck := func(marker string) func(*testing.T, string, string) {
		return func(t *testing.T, archivePath, password string) {
			t.Helper()
			if _, err := writeOracleTry(t, "", "t", archivePath); err == nil {
				t.Fatalf("oracle tested %s without a password", archivePath)
			}
			if _, err := writeOracleTry(t, "", "t", "-p"+password, archivePath); err != nil {
				t.Fatalf("oracle test with password: %v", err)
			}
			listing := writeOracleListing(t, archivePath, password)
			if !strings.Contains(listing, marker) {
				t.Fatalf("oracle listing for %s lacks %q:\n%s", archivePath, marker, listing)
			}
		}
	}
	headerCheck := func(t *testing.T, archivePath, password string) {
		t.Helper()
		if _, err := writeOracleTry(t, "", "l", archivePath); err == nil {
			t.Fatalf("oracle listed a header-encrypted 7z without a password")
		}
		encryptedCheck("Encrypted = +")(t, archivePath, password)
		if listing := writeOracleListing(t, archivePath, password); !strings.Contains(listing, "LZMA2") {
			t.Fatalf("7z header listing lacks LZMA2:\n%s", listing)
		}
	}
	cases := []struct {
		name     string
		rel      string
		choice   archive.Choice
		password string
		check    func(*testing.T, string, string)
	}{
		{
			name:   "7z-maximum-x7",
			rel:    "created.7z",
			choice: archive.Choice{Format: archive.Format7z, Level: writeExplicitLevel(t, 7)},
			check:  plainCheck,
		},
		{
			name: "7z-header-aes-x7",
			rel:  "enc/header.7z",
			choice: archive.Choice{
				Format:     archive.Format7z,
				Level:      writeExplicitLevel(t, 7),
				Encryption: archive.Encryption{Mode: archive.EncryptionAES256, EncryptHeaders: true},
			},
			password: pw7z,
			check:    headerCheck,
		},
		{
			name: "zip-aes256-x5",
			rel:  "enc/aes.zip",
			choice: archive.Choice{
				Format:     archive.FormatZip,
				Level:      writeExplicitLevel(t, 5),
				Encryption: archive.Encryption{Mode: archive.EncryptionAES256},
			},
			password: pwZip,
			check:    encryptedCheck("AES-256"),
		},
		{
			name: "zip-zipcrypto-x5",
			rel:  "enc/zc.zip",
			choice: archive.Choice{
				Format:     archive.FormatZip,
				Level:      writeExplicitLevel(t, 5),
				Encryption: archive.Encryption{Mode: archive.EncryptionZipCrypto},
			},
			password: pwZip,
			check:    encryptedCheck("ZipCrypto"),
		},
		{
			name:   "zip-plain-x5",
			rel:    "plain.zip",
			choice: archive.Choice{Format: archive.FormatZip, Level: writeExplicitLevel(t, 5)},
			check:  plainCheck,
		},
		{
			name:   "tar-plain",
			rel:    "plain.tar",
			choice: archive.Choice{Format: archive.FormatTar},
			check:  plainCheck,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sel := writeResolve(t, tc.choice)
			if len(sel.Properties) == 0 && tc.choice.Format != archive.FormatTar {
				t.Fatalf("catalog resolved no properties for %s", tc.name)
			}
			e := newWriteEnv(t)
			c := e.start(t)
			ctx := writeCtx(t)
			var prompts atomic.Int32
			if tc.password != "" {
				ctx = WithPrompter(ctx, promptFunc(func(_ context.Context, _ Prompt) (Secret, error) {
					prompts.Add(1)
					return NewSecret([]byte(tc.password)), nil
				}))
			}
			var progress atomic.Int32
			res, err := c.CreateToStage(ctx, CreateToStageInput{
				StageIdentifier: e.stage.Identity(),
				OutputName:      tc.rel,
				Format:          tc.choice.Format,
				InputPaths:      []string{inDir},
				Properties:      sel.Properties,
				NeedsPwd:        tc.password != "",
			}, func(Progress) { progress.Add(1) })
			if err != nil {
				t.Fatalf("CreateToStage: %v (result %+v)", err, res)
			}
			if res.Outcome != StageOutcomeSuccess || res.Receipt == nil {
				t.Fatalf("CreateToStage result = %+v, want success receipt", res)
			}
			if res.Stats != (StageStats{}) {
				t.Fatalf("success stats = %+v", res.Stats)
			}
			receipt := res.Receipt
			if receipt.Operation != "createToStage" || receipt.StagedArchive != tc.rel ||
				receipt.StageIdentity != e.stage.Identity() || receipt.Counts.Failures != 0 ||
				receipt.Counts.Files == 0 {
				t.Fatalf("receipt = %+v", receipt)
			}
			if progress.Load() == 0 {
				t.Fatalf("no progress observed")
			}
			if tc.password != "" {
				if prompts.Load() != 1 {
					t.Fatalf("prompts = %d, want 1", prompts.Load())
				}
				if strings.Contains(c.stderr.Text(), tc.password) {
					t.Fatalf("password leaked into stderr")
				}
			} else if prompts.Load() != 0 {
				t.Fatalf("plain create prompted %d times", prompts.Load())
			}
			targetArchive := filepath.Join(e.target, filepath.FromSlash(tc.rel))
			if _, err := os.Lstat(targetArchive); !os.IsNotExist(err) {
				t.Fatalf("staged archive visible before Commit: %v", err)
			}
			rel := writeRel(t, tc.rel)
			cr, err := e.root.Commit(e.stage, []safefs.OutputMappingFile{{
				Path: rel, Kind: safefs.OutputFile, Overwrite: safefs.NoOverwrite(),
			}})
			if err != nil {
				t.Fatalf("Commit: %v", err)
			}
			if cr.Files != 1 {
				t.Fatalf("Commit result = %+v", cr)
			}
			tc.check(t, targetArchive, tc.password)
			oracleOut := filepath.Join(t.TempDir(), "oracle-out")
			writeOracleExtract(t, targetArchive, oracleOut, tc.password)
			writeAssertTrees(t, tc.name, inSnap, writeSnapshot(t, filepath.Join(oracleOut, "in")))
			if _, err := e.root.Cleanup(e.stage); err != nil {
				t.Fatalf("Cleanup: %v", err)
			}
			entries, err := os.ReadDir(e.target)
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range entries {
				if strings.HasPrefix(entry.Name(), ".mygozip-staging-") {
					t.Fatalf("staging left behind after Cleanup: %s", entry.Name())
				}
			}
		})
	}
}

type writeExtractCase struct {
	name     string
	archive  string
	password string
	symlinks bool
}

func writeExtractFixtures(t *testing.T) (inDir string, cases []writeExtractCase) {
	t.Helper()
	sample := t.TempDir()
	inDir = filepath.Join(sample, "in")
	write := func(rel string, data []byte) {
		p := filepath.Join(inDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("hello.txt", []byte("hello independent extraction\n"))
	write("empty.txt", nil)
	write("nested/deep.txt", []byte("nested deep file\n"))
	write("nested/deeper/blob.bin", deterministicBytes("write-nested-blob", 4096))
	write("blob.bin", deterministicBytes("write-top-blob", 32768))
	write("中文-😀-café.txt", []byte("UTF-8 filename content\n"))
	if err := os.MkdirAll(filepath.Join(inDir, "empty_dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	o := func(name string, args ...string) string {
		full := append([]string{"a", "-bso0"}, args...)
		full = append(full, filepath.Join(sample, name), "in")
		runOracle(t, sample, full...)
		return filepath.Join(sample, name)
	}
	const pw7z = `7z-密碼-🔐-Q"uote\Back`
	const pwZip = `Zip-"Quo\te"-5!`
	cases = []writeExtractCase{
		{name: "7z-x7", archive: o("plain.7z", "-m0=LZMA2", "-mx=7")},
		{name: "zip-x5", archive: o("plain.zip", "-tzip", "-mx=5")},
		{name: "tar", archive: o("plain.tar", "-ttar")},
		{name: "7z-header-aes-x7", archive: o("header.7z", "-m0=LZMA2", "-mx=7", "-p"+pw7z, "-mhe=on"), password: pw7z},
		{name: "zip-aes256-x5", archive: o("aes.zip", "-tzip", "-mem=AES256", "-mx=5", "-p"+pwZip), password: pwZip},
		{name: "zip-zipcrypto-x5", archive: o("zc.zip", "-tzip", "-mem=ZipCrypto", "-mx=5", "-p"+pwZip), password: pwZip},
	}
	symRoot := t.TempDir()
	symIn := filepath.Join(symRoot, "in")
	if err := os.MkdirAll(symIn, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(symIn, "hello.txt"), []byte("linked content\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, link := range [][2]string{{"link.txt", "hello.txt"}, {"a", "b"}, {"b", "hello.txt"}} {
		if err := os.Symlink(link[1], filepath.Join(symIn, link[0])); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}
	chain := filepath.Join(symRoot, "chain.tar")
	runOracle(t, symRoot, "a", "-bso0", "-ttar", "-snl", chain, "in")
	cases = append(cases, writeExtractCase{name: "tar-planned-link-chain", archive: chain, symlinks: true})
	return inDir, cases
}

func writeApprovedFromItems(t *testing.T, items []IndexedItem) ([]ApprovedEntry, []safefs.OutputMappingFile) {
	t.Helper()
	entries := make([]ApprovedEntry, 0, len(items))
	mapping := make([]safefs.OutputMappingFile, 0, len(items))
	for _, it := range items {
		rel, err := safefs.ParseRelativePath(it.Entry.Path)
		if err != nil {
			t.Fatalf("archive entry %q is not a safe mapping path: %v", it.Entry.Path, err)
		}
		kind := safefs.OutputFile
		if it.Entry.Directory {
			kind = safefs.OutputDir
		} else if it.Entry.LinkTarget != "" {
			kind = safefs.OutputSymlink
		}
		entries = append(entries, ApprovedEntry{Index: it.Index, Path: rel, Kind: kind, LinkTarget: it.Entry.LinkTarget})
		mapping = append(mapping, safefs.OutputMappingFile{
			Path: rel, Kind: kind, LinkTarget: it.Entry.LinkTarget, Overwrite: safefs.NoOverwrite(),
		})
	}
	return entries, mapping
}

func writeExpectedExtractCounts(entries []ApprovedEntry) (files, folders, symlinks int) {
	for _, e := range entries {
		switch e.Kind {
		case safefs.OutputDir:
			folders++
		case safefs.OutputSymlink:
			symlinks++
		default:
			files++
		}
	}
	return
}

func TestRealExtractApprovedOracle(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged write output is only implemented on macOS")
	}
	_, cases := writeExtractFixtures(t)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newWriteEnv(t)
			c := e.start(t)
			ctx := writeCtx(t)
			var prompts atomic.Int32
			if tc.password != "" {
				ctx = WithPrompter(ctx, promptFunc(func(_ context.Context, _ Prompt) (Secret, error) {
					prompts.Add(1)
					return NewSecret([]byte(tc.password)), nil
				}))
			}
			src, err := NewFileSource(tc.archive)
			if err != nil {
				t.Fatalf("NewFileSource: %v", err)
			}
			listing, err := c.InspectIndexed(ctx, src, "")
			if err != nil {
				t.Fatalf("InspectIndexed: %v", err)
			}
			entries, mapping := writeApprovedFromItems(t, listing.Items)
			expectedFiles, expectedFolders, expectedSymlinks := writeExpectedExtractCounts(entries)
			if tc.symlinks {
				for i, j := 0, len(mapping)-1; i < j; i, j = i+1, j-1 {
					mapping[i], mapping[j] = mapping[j], mapping[i]
				}
			}
			var progress atomic.Int32
			res, err := c.ExtractApproved(ctx, ExtractApprovedInput{
				Source: src, StageIdentifier: e.stage.Identity(), Map: entries,
			}, func(Progress) { progress.Add(1) })
			if err != nil {
				t.Fatalf("ExtractApproved: %v (result %+v)", err, res)
			}
			if res.Outcome != StageOutcomeSuccess || res.Receipt == nil {
				t.Fatalf("ExtractApproved result = %+v, want success receipt", res)
			}
			if res.Stats != (StageStats{}) {
				t.Fatalf("success stats = %+v", res.Stats)
			}
			receipt := res.Receipt
			if receipt.Operation != "extractApproved" || receipt.StageIdentity != e.stage.Identity() ||
				receipt.ApprovedItems != len(entries) || receipt.ApprovedFiles != expectedFiles ||
				receipt.ApprovedFolders != expectedFolders || receipt.ApprovedSymlinks != expectedSymlinks ||
				receipt.Counts.Files != expectedFiles+expectedSymlinks || receipt.Counts.Folders != expectedFolders ||
				receipt.Counts.Failures != 0 || receipt.StagedArchive != "" {
				t.Fatalf("receipt = %+v", receipt)
			}
			if progress.Load() == 0 {
				t.Fatalf("no progress observed")
			}
			if tc.password != "" {
				if prompts.Load() == 0 {
					t.Fatalf("encrypted extraction produced no prompt")
				}
				if _, err := writeOracleTry(t, "", "t", tc.archive); err == nil {
					t.Fatalf("oracle tested encrypted archive without password")
				}
				if strings.Contains(c.stderr.Text(), tc.password) {
					t.Fatalf("password leaked into stderr")
				}
			} else if prompts.Load() != 0 {
				t.Fatalf("plain extraction prompted %d times", prompts.Load())
			}
			for _, m := range mapping {
				if _, err := os.Lstat(filepath.Join(e.target, filepath.FromSlash(m.Path.String()))); !os.IsNotExist(err) {
					t.Fatalf("mapped path %s visible before Commit: %v", m.Path, err)
				}
			}
			cr, err := e.root.Commit(e.stage, mapping)
			if err != nil {
				t.Fatalf("Commit: %v", err)
			}
			if cr.Links != expectedSymlinks {
				t.Fatalf("Commit links = %d, want %d (%+v)", cr.Links, expectedSymlinks, cr)
			}
			oracleOut := filepath.Join(t.TempDir(), "oracle-out")
			writeOracleExtract(t, tc.archive, oracleOut, tc.password)
			writeAssertTrees(t, tc.name, writeSnapshot(t, filepath.Join(oracleOut, "in")), writeSnapshot(t, filepath.Join(e.target, "in")))
			if _, err := e.root.Cleanup(e.stage); err != nil {
				t.Fatalf("Cleanup: %v", err)
			}
		})
	}
}

func TestExtractApprovedNoPrompterCancelAndRetry(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged write output is only implemented on macOS")
	}
	_, cases := writeExtractFixtures(t)
	var enc writeExtractCase
	for _, tc := range cases {
		if tc.name == "7z-header-aes-x7" {
			enc = tc
		}
	}
	if enc.archive == "" {
		t.Fatal("header-encrypted fixture missing")
	}
	e := newWriteEnv(t)
	c := e.start(t)
	ctx := WithPrompter(writeCtx(t), promptFunc(func(_ context.Context, _ Prompt) (Secret, error) {
		return NewSecret([]byte(enc.password)), nil
	}))
	src, err := NewFileSource(enc.archive)
	if err != nil {
		t.Fatal(err)
	}
	listing, err := c.InspectIndexed(ctx, src, "")
	if err != nil {
		t.Fatalf("InspectIndexed with prompter: %v", err)
	}
	entries, _ := writeApprovedFromItems(t, listing.Items)
	input := ExtractApprovedInput{Source: src, StageIdentifier: e.stage.Identity(), Map: entries}
	res, err := c.ExtractApproved(writeCtx(t), input, nil)
	if err == nil {
		t.Fatalf("ExtractApproved without a prompter succeeded: %+v", res)
	}
	requireCode(t, err, CodePasswordRequired)
	if res.Outcome != StageOutcomePartialFailure || res.Receipt != nil || !res.Stats.NoArtifact ||
		!res.Stats.Failure || res.Stats.Code != CodePasswordRequired || res.Stats.MissingItems != len(entries) {
		t.Fatalf("no-prompter result = %+v, err = %v", res, err)
	}
	if _, err := os.Lstat(filepath.Join(e.target, "in")); !os.IsNotExist(err) {
		t.Fatalf("target content created without password: %v", err)
	}
	if _, err := c.CapabilitiesRaw(writeCtx(t)); err != nil {
		t.Fatalf("worker unusable after prompt abort: %v", err)
	}
	ctx = WithPrompter(writeCtx(t), promptFunc(func(_ context.Context, _ Prompt) (Secret, error) {
		return NewSecret([]byte(enc.password)), nil
	}))
	res, err = c.ExtractApproved(ctx, input, nil)
	if err != nil || res.Outcome != StageOutcomeSuccess || res.Receipt == nil {
		t.Fatalf("retry after prompt abort: res=%+v err=%v", res, err)
	}
	if _, err := os.Lstat(filepath.Join(e.target, "in")); !os.IsNotExist(err) {
		t.Fatalf("target content created before Commit: %v", err)
	}
}

func writeAssertNoEntry(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("%s exists or can't be checked: %v", path, err)
	}
}

func writeAssertTargetEmpty(t *testing.T, target string) {
	t.Helper()
	entries, err := os.ReadDir(target)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		t.Fatalf("target entry remains: %s", entry.Name())
	}
}

func writeBigTree(t *testing.T, size int) (root, inDir string) {
	t.Helper()
	root = t.TempDir()
	inDir = filepath.Join(root, "in")
	if err := os.MkdirAll(inDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inDir, "hello.txt"), []byte("big tree marker\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	pattern := []byte("mygozip write cancel pattern 0123456789\n")
	block := make([]byte, 1<<20)
	for i := 0; i < len(block); i += len(pattern) {
		copy(block[i:], pattern)
	}
	f, err := os.Create(filepath.Join(inDir, "big.bin"))
	if err != nil {
		t.Fatal(err)
	}
	for written := 0; written < size; written += len(block) {
		n := len(block)
		if size-written < n {
			n = size - written
		}
		if _, err := f.Write(block[:n]); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return root, inDir
}

func TestExtractApprovedRejectsWrongStageAndMap(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged write output is only implemented on macOS")
	}
	root, inDir := writeSampleTree(t)
	archivePath := makeOracleArchive(t, root, "plain.7z", "a", "-bso0", "-m0=LZMA2", "-mx=7")

	t.Run("wrong stage identifier", func(t *testing.T) {
		e := newWriteEnv(t)
		c := e.start(t)
		src, err := NewFileSource(archivePath)
		if err != nil {
			t.Fatal(err)
		}
		listing, err := c.InspectIndexed(writeCtx(t), src, "")
		if err != nil {
			t.Fatal(err)
		}
		entries, _ := writeApprovedFromItems(t, listing.Items)
		badID := e.stage.Identity()
		badID.ID[0] ^= 0xff
		res, err := c.ExtractApproved(writeCtx(t), ExtractApprovedInput{Source: src, StageIdentifier: badID, Map: entries}, nil)
		requireCode(t, err, CodeInvalidRequest)
		if res.Outcome != StageOutcomePartialFailure || res.Receipt != nil || !res.Stats.NoArtifact ||
			!res.Stats.Failure || res.Stats.MapMismatch || res.Stats.MissingItems != len(entries) {
			t.Fatalf("wrong stage result = %+v", res)
		}
		writeAssertNoEntry(t, filepath.Join(e.target, "in"))
		if _, err := c.CapabilitiesRaw(writeCtx(t)); err != nil {
			t.Fatalf("worker unusable after preflight rejection: %v", err)
		}
	})

	t.Run("worker rejects malformed map", func(t *testing.T) {
		e := newWriteEnv(t)
		c := e.start(t)
		src, err := NewFileSource(archivePath)
		if err != nil {
			t.Fatal(err)
		}
		bad := []ApprovedEntry{{Index: 0, Kind: safefs.OutputFile}}
		res, err := c.ExtractApproved(writeCtx(t), ExtractApprovedInput{Source: src, StageIdentifier: e.stage.Identity(), Map: bad}, nil)
		requireCode(t, err, CodeInvalidApprovedMap)
		if res.Outcome != StageOutcomePartialFailure || res.Receipt != nil || !res.Stats.NoArtifact ||
			!res.Stats.Failure || !res.Stats.MapMismatch || res.Stats.MissingItems != len(bad) ||
			res.Stats.Code != CodeInvalidApprovedMap {
			t.Fatalf("malformed map result = %+v", res)
		}
		writeAssertNoEntry(t, filepath.Join(e.target, "in"))
		if _, err := c.CapabilitiesRaw(writeCtx(t)); err != nil {
			t.Fatalf("worker unusable after map rejection: %v", err)
		}
		listing, err := c.InspectIndexed(writeCtx(t), src, "")
		if err != nil {
			t.Fatal(err)
		}
		entries, mapping := writeApprovedFromItems(t, listing.Items)
		res, err = c.ExtractApproved(writeCtx(t), ExtractApprovedInput{Source: src, StageIdentifier: e.stage.Identity(), Map: entries}, nil)
		if err != nil || res.Outcome != StageOutcomeSuccess || res.Receipt == nil {
			t.Fatalf("retry after map rejection: res=%+v err=%v", res, err)
		}
		writeAssertNoEntry(t, filepath.Join(e.target, "in"))
		if _, err := e.root.Commit(e.stage, mapping); err != nil {
			t.Fatalf("Commit: %v", err)
		}
	})

	t.Run("bad inherited handle", func(t *testing.T) {
		e := newWriteEnv(t)
		notStage, err := os.CreateTemp(t.TempDir(), "not-a-stage")
		if err != nil {
			t.Fatal(err)
		}
		defer notStage.Close()
		inherit, err := newStageInheritFromFile(notStage, e.stage.Identity())
		if err != nil {
			t.Fatal(err)
		}
		c, err := startWorker(e.worker, e.moduleDir, inherit)
		if err != nil {
			t.Fatalf("startWorker: %v", err)
		}
		t.Cleanup(func() { _ = c.Close() })
		if _, err := c.Hello(writeCtx(t)); err != nil {
			t.Fatalf("Hello: %v", err)
		}
		src, err := NewFileSource(archivePath)
		if err != nil {
			t.Fatal(err)
		}
		listing, err := c.InspectIndexed(writeCtx(t), src, "")
		if err != nil {
			t.Fatalf("InspectIndexed: %v", err)
		}
		entries, _ := writeApprovedFromItems(t, listing.Items)
		res, err := c.ExtractApproved(writeCtx(t), ExtractApprovedInput{Source: src, StageIdentifier: e.stage.Identity(), Map: entries}, nil)
		requireCode(t, err, CodeStageUnavailable)
		if res.Outcome != StageOutcomePartialFailure || res.Receipt != nil || !res.Stats.NoArtifact ||
			!res.Stats.Failure || res.Stats.MapMismatch || res.Stats.MissingItems != len(entries) ||
			res.Stats.Code != CodeStageUnavailable {
			t.Fatalf("bad handle result = %+v", res)
		}
		writeAssertNoEntry(t, filepath.Join(e.target, "in"))
		if _, err := c.CapabilitiesRaw(writeCtx(t)); err != nil {
			t.Fatalf("worker unusable after stage rejection: %v", err)
		}
		if _, err := notStage.Stat(); err != nil {
			t.Fatalf("caller handle was closed by inheritance: %v", err)
		}
	})

	t.Run("wrong identity on inherited real stage", func(t *testing.T) {
		e := newWriteEnv(t)
		other := newWriteEnv(t)
		inheritFile, err := e.stage.InheritHandle()
		if err != nil {
			t.Fatal(err)
		}
		inherit, err := newStageInheritFromFile(inheritFile, other.stage.Identity())
		if err != nil {
			_ = inheritFile.Close()
			t.Fatal(err)
		}
		c, err := startWorker(e.worker, e.moduleDir, inherit)
		_ = inheritFile.Close()
		if err != nil {
			t.Fatalf("startWorker: %v", err)
		}
		t.Cleanup(func() { _ = c.Close() })
		if _, err := c.Hello(writeCtx(t)); err != nil {
			t.Fatalf("Hello: %v", err)
		}
		src, err := NewFileSource(archivePath)
		if err != nil {
			t.Fatal(err)
		}
		listing, err := c.InspectIndexed(writeCtx(t), src, "")
		if err != nil {
			t.Fatalf("InspectIndexed: %v", err)
		}
		entries, _ := writeApprovedFromItems(t, listing.Items)
		res, err := c.ExtractApproved(writeCtx(t), ExtractApprovedInput{Source: src, StageIdentifier: other.stage.Identity(), Map: entries}, nil)
		requireCode(t, err, CodeStageUnavailable)
		if res.Outcome != StageOutcomePartialFailure || res.Receipt != nil || !res.Stats.NoArtifact ||
			!res.Stats.Failure || res.Stats.MissingItems != len(entries) {
			t.Fatalf("wrong identity result = %+v", res)
		}
		writeAssertNoEntry(t, filepath.Join(e.target, "in"))
		if _, err := c.CapabilitiesRaw(writeCtx(t)); err != nil {
			t.Fatalf("worker unusable after identity rejection: %v", err)
		}
	})
	_ = inDir
}

func TestCreateToStageRejectsWrongInputs(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged write output is only implemented on macOS")
	}
	_, inDir := writeCreateInput(t)
	sel := writeResolve(t, archive.Choice{Format: archive.Format7z, Level: writeExplicitLevel(t, 7)})

	t.Run("wrong stage identifier", func(t *testing.T) {
		e := newWriteEnv(t)
		c := e.start(t)
		badID := e.stage.Identity()
		badID.ID[0] ^= 0xff
		res, err := c.CreateToStage(writeCtx(t), CreateToStageInput{
			StageIdentifier: badID, OutputName: "x.7z", Format: archive.Format7z,
			InputPaths: []string{inDir}, Properties: sel.Properties,
		}, nil)
		requireCode(t, err, CodeInvalidRequest)
		if res.Outcome != StageOutcomePartialFailure || res.Receipt != nil || !res.Stats.NoArtifact || !res.Stats.Failure {
			t.Fatalf("wrong stage result = %+v", res)
		}
		writeAssertNoEntry(t, filepath.Join(e.target, "x.7z"))
	})

	t.Run("unsupported format", func(t *testing.T) {
		e := newWriteEnv(t)
		c := e.start(t)
		res, err := c.CreateToStage(writeCtx(t), CreateToStageInput{
			StageIdentifier: e.stage.Identity(), OutputName: "x.cab", Format: archive.Format("cab"),
			InputPaths: []string{inDir},
		}, nil)
		requireCode(t, err, CodeUnsupported)
		if res.Outcome != StageOutcomePartialFailure || res.Receipt != nil || !res.Stats.NoArtifact ||
			!res.Stats.Failure || len(res.ItemFailures) != 0 {
			t.Fatalf("unsupported format result = %+v", res)
		}
	})

	t.Run("worker rejects unsafe output name", func(t *testing.T) {
		e := newWriteEnv(t)
		c := e.start(t)
		res, err := c.CreateToStage(writeCtx(t), CreateToStageInput{
			StageIdentifier: e.stage.Identity(), OutputName: "../escape.7z", Format: archive.Format7z,
			InputPaths: []string{inDir}, Properties: sel.Properties,
		}, nil)
		requireCode(t, err, CodeInvalidRequest)
		if res.Outcome != StageOutcomePartialFailure || res.Receipt != nil || !res.Stats.NoArtifact || !res.Stats.Failure {
			t.Fatalf("unsafe name result = %+v", res)
		}
		writeAssertNoEntry(t, filepath.Join(e.target, "escape.7z"))
		if _, err := c.CapabilitiesRaw(writeCtx(t)); err != nil {
			t.Fatalf("worker unusable after unsafe name rejection: %v", err)
		}
	})

	t.Run("no prompter cancels encrypted create and same stage retries", func(t *testing.T) {
		encSel := writeResolve(t, archive.Choice{
			Format:     archive.Format7z,
			Level:      writeExplicitLevel(t, 7),
			Encryption: archive.Encryption{Mode: archive.EncryptionAES256, EncryptHeaders: true},
		})
		const password = `create-密碼-🔐-Q"uote\Back`
		e := newWriteEnv(t)
		c := e.start(t)
		input := CreateToStageInput{
			StageIdentifier: e.stage.Identity(), OutputName: "enc.7z", Format: archive.Format7z,
			InputPaths: []string{inDir}, Properties: encSel.Properties, NeedsPwd: true,
		}
		res, err := c.CreateToStage(writeCtx(t), input, nil)
		if err == nil {
			t.Fatalf("encrypted create succeeded without a prompter: %+v", res)
		}
		requireCode(t, err, CodePasswordRequired)
		if res.Outcome != StageOutcomePartialFailure || res.Receipt != nil || !res.Stats.NoArtifact || !res.Stats.Failure {
			t.Fatalf("no-prompter create result = %+v err = %v", res, err)
		}
		writeAssertNoEntry(t, filepath.Join(e.target, "enc.7z"))
		if _, err := c.CapabilitiesRaw(writeCtx(t)); err != nil {
			t.Fatalf("worker unusable after create prompt abort: %v", err)
		}
		var prompts atomic.Int32
		ctx := WithPrompter(writeCtx(t), promptFunc(func(_ context.Context, _ Prompt) (Secret, error) {
			prompts.Add(1)
			return NewSecret([]byte(password)), nil
		}))
		res, err = c.CreateToStage(ctx, input, nil)
		if err != nil || res.Outcome != StageOutcomeSuccess || res.Receipt == nil {
			t.Fatalf("retry encrypted create: res=%+v err=%v", res, err)
		}
		if prompts.Load() != 1 {
			t.Fatalf("prompts = %d, want 1", prompts.Load())
		}
		writeAssertNoEntry(t, filepath.Join(e.target, "enc.7z"))
		if _, err := e.root.Commit(e.stage, []safefs.OutputMappingFile{{
			Path: writeRel(t, "enc.7z"), Kind: safefs.OutputFile, Overwrite: safefs.NoOverwrite(),
		}}); err != nil {
			t.Fatalf("Commit: %v", err)
		}
		archivePath := filepath.Join(e.target, "enc.7z")
		if _, err := writeOracleTry(t, "", "l", archivePath); err == nil {
			t.Fatalf("oracle listed header-encrypted archive without password")
		}
		runOracle(t, "", "t", "-p"+password, archivePath)
	})
}

func TestCreateToStageCancelAndKill(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged write output is only implemented on macOS")
	}
	sel := writeResolve(t, archive.Choice{Format: archive.Format7z, Level: writeExplicitLevel(t, 7)})

	t.Run("cancel cleans and retries same stage", func(t *testing.T) {
		_, bigIn := writeBigTree(t, 64<<20)
		e := newWriteEnv(t)
		c := e.start(t)
		ctx, cancel := context.WithCancel(writeCtx(t))
		defer cancel()
		var once sync.Once
		var progress atomic.Int32
		res, err := c.CreateToStage(ctx, CreateToStageInput{
			StageIdentifier: e.stage.Identity(), OutputName: "big.7z", Format: archive.Format7z,
			InputPaths: []string{bigIn}, Properties: sel.Properties,
		}, func(Progress) {
			progress.Add(1)
			once.Do(cancel)
		})
		if err == nil {
			t.Fatalf("create completed after cancel: %+v", res)
		}
		requireCode(t, err, CodeCancelled)
		if res.Outcome != StageOutcomeCancelled || res.Receipt != nil || !res.Stats.NoArtifact ||
			res.Stats.Failure || res.Stats.Code != CodeCancelled {
			t.Fatalf("cancel result = %+v, err = %v", res, err)
		}
		if progress.Load() == 0 {
			t.Fatalf("no progress before cancel")
		}
		writeAssertNoEntry(t, filepath.Join(e.target, "big.7z"))
		_, smallIn := writeSampleTree(t)
		res, err = c.CreateToStage(writeCtx(t), CreateToStageInput{
			StageIdentifier: e.stage.Identity(), OutputName: "big.7z", Format: archive.Format7z,
			InputPaths: []string{smallIn}, Properties: sel.Properties,
		}, nil)
		if err != nil || res.Outcome != StageOutcomeSuccess || res.Receipt == nil {
			t.Fatalf("retry after cancel: res=%+v err=%v", res, err)
		}
		writeAssertNoEntry(t, filepath.Join(e.target, "big.7z"))
		rel := writeRel(t, "big.7z")
		if _, err := e.root.Commit(e.stage, []safefs.OutputMappingFile{{Path: rel, Kind: safefs.OutputFile, Overwrite: safefs.NoOverwrite()}}); err != nil {
			t.Fatalf("Commit: %v", err)
		}
		runOracle(t, "", "t", filepath.Join(e.target, "big.7z"))
	})

	t.Run("sigkill leftovers cleaned without commit", func(t *testing.T) {
		_, bigIn := writeBigTree(t, 64<<20)
		e := newWriteEnv(t)
		c := e.start(t)
		var once sync.Once
		var progress atomic.Int32
		res, err := c.CreateToStage(writeCtx(t), CreateToStageInput{
			StageIdentifier: e.stage.Identity(), OutputName: "big.7z", Format: archive.Format7z,
			InputPaths: []string{bigIn}, Properties: sel.Properties,
		}, func(Progress) {
			progress.Add(1)
			once.Do(func() { _ = c.cmd.Process.Kill() })
		})
		if err == nil {
			t.Fatalf("create reported success after SIGKILL: %+v", res)
		}
		requireCode(t, err, CodeEngineCrashed)
		if res.Outcome != StageOutcomeCrashed || res.Receipt != nil || !res.Stats.NoArtifact ||
			!res.Stats.Failure || res.Stats.Code != CodeEngineCrashed {
			t.Fatalf("sigkill result = %+v, err = %v", res, err)
		}
		if progress.Load() == 0 {
			t.Fatalf("no progress before SIGKILL")
		}
		writeAssertNoEntry(t, filepath.Join(e.target, "big.7z"))
		if _, err := e.root.Cleanup(e.stage); err != nil {
			t.Fatalf("Cleanup after SIGKILL: %v", err)
		}
		writeAssertNoEntry(t, filepath.Join(e.target, "big.7z"))
		writeAssertTargetEmpty(t, e.target)
	})
}

func TestExtractApprovedCancelAndKill(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged write output is only implemented on macOS")
	}
	bigParent, bigIn := writeBigTree(t, 64<<20)
	bigArchive := filepath.Join(bigParent, "big.7z")
	runOracle(t, bigParent, "a", "-bso0", "-m0=Copy", bigArchive, "in")
	src, err := NewFileSource(bigArchive)
	if err != nil {
		t.Fatal(err)
	}
	_ = bigIn

	t.Run("cancel cleans without target", func(t *testing.T) {
		e := newWriteEnv(t)
		c := e.start(t)
		listing, err := c.InspectIndexed(writeCtx(t), src, "")
		if err != nil {
			t.Fatalf("InspectIndexed: %v", err)
		}
		entries, _ := writeApprovedFromItems(t, listing.Items)
		ctx, cancel := context.WithCancel(writeCtx(t))
		defer cancel()
		var once sync.Once
		var progress atomic.Int32
		res, err := c.ExtractApproved(ctx, ExtractApprovedInput{Source: src, StageIdentifier: e.stage.Identity(), Map: entries}, func(Progress) {
			progress.Add(1)
			once.Do(cancel)
		})
		if err == nil {
			t.Fatalf("extract completed after cancel: %+v", res)
		}
		requireCode(t, err, CodeCancelled)
		if res.Outcome != StageOutcomeCancelled || res.Receipt != nil || !res.Stats.NoArtifact ||
			res.Stats.Failure || res.Stats.Code != CodeCancelled {
			t.Fatalf("extract cancel result = %+v, err = %v", res, err)
		}
		if progress.Load() == 0 {
			t.Fatalf("no progress before cancel")
		}
		writeAssertNoEntry(t, filepath.Join(e.target, "in"))
		if _, err := e.root.Cleanup(e.stage); err != nil {
			t.Fatalf("Cleanup after cancel: %v", err)
		}
		writeAssertNoEntry(t, filepath.Join(e.target, "in"))
		writeAssertTargetEmpty(t, e.target)
	})

	t.Run("sigkill leftovers cleaned without target", func(t *testing.T) {
		e := newWriteEnv(t)
		c := e.start(t)
		listing, err := c.InspectIndexed(writeCtx(t), src, "")
		if err != nil {
			t.Fatalf("InspectIndexed: %v", err)
		}
		entries, _ := writeApprovedFromItems(t, listing.Items)
		var once sync.Once
		var progress atomic.Int32
		res, err := c.ExtractApproved(writeCtx(t), ExtractApprovedInput{Source: src, StageIdentifier: e.stage.Identity(), Map: entries}, func(Progress) {
			progress.Add(1)
			once.Do(func() { _ = c.cmd.Process.Kill() })
		})
		if err == nil {
			t.Fatalf("extract reported success after SIGKILL: %+v", res)
		}
		requireCode(t, err, CodeEngineCrashed)
		if res.Outcome != StageOutcomeCrashed || res.Receipt != nil || !res.Stats.NoArtifact ||
			!res.Stats.Failure || res.Stats.Code != CodeEngineCrashed {
			t.Fatalf("extract sigkill result = %+v, err = %v", res, err)
		}
		if progress.Load() == 0 {
			t.Fatalf("no progress before SIGKILL")
		}
		writeAssertNoEntry(t, filepath.Join(e.target, "in"))
		if _, err := e.root.Cleanup(e.stage); err != nil {
			t.Fatalf("Cleanup after SIGKILL: %v", err)
		}
		writeAssertNoEntry(t, filepath.Join(e.target, "in"))
		writeAssertTargetEmpty(t, e.target)
	})
}

func TestRawWorkerRejectsUnknownStageFD(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged write output is only implemented on macOS")
	}
	worker, moduleDir := writeWorkerPaths(t)
	cmd := exec.Command(worker, "--module-dir", moduleDir)
	cmd.Env = workerEnvironment()
	cmd.Dir = moduleDir
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr := newBoundedBuffer(4096)
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start raw worker: %v", err)
	}
	done := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = cmd.Wait()
		close(done)
	}()
	t.Cleanup(func() {
		_ = stdin.Close()
		select {
		case <-done:
		default:
			_ = cmd.Process.Kill()
			<-done
		}
	})
	br := bufio.NewReaderSize(stdout, 64<<10)
	send := func(payload string) {
		t.Helper()
		if err := writeFrame(stdin, []byte(payload), MaxFrameBytes); err != nil {
			t.Fatalf("write raw frame: %v", err)
		}
	}
	read := func() map[string]any {
		t.Helper()
		payload, err := readFrame(br, MaxFrameBytes)
		if err != nil {
			t.Fatalf("read raw frame: %v", err)
		}
		var out map[string]any
		if err := json.Unmarshal(payload, &out); err != nil {
			t.Fatalf("raw frame JSON: %v", err)
		}
		return out
	}
	send(`{"type":"hello","protocol":1}`)
	if ack := read(); ack["type"] != "helloAck" {
		t.Fatalf("raw helloAck: %+v", ack)
	}
	absPath := filepath.Join(t.TempDir(), "archive.7z")
	identity := safefs.FileIdentity{Volume: 1, ID: [16]byte{1}}.String()
	for _, tc := range []struct {
		name string
		fd   int
		code string
	}{
		{name: "stdin fd rejected", fd: 0, code: "invalidRequest"},
		{name: "unknown fd 3 rejected", fd: 3, code: "stageUnavailable"},
	} {
		payload := fmt.Sprintf(`{"type":"extractApproved","id":1,"path":%q,"stageFd":%d,"stageIdentity":%q,"entries":[]}`, absPath, tc.fd, identity)
		send(payload)
		resp := read()
		if resp["type"] != "error" || resp["code"] != tc.code {
			t.Fatalf("%s: response = %+v, want error %s", tc.name, resp, tc.code)
		}
	}
	send(`{"type":"capabilities","id":2}`)
	if resp := read(); resp["type"] != "done" || resp["status"] != "ok" {
		t.Fatalf("worker unusable after stage rejections: %+v", resp)
	}
	if err := stdin.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
		if waitErr != nil {
			t.Fatalf("raw worker exit: %v (stderr %q)", waitErr, stderr.Text())
		}
	case <-time.After(5 * time.Second):
		_ = cmd.Process.Kill()
		<-done
		t.Fatalf("raw worker did not exit after stdin close")
	}
}

const writeFakePy = `import sys, os, json, struct

mod = sys.argv[sys.argv.index('--module-dir') + 1]
with open(os.path.join(mod, 'scenario.json'), 'r') as f:
    sc = json.load(f)

def read_frame():
    hdr = sys.stdin.buffer.read(4)
    if len(hdr) < 4:
        return None
    n = struct.unpack('>I', hdr)[0]
    body = sys.stdin.buffer.read(n)
    if len(body) < n:
        return None
    return json.loads(body)

def write_frame(obj):
    data = json.dumps(obj, separators=(',', ':')).encode('utf-8')
    sys.stdout.buffer.write(struct.pack('>I', len(data)))
    sys.stdout.buffer.write(data)
    sys.stdout.buffer.flush()

hello = read_frame()
if hello is None:
    sys.exit(0)
write_frame({'type': 'helloAck', 'protocol': sc['protocol'], 'abiVersion': sc['abiVersion'], 'manifest': sc['manifest'], 'capabilities': sc['capabilities'], 'limits': sc['limits']})

while True:
    req = read_frame()
    if req is None:
        break
    kind = req.get('type')
    rid = req.get('id', 0)
    if kind == 'capabilities':
        write_frame({'type': 'done', 'id': rid, 'status': 'ok', 'capabilities': sc['capabilities']})
        continue
    mode = sc['mode']
    marker = sc['marker']
    if mode == 'error-marker':
        write_frame({'type': 'error', 'id': rid, 'code': 'unknown-' + marker, 'message': marker})
        continue
    if mode == 'error-map':
        write_frame({'type': 'error', 'id': rid, 'code': 'invalidApprovedMap', 'message': 'bad map'})
        continue
    if kind == 'extractApproved' or kind == 'createToStage':
        if mode == 'ok-missing-counts':
            write_frame({'type': 'done', 'id': rid, 'status': 'ok'})
        elif mode == 'ok-short':
            write_frame({'type': 'done', 'id': rid, 'status': 'ok', 'fileCount': 0, 'folderCount': 0, 'failureCount': 0})
        elif mode == 'ok-extra-field':
            write_frame({'type': 'done', 'id': rid, 'status': 'ok', 'fileCount': 1, 'folderCount': 0, 'failureCount': 0, 'source': marker})
        else:
            write_frame({'type': 'done', 'id': rid, 'status': 'ok', 'fileCount': 1, 'folderCount': 0, 'failureCount': 0})
        continue
    write_frame({'type': 'error', 'id': rid, 'code': 'invalidRequest', 'message': 'unsupported'})`

func newWriteFake(t *testing.T, mode string) (*writeEnv, *Client) {
	t.Helper()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is required for the negative fake-worker response tests")
	}
	target, root, stage := newWriteStageOnly(t)
	buildRoot := t.TempDir()
	binDir := filepath.Join(buildRoot, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	workerPath := filepath.Join(binDir, "engine-worker")
	script := "#!" + python + "\n" + writeFakePy
	if err := os.WriteFile(workerPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	corePath := filepath.Join(binDir, "NanaZip.Core.so")
	if err := os.WriteFile(corePath, []byte("fake-core-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	workerHash, workerBytes := fileDigest(t, workerPath)
	coreHash, coreBytes := fileDigest(t, corePath)
	caps := RawCapabilities{
		Formats: []RawFormat{{Name: "7z", Extensions: []string{"7z"}, CanExtract: true, CanUpdate: true}},
		Codecs:  []RawCodec{{Name: "LZMA2", NumStreams: 1, CanEncode: true, CanDecode: true}},
		Hashers: []RawHasher{{Name: "CRC32", DigestSize: 4}},
	}
	upstream := map[string]any{
		"repository": "https://example.invalid/NanaZip.git",
		"tag":        "7.0.1935.0",
		"tagObject":  strings.Repeat("5", 40),
		"commit":     strings.Repeat("b", 40),
		"version":    "7.0.1935.0",
	}
	patchHash := strings.Repeat("d", 64)
	build := map[string]any{
		"schema":          1,
		"builtAt":         "2026-12-28T00:00:00Z",
		"protocolVersion": 1,
		"abiVersion":      2,
		"platform":        map[string]any{"os": runtime.GOOS, "arch": runtime.GOARCH},
		"upstream":        upstream,
		"source": map[string]any{
			"preparedTreeCommit": strings.Repeat("b", 40),
			"fileCount":          1,
			"patchOverallSha256": strings.Repeat("c", 64),
			"mileMobilityCommit": strings.Repeat("e", 40),
		},
		"patches":   []any{map[string]any{"file": "patches/0001.patch", "sha256": patchHash}},
		"toolchain": map[string]any{"go": "test"},
		"flags":     map[string]any{"target": "test"},
		"artifacts": map[string]any{
			"bin/engine-worker":   map[string]any{"sha256": workerHash, "bytes": workerBytes},
			"bin/NanaZip.Core.so": map[string]any{"sha256": coreHash, "bytes": coreBytes},
		},
		"licenses":     map[string]any{},
		"capabilities": caps,
	}
	manifest := map[string]any{
		"name":            "mygozip-engine-worker",
		"protocolVersion": 1,
		"abiVersion":      2,
		"upstream":        upstream,
		"patches":         []any{map[string]any{"file": "patches/0001.patch", "sha256": patchHash}},
		"build":           build,
	}
	diskBuild, err := json.Marshal(build)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "engine-build.json"), diskBuild, 0o644); err != nil {
		t.Fatal(err)
	}
	const marker = "WRITE-FRAME-MARKER-91"
	scenario, err := json.Marshal(map[string]any{
		"mode": mode, "manifest": manifest, "capabilities": caps, "protocol": 1, "abiVersion": 2,
		"limits": map[string]any{"maxFrameBytes": MaxFrameBytes}, "marker": marker,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "scenario.json"), scenario, 0o644); err != nil {
		t.Fatal(err)
	}
	e := &writeEnv{worker: workerPath, moduleDir: binDir, target: target, root: root, stage: stage}
	c, err := StartWithStage(e.worker, e.moduleDir, e.stage)
	if err != nil {
		t.Fatalf("StartWithStage fake: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if _, err := c.Hello(writeCtx(t)); err != nil {
		t.Fatalf("fake Hello: %v", err)
	}
	return e, c
}

func TestWriteResponseIntegrityAndNoEcho(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged write output is only implemented on macOS")
	}
	const marker = "WRITE-FRAME-MARKER-91"
	srcPath := filepath.Join(t.TempDir(), "source.bin")
	if err := os.WriteFile(srcPath, []byte("source"), 0o644); err != nil {
		t.Fatal(err)
	}
	src, err := NewFileSource(srcPath)
	if err != nil {
		t.Fatal(err)
	}
	rel := writeRel(t, "out/file.txt")
	entries := []ApprovedEntry{{Index: 0, Path: rel, Kind: safefs.OutputFile}}
	type expectation struct {
		mode        string
		outcome     StageOutcome
		code        ErrorCode
		mapMismatch bool
		missing     int
		live        bool
	}
	extractCases := []expectation{
		{mode: "ok-missing-counts", outcome: StageOutcomePartialFailure, code: CodeEngineProtocol, mapMismatch: true, missing: 1, live: true},
		{mode: "ok-short", outcome: StageOutcomePartialFailure, code: CodeEngineProtocol, mapMismatch: true, missing: 1, live: true},
		{mode: "ok-extra-field", outcome: StageOutcomeCrashed, code: CodeEngineProtocol, missing: 1, live: false},
		{mode: "error-marker", outcome: StageOutcomeCrashed, code: CodeEngineProtocol, missing: 1, live: true},
		{mode: "error-map", outcome: StageOutcomePartialFailure, code: CodeInvalidApprovedMap, mapMismatch: true, missing: 1, live: true},
	}
	for _, tc := range extractCases {
		t.Run("extract/"+tc.mode, func(t *testing.T) {
			e, c := newWriteFake(t, tc.mode)
			res, err := c.ExtractApproved(writeCtx(t), ExtractApprovedInput{
				Source: src, StageIdentifier: e.stage.Identity(), Map: entries,
			}, nil)
			if err == nil {
				t.Fatalf("fake %s response was accepted as success: %+v", tc.mode, res)
			}
			if res.Outcome != tc.outcome || res.Receipt != nil || !res.Stats.NoArtifact || !res.Stats.Failure ||
				res.Stats.Code != tc.code || res.Stats.MapMismatch != tc.mapMismatch || res.Stats.MissingItems != tc.missing {
				t.Fatalf("result = %+v, err = %v", res, err)
			}
			if strings.Contains(err.Error(), marker) || strings.Contains(fmt.Sprint(res), marker) {
				t.Fatalf("client echoed the rejected frame marker: err=%v res=%+v", err, res)
			}
			writeAssertNoEntry(t, filepath.Join(e.target, "out"))
			if tc.live {
				if _, err := c.CapabilitiesRaw(writeCtx(t)); err != nil {
					t.Fatalf("worker not live after %s: %v", tc.mode, err)
				}
			}
		})
	}
	inputDir := t.TempDir()
	createCases := []expectation{
		{mode: "ok-missing-counts", outcome: StageOutcomePartialFailure, code: CodeEngineProtocol, mapMismatch: true, live: true},
		{mode: "ok-extra-field", outcome: StageOutcomeCrashed, code: CodeEngineProtocol, live: false},
		{mode: "error-marker", outcome: StageOutcomeCrashed, code: CodeEngineProtocol, live: true},
	}
	for _, tc := range createCases {
		t.Run("create/"+tc.mode, func(t *testing.T) {
			e, c := newWriteFake(t, tc.mode)
			res, err := c.CreateToStage(writeCtx(t), CreateToStageInput{
				StageIdentifier: e.stage.Identity(), OutputName: "out.7z", Format: archive.Format7z,
				InputPaths: []string{inputDir}, Properties: nil,
			}, nil)
			if err == nil {
				t.Fatalf("fake %s response was accepted as success: %+v", tc.mode, res)
			}
			if res.Outcome != tc.outcome || res.Receipt != nil || !res.Stats.NoArtifact || !res.Stats.Failure ||
				res.Stats.Code != tc.code || res.Stats.MapMismatch != tc.mapMismatch || res.Stats.MissingItems != tc.missing {
				t.Fatalf("result = %+v, err = %v", res, err)
			}
			if strings.Contains(err.Error(), marker) || strings.Contains(fmt.Sprint(res), marker) {
				t.Fatalf("client echoed the rejected frame marker: err=%v res=%+v", err, res)
			}
			writeAssertNoEntry(t, filepath.Join(e.target, "out.7z"))
			if tc.live {
				if _, err := c.CapabilitiesRaw(writeCtx(t)); err != nil {
					t.Fatalf("worker not live after %s: %v", tc.mode, err)
				}
			}
		})
	}
}

func TestWriteRequestWireShape(t *testing.T) {
	extract, err := json.Marshal(extractApprovedWire{
		Type: "extractApproved", ID: 7, Path: "/tmp/a.7z", StageFD: 3, StageIdentity: "v1:0000000000000001:00000000000000000000000000000001",
		Entries: []approvedEntryWire{
			{Index: 0, Path: "out/a.txt", Kind: "file"},
			{Index: 1, Path: "out/l", Kind: "symlink", LinkTarget: "a.txt"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var extractFields map[string]json.RawMessage
	if err := json.Unmarshal(extract, &extractFields); err != nil {
		t.Fatal(err)
	}
	wantExtract := []string{"type", "id", "path", "stageFd", "stageIdentity", "entries"}
	if len(extractFields) != len(wantExtract) {
		t.Fatalf("extract request fields = %v", extractFields)
	}
	for _, key := range wantExtract {
		if _, ok := extractFields[key]; !ok {
			t.Fatalf("extract request missing %q", key)
		}
	}
	var extractEntries []map[string]json.RawMessage
	if err := json.Unmarshal(extractFields["entries"], &extractEntries); err != nil {
		t.Fatal(err)
	}
	if len(extractEntries) != 2 {
		t.Fatalf("entries = %v", extractEntries)
	}
	if _, ok := extractEntries[0]["linkTarget"]; ok {
		t.Fatalf("file entry carries linkTarget: %v", extractEntries[0])
	}
	if _, ok := extractEntries[1]["linkTarget"]; !ok {
		t.Fatalf("symlink entry lacks linkTarget: %v", extractEntries[1])
	}

	create, err := json.Marshal(createToStageWire{
		Type: "createToStage", ID: 8, StageFD: 3, StageIdentity: "v1:0000000000000001:00000000000000000000000000000001",
		Archive: "out.7z", Format: "7z", Inputs: []string{"/tmp/in"},
		Properties:    []propertyWire{{Name: "x", Value: "7"}, {Name: "he", Value: "on"}},
		NeedsPassword: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	var createFields map[string]json.RawMessage
	if err := json.Unmarshal(create, &createFields); err != nil {
		t.Fatal(err)
	}
	wantCreate := []string{"type", "id", "stageFd", "stageIdentity", "archive", "format", "inputs", "properties", "needsPassword"}
	if len(createFields) != len(wantCreate) {
		t.Fatalf("create request fields = %v", createFields)
	}
	for _, key := range wantCreate {
		if _, ok := createFields[key]; !ok {
			t.Fatalf("create request missing %q", key)
		}
	}
	for _, raw := range [][]byte{extract, create} {
		var generic map[string]json.RawMessage
		if err := json.Unmarshal(raw, &generic); err != nil {
			t.Fatal(err)
		}
		for _, forbidden := range []string{"password", "secret", "promptAnswer", "answer", "passwd"} {
			if _, ok := generic[forbidden]; ok {
				t.Fatalf("normal write request carries forbidden field %q: %s", forbidden, raw)
			}
		}
	}
}
