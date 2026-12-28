package integrationmac

import (
	"context"
	"fmt"
	"strings"
)

// SignatureInfo is the read-only code-signing and entitlement information the
// adapter verifies for the self bundle and extension.
type SignatureInfo struct {
	Identifier  string
	TeamID      string
	AdHoc       bool
	Authorities []string
	AppGroups   []string
	Sandbox     bool
}

// SignatureReader reads and verifies the code signature of a bundle or appex.
// A non-nil error means the signature could not be verified or read; the
// adapter treats that as untrusted and never falls back to path or file
// existence.
type SignatureReader interface {
	Read(ctx context.Context, bundlePath string) (SignatureInfo, error)
}

// codesignReader is the production reader. It runs fixed codesign commands
// through the injected Runner and parses their output strictly.
type codesignReader struct {
	runner Runner
}

func newCodesignReader(runner Runner) *codesignReader { return &codesignReader{runner: runner} }

func (r *codesignReader) Read(ctx context.Context, bundlePath string) (SignatureInfo, error) {
	if !validBundleArg(bundlePath) {
		return SignatureInfo{}, fmt.Errorf("%w: unsafe bundle path", ErrSelfIdentity)
	}
	if err := runFixed(ctx, r.runner, codesignVerifyCommand(bundlePath)); err != nil {
		return SignatureInfo{}, fmt.Errorf("%w: code signature did not verify", ErrSelfIdentity)
	}
	display := codesignDisplayCommand(bundlePath)
	result, err := r.runner.Run(ctx, display)
	if err != nil {
		return SignatureInfo{}, fmt.Errorf("%w: %s: %w", ErrFixedCommand, display.Kind, err)
	}
	if err := commandFailed(display.Kind, result); err != nil {
		return SignatureInfo{}, err
	}
	info, err := parseCodesignDisplay(result.Stdout, result.Stderr)
	if err != nil {
		return SignatureInfo{}, err
	}
	entitlements := codesignEntitlementsCommand(bundlePath)
	entResult, err := r.runner.Run(ctx, entitlements)
	if err != nil {
		return SignatureInfo{}, fmt.Errorf("%w: %s: %w", ErrFixedCommand, entitlements.Kind, err)
	}
	if err := commandFailed(entitlements.Kind, entResult); err != nil {
		return SignatureInfo{}, err
	}
	root, err := parseEntitlementsXML(entResult.Stdout)
	if err != nil {
		return SignatureInfo{}, err
	}
	info.AppGroups, info.Sandbox, err = extractEntitlements(root)
	if err != nil {
		return SignatureInfo{}, err
	}
	return info, nil
}

// parseCodesignDisplay parses the verbose display output (printed to stderr).
// It requires the Identifier and TeamIdentifier fields and collects Authority
// lines and the adhoc flag; unknown extra fields are ignored so newer
// codesign output can add lines, but a missing required field is an error.
func parseCodesignDisplay(stdout, stderr []byte) (SignatureInfo, error) {
	text := string(stdout)
	if strings.TrimSpace(string(stderr)) != "" {
		if text != "" {
			text += "\n"
		}
		text += string(stderr)
	}
	var info SignatureInfo
	seenIdentifier, seenTeam := false, false
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimSuffix(raw, "\r")
		switch {
		case strings.HasPrefix(line, "Identifier="):
			value := strings.TrimPrefix(line, "Identifier=")
			if value == "" {
				return SignatureInfo{}, fmt.Errorf("%w: empty signing identifier", ErrMalformedResult)
			}
			if seenIdentifier && info.Identifier != value {
				return SignatureInfo{}, fmt.Errorf("%w: conflicting signing identifiers", ErrMalformedResult)
			}
			info.Identifier = value
			seenIdentifier = true
		case strings.HasPrefix(line, "TeamIdentifier="):
			value := strings.TrimPrefix(line, "TeamIdentifier=")
			if seenTeam && info.TeamID != normalizeTeam(value) {
				return SignatureInfo{}, fmt.Errorf("%w: conflicting team identifiers", ErrMalformedResult)
			}
			info.TeamID = normalizeTeam(value)
			seenTeam = true
		case strings.HasPrefix(line, "Authority="):
			info.Authorities = append(info.Authorities, strings.TrimPrefix(line, "Authority="))
		case strings.HasPrefix(line, "CodeDirectory "):
			if strings.Contains(line, "(adhoc)") {
				info.AdHoc = true
			}
		case line == "Signature=adhoc":
			info.AdHoc = true
		}
	}
	if !seenIdentifier || !seenTeam {
		return SignatureInfo{}, fmt.Errorf("%w: codesign output is missing required fields", ErrMalformedResult)
	}
	return info, nil
}

func normalizeTeam(value string) string {
	value = strings.TrimSpace(value)
	if value == "not set" {
		return ""
	}
	return value
}

func extractEntitlements(root map[string]any) ([]string, bool, error) {
	var groups []string
	if raw, ok := root["com.apple.security.application-groups"]; ok {
		list, ok := raw.([]any)
		if !ok {
			return nil, false, fmt.Errorf("%w: application-groups entitlement is not an array", ErrMalformedResult)
		}
		for _, item := range list {
			value, ok := item.(string)
			if !ok || value == "" {
				return nil, false, fmt.Errorf("%w: application-groups entitlement has a non-string entry", ErrMalformedResult)
			}
			groups = append(groups, value)
		}
	}
	sandbox := false
	if raw, ok := root["com.apple.security.app-sandbox"]; ok {
		value, ok := raw.(bool)
		if !ok {
			return nil, false, fmt.Errorf("%w: app-sandbox entitlement is not a boolean", ErrMalformedResult)
		}
		sandbox = value
	}
	return groups, sandbox, nil
}
