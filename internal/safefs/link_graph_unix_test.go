//go:build darwin || linux

package safefs

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func graphLink(t *testing.T, raw, target string) OutputMappingFile {
	t.Helper()
	return OutputMappingFile{Path: mustParsePath(t, raw), Kind: OutputSymlink, LinkTarget: target}
}

func graphStageLinks(t *testing.T, stage *Stage, files []OutputMappingFile) {
	t.Helper()
	for _, m := range files {
		if err := stage.Symlink(m.Path, m.LinkTarget); err != nil {
			t.Fatalf("Stage.Symlink(%q, %q): %v", m.Path.String(), m.LinkTarget, err)
		}
	}
}

func graphOutsideSecret(t *testing.T, label string) (string, string) {
	t.Helper()
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secret, []byte(label), 0o644); err != nil {
		t.Fatal(err)
	}
	return outside, secret
}

func graphCommit(t *testing.T, files []OutputMappingFile) (*Root, string, CommitResult, error) {
	t.Helper()
	root, dir := newRoot(t)
	stage := newStage(t, root)
	graphStageLinks(t, stage, files)
	res, err := root.Commit(stage, files)
	if _, cerr := root.Cleanup(stage); cerr != nil {
		t.Fatalf("Cleanup: %v", cerr)
	}
	return root, dir, res, err
}

func graphAssertRejected(t *testing.T, dir string, initial []string, files []OutputMappingFile, want error) {
	t.Helper()
	_, _, res, err := graphCommit(t, files)
	if !errors.Is(err, want) {
		t.Fatalf("Commit error = %v, want %v", err, want)
	}
	if res.Links != 0 {
		t.Fatalf("Commit result = %+v, want Links=0", res)
	}
	assertTargets(t, dir, initial...)
	for _, m := range files {
		assertHostAbsent(t, filepath.Join(dir, filepath.FromSlash(m.Path.String())))
	}
}

func graphOrders(t *testing.T, a, b OutputMappingFile) [][]OutputMappingFile {
	t.Helper()
	return [][]OutputMappingFile{{a, b}, {b, a}}
}

