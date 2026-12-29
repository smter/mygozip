package archive_test

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"mygozip/internal/archive"
)

const (
	testSnapshot = "cap-1"
	testCommit   = "b41904d1c7d5ea8401af91b107f8f6c9411d3df5"
)

func testBuild() archive.BuildInfo {
	return archive.BuildInfo{
		UpstreamTag:    "7.0.1935.0",
		UpstreamCommit: testCommit,
		Patch:          "mygozip-p0",
		Protocol:       1,
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func mustLevelSet(t *testing.T, levels ...archive.CompressionLevel) archive.LevelSet {
	t.Helper()
	set, err := archive.NewLevelSet(levels...)
	must(t, err)
	return set
}

// testCapabilities mirrors the verified format facts without claiming a build:
// 7z and Zip are writable with different level sets, Tar is Store-only, RAR is
// read-only.
func testCapabilities(t *testing.T) archive.Capabilities {
	t.Helper()
	return archive.Capabilities{
		SnapshotID: testSnapshot,
		Build:      testBuild(),
		Formats: []archive.FormatCapability{
			{
				Format: archive.Format7z, Read: true, Write: true,
				WriteLevels:     mustLevelSet(t, 0, 1, 2, 3, 4, 5, 6, 7, 8, 9),
				WriteCodecs:     []archive.Codec{archive.CodecStore, archive.CodecLZMA, archive.CodecLZMA2, archive.CodecPPMd, archive.CodecBZip2},
				WriteEncryption: []archive.EncryptionSupport{{Mode: archive.EncryptionAES256, HeaderEncryption: true}},
			},
			{
				Format: archive.FormatZip, Read: true, Write: true,
				WriteLevels:     mustLevelSet(t, 0, 1, 3, 5, 7, 9),
				WriteCodecs:     []archive.Codec{archive.CodecStore, archive.CodecDeflate},
				WriteEncryption: []archive.EncryptionSupport{{Mode: archive.EncryptionAES256}, {Mode: archive.EncryptionZipCrypto}},
			},
			{Format: archive.FormatTar, Read: true, Write: true, WriteLevels: mustLevelSet(t, 0)},
			{Format: archive.FormatRar, Read: true},
		},
	}
}

func levelRange(from, to archive.CompressionLevel) []archive.CompressionLevel {
	levels := make([]archive.CompressionLevel, 0, int(to)-int(from)+1)
	for level := int(from); level <= int(to); level++ {
		levels = append(levels, archive.CompressionLevel(level))
	}
	return levels
}

// nativeLevelCapabilities adds Brotli and Lizard handler ranges as schema
// fixtures; it does not claim either handler is built or available.
func nativeLevelCapabilities(t *testing.T) archive.Capabilities {
	t.Helper()
	caps := testCapabilities(t)
	caps.Formats = append(caps.Formats,
		archive.FormatCapability{
			Format: archive.FormatBrotli, Read: true, Write: true,
			WriteLevels: mustLevelSet(t, levelRange(0, 11)...),
		},
		archive.FormatCapability{
			Format: archive.FormatLizard, Read: true, Write: true,
			WriteLevels: mustLevelSet(t, levelRange(10, 49)...),
		},
	)
	return caps
}

func resolved7zParameters(t *testing.T, level archive.LevelSelection) *archive.ResolvedParameters {
	t.Helper()
	omit, err := archive.NewAutoOmitParameter("fb")
	must(t, err)
	sendDefault, err := archive.NewAutoSendDefaultParameter("memuse", "80%")
	must(t, err)
	custom, err := archive.NewCustomParameter("d", "64MiB")
	must(t, err)
	return &archive.ResolvedParameters{
		Codec:      archive.CodecLZMA2,
		Level:      level,
		Encryption: archive.Encryption{Mode: archive.EncryptionAES256, EncryptHeaders: true},
		Parameters: []archive.ParameterValue{omit, sendDefault, custom},
	}
}

func selection(t *testing.T, level archive.CompressionLevel) archive.LevelSelection {
	t.Helper()
	sel, err := archive.ExplicitLevel(level)
	must(t, err)
	return sel
}

func createPlan(t *testing.T, format archive.Format, params *archive.ResolvedParameters) archive.OperationPlan {
	t.Helper()
	dir := t.TempDir()
	return archive.OperationPlan{
		PlanID: "plan-create-1", SnapshotID: testSnapshot, Build: testBuild(),
		Operation: archive.OperationCreate, Format: format,
		Source: archive.Source{
			Inputs:      []string{filepath.Join(dir, "input.txt")},
			Fingerprint: "sha256:input-fingerprint",
		},
		Target:     archive.Target{Root: dir, Name: "out." + string(format)},
		Parameters: params,
		Overwrite:  archive.OverwriteAsk,
	}
}

func extractPlan(t *testing.T, format archive.Format) archive.OperationPlan {
	t.Helper()
	dir := t.TempDir()
	ref := archive.ArchiveRef{Path: filepath.Join(dir, "input."+string(format))}
	return archive.OperationPlan{
		PlanID: "plan-extract-1", SnapshotID: testSnapshot, Build: testBuild(),
		Operation: archive.OperationExtract, Format: format,
		Source:    archive.Source{Archive: &ref, Fingerprint: "sha256:archive-fingerprint"},
		Target:    archive.Target{Root: dir},
		Overwrite: archive.OverwriteAsk,
	}
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func propertyValue(plan archive.OperationPlan, key string) (string, bool) {
	if plan.Parameters == nil {
		return "", false
	}
	for _, prop := range plan.Parameters.Properties() {
		if prop.Key == key {
			return prop.Value, true
		}
	}
	return "", false
}

func TestCompressionLevelDistinguishesMaximumFromUltra(t *testing.T) {
	if archive.LevelMaximum != 7 || archive.LevelUltra != 9 || archive.LevelNormal != 5 {
		t.Fatalf("level constants changed: maximum=%d ultra=%d normal=%d",
			archive.LevelMaximum, archive.LevelUltra, archive.LevelNormal)
	}
	if archive.LevelMaximum == archive.LevelUltra {
		t.Fatal("Maximum and Ultra must be different levels")
	}
	if !archive.LevelMaximum.IsMaximum() || archive.LevelMaximum.IsUltra() {
		t.Errorf("Maximum must report exactly Maximum: isMaximum=%v isUltra=%v",
			archive.LevelMaximum.IsMaximum(), archive.LevelMaximum.IsUltra())
	}
	if !archive.LevelUltra.IsUltra() || archive.LevelUltra.IsMaximum() {
		t.Errorf("Ultra must report exactly Ultra: isUltra=%v isMaximum=%v",
			archive.LevelUltra.IsUltra(), archive.LevelUltra.IsMaximum())
	}
	for level := 0; level <= 49; level++ {
		if !archive.CompressionLevel(level).Valid() {
			t.Errorf("level %d should be valid", level)
		}
	}
	for _, level := range []archive.CompressionLevel{50, 51, 100, 255} {
		if level.Valid() {
			t.Errorf("level %d should be invalid", level)
		}
		if _, err := archive.ExplicitLevel(level); !errors.Is(err, archive.ErrInvalid) {
			t.Errorf("ExplicitLevel(%d) error = %v, want ErrInvalid", level, err)
		}
	}
}

func TestLevelSetRejectsLevelsOutsideScale(t *testing.T) {
	set := mustLevelSet(t, archive.LevelStore, 5, archive.LevelMaximum, archive.LevelUltra)
	for _, level := range []archive.CompressionLevel{0, 5, 7, 9} {
		if !set.Contains(level) {
			t.Errorf("set should contain %d", level)
		}
	}
	for _, level := range []archive.CompressionLevel{1, 2, 3, 4, 6, 8, 10} {
		if set.Contains(level) {
			t.Errorf("set should not contain %d", level)
		}
	}
	if got, want := set.Levels(), []archive.CompressionLevel{0, 5, 7, 9}; !reflect.DeepEqual(got, want) {
		t.Errorf("Levels() = %v, want %v", got, want)
	}
	empty, err := archive.NewLevelSet()
	must(t, err)
	if !empty.Empty() || empty.Contains(0) {
		t.Errorf("empty set should be empty and contain nothing")
	}
	if _, err := archive.NewLevelSet(7, 50); !errors.Is(err, archive.ErrInvalid) {
		t.Errorf("NewLevelSet(7, 50) error = %v, want ErrInvalid", err)
	}
	if err := archive.LevelSet(1 << 50).Validate(); !errors.Is(err, archive.ErrInvalid) {
		t.Errorf("LevelSet with bit above 49: error = %v, want ErrInvalid", err)
	}
	if err := archive.LevelSet(1 << 9).Validate(); err != nil {
		t.Errorf("LevelSet with Ultra bit should be valid: %v", err)
	}
	if err := archive.LevelSet(1 << 49).Validate(); err != nil {
		t.Errorf("LevelSet with native level 49 bit should be valid: %v", err)
	}
}

func TestLevelSelectionSendsXOnlyWhenExplicit(t *testing.T) {
	auto := archive.AutoLevel()
	if !auto.IsAuto() {
		t.Error("AutoLevel must be automatic")
	}
	if _, ok := auto.Level(); ok {
		t.Error("AutoLevel must not expose a level")
	}
	if _, ok := auto.Property(); ok {
		t.Error("Auto level must not send an x property")
	}
	cases := []struct {
		name  string
		level archive.CompressionLevel
		want  archive.Property
	}{
		{"store", archive.LevelStore, archive.Property{Key: "x", Value: "0"}},
		{"normal", archive.LevelNormal, archive.Property{Key: "x", Value: "5"}},
		{"maximum", archive.LevelMaximum, archive.Property{Key: "x", Value: "7"}},
		{"ultra", archive.LevelUltra, archive.Property{Key: "x", Value: "9"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sel := selection(t, tc.level)
			if sel.IsAuto() {
				t.Fatal("explicit level must not be automatic")
			}
			got, ok := sel.Level()
			if !ok || got != tc.level {
				t.Fatalf("Level() = %d, %v; want %d, true", got, ok, tc.level)
			}
			prop, ok := sel.Property()
			if !ok || prop != tc.want {
				t.Fatalf("Property() = %+v, %v; want %+v, true", prop, ok, tc.want)
			}
		})
	}
}

func TestLevelSelectionHonorsAllowedLevelSet(t *testing.T) {
	all := mustLevelSet(t, 0, 1, 2, 3, 4, 5, 6, 7, 8, 9)
	zip := mustLevelSet(t, 0, 1, 3, 5, 7, 9)
	tar := mustLevelSet(t, 0)
	max := selection(t, archive.LevelMaximum)
	ultra := selection(t, archive.LevelUltra)
	normal := selection(t, archive.LevelNormal)
	two := selection(t, 2)
	store := selection(t, archive.LevelStore)
	cases := []struct {
		name      string
		selection archive.LevelSelection
		allowed   archive.LevelSet
		wantErr   error
	}{
		{"auto on empty set", archive.AutoLevel(), 0, nil},
		{"auto on tar", archive.AutoLevel(), tar, nil},
		{"maximum on full set", max, all, nil},
		{"maximum on zip", max, zip, nil},
		{"ultra on zip", ultra, zip, nil},
		{"maximum on tar", max, tar, archive.ErrUnsupported},
		{"normal on tar", normal, tar, archive.ErrUnsupported},
		{"level two on zip", two, zip, archive.ErrUnsupported},
		{"store on tar", store, tar, nil},
		{"store on empty set", store, 0, archive.ErrUnsupported},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.selection.Validate(tc.allowed)
			if tc.wantErr == nil {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("Validate() = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestLevelSelectionJSONRoundTrip(t *testing.T) {
	cases := []struct {
		name string
		sel  archive.LevelSelection
		want string
	}{
		{"auto", archive.AutoLevel(), `"auto"`},
		{"store", selection(t, archive.LevelStore), `0`},
		{"maximum", selection(t, archive.LevelMaximum), `7`},
		{"ultra", selection(t, archive.LevelUltra), `9`},
		{"brotli native", selection(t, 11), `11`},
		{"lizard native", selection(t, 49), `49`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			data, err := json.Marshal(tc.sel)
			must(t, err)
			if string(data) != tc.want {
				t.Fatalf("Marshal() = %s, want %s", data, tc.want)
			}
			var decoded archive.LevelSelection
			must(t, json.Unmarshal(data, &decoded))
			if decoded != tc.sel {
				t.Fatalf("round trip = %+v, want %+v", decoded, tc.sel)
			}
		})
	}
	for _, raw := range []string{`50`, `-1`, `256`, `"7"`, `null`, `"AUTO"`, `1.5`, `true`} {
		var sel archive.LevelSelection
		if err := json.Unmarshal([]byte(raw), &sel); err == nil {
			t.Errorf("Unmarshal(%s) should fail, got %+v", raw, sel)
		}
	}
}

func TestParameterStatesStayDistinct(t *testing.T) {
	omit, err := archive.NewAutoOmitParameter("fb")
	must(t, err)
	if omit.State != archive.AutoOmit || omit.Value != "" {
		t.Fatalf("omit parameter = %+v, want state omit with no value", omit)
	}
	if _, ok := omit.Property(); ok {
		t.Error("omitted parameter must not produce a property")
	}
	must(t, omit.Validate())

	defaulted, err := archive.NewAutoSendDefaultParameter("memuse", "80%")
	must(t, err)
	if defaulted.State != archive.AutoSendDefault || defaulted.Value != "80%" {
		t.Fatalf("sendDefault parameter = %+v", defaulted)
	}
	defaultProp, ok := defaulted.Property()
	if !ok || defaultProp != (archive.Property{Key: "memuse", Value: "80%"}) {
		t.Fatalf("sendDefault property = %+v, %v", defaultProp, ok)
	}
	must(t, defaulted.Validate())

	custom, err := archive.NewCustomParameter("memuse", "80%")
	must(t, err)
	if custom.State != archive.Custom {
		t.Fatalf("custom state = %q, want custom", custom.State)
	}
	customProp, ok := custom.Property()
	if !ok || customProp != defaultProp {
		t.Fatalf("custom property = %+v, %v; want same sent value as default", customProp, ok)
	}
	if defaulted.State == custom.State {
		t.Fatal("sendDefault and custom must not collapse into one state")
	}
	defaultJSON, err := json.Marshal(defaulted)
	must(t, err)
	customJSON, err := json.Marshal(custom)
	must(t, err)
	if !strings.Contains(string(defaultJSON), `"state":"sendDefault"`) {
		t.Errorf("sendDefault JSON = %s", defaultJSON)
	}
	if !strings.Contains(string(customJSON), `"state":"custom"`) {
		t.Errorf("custom JSON = %s", customJSON)
	}
}

func TestParameterValidationRejectsInvalidStates(t *testing.T) {
	cases := []struct {
		name string
		pv   archive.ParameterValue
		want error
	}{
		{"zero value", archive.ParameterValue{}, archive.ErrInvalid},
		{"unknown state", archive.ParameterValue{Key: "d", State: "auto", Value: "1"}, archive.ErrInvalid},
		{"omit with value", archive.ParameterValue{Key: "d", State: archive.AutoOmit, Value: "1"}, archive.ErrInvalid},
		{"sendDefault without value", archive.ParameterValue{Key: "memuse", State: archive.AutoSendDefault}, archive.ErrInvalid},
		{"custom without value", archive.ParameterValue{Key: "d", State: archive.Custom}, archive.ErrInvalid},
		{"custom blank value", archive.ParameterValue{Key: "d", State: archive.Custom, Value: " "}, archive.ErrInvalid},
		{"value with equals", archive.ParameterValue{Key: "d", State: archive.Custom, Value: "a=b"}, archive.ErrInvalid},
		{"reserved level key", archive.ParameterValue{Key: "x", State: archive.Custom, Value: "7"}, archive.ErrInvalid},
		{"reserved method key", archive.ParameterValue{Key: "m", State: archive.Custom, Value: "LZMA2"}, archive.ErrInvalid},
		{"uppercase key", archive.ParameterValue{Key: "D", State: archive.Custom, Value: "64MiB"}, archive.ErrInvalid},
		{"key with space", archive.ParameterValue{Key: "d size", State: archive.Custom, Value: "1"}, archive.ErrInvalid},
		{"empty key", archive.ParameterValue{Key: "", State: archive.Custom, Value: "1"}, archive.ErrInvalid},
		{"password key", archive.ParameterValue{Key: "password", State: archive.Custom, Value: "hunter2"}, archive.ErrCredentialParameter},
		{"passwd key", archive.ParameterValue{Key: "passwd", State: archive.Custom, Value: "hunter2"}, archive.ErrCredentialParameter},
		{"pwd key", archive.ParameterValue{Key: "pwd", State: archive.Custom, Value: "hunter2"}, archive.ErrCredentialParameter},
		{"secret key", archive.ParameterValue{Key: "secret", State: archive.Custom, Value: "hunter2"}, archive.ErrCredentialParameter},
		{"cli p key", archive.ParameterValue{Key: "p", State: archive.Custom, Value: "hunter2"}, archive.ErrCredentialParameter},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.pv.Validate()
			if !errors.Is(err, tc.want) {
				t.Fatalf("Validate() = %v, want %v", err, tc.want)
			}
		})
	}

	for _, key := range []string{"password", "passwd", "pwd", "secret", "p"} {
		if _, err := archive.NewCustomParameter(key, "hunter2"); !errors.Is(err, archive.ErrCredentialParameter) {
			t.Errorf("NewCustomParameter(%q) error = %v, want ErrCredentialParameter", key, err)
		}
		if _, err := archive.NewAutoOmitParameter(key); !errors.Is(err, archive.ErrCredentialParameter) {
			t.Errorf("NewAutoOmitParameter(%q) error = %v, want ErrCredentialParameter", key, err)
		}
	}
	// Legitimate method parameters must not be mistaken for password channels.
	for _, key := range []string{"pass", "mem", "memuse", "lc", "o", "b"} {
		if _, err := archive.NewCustomParameter(key, "2"); err != nil {
			t.Errorf("NewCustomParameter(%q, 2) = %v, want nil", key, err)
		}
	}
	if _, err := archive.NewAutoSendDefaultParameter("pass", "2"); err != nil {
		t.Errorf("pass as a sendDefault parameter should be allowed: %v", err)
	}
}

func TestResolvedParametersPropertiesAndOmitted(t *testing.T) {
	params := resolved7zParameters(t, selection(t, archive.LevelMaximum))
	wantProperties := []archive.Property{
		{Key: "x", Value: "7"},
		{Key: "m", Value: "LZMA2"},
		{Key: "memuse", Value: "80%"},
		{Key: "d", Value: "64MiB"},
	}
	if got := params.Properties(); !reflect.DeepEqual(got, wantProperties) {
		t.Errorf("Properties() = %+v, want %+v", got, wantProperties)
	}
	if got, want := params.Omitted(), []string{"fb"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Omitted() = %v, want %v", got, want)
	}
	if err := params.Validate(); err != nil {
		t.Errorf("Validate() = %v, want nil", err)
	}

	omit, err := archive.NewAutoOmitParameter("fb")
	must(t, err)
	sendDefault, err := archive.NewAutoSendDefaultParameter("memuse", "80%")
	must(t, err)
	allAuto := archive.ResolvedParameters{
		Level:      archive.AutoLevel(),
		Encryption: archive.Encryption{Mode: archive.EncryptionNone},
		Parameters: []archive.ParameterValue{omit, sendDefault},
	}
	if got, want := allAuto.Properties(), []archive.Property{{Key: "memuse", Value: "80%"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("all-Auto Properties() = %+v, want %+v (only sendDefault is sent)", got, want)
	}
	if got, want := allAuto.Omitted(), []string{"x", "m", "fb"}; !reflect.DeepEqual(got, want) {
		t.Errorf("all-Auto Omitted() = %v, want %v", got, want)
	}
	if contains(allAuto.Omitted(), "memuse") {
		t.Error("sendDefault parameter must not be reported as omitted")
	}

	autoLevelExplicitMethod := archive.ResolvedParameters{
		Codec:      archive.CodecDeflate,
		Level:      archive.AutoLevel(),
		Encryption: archive.Encryption{Mode: archive.EncryptionNone},
	}
	if got, want := autoLevelExplicitMethod.Properties(), []archive.Property{{Key: "m", Value: "Deflate"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("Properties() = %+v, want %+v", got, want)
	}
	if got, want := autoLevelExplicitMethod.Omitted(), []string{"x"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Omitted() = %v, want %v", got, want)
	}
}

func TestResolvedParametersRejectDuplicateKeys(t *testing.T) {
	first, err := archive.NewCustomParameter("d", "1KiB")
	must(t, err)
	second, err := archive.NewCustomParameter("d", "2KiB")
	must(t, err)
	params := archive.ResolvedParameters{
		Level:      archive.AutoLevel(),
		Encryption: archive.Encryption{Mode: archive.EncryptionNone},
		Parameters: []archive.ParameterValue{first, second},
	}
	if err := params.Validate(); !errors.Is(err, archive.ErrInvalid) {
		t.Fatalf("duplicate key: error = %v, want ErrInvalid", err)
	}
}

func TestEncryptionValidation(t *testing.T) {
	for _, mode := range []archive.EncryptionMode{archive.EncryptionNone, archive.EncryptionAES256, archive.EncryptionZipCrypto} {
		if !mode.Valid() {
			t.Errorf("mode %q should be valid", mode)
		}
	}
	for _, mode := range []archive.EncryptionMode{"", "aes128", "zipcrypto", "ZIPCRYPTO"} {
		if mode.Valid() {
			t.Errorf("mode %q should be invalid", mode)
		}
		if err := (archive.Encryption{Mode: mode}).Validate(); !errors.Is(err, archive.ErrInvalid) {
			t.Errorf("Encryption{%q}.Validate() = %v, want ErrInvalid", mode, err)
		}
	}
	valid := []archive.Encryption{
		{Mode: archive.EncryptionNone},
		{Mode: archive.EncryptionAES256},
		{Mode: archive.EncryptionAES256, EncryptHeaders: true},
		{Mode: archive.EncryptionZipCrypto},
	}
	for _, enc := range valid {
		if err := enc.Validate(); err != nil {
			t.Errorf("Encryption%+v.Validate() = %v, want nil", enc, err)
		}
	}
	invalid := []archive.Encryption{
		{Mode: archive.EncryptionNone, EncryptHeaders: true},
		{Mode: archive.EncryptionZipCrypto, EncryptHeaders: true},
	}
	for _, enc := range invalid {
		if err := enc.Validate(); !errors.Is(err, archive.ErrInvalid) {
			t.Errorf("Encryption%+v.Validate() = %v, want ErrInvalid", enc, err)
		}
	}
}

func TestPlanMaximumUltraAndAutoProperties(t *testing.T) {
	caps := testCapabilities(t)
	maxPlan := createPlan(t, archive.Format7z, resolved7zParameters(t, selection(t, archive.LevelMaximum)))
	ultraPlan := createPlan(t, archive.Format7z, resolved7zParameters(t, selection(t, archive.LevelUltra)))
	must(t, maxPlan.ValidateAgainst(caps))
	must(t, ultraPlan.ValidateAgainst(caps))

	if got, ok := propertyValue(maxPlan, "x"); !ok || got != "7" {
		t.Errorf("Maximum must send x=7, got %q (present=%v)", got, ok)
	}
	if got, ok := propertyValue(ultraPlan, "x"); !ok || got != "9" {
		t.Errorf("Ultra must send x=9, got %q (present=%v)", got, ok)
	}
	for name, plan := range map[string]archive.OperationPlan{"maximum": maxPlan, "ultra": ultraPlan} {
		if contains(plan.Parameters.Omitted(), "x") {
			t.Errorf("%s: explicit level must not be listed as omitted", name)
		}
	}

	omit, err := archive.NewAutoOmitParameter("fb")
	must(t, err)
	sendDefault, err := archive.NewAutoSendDefaultParameter("memuse", "80%")
	must(t, err)
	autoPlan := createPlan(t, archive.Format7z, &archive.ResolvedParameters{
		Codec:      archive.CodecLZMA2,
		Level:      archive.AutoLevel(),
		Encryption: archive.Encryption{Mode: archive.EncryptionNone},
		Parameters: []archive.ParameterValue{omit, sendDefault},
	})
	must(t, autoPlan.ValidateAgainst(caps))
	if _, ok := propertyValue(autoPlan, "x"); ok {
		t.Error("Auto level must not send x")
	}
	if !contains(autoPlan.Parameters.Omitted(), "x") {
		t.Error("Auto level must report x as omitted")
	}
	if got, ok := propertyValue(autoPlan, "memuse"); !ok || got != "80%" {
		t.Errorf("Auto sendDefault memuse must send 80%%, got %q (present=%v)", got, ok)
	}
	if contains(autoPlan.Parameters.Omitted(), "memuse") {
		t.Error("Auto sendDefault memuse must not be reported as omitted")
	}
	if _, ok := propertyValue(autoPlan, "fb"); ok {
		t.Error("AutoOmit fb must not be sent")
	}
	if !contains(autoPlan.Parameters.Omitted(), "fb") {
		t.Error("AutoOmit fb must be reported as omitted")
	}

	autoMethod := createPlan(t, archive.Format7z, &archive.ResolvedParameters{
		Level:      selection(t, archive.LevelNormal),
		Encryption: archive.Encryption{Mode: archive.EncryptionNone},
	})
	must(t, autoMethod.ValidateAgainst(caps))
	if _, ok := propertyValue(autoMethod, "m"); ok {
		t.Error("Auto method must not send m")
	}
	if !contains(autoMethod.Parameters.Omitted(), "m") {
		t.Error("Auto method must report m as omitted")
	}
}

func TestPlanJSONRoundTripIsSerializable(t *testing.T) {
	caps := testCapabilities(t)
	plan := createPlan(t, archive.Format7z, resolved7zParameters(t, selection(t, archive.LevelMaximum)))
	plan.Warnings = []archive.Warning{{Code: "weak-encryption", Message: "ZipCrypto is weak"}}
	must(t, plan.ValidateAgainst(caps))

	data, err := json.Marshal(plan)
	must(t, err)
	text := string(data)
	for _, want := range []string{
		`"level":7`,
		`"state":"omit"`,
		`"state":"sendDefault"`,
		`"state":"custom"`,
		`"mode":"aes256"`,
		`"encryptHeaders":true`,
		`"key":"memuse"`,
		`"value":"80%"`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("plan JSON missing %s: %s", want, text)
		}
	}
	for _, forbidden := range []string{`"password"`, `"secret"`, "hunter2"} {
		if strings.Contains(strings.ToLower(text), forbidden) {
			t.Errorf("plan JSON must not contain %q: %s", forbidden, text)
		}
	}

	var decoded archive.OperationPlan
	must(t, json.Unmarshal(data, &decoded))
	must(t, decoded.ValidateAgainst(caps))
	if !reflect.DeepEqual(decoded.Parameters.Properties(), plan.Parameters.Properties()) {
		t.Errorf("decoded properties = %+v, want %+v", decoded.Parameters.Properties(), plan.Parameters.Properties())
	}
	if !reflect.DeepEqual(decoded.Parameters.Omitted(), plan.Parameters.Omitted()) {
		t.Errorf("decoded omitted = %v, want %v", decoded.Parameters.Omitted(), plan.Parameters.Omitted())
	}

	autoPlan := createPlan(t, archive.Format7z, &archive.ResolvedParameters{
		Level:      archive.AutoLevel(),
		Encryption: archive.Encryption{Mode: archive.EncryptionNone},
	})
	autoJSON, err := json.Marshal(autoPlan)
	must(t, err)
	if !strings.Contains(string(autoJSON), `"level":"auto"`) {
		t.Errorf("Auto level must serialize as \"auto\": %s", autoJSON)
	}
}

func TestPlanNeverCarriesPasswordInParameters(t *testing.T) {
	if _, err := archive.NewCustomParameter("password", "hunter2"); !errors.Is(err, archive.ErrCredentialParameter) {
		t.Fatalf("NewCustomParameter(password) error = %v, want ErrCredentialParameter", err)
	}
	plan := createPlan(t, archive.Format7z, &archive.ResolvedParameters{
		Codec:      archive.CodecLZMA2,
		Level:      selection(t, archive.LevelMaximum),
		Encryption: archive.Encryption{Mode: archive.EncryptionAES256, EncryptHeaders: true},
		Parameters: []archive.ParameterValue{{Key: "password", State: archive.Custom, Value: "hunter2"}},
	})
	if err := plan.ValidateAgainst(testCapabilities(t)); !errors.Is(err, archive.ErrCredentialParameter) {
		t.Fatalf("plan with password parameter: error = %v, want ErrCredentialParameter", err)
	}
}

func TestPlanValidateRejectsMalformedCreate(t *testing.T) {
	max := selection(t, archive.LevelMaximum)
	base := func() archive.OperationPlan {
		return createPlan(t, archive.Format7z, resolved7zParameters(t, max))
	}
	cases := []struct {
		name   string
		mutate func(*archive.OperationPlan)
		want   error
	}{
		{"missing plan id", func(p *archive.OperationPlan) { p.PlanID = "" }, archive.ErrInvalid},
		{"missing snapshot", func(p *archive.OperationPlan) { p.SnapshotID = "" }, archive.ErrInvalid},
		{"invalid build", func(p *archive.OperationPlan) { p.Build.Protocol = 0 }, archive.ErrInvalid},
		{"unknown operation", func(p *archive.OperationPlan) { p.Operation = "delete" }, archive.ErrInvalid},
		{"invalid format", func(p *archive.OperationPlan) { p.Format = "ZIP" }, archive.ErrInvalid},
		{"unknown overwrite policy", func(p *archive.OperationPlan) { p.Overwrite = "always" }, archive.ErrInvalid},
		{"missing fingerprint", func(p *archive.OperationPlan) { p.Source.Fingerprint = "" }, archive.ErrInvalid},
		{"create with archive source", func(p *archive.OperationPlan) {
			p.Source.Archive = &archive.ArchiveRef{Path: filepath.Join(t.TempDir(), "x.7z")}
		}, archive.ErrInvalid},
		{"create without inputs", func(p *archive.OperationPlan) { p.Source.Inputs = nil }, archive.ErrInvalid},
		{"create with relative input", func(p *archive.OperationPlan) { p.Source.Inputs = []string{"input.txt"} }, archive.ErrInvalid},
		{"create with duplicate input", func(p *archive.OperationPlan) {
			p.Source.Inputs = []string{p.Source.Inputs[0], p.Source.Inputs[0]}
		}, archive.ErrInvalid},
		{"create missing output name", func(p *archive.OperationPlan) { p.Target.Name = "" }, archive.ErrInvalid},
		{"target name escapes root", func(p *archive.OperationPlan) { p.Target.Name = "../out.7z" }, archive.ErrInvalid},
		{"target name has separator", func(p *archive.OperationPlan) { p.Target.Name = "sub/out.7z" }, archive.ErrInvalid},
		{"target relative root", func(p *archive.OperationPlan) { p.Target.Root = "out" }, archive.ErrInvalid},
		{"create missing parameters", func(p *archive.OperationPlan) { p.Parameters = nil }, archive.ErrInvalid},
		{"empty warning code", func(p *archive.OperationPlan) {
			p.Warnings = []archive.Warning{{Code: "  "}}
		}, archive.ErrInvalid},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plan := base()
			tc.mutate(&plan)
			if err := plan.Validate(); !errors.Is(err, tc.want) {
				t.Fatalf("Validate() = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestPlanValidateRejectsMalformedExtractAndReadOps(t *testing.T) {
	max := selection(t, archive.LevelMaximum)
	cases := []struct {
		name   string
		mutate func(*archive.OperationPlan)
		want   error
	}{
		{"extract without archive", func(p *archive.OperationPlan) { p.Source.Archive = nil }, archive.ErrInvalid},
		{"extract with inputs", func(p *archive.OperationPlan) {
			p.Source.Inputs = []string{filepath.Join(t.TempDir(), "a.txt")}
		}, archive.ErrInvalid},
		{"extract with compression parameters", func(p *archive.OperationPlan) {
			p.Parameters = resolved7zParameters(t, max)
		}, archive.ErrInvalid},
		{"extract missing target root", func(p *archive.OperationPlan) { p.Target = archive.Target{} }, archive.ErrInvalid},
		{"extract container escapes root", func(p *archive.OperationPlan) { p.Target.Name = "../escape" }, archive.ErrInvalid},
		{"unknown format", func(p *archive.OperationPlan) { p.Format = "" }, archive.ErrInvalid},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plan := extractPlan(t, archive.Format7z)
			tc.mutate(&plan)
			if err := plan.Validate(); !errors.Is(err, tc.want) {
				t.Fatalf("Validate() = %v, want %v", err, tc.want)
			}
		})
	}

	// Test has no destination and must not carry compression parameters.
	dir := t.TempDir()
	ref := archive.ArchiveRef{Path: filepath.Join(dir, "input.7z")}
	testPlan := archive.OperationPlan{
		PlanID: "plan-test-1", SnapshotID: testSnapshot, Build: testBuild(),
		Operation: archive.OperationTest, Format: archive.Format7z,
		Source:    archive.Source{Archive: &ref, Fingerprint: "sha256:archive-fingerprint"},
		Overwrite: archive.OverwriteAsk,
	}
	if err := testPlan.Validate(); err != nil {
		t.Fatalf("valid test plan: %v", err)
	}
}

func TestPlanValidateAgainstCapabilities(t *testing.T) {
	caps := testCapabilities(t)
	max := selection(t, archive.LevelMaximum)
	params := func(level archive.LevelSelection, codec archive.Codec, encryption archive.Encryption) *archive.ResolvedParameters {
		return &archive.ResolvedParameters{Level: level, Codec: codec, Encryption: encryption}
	}
	none := archive.Encryption{Mode: archive.EncryptionNone}
	aes := archive.Encryption{Mode: archive.EncryptionAES256}
	aesHeaders := archive.Encryption{Mode: archive.EncryptionAES256, EncryptHeaders: true}
	zipCrypto := archive.Encryption{Mode: archive.EncryptionZipCrypto}
	modifyPlan := func(format archive.Format) archive.OperationPlan {
		dir := t.TempDir()
		ref := archive.ArchiveRef{Path: filepath.Join(dir, "input."+string(format))}
		return archive.OperationPlan{
			PlanID: "plan-modify-1", SnapshotID: testSnapshot, Build: testBuild(),
			Operation: archive.OperationModify, Format: format,
			Source:    archive.Source{Archive: &ref, Fingerprint: "sha256:archive-fingerprint"},
			Overwrite: archive.OverwriteAsk,
		}
	}

	readMostlyCaps := testCapabilities(t)
	readMostlyCaps.Formats = append(readMostlyCaps.Formats, archive.FormatCapability{
		Format: archive.FormatGZip, Read: false, Write: true,
	})
	if err := readMostlyCaps.Validate(); err != nil {
		t.Fatalf("readMostlyCaps should be structurally valid: %v", err)
	}

	cases := []struct {
		name string
		plan archive.OperationPlan
		caps archive.Capabilities
		want error
	}{
		{"7z Maximum with LZMA2 and AES headers", createPlan(t, archive.Format7z, params(max, archive.CodecLZMA2, aesHeaders)), caps, nil},
		{"zip Maximum with Deflate", createPlan(t, archive.FormatZip, params(max, archive.CodecDeflate, none)), caps, nil},
		{"zip Store level", createPlan(t, archive.FormatZip, params(selection(t, archive.LevelStore), archive.CodecDeflate, none)), caps, nil},
		{"zip ZipCrypto", createPlan(t, archive.FormatZip, params(max, archive.CodecDeflate, zipCrypto)), caps, nil},
		{"zip AES without header encryption", createPlan(t, archive.FormatZip, params(max, archive.CodecDeflate, aes)), caps, nil},
		{"tar Auto level", createPlan(t, archive.FormatTar, params(archive.AutoLevel(), "", none)), caps, nil},
		{"tar Store level", createPlan(t, archive.FormatTar, params(selection(t, archive.LevelStore), "", none)), caps, nil},
		{"extract RAR", extractPlan(t, archive.FormatRar), caps, nil},
		{"modify 7z", modifyPlan(archive.Format7z), caps, nil},
		{"tar Maximum", createPlan(t, archive.FormatTar, params(max, "", none)), caps, archive.ErrUnsupported},
		{"tar Normal", createPlan(t, archive.FormatTar, params(selection(t, archive.LevelNormal), "", none)), caps, archive.ErrUnsupported},
		{"zip level 2", createPlan(t, archive.FormatZip, params(selection(t, 2), archive.CodecDeflate, none)), caps, archive.ErrUnsupported},
		{"7z unavailable codec", createPlan(t, archive.Format7z, params(max, archive.CodecBrotli, none)), caps, archive.ErrUnsupported},
		{"zip LZMA2 method", createPlan(t, archive.FormatZip, params(max, archive.CodecLZMA2, none)), caps, archive.ErrUnsupported},
		{"tar explicit method", createPlan(t, archive.FormatTar, params(archive.AutoLevel(), archive.CodecStore, none)), caps, archive.ErrUnsupported},
		{"7z ZipCrypto", createPlan(t, archive.Format7z, params(max, archive.CodecLZMA2, zipCrypto)), caps, archive.ErrUnsupported},
		{"zip header encryption", createPlan(t, archive.FormatZip, params(max, archive.CodecDeflate, aesHeaders)), caps, archive.ErrUnsupported},
		{"tar AES", createPlan(t, archive.FormatTar, params(archive.AutoLevel(), "", aes)), caps, archive.ErrUnsupported},
		{"create RAR read-only", createPlan(t, archive.FormatRar, params(archive.AutoLevel(), "", none)), caps, archive.ErrUnsupported},
		{"modify RAR read-only", modifyPlan(archive.FormatRar), caps, archive.ErrUnsupported},
		{"extract format not in snapshot", extractPlan(t, archive.FormatZstd), caps, archive.ErrUnsupported},
		{"extract format not readable", extractPlan(t, archive.FormatGZip), readMostlyCaps, archive.ErrUnsupported},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.plan.ValidateAgainst(tc.caps)
			if tc.want == nil {
				if err != nil {
					t.Fatalf("ValidateAgainst() = %v, want nil", err)
				}
				return
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("ValidateAgainst() = %v, want %v", err, tc.want)
			}
		})
	}

	// A plan belongs to one snapshot and build.
	plan := createPlan(t, archive.Format7z, params(max, archive.CodecLZMA2, aesHeaders))
	staleSnapshot := plan
	staleSnapshot.SnapshotID = "cap-0"
	if err := staleSnapshot.ValidateAgainst(caps); !errors.Is(err, archive.ErrUnsupported) {
		t.Errorf("snapshot mismatch: error = %v, want ErrUnsupported", err)
	}
	staleBuild := plan
	staleBuild.Build.Patch = "other-patch"
	if err := staleBuild.ValidateAgainst(caps); !errors.Is(err, archive.ErrUnsupported) {
		t.Errorf("build mismatch: error = %v, want ErrUnsupported", err)
	}
}

func TestArchiveRefValidation(t *testing.T) {
	dir := t.TempDir()
	first := filepath.Join(dir, "a.7z.001")
	second := filepath.Join(dir, "a.7z.002")
	ref, err := archive.NewArchiveRef(first)
	must(t, err)
	if ref.Path != first || len(ref.Volumes) != 0 {
		t.Errorf("NewArchiveRef = %+v", ref)
	}
	multi := archive.ArchiveRef{Path: first, Volumes: []string{first, second}}
	must(t, multi.Validate())

	cases := []struct {
		name string
		ref  archive.ArchiveRef
	}{
		{"empty path", archive.ArchiveRef{}},
		{"relative path", archive.ArchiveRef{Path: "a.7z"}},
		{"unclean path", archive.ArchiveRef{Path: dir + string(filepath.Separator) + "sub" + string(filepath.Separator) + ".." + string(filepath.Separator) + "a.7z"}},
		{"NUL path", archive.ArchiveRef{Path: dir + "/a\x00.7z"}},
		{"volumes not starting at path", archive.ArchiveRef{Path: first, Volumes: []string{second, first}}},
		{"duplicate volume", archive.ArchiveRef{Path: first, Volumes: []string{first, first}}},
		{"relative volume", archive.ArchiveRef{Path: first, Volumes: []string{first, "a.7z.002"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.ref.Validate(); !errors.Is(err, archive.ErrInvalid) {
				t.Fatalf("Validate() = %v, want ErrInvalid", err)
			}
		})
	}
}

func TestCapabilitiesValidation(t *testing.T) {
	caps := testCapabilities(t)
	must(t, caps.Validate())
	fc, ok := caps.Format(archive.Format7z)
	if !ok || !fc.Write || !fc.Read {
		t.Errorf("Format(7z) = %+v, %v", fc, ok)
	}
	if _, ok := caps.Format(archive.FormatWim); ok {
		t.Error("Format(wim) should not be present")
	}

	readOnly := func() archive.FormatCapability {
		return archive.FormatCapability{Format: archive.FormatWim, Read: true}
	}
	cases := []struct {
		name   string
		mutate func(*archive.Capabilities)
	}{
		{"empty snapshot", func(c *archive.Capabilities) { c.SnapshotID = "" }},
		{"invalid build", func(c *archive.Capabilities) { c.Build.UpstreamTag = "" }},
		{"duplicate format", func(c *archive.Capabilities) { c.Formats = append(c.Formats, c.Formats[0]) }},
		{"format neither read nor write", func(c *archive.Capabilities) {
			c.Formats = append(c.Formats, archive.FormatCapability{Format: archive.FormatWim})
		}},
		{"read-only with write levels", func(c *archive.Capabilities) {
			fc := readOnly()
			fc.WriteLevels = mustLevelSet(t, 0)
			c.Formats = append(c.Formats, fc)
		}},
		{"read-only with write codecs", func(c *archive.Capabilities) {
			fc := readOnly()
			fc.WriteCodecs = []archive.Codec{archive.CodecStore}
			c.Formats = append(c.Formats, fc)
		}},
		{"level bit above 49", func(c *archive.Capabilities) { c.Formats[2].WriteLevels = archive.LevelSet(1) << 50 }},
		{"invalid codec", func(c *archive.Capabilities) {
			c.Formats[2].WriteCodecs = []archive.Codec{"Bad Codec"}
		}},
		{"duplicate codec", func(c *archive.Capabilities) {
			c.Formats[0].WriteCodecs = append(c.Formats[0].WriteCodecs, archive.CodecLZMA2)
		}},
		{"none advertised as encryption mode", func(c *archive.Capabilities) {
			fc := readOnly()
			fc.Read, fc.Write = true, true
			fc.WriteEncryption = []archive.EncryptionSupport{{Mode: archive.EncryptionNone}}
			c.Formats = append(c.Formats, fc)
		}},
		{"header encryption with ZipCrypto", func(c *archive.Capabilities) {
			c.Formats[1].WriteEncryption = append(c.Formats[1].WriteEncryption, archive.EncryptionSupport{Mode: archive.EncryptionZipCrypto, HeaderEncryption: true})
		}},
		{"duplicate encryption mode", func(c *archive.Capabilities) {
			c.Formats[0].WriteEncryption = append(c.Formats[0].WriteEncryption, archive.EncryptionSupport{Mode: archive.EncryptionAES256})
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := testCapabilities(t)
			tc.mutate(&c)
			if err := c.Validate(); !errors.Is(err, archive.ErrInvalid) {
				t.Fatalf("Validate() = %v, want ErrInvalid", err)
			}
		})
	}
}

func TestEventsValidation(t *testing.T) {
	cases := []struct {
		name    string
		event   archive.Event
		wantErr bool
	}{
		{"progress known total", archive.ProgressEvent(3, 10), false},
		{"progress unknown total", archive.ProgressEvent(0, -1), false},
		{"progress negative done", archive.ProgressEvent(-1, 10), true},
		{"progress bad total", archive.ProgressEvent(0, -2), true},
		{"progress done above total", archive.ProgressEvent(11, 10), true},
		{"warning", archive.WarningEvent("weak-encryption", "ZipCrypto is weak"), false},
		{"warning without code", archive.WarningEvent("", "x"), true},
		{"item failure", archive.ItemFailedEvent("a/b.txt", "unsafe-path", ""), false},
		{"item failure without path", archive.ItemFailedEvent("", "unsafe-path", ""), true},
		{"item failure without code", archive.ItemFailedEvent("a/b.txt", "", ""), true},
		{"zero event", archive.Event{}, true},
		{"unknown kind", archive.Event{Kind: "bogus"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.event.Validate()
			if tc.wantErr && err == nil {
				t.Fatal("Validate() = nil, want error")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("Validate() = %v, want nil", err)
			}
		})
	}
}

func TestRunResultValidation(t *testing.T) {
	dir := t.TempDir()
	artifact := filepath.Join(dir, "out.7z")
	cases := []struct {
		name    string
		result  archive.RunResult
		wantErr bool
	}{
		{"completed", archive.RunResult{Status: archive.RunCompleted, Files: 2, Directories: 1, Bytes: 42, Artifacts: []string{artifact}}, false},
		{"completed with warnings", archive.RunResult{Status: archive.RunCompleted, Warnings: []archive.Warning{{Code: "weak-encryption"}}}, false},
		{"cancelled", archive.RunResult{Status: archive.RunCancelled}, false},
		{"completed with failures", archive.RunResult{Status: archive.RunCompletedWithFailures, Failures: []archive.ItemFailure{{Path: "a.txt", Code: "unsafe-path"}}}, false},
		{"completed with failures but none listed", archive.RunResult{Status: archive.RunCompletedWithFailures}, true},
		{"completed with failure listed", archive.RunResult{Status: archive.RunCompleted, Failures: []archive.ItemFailure{{Path: "a.txt", Code: "x"}}}, true},
		{"unknown status", archive.RunResult{Status: "done"}, true},
		{"negative count", archive.RunResult{Status: archive.RunCompleted, Files: -1}, true},
		{"relative artifact", archive.RunResult{Status: archive.RunCompleted, Artifacts: []string{"out.7z"}}, true},
		{"duplicate artifact", archive.RunResult{Status: archive.RunCompleted, Artifacts: []string{artifact, artifact}}, true},
		{"failure without path", archive.RunResult{Status: archive.RunCompletedWithFailures, Failures: []archive.ItemFailure{{Code: "x"}}}, true},
		{"warning without code", archive.RunResult{Status: archive.RunCompleted, Warnings: []archive.Warning{{Message: "x"}}}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.result.Validate()
			if tc.wantErr && err == nil {
				t.Fatal("Validate() = nil, want error")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("Validate() = %v, want nil", err)
			}
		})
	}
}

func TestResolvedParametersReturnFreshSlices(t *testing.T) {
	params := resolved7zParameters(t, selection(t, archive.LevelMaximum))
	props := params.Properties()
	props[0].Value = "9"
	props = append(props, archive.Property{Key: "injected", Value: "1"})
	if got := params.Properties()[0]; got.Value != "7" {
		t.Errorf("mutating Properties() result changed the model: got %q, want 7", got.Value)
	}
	if got := len(params.Properties()); got != 4 {
		t.Errorf("Properties() length = %d, want 4", got)
	}
	omitted := params.Omitted()
	omitted[0] = "injected"
	if got := params.Omitted()[0]; got != "fb" {
		t.Errorf("mutating Omitted() result changed the model: got %q, want fb", got)
	}
}

func TestRequestCarriesSelectionsAndNoCredentialField(t *testing.T) {
	dir := t.TempDir()
	req := archive.Request{
		Operation:  archive.OperationCreate,
		Inputs:     []string{filepath.Join(dir, "in.txt")},
		TargetDir:  dir,
		Format:     archive.Format7z,
		Codec:      archive.CodecLZMA2,
		Level:      selection(t, archive.LevelMaximum),
		Encryption: archive.Encryption{Mode: archive.EncryptionAES256, EncryptHeaders: true},
		CustomParameters: []archive.Property{
			{Key: "d", Value: "64MiB"},
		},
		Overwrite: archive.OverwriteAsk,
	}
	data, err := json.Marshal(req)
	must(t, err)
	text := string(data)
	for _, want := range []string{`"level":7`, `"encryption":{"mode":"aes256","encryptHeaders":true}`, `"customParameters":[{"key":"d","value":"64MiB"}]`} {
		if !strings.Contains(text, want) {
			t.Errorf("request JSON missing %s: %s", want, text)
		}
	}
	for _, forbidden := range []string{`"password"`, `"secret"`, `hunter2`} {
		if strings.Contains(strings.ToLower(text), forbidden) {
			t.Errorf("request JSON must not contain %s: %s", forbidden, text)
		}
	}
	var decoded archive.Request
	must(t, json.Unmarshal(data, &decoded))
	if !reflect.DeepEqual(decoded, req) {
		t.Errorf("round trip mismatch:\n got %+v\nwant %+v", decoded, req)
	}
}

func TestRequestJSONRejectsCredentialParameters(t *testing.T) {
	const secret = "hunter2-secret-value"
	for _, key := range []string{"password", "passwd", "pwd", "secret", "p"} {
		t.Run("marshal "+key, func(t *testing.T) {
			req := archive.Request{
				Operation:        archive.OperationCreate,
				CustomParameters: []archive.Property{{Key: key, Value: secret}},
			}
			_, err := json.Marshal(req)
			if !errors.Is(err, archive.ErrCredentialParameter) {
				t.Fatalf("Marshal() error = %v, want ErrCredentialParameter", err)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("Marshal() error leaks parameter value: %v", err)
			}
		})
		t.Run("unmarshal "+key, func(t *testing.T) {
			payload := `{"operation":"create","targetDir":"/tmp/target","customParameters":[{"key":"` + key + `","value":"` + secret + `"}]}`
			before := archive.Request{Operation: archive.OperationExtract, TargetDir: "/keep"}
			target := before
			err := json.Unmarshal([]byte(payload), &target)
			if !errors.Is(err, archive.ErrCredentialParameter) {
				t.Fatalf("Unmarshal() error = %v, want ErrCredentialParameter", err)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("Unmarshal() error leaks parameter value: %v", err)
			}
			if !reflect.DeepEqual(target, before) {
				t.Fatalf("Unmarshal() changed receiver on failure: got %+v, want %+v", target, before)
			}
		})
	}
}

func TestRequestJSONRoundTripsValidCustomParametersAndDraft(t *testing.T) {
	dir := t.TempDir()
	req := archive.Request{
		Operation:  archive.OperationCreate,
		Inputs:     []string{filepath.Join(dir, "in.txt")},
		TargetDir:  dir,
		Format:     archive.Format7z,
		Codec:      archive.CodecLZMA2,
		Level:      selection(t, archive.LevelMaximum),
		Encryption: archive.Encryption{Mode: archive.EncryptionAES256},
		CustomParameters: []archive.Property{
			{Key: "pass", Value: "2"},
			{Key: "d", Value: "64MiB"},
		},
		Overwrite: archive.OverwriteAsk,
	}
	data, err := json.Marshal(req)
	must(t, err)
	text := string(data)
	for _, want := range []string{`"key":"pass"`, `"value":"2"`, `"level":7`, `"operation":"create"`} {
		if !strings.Contains(text, want) {
			t.Errorf("request JSON missing %s: %s", want, text)
		}
	}
	for _, forbidden := range []string{`"password"`, `"secret"`, "hunter2"} {
		if strings.Contains(strings.ToLower(text), forbidden) {
			t.Errorf("request JSON must not contain %s: %s", forbidden, text)
		}
	}
	var decoded archive.Request
	must(t, json.Unmarshal(data, &decoded))
	if !reflect.DeepEqual(decoded, req) {
		t.Errorf("round trip mismatch:\n got %+v\nwant %+v", decoded, req)
	}

	draft := archive.Request{CustomParameters: []archive.Property{{Key: "pass", Value: "2"}}}
	draftJSON, err := json.Marshal(draft)
	must(t, err)
	var decodedDraft archive.Request
	must(t, json.Unmarshal(draftJSON, &decodedDraft))
	if !reflect.DeepEqual(decodedDraft, draft) {
		t.Errorf("draft round trip mismatch:\n got %+v\nwant %+v", decodedDraft, draft)
	}
}

func TestRequestJSONRejectsInvalidCustomOverrides(t *testing.T) {
	const secret = "hunter2-secret-value"
	cases := []struct {
		name string
		prop archive.Property
		want error
	}{
		{"reserved level key", archive.Property{Key: "x", Value: "7"}, archive.ErrInvalid},
		{"reserved method key", archive.Property{Key: "m", Value: "LZMA2"}, archive.ErrInvalid},
		{"uppercase credential key", archive.Property{Key: "Password", Value: secret}, archive.ErrCredentialParameter},
		{"empty key", archive.Property{Key: "", Value: secret}, archive.ErrInvalid},
		{"value with newline", archive.Property{Key: "d", Value: secret + "\n"}, archive.ErrInvalid},
		{"value with equals", archive.Property{Key: "d", Value: secret + "=1"}, archive.ErrInvalid},
		{"empty value", archive.Property{Key: "d", Value: ""}, archive.ErrInvalid},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := json.Marshal(archive.Request{CustomParameters: []archive.Property{tc.prop}})
			if !errors.Is(err, tc.want) {
				t.Fatalf("Marshal() error = %v, want %v", err, tc.want)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("Marshal() error leaks parameter value: %v", err)
			}
		})
	}
}

func TestHashPlanRejectsCompressionParameters(t *testing.T) {
	dir := t.TempDir()
	ref := archive.ArchiveRef{Path: filepath.Join(dir, "input.7z")}
	hashPlan := archive.OperationPlan{
		PlanID: "plan-hash-1", SnapshotID: testSnapshot, Build: testBuild(),
		Operation: archive.OperationHash, Format: archive.Format7z,
		Source:    archive.Source{Archive: &ref, Fingerprint: "sha256:archive-fingerprint"},
		Overwrite: archive.OverwriteAsk,
	}
	must(t, hashPlan.Validate())
	must(t, hashPlan.ValidateAgainst(testCapabilities(t)))

	withParams := hashPlan
	withParams.Parameters = resolved7zParameters(t, selection(t, archive.LevelMaximum))
	if err := withParams.Validate(); !errors.Is(err, archive.ErrInvalid) {
		t.Fatalf("hash plan with parameters: Validate() = %v, want ErrInvalid", err)
	}
	if err := withParams.ValidateAgainst(testCapabilities(t)); !errors.Is(err, archive.ErrInvalid) {
		t.Fatalf("hash plan with parameters: ValidateAgainst() = %v, want ErrInvalid", err)
	}
}

func TestCreateAndModifyParameterRules(t *testing.T) {
	dir := t.TempDir()
	ref := archive.ArchiveRef{Path: filepath.Join(dir, "input.7z")}
	modify := archive.OperationPlan{
		PlanID: "plan-modify-params", SnapshotID: testSnapshot, Build: testBuild(),
		Operation: archive.OperationModify, Format: archive.Format7z,
		Source:     archive.Source{Archive: &ref, Fingerprint: "sha256:archive-fingerprint"},
		Parameters: resolved7zParameters(t, selection(t, archive.LevelMaximum)),
		Overwrite:  archive.OverwriteAsk,
	}
	must(t, modify.Validate())
	must(t, modify.ValidateAgainst(testCapabilities(t)))

	create := createPlan(t, archive.Format7z, nil)
	if err := create.Validate(); !errors.Is(err, archive.ErrInvalid) {
		t.Fatalf("create plan without parameters: Validate() = %v, want ErrInvalid", err)
	}
}

// TestHashTargetIdentityModel covers the hash-only target identity fields on
// the plan and the caller's expected-target fields on Request. Identity text is
// opaque to this package; the engine validates its exact format.
func TestHashTargetIdentityModel(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "data.txt")
	hashOptions := &archive.HashOptions{Mode: archive.HashModeChecksumFile, Algorithms: []archive.HashName{"SHA256"}}
	base := func() archive.OperationPlan {
		return archive.OperationPlan{
			PlanID: "plan-hash-identity", SnapshotID: testSnapshot, Build: testBuild(),
			Operation: archive.OperationHash,
			Source:    archive.Source{Inputs: []string{src}, Fingerprint: "fp1:sha256:source"},
			Target:    archive.Target{Root: dir, Name: "data.txt.sha256", ExistingIdentity: "v1:0000000000000001:0123456789abcdef0123456789abcdef"},
			Hash:      hashOptions, Overwrite: archive.OverwriteReplace,
		}
	}
	valid := base()
	must(t, valid.Validate())
	validPlan, err := json.Marshal(valid)
	must(t, err)
	if !strings.Contains(string(validPlan), `"existingIdentity":"v1:0000000000000001:0123456789abcdef0123456789abcdef"`) {
		t.Fatalf("plan JSON omitted existingIdentity: %s", validPlan)
	}

	badIdentity := base()
	badIdentity.Target.ExistingIdentity = "v1:\x00"
	if err := badIdentity.Validate(); !errors.Is(err, archive.ErrInvalid) {
		t.Fatalf("control-character identity: Validate() = %v, want ErrInvalid", err)
	}

	// The pin is a hash-plan field only: create/extract/other operations reject
	// it rather than silently ignoring it.
	other := extractPlan(t, archive.Format7z)
	other.Target.ExistingIdentity = "v1:0000000000000001:0123456789abcdef0123456789abcdef"
	if err := other.Validate(); !errors.Is(err, archive.ErrInvalid) {
		t.Fatalf("extract with identity pin: Validate() = %v, want ErrInvalid", err)
	}
	create := createPlan(t, archive.Format7z, resolved7zParameters(t, selection(t, archive.LevelMaximum)))
	create.Target.ExistingIdentity = "v1:0000000000000001:0123456789abcdef0123456789abcdef"
	if err := create.Validate(); !errors.Is(err, archive.ErrInvalid) {
		t.Fatalf("create with identity pin: Validate() = %v, want ErrInvalid", err)
	}

	// Request expectations round-trip as values and stay out of plans until the
	// engine pins the observed target identity. Non-hash requests keep the zero
	// values (the engine does not read them there).
	req := archive.Request{
		Operation: archive.OperationHash, Inputs: []string{src}, Hash: hashOptions,
		Overwrite:              archive.OverwriteReplace,
		ExpectedTargetIdentity: "v1:0000000000000001:0123456789abcdef0123456789abcdef",
	}
	raw, err := json.Marshal(req)
	must(t, err)
	if !strings.Contains(string(raw), `"expectedTargetIdentity":"v1:`) {
		t.Fatalf("request JSON omitted expectedTargetIdentity: %s", raw)
	}
	var decoded archive.Request
	must(t, json.Unmarshal(raw, &decoded))
	if decoded.ExpectedTargetIdentity != req.ExpectedTargetIdentity || decoded.ExpectedAbsent {
		t.Fatalf("request round-trip = %+v, want identity %q and no absent flag", decoded, req.ExpectedTargetIdentity)
	}
	absReq := archive.Request{
		Operation: archive.OperationHash, Inputs: []string{src}, Hash: hashOptions,
		Overwrite: archive.OverwriteReplace, ExpectedAbsent: true,
	}
	raw, err = json.Marshal(absReq)
	must(t, err)
	if !strings.Contains(string(raw), `"expectedAbsent":true`) || strings.Contains(string(raw), "expectedTargetIdentity") {
		t.Fatalf("request JSON expectedAbsent = %s", raw)
	}
	var decodedAbsent archive.Request
	must(t, json.Unmarshal(raw, &decodedAbsent))
	if !decodedAbsent.ExpectedAbsent || decodedAbsent.ExpectedTargetIdentity != "" {
		t.Fatalf("expectedAbsent round-trip = %+v", decodedAbsent)
	}
}

