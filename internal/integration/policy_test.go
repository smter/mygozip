package integration

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func validPolicy() Policy {
	return Policy{
		Version:         PolicyVersion,
		ManifestVersion: "manifest-1",
		Language:        LanguageEnglish,
		LegacyExtras:    false,
		CommandIDs:      []string{"archive.open", "archive.extract.smart"},
	}
}

func TestPolicyDefaultsAndResolve(t *testing.T) {
	defaults := DefaultPolicyCommandIDs()
	legacy := LegacyPolicyCommandIDs()
	if len(defaults) != 17 || len(legacy) != 3 {
		t.Fatalf("default/legacy counts = %d/%d, want 17/3", len(defaults), len(legacy))
	}
	for _, id := range defaults {
		if isLegacyOnlyShellCommand(id) {
			t.Fatalf("default group contains legacy-only %q", id)
		}
	}
	for _, id := range legacy {
		if !isLegacyOnlyShellCommand(id) {
			t.Fatalf("legacy group contains non-legacy %q", id)
		}
	}
	p, err := ResolvePolicy(Desired{}, "manifest-1")
	if err != nil {
		t.Fatal(err)
	}
	if p.Version != 1 || p.Language != LanguageEnglish || p.LegacyExtras || !reflect.DeepEqual(p.CommandIDs, defaults) {
		t.Fatalf("default resolved policy = %+v", p)
	}
	data, err := MarshalPolicy(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) > MaxPolicyBytes {
		t.Fatalf("policy bytes = %d", len(data))
	}
	if strings.Contains(string(data), "\n") || strings.Contains(string(data), " ") {
		t.Fatalf("policy JSON is not compact: %q", data)
	}
	if !strings.HasPrefix(string(data), "{\"v\":1,\"manifestVersion\":\"manifest-1\",\"language\":\"en\",\"legacyExtras\":false,\"commandIDs\":[") {
		t.Fatalf("policy field order/schema changed: %s", data)
	}
	got, err := ParsePolicy(data)
	if err != nil || !reflect.DeepEqual(got, p) {
		t.Fatalf("round trip = %+v, %v; want %+v", got, err, p)
	}

	all, err := ResolvePolicy(Desired{LegacyExtras: true, Language: LanguageChineseSimplified}, "manifest-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(all.CommandIDs) != 20 || !all.LegacyExtras || all.Language != LanguageChineseSimplified {
		t.Fatalf("legacy-extras default policy = %+v", all)
	}
	for _, id := range legacy {
		found := false
		for _, got := range all.CommandIDs {
			if got == id {
				found = true
			}
		}
		if !found {
			t.Fatalf("legacy default missing %q", id)
		}
	}
	explicit, err := ResolvePolicy(Desired{
		CommandIDs:   []string{"archive.openWith", "archive.open"},
		LegacyExtras: true,
	}, "manifest-2")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(explicit.CommandIDs, []string{"archive.openWith", "archive.open"}) {
		t.Fatalf("explicit policy command order = %v", explicit.CommandIDs)
	}
	if explicit.Language != LanguageEnglish {
		t.Fatalf("empty language did not resolve to en: %q", explicit.Language)
	}
	if _, err := ResolvePolicy(Desired{CommandIDs: []string{"archive.openWith"}}, "manifest-1"); !errors.Is(err, ErrInvalidDesired) {
		t.Fatalf("legacy-only without extras error = %v, want ErrInvalidDesired", err)
	}
	if _, err := ResolvePolicy(Desired{CommandIDs: []string{"archive.nope"}}, "manifest-1"); !errors.Is(err, ErrInvalidDesired) {
		t.Fatalf("unknown command error = %v, want ErrInvalidDesired", err)
	}
	for _, m := range []string{"", "bad\x00", strings.Repeat("m", 257)} {
		if _, err := ResolvePolicy(Desired{}, m); !errors.Is(err, ErrInvalidPolicy) {
			t.Fatalf("manifest %q error = %v, want ErrInvalidPolicy", m, err)
		}
	}
}