func TestPlannedLinkSuffixEscapesRejected(t *testing.T) {
	_, secret := graphOutsideSecret(t, "OUTSIDE-GRAPH")
	type escapeCase struct {
		name    string
		initial []string
		setup   func(t *testing.T, dir string)
		a, b    OutputMappingFile
	}
	mkdir := func(t *testing.T, dir, raw string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(dir, filepath.FromSlash(raw)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cases := []escapeCase{
		{
			name: "root redirect suffix", initial: []string{"y"},
			setup: func(t *testing.T, dir string) {
				makeLinkOrSkip(t, secret, filepath.Join(dir, "y"), false)
			},
			a: graphLink(t, "a", "z/y"), b: graphLink(t, "z", "."),
		},
		{
			name: "existing symlink under planned target dir", initial: []string{"data"},
			setup: func(t *testing.T, dir string) {
				mkdir(t, dir, "data")
				makeLinkOrSkip(t, secret, filepath.Join(dir, "data", "x"), false)
			},
			a: graphLink(t, "a", "z/x"), b: graphLink(t, "z", "data"),
		},
		{
			name: "planned intermediate link redirect", initial: []string{"data", "y"},
			setup: func(t *testing.T, dir string) {
				mkdir(t, dir, "data")
				makeLinkOrSkip(t, secret, filepath.Join(dir, "y"), false)
			},
			a: graphLink(t, "a", "data/x/y"), b: graphLink(t, "data/x", ".."),
		},
		{
			name: "nested link parent planned redirect", initial: []string{"d"},
			setup: func(t *testing.T, dir string) {
				mkdir(t, dir, "d")
				makeLinkOrSkip(t, secret, filepath.Join(dir, "d", "y"), false)
			},
			a: graphLink(t, "d/a", "z/y"), b: graphLink(t, "d/z", "."),
		},
		{
			name: "nested planned target directory", initial: []string{"d"},
			setup: func(t *testing.T, dir string) {
				mkdir(t, dir, "d/data")
				makeLinkOrSkip(t, secret, filepath.Join(dir, "d", "data", "y"), false)
			},
			a: graphLink(t, "a", "d/z/y"), b: graphLink(t, "d/z", "data"),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for oi, order := range graphOrders(t, tc.a, tc.b) {
				root, dir := newRoot(t)
				tc.setup(t, dir)
				stage := newStage(t, root)
				graphStageLinks(t, stage, order)
				res, err := root.Commit(stage, order)
				if !errors.Is(err, ErrPathChanged) {
					t.Fatalf("order %d: Commit error = %v, want ErrPathChanged", oi, err)
				}
				if res.Links != 0 {
					t.Fatalf("order %d: result = %+v, want Links=0", oi, res)
				}
				assertTargets(t, dir, tc.initial...)
				for _, m := range order {
					assertHostAbsent(t, filepath.Join(dir, filepath.FromSlash(m.Path.String())))
				}
				if got := readHost(t, secret); got != "OUTSIDE-GRAPH" {
					t.Fatalf("order %d: outside secret = %q", oi, got)
				}
				if _, cerr := root.Cleanup(stage); cerr != nil {
					t.Fatalf("Cleanup: %v", cerr)
				}
			}
		})
	}
	t.Run("safe link in same batch is not published", func(t *testing.T) {
		root, dir := newRoot(t)
		if err := os.Mkdir(filepath.Join(dir, "data"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "data", "file.txt"), []byte("DATA"), 0o644); err != nil {
			t.Fatal(err)
		}
		makeLinkOrSkip(t, secret, filepath.Join(dir, "y"), false)
		files := []OutputMappingFile{
			graphLink(t, "good", "data/file.txt"),
			graphLink(t, "bad", "z/y"),
			graphLink(t, "z", "."),
		}
		stage := newStage(t, root)
		graphStageLinks(t, stage, files)
		res, err := root.Commit(stage, files)
		if !errors.Is(err, ErrPathChanged) {
			t.Fatalf("Commit error = %v, want ErrPathChanged", err)
		}
		if res.Links != 0 {
			t.Fatalf("result = %+v, want no links published", res)
		}
		assertTargets(t, dir, "data", "y")
		assertHostAbsent(t, filepath.Join(dir, "good"))
		assertHostAbsent(t, filepath.Join(dir, "bad"))
		assertHostAbsent(t, filepath.Join(dir, "z"))
		if _, cerr := root.Cleanup(stage); cerr != nil {
			t.Fatal(cerr)
		}
	})
	t.Run("published dirs and files remain reported when link batch rejected", func(t *testing.T) {
		root, dir := newRoot(t)
		makeLinkOrSkip(t, secret, filepath.Join(dir, "y"), false)
		stage := newStage(t, root)
		if err := stage.Mkdir(mustParsePath(t, "newdir")); err != nil {
			t.Fatal(err)
		}
		writeStaged(t, stage, "f.txt", "FILE-PUBLISHED")
		graphStageLinks(t, stage, []OutputMappingFile{graphLink(t, "a", "z/y"), graphLink(t, "z", ".")})
		files := []OutputMappingFile{
			mapDir(t, "newdir"),
			mapFile(t, "f.txt"),
			graphLink(t, "a", "z/y"),
			graphLink(t, "z", "."),
		}
		res, err := root.Commit(stage, files)
		if !errors.Is(err, ErrPathChanged) {
			t.Fatalf("Commit error = %v, want ErrPathChanged", err)
		}
		if res.Dirs != 1 || res.Files != 1 || res.Links != 0 {
			t.Fatalf("result = %+v, want Dirs=1 Files=1 Links=0", res)
		}
		assertTargets(t, dir, "f.txt", "newdir", "y")
		if got := readHost(t, filepath.Join(dir, "f.txt")); got != "FILE-PUBLISHED" {
			t.Fatalf("published file content = %q", got)
		}
		assertHostAbsent(t, filepath.Join(dir, "a"))
		assertHostAbsent(t, filepath.Join(dir, "z"))
		if _, cerr := root.Cleanup(stage); cerr != nil {
			t.Fatal(cerr)
		}
	})
}

func TestPlannedLinkCyclesRejected(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, dir string)
		files func(t *testing.T) []OutputMappingFile
	}{
		{
			name: "self link",
			files: func(t *testing.T) []OutputMappingFile {
				return []OutputMappingFile{graphLink(t, "a", "a")}
			},
		},
		{
			name: "two link cycle",
			files: func(t *testing.T) []OutputMappingFile {
				return []OutputMappingFile{graphLink(t, "a", "b"), graphLink(t, "b", "a")}
			},
		},
		{
			name: "three link cycle",
			files: func(t *testing.T) []OutputMappingFile {
				return []OutputMappingFile{graphLink(t, "a", "b"), graphLink(t, "b", "c"), graphLink(t, "c", "a")}
			},
		},
		{
			name: "cycle through suffix",
			files: func(t *testing.T) []OutputMappingFile {
				return []OutputMappingFile{graphLink(t, "a", "b/x"), graphLink(t, "b", "a")}
			},
		},
		{
			name: "cycle under existing dir",
			setup: func(t *testing.T, dir string) {
				if err := os.Mkdir(filepath.Join(dir, "d"), 0o755); err != nil {
					t.Fatal(err)
				}
			},
			files: func(t *testing.T) []OutputMappingFile {
				return []OutputMappingFile{graphLink(t, "d/a", "../d/b"), graphLink(t, "d/b", "../d/a")}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			files := tc.files(t)
			orders := [][]OutputMappingFile{files}
			if len(files) > 1 {
				reversed := make([]OutputMappingFile, len(files))
				for i := range files {
					reversed[len(files)-1-i] = files[i]
				}
				orders = append(orders, reversed)
			}
			for oi, order := range orders {
				root, dir := newRoot(t)
				if tc.setup != nil {
					tc.setup(t, dir)
				}
				initial := []string{}
				if tc.setup != nil {
					initial = append(initial, targetNames(t, dir)...)
				}
				stage := newStage(t, root)
				graphStageLinks(t, stage, order)
				res, err := root.Commit(stage, order)
				if !errors.Is(err, ErrPathChanged) {
					t.Fatalf("order %d: Commit error = %v, want ErrPathChanged", oi, err)
				}
				if res.Links != 0 {
					t.Fatalf("order %d: result = %+v, want Links=0", oi, res)
				}
				assertTargets(t, dir, initial...)
				for _, m := range order {
					assertHostAbsent(t, filepath.Join(dir, filepath.FromSlash(m.Path.String())))
				}
				if _, cerr := root.Cleanup(stage); cerr != nil {
					t.Fatal(cerr)
				}
			}
		})
	}
}