func TestPlanRejectsCredentialParametersWithoutLeakingValue(t *testing.T) {
	const secret = "hunter2-secret-value"
	for _, key := range []string{"password", "passwd", "pwd", "secret", "p"} {
		t.Run(key, func(t *testing.T) {
			plan := createPlan(t, archive.Format7z, &archive.ResolvedParameters{
				Codec:      archive.CodecLZMA2,
				Level:      selection(t, archive.LevelMaximum),
				Encryption: archive.Encryption{Mode: archive.EncryptionAES256, EncryptHeaders: true},
				Parameters: []archive.ParameterValue{{Key: key, State: archive.Custom, Value: secret}},
			})
			checks := []struct {
				name string
				err  error
			}{
				{"Validate", plan.Validate()},
				{"ValidateAgainst", plan.ValidateAgainst(testCapabilities(t))},
			}
			for _, check := range checks {
				if !errors.Is(check.err, archive.ErrCredentialParameter) {
					t.Fatalf("%s() error = %v, want ErrCredentialParameter", check.name, check.err)
				}
				if strings.Contains(check.err.Error(), secret) {
					t.Fatalf("%s() error leaks parameter value: %v", check.name, check.err)
				}
			}
		})
	}

	pass, err := archive.NewCustomParameter("pass", "2")
	must(t, err)
	plan := createPlan(t, archive.FormatZip, &archive.ResolvedParameters{
		Codec:      archive.CodecDeflate,
		Level:      selection(t, archive.LevelNormal),
		Encryption: archive.Encryption{Mode: archive.EncryptionNone},
		Parameters: []archive.ParameterValue{pass},
	})
	must(t, plan.ValidateAgainst(testCapabilities(t)))
	if got, ok := propertyValue(plan, "pass"); !ok || got != "2" {
		t.Fatalf("pass property = %q, %v; want 2, true", got, ok)
	}
}

