// Command shellmanifest deterministically generates the native shell menu
// tables and association materials from the Go command/UI/archive catalogs.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path/filepath"
)

func writeGenerated(root string, files []generatedFile) error {
	for _, file := range files {
		path := filepath.Join(root, filepath.FromSlash(file.Path))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return fmt.Errorf("create generated directory: %w", err)
		}
		if err := os.WriteFile(path, file.Data, 0o644); err != nil {
			return fmt.Errorf("write %s: %w", file.Path, err)
		}
	}
	return nil
}

func checkGenerated(root string, files []generatedFile) error {
	for _, file := range files {
		path := filepath.Join(root, filepath.FromSlash(file.Path))
		existing, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("%s: %w", file.Path, err)
		}
		if !bytes.Equal(existing, file.Data) {
			return fmt.Errorf("%s is stale; run go run ./cmd/shellmanifest", file.Path)
		}
	}
	return nil
}

func run(args []string) int {
	flags := flag.NewFlagSet("shellmanifest", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	root := flags.String("root", ".", "workspace root containing native/shell/runtime, native/worker and native/shell/windows/identity.json")
	check := flags.Bool("check", false, "verify committed generated files instead of writing them")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "shellmanifest: unexpected arguments")
		return 2
	}
	files, err := generate(*root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "shellmanifest: %v\n", err)
		return 1
	}
	if *check {
		err = checkGenerated(*root, files)
	} else {
		err = writeGenerated(*root, files)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "shellmanifest: %v\n", err)
		return 1
	}
	return 0
}

func main() {
	os.Exit(run(os.Args[1:]))
}