func graphChainLinks(t *testing.T, n int) []OutputMappingFile {
	t.Helper()
	names := make([]string, n)
	for i := range names {
		names[i] = fmt.Sprintf("l%02d", i)
	}
	files := make([]OutputMappingFile, 0, n)
	for i := 0; i < n; i++ {
		target := "data"
		if i+1 < n {
			target = names[i+1]
		}
		files = append(files, graphLink(t, names[i], target))
	}
	return files
}

func TestPlannedLinkDepthLimit(t *testing.T) {
	newDataRoot := func(t *testing.T) (*Root, string) {
		t.Helper()
		root, dir := newRoot(t)
		if err := os.Mkdir(filepath.Join(dir, "data"), 0o755); err != nil {
			t.Fatal(err)
		}
		return root, dir
	}
	t.Run("depth 31 allowed", func(t *testing.T) {
		root, dir := newDataRoot(t)
		files := graphChainLinks(t, 31)
		stage := newStage(t, root)
		graphStageLinks(t, stage, files)
		res, err := root.Commit(stage, files)
		if err != nil {
			t.Fatalf("Commit depth-31 chain: %v", err)
		}
		if res.Links != 31 {
			t.Fatalf("result = %+v, want Links=31", res)
		}
		fi, err := os.Stat(filepath.Join(dir, "l00"))
		if err != nil || !fi.IsDir() {
			t.Fatalf("l00 resolves to %v, %v; want data dir", fi, err)
		}
		if _, cerr := root.Cleanup(stage); cerr != nil {
			t.Fatal(cerr)
		}
	})
	for _, reverse := range []bool{false, true} {
		t.Run(fmt.Sprintf("depth 32 rejected reverse=%v", reverse), func(t *testing.T) {
			root, dir := newDataRoot(t)
			files := graphChainLinks(t, 32)
			if reverse {
				for i, j := 0, len(files)-1; i < j; i, j = i+1, j-1 {
					files[i], files[j] = files[j], files[i]
				}
			}
			stage := newStage(t, root)
			graphStageLinks(t, stage, files)
			res, err := root.Commit(stage, files)
			if !errors.Is(err, ErrPathChanged) {
				t.Fatalf("Commit depth-32 chain error = %v, want ErrPathChanged", err)
			}
			if res.Links != 0 {
				t.Fatalf("result = %+v, want Links=0", res)
			}
			assertTargets(t, dir, "data")
			for i := 0; i < 32; i++ {
				assertHostAbsent(t, filepath.Join(dir, fmt.Sprintf("l%02d", i)))
			}
			if _, cerr := root.Cleanup(stage); cerr != nil {
				t.Fatal(cerr)
			}
		})
	}
}