func TestNativeLevelsExtendTheDomainWithoutOverflow(t *testing.T) {
	for _, tc := range []struct {
		level archive.CompressionLevel
		json  string
	}{
		{11, `11`},
		{49, `49`},
	} {
		sel, err := archive.ExplicitLevel(tc.level)
		must(t, err)
		data, err := json.Marshal(sel)
		must(t, err)
		if string(data) != tc.json {
			t.Fatalf("Marshal(%d) = %s, want %s", tc.level, data, tc.json)
		}
		var decoded archive.LevelSelection
		must(t, json.Unmarshal(data, &decoded))
		got, ok := decoded.Level()
		if !ok || got != tc.level {
			t.Fatalf("decoded level = %d, %v; want %d, true", got, ok, tc.level)
		}
	}
	for _, level := range []archive.CompressionLevel{50, 51, 100, 255} {
		if level.Valid() {
			t.Fatalf("level %d should be outside the known domain", level)
		}
		if _, err := archive.ExplicitLevel(level); !errors.Is(err, archive.ErrInvalid) {
			t.Fatalf("ExplicitLevel(%d) error = %v, want ErrInvalid", level, err)
		}
		if _, err := archive.NewLevelSet(level); !errors.Is(err, archive.ErrInvalid) {
			t.Fatalf("NewLevelSet(%d) error = %v, want ErrInvalid", level, err)
		}
	}
	for _, raw := range []string{`50`, `255`} {
		var sel archive.LevelSelection
		if err := json.Unmarshal([]byte(raw), &sel); err == nil {
			t.Fatalf("Unmarshal(%s) should fail, got %+v", raw, sel)
		}
	}
	native, err := archive.NewLevelSet(11, 49)
	must(t, err)
	if got, want := native.Levels(), []archive.CompressionLevel{11, 49}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Levels() = %v, want %v", got, want)
	}
	if native.Contains(50) || native.Contains(10) {
		t.Fatalf("native level set contains an unwanted level: %v", native.Levels())
	}
	if err := (archive.LevelSet(1) << 49).Validate(); err != nil {
		t.Fatalf("LevelSet bit 49 should be valid: %v", err)
	}
	if err := (archive.LevelSet(1) << 50).Validate(); !errors.Is(err, archive.ErrInvalid) {
		t.Fatalf("LevelSet bit 50 error = %v, want ErrInvalid", err)
	}
	if !archive.AutoLevel().IsAuto() {
		t.Fatal("zero level selection must stay Auto")
	}
	store := selection(t, archive.LevelStore)
	if store.IsAuto() {
		t.Fatal("explicit Store level must not collapse into Auto")
	}
	if data, err := json.Marshal(store); err != nil || string(data) != `0` {
		t.Fatalf("Store marshal = %s, %v; want 0", data, err)
	}

	req := archive.Request{Level: selection(t, 11)}
	reqJSON, err := json.Marshal(req)
	must(t, err)
	if !strings.Contains(string(reqJSON), `"level":11`) {
		t.Fatalf("request JSON = %s, want level 11", reqJSON)
	}
	var decodedReq archive.Request
	must(t, json.Unmarshal(reqJSON, &decodedReq))
	if got, ok := decodedReq.Level.Level(); !ok || got != 11 {
		t.Fatalf("decoded request level = %d, %v; want 11, true", got, ok)
	}
}

