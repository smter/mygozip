package integrationmac

import (
	"bytes"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// electionState is the parsed PlugInKit user election for one extension
// instance. Only electionUse is represented as an owned item; every other
// value is reported without claiming the extension is enabled.
type electionState string

const (
	electionDefault    electionState = "default"
	electionUse        electionState = "use"
	electionIgnore     electionState = "ignore"
	electionDebugger   electionState = "debugger"
	electionSuperseded electionState = "superseded"
	electionUnknown    electionState = "unknown"
	electionHidden     electionState = "hidden"
)

type extensionInstance struct {
	Identifier string
	Version    string
	Path       string
	Election   electionState
}

var (
	pkUUIDPattern    = regexp.MustCompile(`^[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}$`)
	pkDatePattern    = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2} [+-][0-9]{4}$`)
	pkVersionPattern = regexp.MustCompile(`^[A-Za-z0-9._+-]{1,64}$`)
	pkSummaryPattern = regexp.MustCompile(`^\(([0-9]+) plug-?ins?\)$`)
)

// parsePluginkitMatch strictly parses the stdout of
// "pluginkit -m -A -D -v -i <extension id>". The verbose format is observed
// through the documented pluginkit match mode: an election prefix, then
// identifier(version), UUID, timestamp, and absolute path separated by tabs,
// followed by a summary line. Any unexpected shape, identifier, count mismatch,
// or unknown prefix is an error; the adapter fails closed instead of guessing.
// The private PlugInKit API is not used.
func parsePluginkitMatch(stdout []byte, expectedIdentifier string) ([]extensionInstance, error) {
	fail := func(reason string) ([]extensionInstance, error) {
		return nil, fmt.Errorf("%w: plugin match output %s", ErrMalformedResult, reason)
	}
	if len(stdout) == 0 || len(stdout) > maxCommandOutput {
		return fail("is empty or too large")
	}
	if bytes.IndexByte(stdout, 0) >= 0 {
		return fail("contains NUL")
	}
	lines := strings.Split(strings.TrimSuffix(string(stdout), "\n"), "\n")
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) == 0 {
		return fail("has no summary")
	}
	summary := strings.TrimSpace(lines[len(lines)-1])
	dataLines := lines[:len(lines)-1]
	var expectedCount int
	if summary == "(no matches)" {
		expectedCount = 0
	} else {
		match := pkSummaryPattern.FindStringSubmatch(summary)
		if match == nil {
			return fail("has an unexpected summary line")
		}
		count, err := strconv.Atoi(match[1])
		if err != nil || count < 0 || count > 10000 {
			return fail("has an invalid summary count")
		}
		expectedCount = count
	}
	if len(dataLines) != expectedCount {
		return fail("summary count does not match data lines")
	}
	instances := make([]extensionInstance, 0, len(dataLines))
	for _, raw := range dataLines {
		if raw == "" {
			return fail("contains an empty data line")
		}
		fields := strings.Split(raw, "\t")
		if len(fields) != 4 {
			return fail("has a data line without four fields")
		}
		first := fields[0]
		var election electionState
		var rest string
		if len(first) == 0 {
			return fail("has an empty identifier field")
		}
		switch first[0] {
		case '+':
			election = electionUse
			rest = strings.TrimLeft(first[1:], " ")
			if rest == first[1:] || rest == "" {
				return fail("has a malformed use prefix")
			}
		case '-':
			election = electionIgnore
			rest = strings.TrimLeft(first[1:], " ")
			if rest == first[1:] || rest == "" {
				return fail("has a malformed ignore prefix")
			}
		case '!':
			election = electionDebugger
			rest = strings.TrimLeft(first[1:], " ")
			if rest == first[1:] || rest == "" {
				return fail("has a malformed debugger prefix")
			}
		case '=':
			election = electionSuperseded
			rest = strings.TrimLeft(first[1:], " ")
			if rest == first[1:] || rest == "" {
				return fail("has a malformed superseded prefix")
			}
		case '?':
			election = electionUnknown
			rest = strings.TrimLeft(first[1:], " ")
			if rest == first[1:] || rest == "" {
				return fail("has a malformed unknown prefix")
			}
		case 'H':
			election = electionHidden
			rest = strings.TrimLeft(first[1:], " ")
			if rest == first[1:] || rest == "" {
				return fail("has a malformed hidden prefix")
			}
		case ' ':
			election = electionDefault
			rest = strings.TrimLeft(first, " ")
			if rest == "" {
				return fail("has an empty identifier field")
			}
		default:
			return fail("has an unknown election prefix")
		}
		prefix := expectedIdentifier + "("
		if !strings.HasPrefix(rest, prefix) || !strings.HasSuffix(rest, ")") {
			return fail("does not name the expected extension identifier")
		}
		version := rest[len(prefix) : len(rest)-1]
		if !pkVersionPattern.MatchString(version) {
			return fail("has an unexpected version field")
		}
		if !pkUUIDPattern.MatchString(fields[1]) {
			return fail("has an invalid UUID field")
		}
		if !pkDatePattern.MatchString(fields[2]) {
			return fail("has an invalid timestamp field")
		}
		path := fields[3]
		if !validPathText(path) {
			return fail("has an invalid extension path")
		}
		for _, r := range version + fields[1] + fields[2] + path {
			if r < 0x20 && r != '\t' {
				return fail("contains a control character")
			}
		}
		instances = append(instances, extensionInstance{
			Identifier: expectedIdentifier,
			Version:    version,
			Path:       path,
			Election:   election,
		})
	}
	return instances, nil
}