func TestPlannedLinkSafeChainsAllowed(t *testing.T) {
	t.Run("downward chain to existing file", func(t *testing.T) {
		root, dir := newRoot(t)
		if err := os.MkdirAll(filepath.Join(dir, "data"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "data", "file.txt"), []byte("DATA"), 0o644); err != nil {
			t.Fatal(err)
		}
		a, b := graphLink(t, "a", "planner/file.txt"), graphLink(t, "planner", "data")
		for oi, order := range graphOrders(t, a, b) {
			stage := newStage(t, root)
			graphStageLinks(t, stage, order)
			res, err := root.Commit(stage, order)
			if err != nil {
				t.Fatalf("order %d: Commit: %v", oi, err)
			}
			if res.Links != 2 {
				t.Fatalf("order %d: result = %+v, want Links=2", oi, res)
			}
			if got := readHost(t, filepath.Join(dir, "a")); got != "DATA" {
				t.Fatalf("order %d: a reads %q, want DATA", oi, got)
			}
			if got, err := os.Readlink(filepath.Join(dir, "a")); err != nil || got != "planner/file.txt" {
				t.Fatalf("order %d: Readlink(a) = %q, %v; target text must stay unchanged", oi, got, err)
			}
			if _, cerr := root.Cleanup(stage); cerr != nil {
				t.Fatal(cerr)
			}
			// Reset target links between the two orders.
			os.Remove(filepath.Join(dir, "a"))
			os.Remove(filepath.Join(dir, "planner"))
		}
	})
	t.Run("planned link resolving to existing directory", func(t *testing.T) {
		root, dir := newRoot(t)
		if err := os.MkdirAll(filepath.Join(dir, "data"), 0o755); err != nil {
			t.Fatal(err)
		}
		a, b := graphLink(t, "a", "p"), graphLink(t, "p", "data")
		for oi, order := range graphOrders(t, a, b) {
			stage := newStage(t, root)
			graphStageLinks(t, stage, order)
			if _, err := root.Commit(stage, order); err != nil {
				t.Fatalf("order %d: Commit: %v", oi, err)
			}
			fi, err := os.Stat(filepath.Join(dir, "a"))
			if err != nil || !fi.IsDir() {
				t.Fatalf("order %d: a resolves to %v, %v; want data dir", oi, fi, err)
			}
			if _, cerr := root.Cleanup(stage); cerr != nil {
				t.Fatal(cerr)
			}
			os.Remove(filepath.Join(dir, "a"))
			os.Remove(filepath.Join(dir, "p"))
		}
	})
	t.Run("parent step inside planned link target", func(t *testing.T) {
		root, dir := newRoot(t)
		if err := os.MkdirAll(filepath.Join(dir, "data"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(dir, "d"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "data", "file.txt"), []byte("DATA"), 0o644); err != nil {
			t.Fatal(err)
		}
		a, b := graphLink(t, "a", "d/p/file.txt"), graphLink(t, "d/p", "../data")
		for oi, order := range graphOrders(t, a, b) {
			stage := newStage(t, root)
			graphStageLinks(t, stage, order)
			if _, err := root.Commit(stage, order); err != nil {
				t.Fatalf("order %d: Commit: %v", oi, err)
			}
			if got := readHost(t, filepath.Join(dir, "a")); got != "DATA" {
				t.Fatalf("order %d: a reads %q, want DATA", oi, got)
			}
			if got, err := os.Readlink(filepath.Join(dir, "d", "p")); err != nil || got != "../data" {
				t.Fatalf("order %d: Readlink(d/p) = %q, %v", oi, got, err)
			}
			if _, cerr := root.Cleanup(stage); cerr != nil {
				t.Fatal(cerr)
			}
			os.Remove(filepath.Join(dir, "a"))
			os.Remove(filepath.Join(dir, "d", "p"))
		}
	})
	t.Run("planned link with missing created parent and parent step", func(t *testing.T) {
		root, dir := newRoot(t)
		if err := os.MkdirAll(filepath.Join(dir, "data"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "data", "file.txt"), []byte("DATA"), 0o644); err != nil {
			t.Fatal(err)
		}
		a, b := graphLink(t, "a", "d/p/file.txt"), graphLink(t, "d/p", "../data")
		for oi, order := range graphOrders(t, a, b) {
			stage := newStage(t, root)
			graphStageLinks(t, stage, order)
			res, err := root.Commit(stage, order)
			if err != nil {
				t.Fatalf("order %d: Commit: %v", oi, err)
			}
			if res.Links != 2 || res.Dirs != 1 {
				t.Fatalf("order %d: result = %+v, want Links=2 Dirs=1", oi, res)
			}
			if got := readHost(t, filepath.Join(dir, "a")); got != "DATA" {
				t.Fatalf("order %d: a reads %q, want DATA", oi, got)
			}
			if _, cerr := root.Cleanup(stage); cerr != nil {
				t.Fatal(cerr)
			}
			os.Remove(filepath.Join(dir, "a"))
			os.Remove(filepath.Join(dir, "d", "p"))
			os.Remove(filepath.Join(dir, "d"))
		}
	})
	t.Run("planned link target dot resolves to parent", func(t *testing.T) {
		root, dir := newRoot(t)
		if err := os.MkdirAll(filepath.Join(dir, "data"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "data", "file.txt"), []byte("DATA"), 0o644); err != nil {
			t.Fatal(err)
		}
		a, b := graphLink(t, "a", "planner/data/file.txt"), graphLink(t, "planner", ".")
		for oi, order := range graphOrders(t, a, b) {
			stage := newStage(t, root)
			graphStageLinks(t, stage, order)
			if _, err := root.Commit(stage, order); err != nil {
				t.Fatalf("order %d: Commit: %v", oi, err)
			}
			if got := readHost(t, filepath.Join(dir, "a")); got != "DATA" {
				t.Fatalf("order %d: a reads %q, want DATA", oi, got)
			}
			if _, cerr := root.Cleanup(stage); cerr != nil {
				t.Fatal(cerr)
			}
			os.Remove(filepath.Join(dir, "a"))
			os.Remove(filepath.Join(dir, "planner"))
		}
	})
	t.Run("dangling through planned link", func(t *testing.T) {
		a, b := graphLink(t, "a", "z/missing/child.txt"), graphLink(t, "z", "data")
		for oi, order := range graphOrders(t, a, b) {
			root, dir := newRoot(t)
			if err := os.MkdirAll(filepath.Join(dir, "data"), 0o755); err != nil {
				t.Fatal(err)
			}
			stage := newStage(t, root)
			graphStageLinks(t, stage, order)
			res, err := root.Commit(stage, order)
			if err != nil {
				t.Fatalf("order %d: Commit: %v", oi, err)
			}
			if res.Links != 2 {
				t.Fatalf("order %d: result = %+v, want Links=2", oi, res)
			}
			if _, rerr := os.ReadFile(filepath.Join(dir, "a")); rerr == nil {
				t.Fatalf("order %d: dangling link a unexpectedly resolved", oi)
			}
			if got, rerr := os.Readlink(filepath.Join(dir, "a")); rerr != nil || got != "z/missing/child.txt" {
				t.Fatalf("order %d: Readlink(a) = %q, %v", oi, got, rerr)
			}
			if _, cerr := root.Cleanup(stage); cerr != nil {
				t.Fatal(cerr)
			}
		}
	})
	t.Run("real existing dir and file allowed", func(t *testing.T) {
		root, dir := newRoot(t)
		if err := os.MkdirAll(filepath.Join(dir, "data"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "data", "file.txt"), []byte("INSIDE"), 0o644); err != nil {
			t.Fatal(err)
		}
		files := []OutputMappingFile{graphLink(t, "l", "data/file.txt")}
		stage := newStage(t, root)
		graphStageLinks(t, stage, files)
		res, err := root.Commit(stage, files)
		if err != nil {
			t.Fatalf("Commit: %v", err)
		}
		if res.Links != 1 {
			t.Fatalf("result = %+v, want Links=1", res)
		}
		if got := readHost(t, filepath.Join(dir, "l")); got != "INSIDE" {
			t.Fatalf("l reads %q, want INSIDE", got)
		}
		if got := readHost(t, filepath.Join(dir, "data", "file.txt")); got != "INSIDE" {
			t.Fatalf("existing target file changed to %q", got)
		}
		if _, cerr := root.Cleanup(stage); cerr != nil {
			t.Fatal(cerr)
		}
	})
}

func TestPlannedLinkCaseAndNormalizationVariants(t *testing.T) {
	t.Run("case variant planned link suffix escape rejected", func(t *testing.T) {
		_, secret := graphOutsideSecret(t, "OUTSIDE-CASE")
		a, b := graphLink(t, "escape", "PLANNER/../y"), graphLink(t, "planner", ".")
		for oi, order := range graphOrders(t, a, b) {
			root, dir := newRoot(t)
			makeLinkOrSkip(t, secret, filepath.Join(dir, "y"), false)
			stage := newStage(t, root)
			graphStageLinks(t, stage, order)
			res, err := root.Commit(stage, order)
			if !errors.Is(err, ErrPathChanged) {
				t.Fatalf("order %d: Commit error = %v, want ErrPathChanged", oi, err)
			}
			if res.Links != 0 {
				t.Fatalf("order %d: result = %+v, want Links=0", oi, res)
			}
			assertTargets(t, dir, "y")
			if got := readHost(t, secret); got != "OUTSIDE-CASE" {
				t.Fatalf("order %d: outside secret = %q", oi, got)
			}
			if _, cerr := root.Cleanup(stage); cerr != nil {
				t.Fatal(cerr)
			}
		}
	})
	t.Run("nfd target matches nfc planned link", func(t *testing.T) {
		_, secret := graphOutsideSecret(t, "OUTSIDE-NFD")
		a, b := graphLink(t, "escape", "café/../y"), graphLink(t, "café", ".")
		for oi, order := range graphOrders(t, a, b) {
			root, dir := newRoot(t)
			makeLinkOrSkip(t, secret, filepath.Join(dir, "y"), false)
			stage := newStage(t, root)
			graphStageLinks(t, stage, order)
			res, err := root.Commit(stage, order)
			if !errors.Is(err, ErrPathChanged) {
				t.Fatalf("order %d: Commit error = %v, want ErrPathChanged", oi, err)
			}
			if res.Links != 0 {
				t.Fatalf("order %d: result = %+v, want Links=0", oi, res)
			}
			assertTargets(t, dir, "y")
			if got := readHost(t, secret); got != "OUTSIDE-NFD" {
				t.Fatalf("order %d: outside secret = %q", oi, got)
			}
			if _, cerr := root.Cleanup(stage); cerr != nil {
				t.Fatal(cerr)
			}
		}
	})
	t.Run("case variant of existing target under planned dir", func(t *testing.T) {
		_, secret := graphOutsideSecret(t, "OUTSIDE-TARGET-CASE")
		a, b := graphLink(t, "a", "Z/X"), graphLink(t, "z", "data")
		for oi, order := range graphOrders(t, a, b) {
			root, dir := newRoot(t)
			if err := os.Mkdir(filepath.Join(dir, "data"), 0o755); err != nil {
				t.Fatal(err)
			}
			makeLinkOrSkip(t, secret, filepath.Join(dir, "data", "x"), false)
			stage := newStage(t, root)
			graphStageLinks(t, stage, order)
			res, err := root.Commit(stage, order)
			if runtime.GOOS == "darwin" {
				if !errors.Is(err, ErrPathChanged) {
					t.Fatalf("order %d: Commit error = %v, want ErrPathChanged", oi, err)
				}
				if res.Links != 0 {
					t.Fatalf("order %d: result = %+v, want Links=0", oi, res)
				}
			} else {
				if err != nil {
					t.Fatalf("order %d: Commit: %v", oi, err)
				}
				if res.Links != 2 {
					t.Fatalf("order %d: result = %+v, want Links=2", oi, res)
				}
				if _, rerr := os.ReadFile(filepath.Join(dir, "a")); rerr == nil {
					t.Fatalf("order %d: case-variant link unexpectedly resolved", oi)
				}
			}
			if got := readHost(t, secret); got != "OUTSIDE-TARGET-CASE" {
				t.Fatalf("order %d: outside secret = %q", oi, got)
			}
			if _, cerr := root.Cleanup(stage); cerr != nil {
				t.Fatal(cerr)
			}
		}
	})
	t.Run("mapping collisions rejected before publication", func(t *testing.T) {
		for _, files := range [][]OutputMappingFile{
			{graphLink(t, "a", "data"), graphLink(t, "A", "data")},
			{graphLink(t, "café", "data"), graphLink(t, "café", "data")},
		} {
			root, dir := newRoot(t)
			stage := newStage(t, root)
			res, err := root.Commit(stage, files)
			if !errors.Is(err, ErrPathCollision) {
				t.Fatalf("Commit collision error = %v, want ErrPathCollision", err)
			}
			if res.Links != 0 {
				t.Fatalf("result = %+v, want Links=0", res)
			}
			assertTargets(t, dir)
			if _, cerr := root.Cleanup(stage); cerr != nil {
				t.Fatal(cerr)
			}
		}
	})
}

func TestPlannedLinkOccupiedPathAndExistingEntries(t *testing.T) {
	_, secret := graphOutsideSecret(t, "OUTSIDE-OCCUPIED")
	kinds := []struct {
		name  string
		setup func(t *testing.T, dir string) (string, func(t *testing.T))
	}{
		{"regular file", func(t *testing.T, dir string) (string, func(t *testing.T)) {
			p := filepath.Join(dir, "occupied")
			if err := os.WriteFile(p, []byte("KEEP"), 0o644); err != nil {
				t.Fatal(err)
			}
			return "occupied", func(t *testing.T) {
				if got := readHost(t, p); got != "KEEP" {
					t.Fatalf("occupied file changed to %q", got)
				}
			}
		}},
		{"symlink", func(t *testing.T, dir string) (string, func(t *testing.T)) {
			p := filepath.Join(dir, "occupied")
			makeLinkOrSkip(t, secret, p, false)
			return "occupied", func(t *testing.T) {
				if got, err := os.Readlink(p); err != nil || got != secret {
					t.Fatalf("occupied symlink changed to %q, %v", got, err)
				}
			}
		}},
		{"directory", func(t *testing.T, dir string) (string, func(t *testing.T)) {
			p := filepath.Join(dir, "occupied")
			if err := os.Mkdir(p, 0o755); err != nil {
				t.Fatal(err)
			}
			return "occupied", func(t *testing.T) {
				fi, err := os.Lstat(p)
				if err != nil || !fi.IsDir() {
					t.Fatalf("occupied dir changed: %v, %v", fi, err)
				}
			}
		}},
	}
	for _, tc := range kinds {
		t.Run("occupied link path "+tc.name, func(t *testing.T) {
			for _, order := range [][]int{{0, 1}, {1, 0}} {
				root, dir := newRoot(t)
				if err := os.MkdirAll(filepath.Join(dir, "data"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "data", "file.txt"), []byte("DATA"), 0o644); err != nil {
					t.Fatal(err)
				}
				pathName, check := tc.setup(t, dir)
				files := []OutputMappingFile{
					graphLink(t, "good", "data/file.txt"),
					graphLink(t, pathName, "data/file.txt"),
				}
				ordered := []OutputMappingFile{files[order[0]], files[order[1]]}
				stage := newStage(t, root)
				graphStageLinks(t, stage, ordered)
				res, err := root.Commit(stage, ordered)
				if !errors.Is(err, ErrExists) {
					t.Fatalf("Commit error = %v, want ErrExists", err)
				}
				if res.Links != 0 {
					t.Fatalf("result = %+v, want Links=0", res)
				}
				assertHostAbsent(t, filepath.Join(dir, "good"))
				check(t)
				if got := readHost(t, secret); got != "OUTSIDE-OCCUPIED" {
					t.Fatalf("outside secret = %q", got)
				}
				if _, cerr := root.Cleanup(stage); cerr != nil {
					t.Fatal(cerr)
				}
			}
		})
	}
	t.Run("link parent existing symlink rejected", func(t *testing.T) {
		root, dir := newRoot(t)
		outsideDir := t.TempDir()
		makeLinkOrSkip(t, outsideDir, filepath.Join(dir, "p"), true)
		files := []OutputMappingFile{graphLink(t, "p/escape", "secret.txt")}
		stage := newStage(t, root)
		graphStageLinks(t, stage, files)
		res, err := root.Commit(stage, files)
		if !errors.Is(err, ErrPathChanged) {
			t.Fatalf("Commit error = %v, want ErrPathChanged", err)
		}
		if res.Links != 0 {
			t.Fatalf("result = %+v, want Links=0", res)
		}
		assertHostAbsent(t, filepath.Join(outsideDir, "escape"))
		assertHostAbsent(t, filepath.Join(outsideDir, "secret.txt"))
		if _, cerr := root.Cleanup(stage); cerr != nil {
			t.Fatal(cerr)
		}
	})
	t.Run("link parent existing file rejected", func(t *testing.T) {
		root, dir := newRoot(t)
		if err := os.WriteFile(filepath.Join(dir, "p"), []byte("KEEP"), 0o644); err != nil {
			t.Fatal(err)
		}
		files := []OutputMappingFile{graphLink(t, "p/escape", "x")}
		stage := newStage(t, root)
		graphStageLinks(t, stage, files)
		res, err := root.Commit(stage, files)
		if !errors.Is(err, ErrPathChanged) {
			t.Fatalf("Commit error = %v, want ErrPathChanged", err)
		}
		if res.Links != 0 {
			t.Fatalf("result = %+v, want Links=0", res)
		}
		if got := readHost(t, filepath.Join(dir, "p")); got != "KEEP" {
			t.Fatalf("parent file changed to %q", got)
		}
		if _, cerr := root.Cleanup(stage); cerr != nil {
			t.Fatal(cerr)
		}
	})
	t.Run("planned dir mapping reuses existing real dir", func(t *testing.T) {
		root, dir := newRoot(t)
		if err := os.MkdirAll(filepath.Join(dir, "data"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "data", "file.txt"), []byte("INSIDE"), 0o644); err != nil {
			t.Fatal(err)
		}
		stage := newStage(t, root)
		if err := stage.Mkdir(mustParsePath(t, "data")); err != nil {
			t.Fatal(err)
		}
		link := graphLink(t, "l", "data/file.txt")
		graphStageLinks(t, stage, []OutputMappingFile{link})
		files := []OutputMappingFile{mapDir(t, "data"), link}
		res, err := root.Commit(stage, files)
		if err != nil {
			t.Fatalf("Commit: %v", err)
		}
		if res.Links != 1 || res.Dirs != 0 {
			t.Fatalf("result = %+v, want Links=1 Dirs=0", res)
		}
		if got := readHost(t, filepath.Join(dir, "l")); got != "INSIDE" {
			t.Fatalf("l reads %q, want INSIDE", got)
		}
		if _, cerr := root.Cleanup(stage); cerr != nil {
			t.Fatal(cerr)
		}
	})
}

func TestPlannedLinkUnknownMissingAndSuffixRules(t *testing.T) {
	t.Run("missing inside planned link target before parent step rejected", func(t *testing.T) {
		_, secret := graphOutsideSecret(t, "OUTSIDE-MISSING")
		a, b := graphLink(t, "a", "z/missing/../y"), graphLink(t, "z", "data")
		for oi, order := range graphOrders(t, a, b) {
			root, dir := newRoot(t)
			if err := os.Mkdir(filepath.Join(dir, "data"), 0o755); err != nil {
				t.Fatal(err)
			}
			makeLinkOrSkip(t, secret, filepath.Join(dir, "y"), false)
			stage := newStage(t, root)
			graphStageLinks(t, stage, order)
			res, err := root.Commit(stage, order)
			if !errors.Is(err, ErrPathChanged) {
				t.Fatalf("order %d: Commit error = %v, want ErrPathChanged", oi, err)
			}
			if res.Links != 0 {
				t.Fatalf("order %d: result = %+v, want Links=0", oi, res)
			}
			assertTargets(t, dir, "data", "y")
			if got := readHost(t, secret); got != "OUTSIDE-MISSING" {
				t.Fatalf("order %d: outside secret = %q", oi, got)
			}
			if _, cerr := root.Cleanup(stage); cerr != nil {
				t.Fatal(cerr)
			}
		}
	})
	t.Run("planned link target missing before parent step rejected", func(t *testing.T) {
		_, secret := graphOutsideSecret(t, "OUTSIDE-MISSING2")
		a, b := graphLink(t, "a", "z"), graphLink(t, "z", "missing/../y")
		for oi, order := range graphOrders(t, a, b) {
			root, dir := newRoot(t)
			makeLinkOrSkip(t, secret, filepath.Join(dir, "y"), false)
			stage := newStage(t, root)
			graphStageLinks(t, stage, order)
			res, err := root.Commit(stage, order)
			if !errors.Is(err, ErrPathChanged) {
				t.Fatalf("order %d: Commit error = %v, want ErrPathChanged", oi, err)
			}
			if res.Links != 0 {
				t.Fatalf("order %d: result = %+v, want Links=0", oi, res)
			}
			assertTargets(t, dir, "y")
			if got := readHost(t, secret); got != "OUTSIDE-MISSING2" {
				t.Fatalf("order %d: outside secret = %q", oi, got)
			}
			if _, cerr := root.Cleanup(stage); cerr != nil {
				t.Fatal(cerr)
			}
		}
	})
	t.Run("suffix parent step through planned link into existing dirs allowed", func(t *testing.T) {
		a, b := graphLink(t, "a", "z/../y"), graphLink(t, "z", "data")
		for oi, order := range graphOrders(t, a, b) {
			root, dir := newRoot(t)
			if err := os.Mkdir(filepath.Join(dir, "data"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "y"), []byte("INSIDE"), 0o644); err != nil {
				t.Fatal(err)
			}
			stage := newStage(t, root)
			graphStageLinks(t, stage, order)
			res, err := root.Commit(stage, order)
			if err != nil {
				t.Fatalf("order %d: Commit: %v", oi, err)
			}
			if res.Links != 2 {
				t.Fatalf("order %d: result = %+v, want Links=2", oi, res)
			}
			if got := readHost(t, filepath.Join(dir, "a")); got != "INSIDE" {
				t.Fatalf("order %d: a reads %q, want INSIDE", oi, got)
			}
			if _, cerr := root.Cleanup(stage); cerr != nil {
				t.Fatal(cerr)
			}
			os.Remove(filepath.Join(dir, "a"))
			os.Remove(filepath.Join(dir, "z"))
		}
	})
	t.Run("suffix parent step after planned link to root rejected", func(t *testing.T) {
		files := []OutputMappingFile{graphLink(t, "a", "z/../y"), graphLink(t, "z", ".")}
		root, dir := newRoot(t)
		if err := os.WriteFile(filepath.Join(dir, "y"), []byte("INSIDE"), 0o644); err != nil {
			t.Fatal(err)
		}
		stage := newStage(t, root)
		graphStageLinks(t, stage, files)
		res, err := root.Commit(stage, files)
		if !errors.Is(err, ErrPathChanged) {
			t.Fatalf("Commit error = %v, want ErrPathChanged", err)
		}
		if res.Links != 0 {
			t.Fatalf("result = %+v, want Links=0", res)
		}
		assertTargets(t, dir, "y")
		if _, cerr := root.Cleanup(stage); cerr != nil {
			t.Fatal(cerr)
		}
	})
	t.Run("planned file used as parent rejected", func(t *testing.T) {
		root, dir := newRoot(t)
		stage := newStage(t, root)
		writeStaged(t, stage, "f", "F")
		link := graphLink(t, "a", "f/x")
		graphStageLinks(t, stage, []OutputMappingFile{link})
		files := []OutputMappingFile{mapFile(t, "f"), link}
		res, err := root.Commit(stage, files)
		if !errors.Is(err, ErrPathChanged) {
			t.Fatalf("Commit error = %v, want ErrPathChanged", err)
		}
		if res.Links != 0 {
			t.Fatalf("result = %+v, want Links=0", res)
		}
		assertHostAbsent(t, filepath.Join(dir, "a"))
		if _, cerr := root.Cleanup(stage); cerr != nil {
			t.Fatal(cerr)
		}
	})
	t.Run("existing file used as parent rejected", func(t *testing.T) {
		root, dir := newRoot(t)
		if err := os.WriteFile(filepath.Join(dir, "f"), []byte("F"), 0o644); err != nil {
			t.Fatal(err)
		}
		files := []OutputMappingFile{graphLink(t, "a", "f/x")}
		stage := newStage(t, root)
		graphStageLinks(t, stage, files)
		res, err := root.Commit(stage, files)
		if !errors.Is(err, ErrPathChanged) {
			t.Fatalf("Commit error = %v, want ErrPathChanged", err)
		}
		if res.Links != 0 {
			t.Fatalf("result = %+v, want Links=0", res)
		}
		assertHostAbsent(t, filepath.Join(dir, "a"))
		if _, cerr := root.Cleanup(stage); cerr != nil {
			t.Fatal(cerr)
		}
	})
}
