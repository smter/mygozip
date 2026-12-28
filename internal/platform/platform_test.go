package platform

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mygozip/internal/command"
)

func TestShareFileValidation(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "archive.7z")
	if err := os.WriteFile(file, []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	good, err := NewShareFile(file)
	if err != nil {
		t.Fatalf("NewShareFile(%s): %v", file, err)
	}
	if good.Path() != file {
		t.Fatalf("Path() = %q, want %q", good.Path(), file)
	}
	if _, err := NewShareFile("relative.7z"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("relative error = %v, want ErrInvalidPath", err)
	}
	if _, err := NewShareFile(dir + "/sub/../archive.7z"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("unclean error = %v, want ErrInvalidPath", err)
	}
	missing := filepath.Join(dir, "missing.7z")
	if _, err := NewShareFile(missing); !errors.Is(err, ErrMissing) {
		t.Fatalf("missing error = %v, want ErrMissing", err)
	}
	if _, err := NewShareFile(dir); !errors.Is(err, ErrNotRegular) {
		t.Fatalf("directory error = %v, want ErrNotRegular", err)
	}
	if _, err := NewShareFiles(nil); !errors.Is(err, ErrNoFiles) {
		t.Fatalf("empty list error = %v, want ErrNoFiles", err)
	}
	if _, err := NewShareFiles([]string{file, file}); !errors.Is(err, ErrDuplicateFile) {
		t.Fatalf("duplicate error = %v, want ErrDuplicateFile", err)
	}
	files, err := NewShareFiles([]string{file})
	if err != nil || len(files) != 1 || files[0].Path() != file {
		t.Fatalf("NewShareFiles = %+v, %v", files, err)
	}
}

func TestNilWindowIsUnavailableNeverFakeSuccess(t *testing.T) {
	file := filepath.Join(t.TempDir(), "out.7z")
	if err := os.WriteFile(file, []byte("archive"), 0o644); err != nil {
		t.Fatal(err)
	}
	files, err := NewShareFiles([]string{file})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name  string
		share func() error
	}{
		{"zero RealMyGoWindow", func() error { return (&RealMyGoWindow{}).Share(files, "out.7z") }},
		{"nil window", func() error { return NewRealMyGoWindow(nil).Share(files, "out.7z") }},
		{"nil receiver", func() error { var a *RealMyGoWindow; return a.Share(files, "out.7z") }},
		{"zero System", func() error { return (&System{}).Share(files, "out.7z") }},
		{"System reset window", func() error { s := NewSystem(); s.SetWindow(nil); return s.Share(files, "out.7z") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.share()
			if !errors.Is(err, ErrWindowUnavailable) {
				t.Fatalf("error = %v, want ErrWindowUnavailable", err)
			}
			if got := ReasonOf(err); got != command.ReasonShareUnavailable {
				t.Fatalf("reason = %q, want %q", got, command.ReasonShareUnavailable)
			}
			if !strings.Contains(err.Error(), string(command.ReasonShareUnavailable)) {
				t.Fatalf("error text is not actionable: %v", err)
			}
		})
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("share attempt touched the artifact: %v", err)
	}
}

func TestShareTitleAndEmptyList(t *testing.T) {
	file := filepath.Join(t.TempDir(), "out.7z")
	if err := os.WriteFile(file, []byte("archive"), 0o644); err != nil {
		t.Fatal(err)
	}
	files, err := NewShareFiles([]string{file})
	if err != nil {
		t.Fatal(err)
	}
	a := NewRealMyGoWindow(nil)
	if err := a.Share(nil, ""); !errors.Is(err, ErrNoFiles) {
		t.Fatalf("empty files error = %v, want ErrNoFiles", err)
	}
	for _, title := range []string{"bad\ntitle", "bad\x00title", strings.Repeat("x", 257)} {
		if err := a.Share(files, title); !errors.Is(err, ErrInvalidTitle) {
			t.Fatalf("title %q error = %v, want ErrInvalidTitle", title, err)
		}
	}
}

func TestSystemPathBoundaryBeforeNativeCall(t *testing.T) {
	dir := t.TempDir()
	existing := filepath.Join(dir, "item.txt")
	if err := os.WriteFile(existing, []byte("item"), 0o644); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "missing.txt")
	sys := NewSystem()
	for name, call := range map[string]func(string) error{
		"reveal":       sys.Reveal,
		"trash":        sys.Trash,
		"openExternal": sys.OpenExternal,
	} {
		if err := call("relative/path"); !errors.Is(err, ErrInvalidPath) {
			t.Fatalf("%s(relative) error = %v, want ErrInvalidPath", name, err)
		}
		if err := call(missing); !errors.Is(err, ErrMissing) {
			t.Fatalf("%s(missing) error = %v, want ErrMissing", name, err)
		}
		if got := ReasonOf(call(missing)); got != command.ReasonSelection {
			t.Fatalf("%s(missing) reason = %q", name, got)
		}
	}
	if _, err := CheckPath(existing); err != nil {
		t.Fatalf("CheckPath(existing): %v", err)
	}
	if _, err := CheckPath(""); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("CheckPath(empty) error = %v", err)
	}
	if _, err := os.Stat(existing); err != nil {
		t.Fatalf("boundary checks damaged the item: %v", err)
	}
}

func TestReasonOfOtherErrors(t *testing.T) {
	if got := ReasonOf(nil); got != "" {
		t.Fatalf("ReasonOf(nil) = %q", got)
	}
	if got := ReasonOf(errors.New("other")); got != "" {
		t.Fatalf("ReasonOf(other) = %q", got)
	}
	if got := ReasonOf(ErrFailed); got != command.ReasonPlatform {
		t.Fatalf("ReasonOf(ErrFailed) = %q", got)
	}
}