func TestPolicyValidate(t *testing.T) {
	base := validPolicy()
	cases := []struct {
		name string
		mod  func(*Policy)
		want error
	}{
		{"valid", func(p *Policy) {}, nil},
		{"version zero", func(p *Policy) { p.Version = 0 }, ErrInvalidPolicy},
		{"version two", func(p *Policy) { p.Version = 2 }, ErrInvalidPolicy},
		{"manifest empty", func(p *Policy) { p.ManifestVersion = "" }, ErrInvalidPolicy},
		{"manifest control", func(p *Policy) { p.ManifestVersion = "a\nb" }, ErrInvalidPolicy},
		{"manifest too long", func(p *Policy) { p.ManifestVersion = strings.Repeat("m", 257) }, ErrInvalidPolicy},
		{"language empty", func(p *Policy) { p.Language = "" }, ErrInvalidPolicy},
		{"language bad", func(p *Policy) { p.Language = "fr" }, ErrInvalidPolicy},
		{"commands empty", func(p *Policy) { p.CommandIDs = nil }, ErrInvalidPolicy},
		{"commands duplicate", func(p *Policy) { p.CommandIDs = []string{"archive.open", "archive.open"} }, ErrInvalidPolicy},
		{"commands unknown", func(p *Policy) { p.CommandIDs = []string{"file.delete"} }, ErrInvalidPolicy},
		{"commands too many", func(p *Policy) {
			ids := DefaultPolicyCommandIDs()
			ids = append(ids, "archive.open", "archive.test", "archive.extract", "archive.hash.crc32")
			p.CommandIDs = ids
		}, ErrInvalidPolicy},
		{"legacy without extras", func(p *Policy) {
			p.CommandIDs = []string{"archive.openWith"}
			p.LegacyExtras = false
		}, ErrInvalidPolicy},
		{"legacy with extras", func(p *Policy) {
			p.CommandIDs = []string{"archive.openWith", "archive.open"}
			p.LegacyExtras = true
		}, nil},
		{"empty id", func(p *Policy) { p.CommandIDs = []string{""} }, ErrInvalidPolicy},
	}
	for _, tc := range cases {
		p := base
		p.CommandIDs = append([]string(nil), base.CommandIDs...)
		tc.mod(&p)
		err := p.Validate()
		if tc.want == nil {
			if err != nil {
				t.Fatalf("%s: unexpected error %v", tc.name, err)
			}
			continue
		}
		if !errors.Is(err, tc.want) {
			t.Fatalf("%s: error = %v, want %v", tc.name, err, tc.want)
		}
	}
}