func TestNativeLevelsRequireCapabilityAllowance(t *testing.T) {
	nativeCaps := nativeLevelCapabilities(t)
	must(t, nativeCaps.Validate())
	standardCaps := testCapabilities(t)
	cases := []struct {
		name   string
		caps   archive.Capabilities
		format archive.Format
		level  archive.CompressionLevel
		wantX  string
		want   error
	}{
		{"Brotli 11", nativeCaps, archive.FormatBrotli, 11, "11", nil},
		{"Lizard 49", nativeCaps, archive.FormatLizard, 49, "49", nil},
		{"Brotli 12", nativeCaps, archive.FormatBrotli, 12, "", archive.ErrUnsupported},
		{"Lizard 9", nativeCaps, archive.FormatLizard, 9, "", archive.ErrUnsupported},
		{"7z 11", standardCaps, archive.Format7z, 11, "", archive.ErrUnsupported},
		{"7z 49", standardCaps, archive.Format7z, 49, "", archive.ErrUnsupported},
		{"Zip 11", standardCaps, archive.FormatZip, 11, "", archive.ErrUnsupported},
		{"Zip 49", standardCaps, archive.FormatZip, 49, "", archive.ErrUnsupported},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plan := createPlan(t, tc.format, &archive.ResolvedParameters{
				Level:      selection(t, tc.level),
				Encryption: archive.Encryption{Mode: archive.EncryptionNone},
			})
			err := plan.ValidateAgainst(tc.caps)
			if tc.want != nil {
				if !errors.Is(err, tc.want) {
					t.Fatalf("ValidateAgainst() = %v, want %v", err, tc.want)
				}
				return
			}
			must(t, err)
			if got, ok := propertyValue(plan, "x"); !ok || got != tc.wantX {
				t.Fatalf("property x = %q, %v; want %q, true", got, ok, tc.wantX)
			}
		})
	}
}

