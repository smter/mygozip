package integrationmac

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"unicode/utf8"
)

var (
	teamIDPattern   = regexp.MustCompile(`^[A-Z0-9]{10}$`)
	appGroupPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]{2,199}$`)
)

// Config is the caller-provided identity of the self app bundle and the
// shared App Group. Nothing here authorizes an OS write; it only lets the
// adapter find and verify its own bundle, extension, and container.
type Config struct {
	// BundlePath is the absolute, clean path of the running MyGoZip.app
	// bundle (for example by resolving os.Executable and its enclosing app).
	// It must not contain symlink-confusing segments; the on-disk canonical
	// check is performed again by Info/Inspect/Mutate.
	BundlePath string
	// AppGroup is the configured shared App Group ID. An empty value is a
	// missing prerequisite (Blocked appGroupMissing); this adapter never
	// synthesizes one. macOS 13+ distribution uses a Team-prefixed ID.
	AppGroup string
	// ExpectedTeamID is the expected Developer ID Team ID. An empty value is
	// a missing trusted-signing prerequisite (Blocked trustedSigningMissing).
	ExpectedTeamID string
	// Manifest is the trusted byte content of the generated self document
	// (ManifestSourceDocument) supplied by the build/caller. New parses the
	// wrapper, recomputes the SHA-256 of the exact payload bytes, and uses that
	// value as ManifestVersion. It is never user input.
	Manifest []byte
}

// Deps are injectable system boundaries. Zero fields select production
// implementations. Tests must inject fakes and must never let the
// production defaults run real system commands.
type Deps struct {
	Runner     Runner
	Signatures SignatureReader
	Store      PolicyStore
	HomeDir    string
}

// Adapter implements integration.Adapter for macOS.
type Adapter struct {
	cfg             Config
	deps            Deps
	home            string
	appex           string
	platform        bool
	manifestVersion string
}

// New validates the configuration without touching the filesystem or
// running any command. Bundle path syntax, Team ID syntax, App Group
// identifier syntax, and the home directory are checked here so that no
// later command argument can be built from an unsafe value.
func New(cfg Config, deps Deps) (*Adapter, error) {
	if !validPathText(cfg.BundlePath) || !strings.HasSuffix(cfg.BundlePath, ".app") {
		return nil, fmt.Errorf("%w: bundle path must be a clean absolute .app path", ErrInvalidConfig)
	}
	if cfg.ExpectedTeamID != "" && !teamIDPattern.MatchString(cfg.ExpectedTeamID) {
		return nil, fmt.Errorf("%w: expected Team ID must be 10 uppercase alphanumeric characters", ErrInvalidConfig)
	}
	if cfg.AppGroup != "" && (!appGroupPattern.MatchString(cfg.AppGroup) || strings.Contains(cfg.AppGroup, "..")) {
		return nil, fmt.Errorf("%w: app group identifier has an unsupported shape", ErrInvalidConfig)
	}
	home := deps.HomeDir
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("%w: home directory is unavailable", ErrInvalidConfig)
		}
	}
	if !validPathText(home) {
		return nil, fmt.Errorf("%w: home directory must be an absolute clean path", ErrInvalidConfig)
	}
	manifestVersion, err := parseGeneratedManifest(cfg.Manifest)
	if err != nil {
		return nil, err
	}
	deps.HomeDir = home
	appex := filepath.Join(cfg.BundlePath, filepath.FromSlash(ExtensionRelativePath))
	if deps.Runner == nil {
		deps.Runner = newExecRunner()
	}
	deps.Runner = &selfGuardedRunner{inner: deps.Runner, bundlePath: cfg.BundlePath, appexPath: appex, home: home, appGroup: cfg.AppGroup}
	if deps.Signatures == nil {
		deps.Signatures = newCodesignReader(deps.Runner)
	}
	if deps.Store == nil {
		deps.Store = newDefaultsPolicyStore(deps.Runner, home)
	}
	return &Adapter{
		cfg:             cfg,
		deps:            deps,
		home:            home,
		appex:           appex,
		platform:        runtime.GOOS == "darwin",
		manifestVersion: manifestVersion,
	}, nil
}

// validPathText reports whether p is an absolute, clean path string with no
// control characters. It does not touch the filesystem.
func validPathText(p string) bool {
	if p == "" || len(p) > 4096 || !utf8.ValidString(p) {
		return false
	}
	for _, r := range p {
		if r == 0 || r < 0x20 || r == 0x7f {
			return false
		}
	}
	if !filepath.IsAbs(p) || filepath.Clean(p) != p {
		return false
	}
	if p == string(filepath.Separator) || p == "." {
		return false
	}
	return true
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
