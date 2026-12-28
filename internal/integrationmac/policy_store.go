package integrationmac

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// PolicyState is the live shared-container policy observation. Marker is the
// adapter self marker written next to the policy key; native code reads only
// the "policy" UserDefaults suite key.
type PolicyState struct {
	Policy        string
	PolicyPresent bool
	Marker        string
	MarkerPresent bool
}

// PolicyStore reads and writes the shared App Group policy key. Production
// uses fixed "defaults" commands on the full Group Containers preferences
// path; tests inject an in-memory implementation. The store is only called
// when the adapter has verified the App Group format, Team prefix, both
// code-signature Team IDs, and both entitlement lists; that remains a
// precondition, not proof of runtime App Group authorization.
type PolicyStore interface {
	ReadPolicy(ctx context.Context, appGroup string) (PolicyState, error)
	WritePolicy(ctx context.Context, appGroup, value string) error
	DeletePolicy(ctx context.Context, appGroup string) error
}

// containerPreferencesPath builds the full Group Containers preferences plist
// path for appGroup. It never returns a path under ~/Library/Preferences.
func containerPreferencesPath(home, appGroup string) (string, error) {
	if !validPathText(home) {
		return "", fmt.Errorf("%w: home directory is unsafe", ErrInvalidConfig)
	}
	if !appGroupPattern.MatchString(appGroup) || strings.Contains(appGroup, "..") {
		return "", fmt.Errorf("%w: app group identifier is unsafe", ErrInvalidConfig)
	}
	return filepath.Join(home, "Library", "Group Containers", appGroup, "Library", "Preferences", appGroup+".plist"), nil
}

// checkContainerLayout verifies, without following links, that the group
// container directories exist and that the preferences plist is a regular
// file if present. Missing directories are reported as not provisioned; a
// symlink or non-directory component is an error. It never creates anything.
// checkContainerDirs reports whether the App Group container directories
// exist, without following links. A missing component is not provisioned; a
// symlink or non-directory component is unsafe.
func checkContainerDirs(home, appGroup string) (bool, error) {
	if _, err := containerPreferencesPath(home, appGroup); err != nil {
		return false, err
	}
	current := home
	for _, component := range []string{"Library", "Group Containers", appGroup, "Library", "Preferences"} {
		current = filepath.Join(current, component)
		info, lerr := os.Lstat(current)
		if os.IsNotExist(lerr) {
			return false, nil
		}
		if lerr != nil {
			return false, fmt.Errorf("%w: container path cannot be inspected", ErrAppGroup)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return false, fmt.Errorf("%w: container path is a symlink or not a directory", ErrAppGroup)
		}
	}
	return true, nil
}

func checkContainerLayout(home, appGroup string) (plistPath string, plistExists bool, err error) {
	plistPath, err = containerPreferencesPath(home, appGroup)
	if err != nil {
		return "", false, err
	}
	dirs, derr := checkContainerDirs(home, appGroup)
	if derr != nil {
		return "", false, derr
	}
	if !dirs {
		return plistPath, false, nil
	}
	info, lerr := os.Lstat(plistPath)
	if os.IsNotExist(lerr) {
		return plistPath, false, nil
	}
	if lerr != nil {
		return "", false, fmt.Errorf("%w: container preferences file cannot be inspected", ErrAppGroup)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return "", false, fmt.Errorf("%w: container preferences file is a symlink or not a regular file", ErrAppGroup)
	}
	return plistPath, true, nil
}

// defaultsPolicyStore is the production PolicyStore. It reads the preferences
// plist with plutil JSON and writes/deletes only the two owned keys using
// fixed defaults commands on the full group-container path.
//
// HARD LIMITS: success here means the group-container plist file content
// matches. It does not prove that cfprefsd has flushed or that a sandboxed
// extension reading UserDefaults(suiteName:) sees the value; direct host
// writes can be overwritten by a daemon flush. Runtime App Group
// authorization and suite visibility are not verified by this adapter.
type defaultsPolicyStore struct {
	runner Runner
	home   string
}