func TestNativeLevelPlanJSONRoundTrip(t *testing.T) {
	caps := nativeLevelCapabilities(t)
	plan := createPlan(t, archive.FormatLizard, &archive.ResolvedParameters{
		Level:      selection(t, 49),
		Encryption: archive.Encryption{Mode: archive.EncryptionNone},
	})
	must(t, plan.ValidateAgainst(caps))
	data, err := json.Marshal(plan)
	must(t, err)
	if !strings.Contains(string(data), `"level":49`) {
		t.Fatalf("plan JSON = %s, want level 49", data)
	}
	var decoded archive.OperationPlan
	must(t, json.Unmarshal(data, &decoded))
	must(t, decoded.ValidateAgainst(caps))
	if got, ok := decoded.Parameters.Level.Level(); !ok || got != 49 {
		t.Fatalf("decoded level = %d, %v; want 49, true", got, ok)
	}
	if got, ok := propertyValue(decoded, "x"); !ok || got != "49" {
		t.Fatalf("decoded property x = %q, %v; want 49, true", got, ok)
	}
}

func TestRequestJSONRawCredentialKeysDoNotLeakSecrets(t *testing.T) {
	const secret = "TEST-SECRET-8f3a"
	credentialKeys := []string{
		"-p" + secret,
		"-P" + secret,
		"-p=" + secret,
		"--password=" + secret,
		"--password " + secret,
		"--password" + secret,
		"--passwd=" + secret,
		"--pwd=" + secret,
		"password=" + secret,
		"p=" + secret,
		"PASSWORD=" + secret,
		"secret=" + secret,
	}
	for _, key := range credentialKeys {
		t.Run("credential "+key, func(t *testing.T) {
			_, err := json.Marshal(archive.Request{CustomParameters: []archive.Property{{Key: key, Value: "x"}}})
			if !errors.Is(err, archive.ErrCredentialParameter) {
				t.Fatalf("Marshal() error = %v, want ErrCredentialParameter", err)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("Marshal() error leaks raw key: %v", err)
			}

			raw, err := json.Marshal(map[string]any{
				"customParameters": []map[string]string{{"key": key, "value": "x"}},
			})
			must(t, err)
			before := archive.Request{Operation: archive.OperationExtract, TargetDir: "/keep"}
			target := before
			err = json.Unmarshal(raw, &target)
			if !errors.Is(err, archive.ErrCredentialParameter) {
				t.Fatalf("Unmarshal() error = %v, want ErrCredentialParameter", err)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("Unmarshal() error leaks raw key: %v", err)
			}
			if !reflect.DeepEqual(target, before) {
				t.Fatalf("Unmarshal() changed receiver on failure: got %+v, want %+v", target, before)
			}
		})
	}

	invalidKeys := []string{
		secret,
		"d=" + secret,
		"d " + secret,
		"pass=" + secret,
	}
	for _, key := range invalidKeys {
		t.Run("invalid "+key, func(t *testing.T) {
			_, err := json.Marshal(archive.Request{CustomParameters: []archive.Property{{Key: key, Value: "2"}}})
			if !errors.Is(err, archive.ErrInvalid) {
				t.Fatalf("Marshal() error = %v, want ErrInvalid", err)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("Marshal() error leaks raw key: %v", err)
			}
		})
	}

	valid, err := json.Marshal(archive.Request{CustomParameters: []archive.Property{{Key: "pass", Value: "2"}}})
	must(t, err)
	if !strings.Contains(string(valid), `"key":"pass"`) {
		t.Fatalf("valid pass parameter was not marshaled: %s", valid)
	}
}

