// Package appconfig resolves the explicit private user-data directory used to
// run MyGoZip without touching the user's real MyGoZip directories.
//
// MYGOZIP_USER_DATA_DIR is a validation and development override. Without it
// nothing here changes MyGo's production paths. A value that is present but
// invalid fails startup instead of falling back to those paths. With a value,
// MyGo's writable per-app directories (user data: settings and window state;
// cache; logs) all move below the private root.
package appconfig

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	// EnvUserDataDir names the absolute private directory that replaces the
	// app's writable per-user directories for this run.
	EnvUserDataDir = "MYGOZIP_USER_DATA_DIR"
	// EnvAutomation is MyGo's explicit automation socket path. With an
	// override active, the app points it inside the private root when the run
	// has not chosen a socket.
	EnvAutomation = "MYGO_AUTOMATION"

	cacheDirName         = "cache"
	logsDirName          = "logs"
	automationSocketName = "automation.sock"
)

// Layout is one override run's writable directories, all below Root.
type Layout struct {
	Root     string
	UserData string
	Cache    string
	Logs     string
}

// Override resolves MYGOZIP_USER_DATA_DIR through lookup. ok is false only
// when the variable is absent. A variable that is present and invalid returns
// an error and ok true; the caller must fail startup rather than fall back.
func Override(lookup func(string) (string, bool)) (Layout, bool, error) {
	raw, set := lookup(EnvUserDataDir)
	if !set {
		return Layout{}, false, nil
	}
	if err := validate(raw); err != nil {
		return Layout{}, true, fmt.Errorf("%s: %w", EnvUserDataDir, err)
	}
	return layoutAt(filepath.Clean(raw)), true, nil
}

func validate(raw string) error {
	if raw == "" {
		return errors.New("must be an absolute directory path, got an empty value")
	}
	if strings.TrimSpace(raw) == "" {
		return errors.New("must be an absolute directory path, got only whitespace")
	}
	if strings.ContainsRune(raw, 0) {
		return errors.New("must not contain a NUL byte")
	}
	if !filepath.IsAbs(raw) {
		return fmt.Errorf("must be an absolute path, got %q", raw)
	}
	root := filepath.Clean(raw)
	if filepath.Dir(root) == root {
		return fmt.Errorf("must not be a filesystem root, got %q", root)
	}
	return nil
}

func layoutAt(root string) Layout {
	return Layout{
		Root:     root,
		UserData: root,
		Cache:    filepath.Join(root, cacheDirName),
		Logs:     filepath.Join(root, logsDirName),
	}
}

// AutomationSocket is the private automation socket path inside Root.
func (l Layout) AutomationSocket() string {
	return filepath.Join(l.Root, automationSocketName)
}

// Prepare creates the private directories with mode 0700 and verifies each
// one is a directory. Existing directories keep the mode the operator gave
// them. Symlinks are followed as normal configuration paths (macOS /tmp and
// /var are symlinks); this setting is operator input, not an untrusted
// archive, so archive path guards do not apply here.
func Prepare(layout Layout) error {
	dirs := []struct{ name, path string }{
		{"user data", layout.UserData},
		{"cache", layout.Cache},
		{"logs", layout.Logs},
	}
	for _, d := range dirs {
		if d.path == "" {
			return fmt.Errorf("%s: private %s directory is empty", EnvUserDataDir, d.name)
		}
		if err := os.MkdirAll(d.path, 0o700); err != nil {
			return fmt.Errorf("%s: cannot prepare private %s directory %s: %w", EnvUserDataDir, d.name, d.path, err)
		}
		info, err := os.Stat(d.path)
		if err != nil {
			return fmt.Errorf("%s: cannot inspect private %s directory %s: %w", EnvUserDataDir, d.name, d.path, err)
		}
		if !info.IsDir() {
			return fmt.Errorf("%s: private %s path %s is not a directory", EnvUserDataDir, d.name, d.path)
		}
	}
	return nil
}

// Defaults returns the production directories MyGo uses when no override is
// set, without creating them. It mirrors the pinned MyGo default paths for the
// writable directories and exists for tests and diagnostics: a test can point
// HOME at a temporary directory, assert the expected strings, and verify
// nothing was created.
func Defaults(appName string) (Layout, error) {
	if appName == "" {
		return Layout{}, errors.New("appconfig: application name is empty")
	}
	config, err := os.UserConfigDir()
	if err != nil {
		return Layout{}, fmt.Errorf("appconfig: user config directory: %w", err)
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return Layout{}, fmt.Errorf("appconfig: user cache directory: %w", err)
	}
	logs := filepath.Join(config, appName, logsDirName)
	if runtime.GOOS == "darwin" {
		home, err := os.UserHomeDir()
		if err != nil {
			return Layout{}, fmt.Errorf("appconfig: user home directory: %w", err)
		}
		logs = filepath.Join(home, "Library", "Logs", appName)
	}
	return Layout{
		UserData: filepath.Join(config, appName),
		Cache:    filepath.Join(cache, appName),
		Logs:     logs,
	}, nil
}