func newDefaultsPolicyStore(runner Runner, home string) *defaultsPolicyStore {
	return &defaultsPolicyStore{runner: runner, home: home}
}

func (s *defaultsPolicyStore) ReadPolicy(ctx context.Context, appGroup string) (PolicyState, error) {
	plistPath, exists, err := checkContainerLayout(s.home, appGroup)
	if err != nil {
		return PolicyState{}, err
	}
	if !exists {
		return PolicyState{}, nil
	}
	result, err := s.runner.Run(ctx, plutilJSONCommand(plistPath))
	if err != nil {
		return PolicyState{}, fmt.Errorf("%w: %s: %w", ErrFixedCommand, CmdPlutilJSON, err)
	}
	if err := commandFailed(CmdPlutilJSON, result); err != nil {
		return PolicyState{}, fmt.Errorf("%w: group preferences could not be read", ErrPolicyState)
	}
	if len(result.Stdout) > maxCommandOutput {
		return PolicyState{}, fmt.Errorf("%w: group preferences JSON is too large", ErrPolicyState)
	}
	var document map[string]any
	dec := json.NewDecoder(bytes.NewReader(result.Stdout))
	dec.UseNumber()
	if err := dec.Decode(&document); err != nil {
		return PolicyState{}, fmt.Errorf("%w: group preferences JSON is malformed", ErrPolicyState)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return PolicyState{}, fmt.Errorf("%w: group preferences JSON has trailing data", ErrPolicyState)
	}
	var state PolicyState
	if value, ok := document[PolicyDefaultsKey]; ok {
		text, ok := value.(string)
		if !ok {
			return PolicyState{}, fmt.Errorf("%w: policy preference is not a string", ErrPolicyState)
		}
		state.Policy = text
		state.PolicyPresent = true
	}
	if value, ok := document[SelfMarkerDefaultsKey]; ok {
		text, ok := value.(string)
		if !ok {
			return PolicyState{}, fmt.Errorf("%w: self marker preference is not a string", ErrPolicyState)
		}
		state.Marker = text
		state.MarkerPresent = true
	}
	return state, nil
}

func (s *defaultsPolicyStore) WritePolicy(ctx context.Context, appGroup, value string) error {
	plistPath, _, err := checkContainerLayout(s.home, appGroup)
	if err != nil {
		return err
	}
	if plistPath == "" {
		return fmt.Errorf("%w: container preferences path is unavailable", ErrAppGroup)
	}
	if _, statErr := os.Lstat(filepath.Dir(plistPath)); os.IsNotExist(statErr) {
		return fmt.Errorf("%w: the App Group container does not exist", ErrAppGroup)
	}
	// Self marker first, then the policy value. A failure after the marker
	// only leaves an inert marker; a failure after the policy would be
	// observed by the adapter post-read and attributed as its own residual.
	if err := runFixed(ctx, s.runner, defaultsWriteCommand(plistPath, SelfMarkerDefaultsKey, SelfMarkerValue)); err != nil {
		return err
	}
	if err := runFixed(ctx, s.runner, defaultsWriteCommand(plistPath, PolicyDefaultsKey, value)); err != nil {
		return err
	}
	return nil
}

func (s *defaultsPolicyStore) DeletePolicy(ctx context.Context, appGroup string) error {
	plistPath, exists, err := checkContainerLayout(s.home, appGroup)
	if err != nil {
		return err
	}
	if !exists {
		return nil
	}
	if err := runFixed(ctx, s.runner, defaultsDeleteCommand(plistPath, PolicyDefaultsKey)); err != nil {
		return err
	}
	if err := runFixed(ctx, s.runner, defaultsDeleteCommand(plistPath, SelfMarkerDefaultsKey)); err != nil {
		return err
	}
	return nil
}