func TestParameterConstructorsDoNotEchoRawKeys(t *testing.T) {
	const secret = "TEST-SECRET-8f3a"
	for _, key := range []string{"-p" + secret, "--password=" + secret, "password=" + secret} {
		if _, err := archive.NewCustomParameter(key, "x"); !errors.Is(err, archive.ErrCredentialParameter) || strings.Contains(err.Error(), secret) {
			t.Fatalf("NewCustomParameter(%q) = %v; want ErrCredentialParameter without secret", key, err)
		}
		if _, err := archive.NewAutoOmitParameter(key); !errors.Is(err, archive.ErrCredentialParameter) || strings.Contains(err.Error(), secret) {
			t.Fatalf("NewAutoOmitParameter(%q) = %v; want ErrCredentialParameter without secret", key, err)
		}
		pv := archive.ParameterValue{Key: key, State: archive.Custom, Value: "x"}
		if err := pv.Validate(); !errors.Is(err, archive.ErrCredentialParameter) || strings.Contains(err.Error(), secret) {
			t.Fatalf("ParameterValue.Validate(%q) = %v; want ErrCredentialParameter without secret", key, err)
		}
	}
	for _, key := range []string{secret, "d=" + secret} {
		if _, err := archive.NewCustomParameter(key, "x"); !errors.Is(err, archive.ErrInvalid) || strings.Contains(err.Error(), secret) {
			t.Fatalf("NewCustomParameter(%q) = %v; want ErrInvalid without secret", key, err)
		}
	}
}