func TestParsePolicyStrictSchema(t *testing.T) {
	base := validPolicy()
	baseBytes, err := MarshalPolicy(base)
	if err != nil {
		t.Fatal(err)
	}
	baseJSON := string(baseBytes)
	// Whitespace around otherwise valid JSON is accepted.
	if _, err := ParsePolicy([]byte(" \n" + baseJSON + "\n ")); err != nil {
		t.Fatalf("whitespace-wrapped policy rejected: %v", err)
	}
	// Marshal output is compact and round-trips.
	all, err := ResolvePolicy(Desired{LegacyExtras: true}, "manifest-1")
	if err != nil {
		t.Fatal(err)
	}
	allBytes, err := MarshalPolicy(all)
	if err != nil {
		t.Fatal(err)
	}
	allParsed, err := ParsePolicy(allBytes)
	if err != nil || !reflect.DeepEqual(allParsed, all) {
		t.Fatalf("all-command policy round trip: %+v %v", allParsed, err)
	}

	cases := []struct {
		name string
		data []byte
	}{
		{"too large", []byte(strings.Repeat(" ", MaxPolicyBytes+1))},
		{"not utf8", append([]byte(baseJSON[:len(baseJSON)-1]), 0xff)},
		{"not object", []byte("[]")},
		{"empty", nil},
		{"truncated", []byte(baseJSON[:len(baseJSON)/2])},
		{"trailing object", []byte(baseJSON + "{}")},
		{"trailing text", []byte(baseJSON + "x")},
		{"duplicate v", []byte(`{"v":1,"v":1,"manifestVersion":"m","language":"en","legacyExtras":false,"commandIDs":["archive.open"]}`)},
		{"duplicate commands", []byte(`{"v":1,"manifestVersion":"m","language":"en","legacyExtras":false,"commandIDs":["archive.open"],"commandIDs":["archive.test"]}`)},
		{"unknown field", []byte(`{"v":1,"manifestVersion":"m","language":"en","legacyExtras":false,"commandIDs":["archive.open"],"password":"TOPSECRET"}`)},
		{"missing v", []byte(`{"manifestVersion":"m","language":"en","legacyExtras":false,"commandIDs":["archive.open"]}`)},
		{"missing manifest", []byte(`{"v":1,"language":"en","legacyExtras":false,"commandIDs":["archive.open"]}`)},
		{"missing language", []byte(`{"v":1,"manifestVersion":"m","legacyExtras":false,"commandIDs":["archive.open"]}`)},
		{"missing legacyExtras", []byte(`{"v":1,"manifestVersion":"m","language":"en","commandIDs":["archive.open"]}`)},
		{"missing commands", []byte(`{"v":1,"manifestVersion":"m","language":"en","legacyExtras":false}`)},
		{"null v", []byte(`{"v":null,"manifestVersion":"m","language":"en","legacyExtras":false,"commandIDs":["archive.open"]}`)},
		{"null commands", []byte(`{"v":1,"manifestVersion":"m","language":"en","legacyExtras":false,"commandIDs":null}`)},
		{"null legacyExtras", []byte(`{"v":1,"manifestVersion":"m","language":"en","legacyExtras":null,"commandIDs":["archive.open"]}`)},
		{"v string", []byte(`{"v":"1","manifestVersion":"m","language":"en","legacyExtras":false,"commandIDs":["archive.open"]}`)},
		{"v float", []byte(`{"v":1.0,"manifestVersion":"m","language":"en","legacyExtras":false,"commandIDs":["archive.open"]}`)},
		{"v two", []byte(`{"v":2,"manifestVersion":"m","language":"en","legacyExtras":false,"commandIDs":["archive.open"]}`)},
		{"language number", []byte(`{"v":1,"manifestVersion":"m","language":1,"legacyExtras":false,"commandIDs":["archive.open"]}`)},
		{"legacyExtras string", []byte(`{"v":1,"manifestVersion":"m","language":"en","legacyExtras":"false","commandIDs":["archive.open"]}`)},
		{"commands string", []byte(`{"v":1,"manifestVersion":"m","language":"en","legacyExtras":false,"commandIDs":"archive.open"}`)},
		{"commands null item", []byte(`{"v":1,"manifestVersion":"m","language":"en","legacyExtras":false,"commandIDs":[null]}`)},
		{"commands empty", []byte(`{"v":1,"manifestVersion":"m","language":"en","legacyExtras":false,"commandIDs":[]}`)},
		{"command unknown", []byte(`{"v":1,"manifestVersion":"m","language":"en","legacyExtras":false,"commandIDs":["archive.nope"]}`)},
		{"commands duplicate", []byte(`{"v":1,"manifestVersion":"m","language":"en","legacyExtras":false,"commandIDs":["archive.open","archive.open"]}`)},
		{"legacy without extras", []byte(`{"v":1,"manifestVersion":"m","language":"en","legacyExtras":false,"commandIDs":["archive.openWith"]}`)},
		{"language bad", []byte(`{"v":1,"manifestVersion":"m","language":"fr","legacyExtras":false,"commandIDs":["archive.open"]}`)},
		{"manifest empty", []byte(`{"v":1,"manifestVersion":"","language":"en","legacyExtras":false,"commandIDs":["archive.open"]}`)},
		{"21 commands", []byte(`{"v":1,"manifestVersion":"m","language":"en","legacyExtras":true,"commandIDs":["archive.open","archive.test","archive.extract","archive.extract.here","archive.extract.smart","archive.extract.to","archive.create","archive.create.7z","archive.create.zip","archive.create.andShare","archive.create.7z.andShare","archive.create.zip.andShare","archive.hash.crc32","archive.hash.crc64","archive.hash.sha1","archive.hash.sha256","archive.hash.all","archive.openWith","archive.hash.sha256ToFile","archive.test.checksum","archive.open"]}`)},
	}
	for _, tc := range cases {
		_, err := ParsePolicy(tc.data)
		if !errors.Is(err, ErrInvalidPolicy) {
			t.Fatalf("%s: error = %v, want ErrInvalidPolicy", tc.name, err)
		}
		if strings.Contains(err.Error(), "TOPSECRET") {
			t.Fatalf("%s: error leaks value: %v", tc.name, err)
		}
	}
	// null and wrong types also exercise the strict parser without panicking.
	for _, raw := range []string{"null", "true", "1", "\"x\"", "{}", "[]", "{\"v\":1}"} {
		if _, err := ParsePolicy([]byte(raw)); !errors.Is(err, ErrInvalidPolicy) {
			t.Fatalf("input %q: error = %v, want ErrInvalidPolicy", raw, err)
		}
	}
}
