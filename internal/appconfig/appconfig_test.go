package appconfig

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func lookupEnv(values map[string]string) func(string) (string, bool) {
	return func(key string) (string, bool) {
		v, ok := values[key]
		return v, ok
	}
}

// isolateHome points the platform user directories at a temporary home so a
// default-path calculation cannot observe or touch the real one.
func isolateHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	switch runtime.GOOS {
	case "windows":
		t.Setenv("USERPROFILE", home)
		t.Setenv("AppData", filepath.Join(home, "AppData", "Roaming"))
		t.Setenv("LocalAppData", filepath.Join(home, "AppData", "Local"))
	case "linux":
		t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
		t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	}
	return home
}

func TestUnsetOverrideKeepsProductionDefaults(t *testing.T) {
	home := isolateHome(t)
	layout, ok, err := Override(lookupEnv(map[string]string{}))
	if err != nil || ok {
		t.Fatalf("Override() = %+v, ok=%v, err=%v; want no override and no error", layout, ok, err)
	}
	if layout != (Layout{}) {
		t.Fatalf("Override() layout = %+v; want zero value", layout)
	}

	defaults, err := Defaults("MyGoZip")
	if err != nil {
		t.Fatalf("Defaults: %v", err)
	}
	config, err := os.UserConfigDir()
	if err != nil {
		t.Fatalf("UserConfigDir: %v", err)
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatalf("UserCacheDir: %v", err)
	}
	if want := filepath.Join(config, "MyGoZip"); defaults.UserData != want {
		t.Fatalf("default user data = %q, want %q", defaults.UserData, want)
	}
	if want := filepath.Join(cache, "MyGoZip"); defaults.Cache != want {
		t.Fatalf("default cache = %q, want %q", defaults.Cache, want)
	}
	if runtime.GOOS == "darwin" {
		if want := filepath.Join(home, "Library", "Logs", "MyGoZip"); defaults.Logs != want {
			t.Fatalf("default logs = %q, want %q", defaults.Logs, want)
		}
	}
	for _, dir := range []string{defaults.UserData, defaults.Cache, defaults.Logs} {
		if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("Defaults touched %s: lstat err=%v", dir, err)
		}
	}
}

func TestInvalidOverrideIsRejected(t *testing.T) {
	root := "/"
	if runtime.GOOS == "windows" {
		root = `C:\`
	}
	cases := map[string]string{
		"empty":           "",
		"whitespace":      "   \t",
		"relative":        "relative/mygozip",
		"dot":             "./mygozip",
		"tilde":           "~/MyGoZip",
		"nul":             "/tmp/mygozip\x00dir",
		"root":            root,
		"root via parent": filepath.Join(root, "tmp", ".."),
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			layout, ok, err := Override(lookupEnv(map[string]string{EnvUserDataDir: raw}))
			if err == nil {
				t.Fatalf("Override(%q) = %+v, ok=%v; want error", raw, layout, ok)
			}
			if !ok {
				t.Fatalf("Override(%q) ok=false; a present variable is reported as set", raw)
			}
			if !strings.Contains(err.Error(), EnvUserDataDir) {
				t.Fatalf("error %q does not name %s", err, EnvUserDataDir)
			}
			if layout != (Layout{}) {
				t.Fatalf("invalid override returned layout %+v", layout)
			}
		})
	}
}

func TestValidOverrideLayout(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "private", "run")
	layout, ok, err := Override(lookupEnv(map[string]string{EnvUserDataDir: root + string(filepath.Separator)}))
	if err != nil || !ok {
		t.Fatalf("Override() = %+v, ok=%v, err=%v", layout, ok, err)
	}
	if layout.Root != root || layout.UserData != root {
		t.Fatalf("root/user data = %q/%q, want %q cleaned", layout.Root, layout.UserData, root)
	}
	if want := filepath.Join(root, "cache"); layout.Cache != want {
		t.Fatalf("cache = %q, want %q", layout.Cache, want)
	}
	if want := filepath.Join(root, "logs"); layout.Logs != want {
		t.Fatalf("logs = %q, want %q", layout.Logs, want)
	}
	if want := filepath.Join(root, "automation.sock"); layout.AutomationSocket() != want {
		t.Fatalf("automation socket = %q, want %q", layout.AutomationSocket(), want)
	}
	if _, err := os.Lstat(root); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Override created %s: err=%v", root, err)
	}
}

func TestPrepareCreatesPrivateDirectories(t *testing.T) {
	root := filepath.Join(t.TempDir(), "private")
	layout, _, err := Override(lookupEnv(map[string]string{EnvUserDataDir: root}))
	if err != nil {
		t.Fatalf("Override: %v", err)
	}
	if err := Prepare(layout); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	for _, dir := range []string{layout.UserData, layout.Cache, layout.Logs} {
		info, err := os.Stat(dir)
		if err != nil || !info.IsDir() {
			t.Fatalf("%s is not a directory: %v", dir, err)
		}
		if runtime.GOOS != "windows" && info.Mode().Perm() != 0o700 {
			t.Fatalf("%s mode = %#o, want 0700", dir, info.Mode().Perm())
		}
	}
	if err := Prepare(layout); err != nil {
		t.Fatalf("Prepare again: %v", err)
	}
}

func TestPrepareKeepsExistingDirectoryMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX mode bits")
	}
	root := filepath.Join(t.TempDir(), "existing")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0o755); err != nil {
		t.Fatal(err)
	}
	layout, _, err := Override(lookupEnv(map[string]string{EnvUserDataDir: root}))
	if err != nil {
		t.Fatalf("Override: %v", err)
	}
	if err := Prepare(layout); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	info, err := os.Stat(root)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Fatalf("Prepare changed existing mode to %#o; it must keep the operator mode", info.Mode().Perm())
	}
}

func TestPrepareRejectsNonDirectory(t *testing.T) {
	root := filepath.Join(t.TempDir(), "occupied")
	if err := os.WriteFile(root, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	layout, _, err := Override(lookupEnv(map[string]string{EnvUserDataDir: root}))
	if err != nil {
		t.Fatalf("Override: %v", err)
	}
	if err := Prepare(layout); err == nil {
		t.Fatal("Prepare succeeded over a regular file; want an error")
	} else if !strings.Contains(err.Error(), EnvUserDataDir) {
		t.Fatalf("error %q does not name %s", err, EnvUserDataDir)
	}
}

func TestPrepareFollowsSymlinkedConfigurationPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs privileges on Windows")
	}
	real := filepath.Join(t.TempDir(), "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	layout, _, err := Override(lookupEnv(map[string]string{EnvUserDataDir: link}))
	if err != nil {
		t.Fatalf("Override: %v", err)
	}
	if err := Prepare(layout); err != nil {
		t.Fatalf("Prepare over symlinked operator path: %v", err)
	}
	got, err := os.Stat(layout.UserData)
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.Stat(real)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(got, want) {
		t.Fatalf("Prepare did not follow the operator symlink %s -> %s", link, real)
	}
}

func TestDefaultsRejectsEmptyAppName(t *testing.T) {
	if _, err := Defaults(""); err == nil {
		t.Fatal("Defaults with an empty app name succeeded; want error")
	}
}