func TestModifyPlanInputBindingJSONRoundTrip(t *testing.T) {
	dir := t.TempDir()
	ref := archive.ArchiveRef{Path: filepath.Join(dir, "input.zip")}
	binding, err := archive.UpdateInputBindingFromEntries([]archive.UpdateInputEntry{{
		Path: "a.txt", Source: filepath.Join(dir, "a.txt"), Size: 3, MTimeNano: 11, CRC32: 7,
		SHA256:         strings.Repeat("b", 64),
		Identity:       "v1:0000000000000001:00000000000000000000000000000004",
		ParentIdentity: "v1:0000000000000001:00000000000000000000000000000001",
	}})
	must(t, err)
	plan := archive.OperationPlan{
		PlanID: "plan-modify-binding", SnapshotID: testSnapshot, Build: testBuild(),
		Operation: archive.OperationModify, Format: archive.FormatZip,
		Source:    archive.Source{Archive: &ref, Inputs: []string{filepath.Join(dir, "a.txt")}, Fingerprint: "sha256:archive-fingerprint"},
		Target:    archive.Target{Root: dir, Name: "input.zip"},
		Overwrite: archive.OverwriteReplace,
		Update: &archive.UpdateSpec{
			Mode:         archive.UpdateAddAndReplace,
			Inputs:       []archive.UpdateInput{{Source: filepath.Join(dir, "a.txt"), Path: "a.txt"}},
			InputBinding: &binding,
			SourceSHA256: strings.Repeat("a", 64), SourceSize: 10, SourceMTimeNano: 11,
			TargetIdentity:     "v1:0000000000000001:00000000000000000000000000000002",
			TargetRootIdentity: "v1:0000000000000001:00000000000000000000000000000003",
		},
	}
	must(t, plan.Validate())
	data, err := json.Marshal(plan)
	must(t, err)
	text := string(data)
	for _, want := range []string{`"inputBinding"`, `"identity"`, `"parentIdentity"`, `"sha256"`} {
		if !strings.Contains(text, want) {
			t.Fatalf("modify plan JSON missing %s: %s", want, text)
		}
	}
	if strings.Contains(strings.ToLower(text), "password") || strings.Contains(strings.ToLower(text), "secret") {
		t.Fatalf("modify plan JSON leaked a credential-like field: %s", text)
	}
	var decoded archive.OperationPlan
	must(t, json.Unmarshal(data, &decoded))
	must(t, decoded.Validate())
	if decoded.Update == nil || decoded.Update.InputBinding == nil ||
		!reflect.DeepEqual(decoded.Update.InputBinding, plan.Update.InputBinding) {
		t.Fatalf("decoded input binding = %+v, want %+v", decoded.Update, plan.Update)
	}
	decoded.Update.InputBinding = nil
	if err := decoded.Validate(); err == nil {
		t.Fatal("modify plan with inputs and no binding validated")
	}
}

func TestUpdateCipherClassification(t *testing.T) {
	cases := []struct {
		format    archive.Format
		method    string
		encrypted bool
		want      archive.UpdateCipher
	}{
		{archive.FormatZip, "Store", false, archive.UpdateCipherPlain},
		{archive.FormatZip, "AES-256 Store", true, archive.UpdateCipherAES256},
		{archive.FormatZip, "AES-192 Deflate", true, archive.UpdateCipherAES192},
		{archive.FormatZip, "AES-128 Store", true, archive.UpdateCipherAES128},
		{archive.FormatZip, "ZipCrypto Deflate", true, archive.UpdateCipherZipCrypto},
		{archive.Format7z, "LZMA2:12 7zAES:19", true, archive.UpdateCipher7zAES},
		{archive.Format7z, "LZMA2:12", false, archive.UpdateCipherPlain},
		{archive.Format7z, "LZMA2:12 7zAES:19", false, archive.UpdateCipherPlain},
		{archive.Format7z, "LZMA2:12 Unknown:1", true, archive.UpdateCipherUnknown},
		{archive.FormatZip, "Weird Store", true, archive.UpdateCipherUnknown},
	}
	for _, tc := range cases {
		if got := archive.ClassifyUpdateItemCipher(tc.format, tc.method, tc.encrypted); got != tc.want {
			t.Fatalf("ClassifyUpdateItemCipher(%s, %q, %v) = %q, want %q", tc.format, tc.method, tc.encrypted, got, tc.want)
		}
	}
}

func TestUpdateEncryptionProfileKeepGates(t *testing.T) {
	file := func(path string, size int64, method string, encrypted bool) archive.UpdateOldEntry {
		return archive.UpdateOldEntry{Path: path, Size: size, HasSize: true, Method: method, Encrypted: encrypted}
	}
	cases := []struct {
		name      string
		format    archive.Format
		old       []archive.UpdateOldEntry
		header    bool
		wantErr   bool
		wantEnc   bool
		wantPlain bool
	}{
		{"plain zip", archive.FormatZip, []archive.UpdateOldEntry{file("a", 3, "Store", false)}, false, false, false, true},
		{"aes256 zip", archive.FormatZip, []archive.UpdateOldEntry{file("a", 3, "AES-256 Store", true)}, false, false, true, false},
		{"zipcrypto zip", archive.FormatZip, []archive.UpdateOldEntry{file("a", 3, "ZipCrypto Deflate", true)}, false, false, true, false},
		{"aes128 zip", archive.FormatZip, []archive.UpdateOldEntry{file("a", 3, "AES-128 Store", true)}, false, true, true, false},
		{"aes192 zip", archive.FormatZip, []archive.UpdateOldEntry{file("a", 3, "AES-192 Store", true)}, false, true, true, false},
		{"mixed aes and zipcrypto", archive.FormatZip, []archive.UpdateOldEntry{file("a", 3, "AES-256 Store", true), file("b", 3, "ZipCrypto Deflate", true)}, false, true, true, false},
		{"mixed plain and encrypted zip", archive.FormatZip, []archive.UpdateOldEntry{file("a", 3, "Store", false), file("b", 3, "AES-256 Store", true)}, false, true, true, true},
		{"mixed plain and encrypted 7z", archive.Format7z, []archive.UpdateOldEntry{file("a", 3, "LZMA2:12", false), file("b", 3, "LZMA2:12 7zAES:19", true)}, false, true, true, true},
		{"7z empty plain is not mixed", archive.Format7z, []archive.UpdateOldEntry{file("a", 0, "LZMA2:12", false), file("b", 3, "LZMA2:12 7zAES:19", true)}, false, false, true, false},
		{"zip empty plain is mixed", archive.FormatZip, []archive.UpdateOldEntry{file("a", 0, "Store", false), file("b", 3, "AES-256 Store", true)}, false, true, true, true},
		{"7z aes only", archive.Format7z, []archive.UpdateOldEntry{file("a", 3, "LZMA2:12 7zAES:19", true)}, false, false, true, false},
		{"7z header encrypted plain items", archive.Format7z, []archive.UpdateOldEntry{file("a", 3, "LZMA2:12", false)}, true, true, false, true},
		{"zip header encrypted", archive.FormatZip, []archive.UpdateOldEntry{file("a", 3, "AES-256 Store", true)}, true, true, true, false},
		{"unknown cipher", archive.FormatZip, []archive.UpdateOldEntry{file("a", 3, "Weird", true)}, false, true, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := archive.ClassifyUpdateEncryption(tc.format, tc.old, tc.header)
			if p.HeaderEncrypted != tc.header || p.Encrypted != tc.wantEnc || p.Plain != tc.wantPlain {
				t.Fatalf("profile = %+v", p)
			}
			err := p.KeepUnsupported(tc.format)
			if (err != nil) != tc.wantErr {
				t.Fatalf("KeepUnsupported = %v, wantErr %v", err, tc.wantErr)
			}
			if err != nil && !errors.Is(err, archive.ErrUnsupported) {
				t.Fatalf("KeepUnsupported error = %v, want ErrUnsupported", err)
			}
		})
	}
}

func TestUpdatePasswordModeValidation(t *testing.T) {
	input := []archive.UpdateInput{{Source: "/abs/a.txt", Path: "a.txt"}}
	good := []archive.UpdateRequest{
		{PasswordMode: archive.UpdatePasswordNone},
		{PasswordMode: archive.UpdatePasswordSet},
		{PasswordMode: archive.UpdatePasswordSet, Cipher: archive.EncryptionAES256},
		{PasswordMode: archive.UpdatePasswordSet, Cipher: archive.EncryptionZipCrypto},
		{Mode: archive.UpdateAddAndReplace, Inputs: input, PasswordMode: archive.UpdatePasswordKeep},
		{Mode: archive.UpdateAddAndReplace, Inputs: input, PasswordMode: archive.UpdatePasswordSet, Cipher: archive.EncryptionAES256},
		{Comments: []archive.UpdateComment{{Index: 0, Comment: "c"}}, PasswordMode: archive.UpdatePasswordNone},
	}
	for i, req := range good {
		if err := req.Validate(); err != nil {
			t.Fatalf("good request %d rejected: %v (%+v)", i, err, req)
		}
	}
	off := false
	bad := []archive.UpdateRequest{
		{},
		{PasswordMode: "bogus"},
		{PasswordMode: archive.UpdatePasswordNone, Cipher: archive.EncryptionAES256},
		{PasswordMode: archive.UpdatePasswordKeep, EncryptHeaders: &off},
		{PasswordMode: archive.UpdatePasswordSet, Cipher: archive.EncryptionNone},
		{PasswordMode: archive.UpdatePasswordSet, Cipher: archive.EncryptionMode("aes128")},
		{PasswordMode: archive.UpdatePasswordSet, Cipher: archive.EncryptionMode("7zAES")},
		{Mode: archive.UpdateAddAndReplace, PasswordMode: archive.UpdatePasswordSet},
	}
	for i, req := range bad {
		if err := req.Validate(); err == nil {
			t.Fatalf("bad request %d accepted: %+v", i, req)
		}
	}
	// The spec is the frozen resolved policy: set always carries aes256 or
	// zipCrypto and the resolved header flag.
	base := archive.UpdateSpec{
		PasswordMode: archive.UpdatePasswordSet, Cipher: archive.EncryptionAES256,
		SourceSHA256: strings.Repeat("a", 64), SourceSize: 1,
		TargetIdentity:     "v1:0000000000000001:00000000000000000000000000000002",
		TargetRootIdentity: "v1:0000000000000001:00000000000000000000000000000003",
	}
	if err := base.Validate(); err != nil {
		t.Fatalf("valid set spec rejected: %v", err)
	}
	missingCipher := base
	missingCipher.Cipher = ""
	if err := missingCipher.Validate(); err == nil {
		t.Fatal("set spec without a cipher accepted")
	}
	keepCipher := base
	keepCipher.PasswordMode = archive.UpdatePasswordKeep
	if err := keepCipher.Validate(); err == nil {
		t.Fatal("keep spec with a cipher accepted")
	}
	noneHeaders := base
	noneHeaders.PasswordMode = archive.UpdatePasswordNone
	noneHeaders.Cipher = ""
	noneHeaders.EncryptHeaders = true
	if err := noneHeaders.Validate(); err == nil {
		t.Fatal("none spec with header encryption accepted")
	}
}

func TestResolveRebuild(t *testing.T) {
	old := []archive.UpdateOldEntry{
		{Index: 0, Path: "a.txt", Size: 5, HasSize: true},
		{Index: 1, Path: "dir", Directory: true},
		{Index: 2, Path: "dir/b.txt", Size: 6, HasSize: true},
		{Index: 3, Path: "c.txt", Size: 7, HasSize: true},
	}
	paths := func(res archive.UpdateResolved) map[string]*uint32 {
		out := make(map[string]*uint32, len(res.Expected))
		for p, e := range res.Expected {
			out[p] = e.FromOldIndex
		}
		return out
	}
	from := func(idx uint32) *uint32 { return &idx }
	t.Run("copy file and directory cascade", func(t *testing.T) {
		res, err := archive.ResolveRebuild(old, archive.UpdateSpec{
			Copies:       []archive.UpdateCopy{{SourceIndex: 0, Path: "copy.txt"}, {SourceIndex: 1, Path: "dup"}},
			PasswordMode: archive.UpdatePasswordNone,
		})
		if err != nil {
			t.Fatalf("ResolveRebuild: %v", err)
		}
		want := map[string]*uint32{"a.txt": from(0), "dir": from(1), "dir/b.txt": from(2), "c.txt": from(3), "copy.txt": from(0), "dup": from(1), "dup/b.txt": from(2)}
		got := paths(res)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("expected paths = %v, want %v", got, want)
		}
		if res.Expected["copy.txt"].Size != 5 || res.Expected["dup/b.txt"].Size != 6 {
			t.Fatalf("copied sizes = %+v / %+v", res.Expected["copy.txt"], res.Expected["dup/b.txt"])
		}
		if len(res.RetainedOld) != 4 {
			t.Fatalf("retained old = %v, want 0..3", res.RetainedOld)
		}
	})
	t.Run("copy directory and delete the original", func(t *testing.T) {
		res, err := archive.ResolveRebuild(old, archive.UpdateSpec{
			DeleteIndices: []uint32{1},
			Copies:        []archive.UpdateCopy{{SourceIndex: 1, Path: "dup"}},
			PasswordMode:  archive.UpdatePasswordSet, Cipher: archive.EncryptionAES256,
		})
		if err != nil {
			t.Fatalf("ResolveRebuild: %v", err)
		}
		want := map[string]*uint32{"a.txt": from(0), "c.txt": from(3), "dup": from(1), "dup/b.txt": from(2)}
		got := paths(res)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("expected paths = %v, want %v", got, want)
		}
		if len(res.RetainedOld) != 4 {
			t.Fatalf("retained old = %v, want the copied descendants retained", res.RetainedOld)
		}
	})
	t.Run("copy source deleted is retained for the copy", func(t *testing.T) {
		res, err := archive.ResolveRebuild(old, archive.UpdateSpec{
			DeleteIndices: []uint32{0},
			Copies:        []archive.UpdateCopy{{SourceIndex: 0, Path: "copy.txt"}},
			PasswordMode:  archive.UpdatePasswordNone,
		})
		if err != nil {
			t.Fatalf("ResolveRebuild: %v", err)
		}
		if _, ok := res.Expected["a.txt"]; ok {
			t.Fatal("deleted original survived")
		}
		if res.Expected["copy.txt"].FromOldIndex == nil || *res.Expected["copy.txt"].FromOldIndex != 0 {
			t.Fatalf("copy source = %+v", res.Expected["copy.txt"])
		}
		found := false
		for _, idx := range res.RetainedOld {
			if idx == 0 {
				found = true
			}
		}
		if !found {
			t.Fatalf("retained old = %v, want old index 0 for the copy", res.RetainedOld)
		}
	})
	t.Run("rename and copy the same source", func(t *testing.T) {
		res, err := archive.ResolveRebuild(old, archive.UpdateSpec{
			Renames:      []archive.UpdateRename{{Index: 0, Path: "renamed.txt"}},
			Copies:       []archive.UpdateCopy{{SourceIndex: 0, Path: "copy.txt"}},
			PasswordMode: archive.UpdatePasswordNone,
		})
		if err != nil {
			t.Fatalf("ResolveRebuild: %v", err)
		}
		if res.Expected["renamed.txt"].FromOldIndex == nil || *res.Expected["renamed.txt"].FromOldIndex != 0 ||
			res.Expected["copy.txt"].FromOldIndex == nil || *res.Expected["copy.txt"].FromOldIndex != 0 {
			t.Fatalf("rename/copy expected = %+v", res.Expected)
		}
	})
	t.Run("pure password rebuild", func(t *testing.T) {
		res, err := archive.ResolveRebuild(old, archive.UpdateSpec{PasswordMode: archive.UpdatePasswordNone})
		if err != nil {
			t.Fatalf("ResolveRebuild: %v", err)
		}
		if len(res.Expected) != len(old) {
			t.Fatalf("expected items = %d, want %d", len(res.Expected), len(old))
		}
		if _, err := archive.ResolveRebuild(old, archive.UpdateSpec{}); err == nil {
			t.Fatal("keep rebuild with no actions was accepted")
		}
	})
	t.Run("rejections", func(t *testing.T) {
		cases := map[string]archive.UpdateSpec{
			"comments":                {Comments: []archive.UpdateComment{{Index: 0, Comment: "x"}}, PasswordMode: archive.UpdatePasswordNone},
			"inputs":                  {Mode: archive.UpdateAddAndReplace, Inputs: []archive.UpdateInput{{Source: "/abs/a.txt", Path: "a.txt"}}, PasswordMode: archive.UpdatePasswordNone},
			"copy onto existing":      {Copies: []archive.UpdateCopy{{SourceIndex: 0, Path: "c.txt"}}, PasswordMode: archive.UpdatePasswordNone},
			"copy onto source":        {Copies: []archive.UpdateCopy{{SourceIndex: 0, Path: "a.txt"}}, PasswordMode: archive.UpdatePasswordNone},
			"file onto dir":           {Copies: []archive.UpdateCopy{{SourceIndex: 0, Path: "dir"}}, PasswordMode: archive.UpdatePasswordNone},
			"dir onto file":           {Copies: []archive.UpdateCopy{{SourceIndex: 1, Path: "c.txt"}}, PasswordMode: archive.UpdatePasswordNone},
			"duplicate copies":        {Copies: []archive.UpdateCopy{{SourceIndex: 0, Path: "copy.txt"}, {SourceIndex: 3, Path: "copy.txt"}}, PasswordMode: archive.UpdatePasswordNone},
			"unsafe copy target":      {Copies: []archive.UpdateCopy{{SourceIndex: 0, Path: "../evil.txt"}}, PasswordMode: archive.UpdatePasswordNone},
			"rename deleted":          {DeleteIndices: []uint32{1}, Renames: []archive.UpdateRename{{Index: 1, Path: "x"}}, PasswordMode: archive.UpdatePasswordNone},
			"rename folder and child": {Renames: []archive.UpdateRename{{Index: 1, Path: "x"}, {Index: 2, Path: "y"}}, PasswordMode: archive.UpdatePasswordNone},
		}
		for name, spec := range cases {
			if _, err := archive.ResolveRebuild(old, spec); err == nil {
				t.Fatalf("%s: invalid rebuild accepted", name)
			}
		}
	})
	t.Run("unsafe old path repair", func(t *testing.T) {
		unsafe := []archive.UpdateOldEntry{
			{Index: 0, Path: "../evil.txt", Size: 4, HasSize: true},
			{Index: 1, Path: "safe.txt", Size: 4, HasSize: true},
		}
		if _, err := archive.ResolveRebuild(unsafe, archive.UpdateSpec{PasswordMode: archive.UpdatePasswordNone}); err == nil {
			t.Fatal("unrepaired unsafe path accepted")
		}
		res, err := archive.ResolveRebuild(unsafe, archive.UpdateSpec{DeleteIndices: []uint32{0}, PasswordMode: archive.UpdatePasswordNone})
		if err != nil {
			t.Fatalf("delete repair: %v", err)
		}
		if _, ok := res.Expected["../evil.txt"]; ok || len(res.Expected) != 1 {
			t.Fatalf("delete repair expected = %+v", res.Expected)
		}
		res, err = archive.ResolveRebuild(unsafe, archive.UpdateSpec{Renames: []archive.UpdateRename{{Index: 0, Path: "fixed.txt"}}, PasswordMode: archive.UpdatePasswordNone})
		if err != nil {
			t.Fatalf("rename repair: %v", err)
		}
		if _, ok := res.Expected["fixed.txt"]; !ok {
			t.Fatalf("rename repair expected = %+v", res.Expected)
		}
		if _, err := archive.ResolveRebuild(unsafe, archive.UpdateSpec{Renames: []archive.UpdateRename{{Index: 0, Path: "../still.txt"}}, PasswordMode: archive.UpdatePasswordNone}); err == nil {
			t.Fatal("rename to an unsafe path accepted")
		}
	})
	t.Run("single-step plan rejects copies", func(t *testing.T) {
		if err := archive.ValidateUpdatePlan(old, nil, archive.UpdateSpec{Copies: []archive.UpdateCopy{{SourceIndex: 0, Path: "copy.txt"}}}); !errors.Is(err, archive.ErrUnsupported) {
			t.Fatalf("ValidateUpdatePlan copies error = %v, want ErrUnsupported", err)
		}
		if _, err := archive.ResolveUpdate(old, nil, archive.UpdateSpec{Copies: []archive.UpdateCopy{{SourceIndex: 0, Path: "copy.txt"}}}); !errors.Is(err, archive.ErrUnsupported) {
			t.Fatalf("ResolveUpdate copies error = %v, want ErrUnsupported", err)
		}
	})
}
