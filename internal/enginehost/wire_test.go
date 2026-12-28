package enginehost

import (
	"reflect"
	"strings"
	"testing"

	"mygozip/internal/archive"
)

func resolvedCreatePlan(t *testing.T, format archive.Format, codec archive.Codec, level archive.LevelSelection, enc archive.Encryption, values ...archive.Property) archive.OperationPlan {
	t.Helper()
	sel, err := archive.DefaultCatalog().Resolve(archive.Choice{Format: format, Codec: codec, Level: level, Encryption: enc, Values: values})
	if err != nil {
		t.Fatalf("Resolve(%s/%s): %v", format, codec, err)
	}
	return archive.OperationPlan{
		Operation: archive.OperationCreate, Format: format,
		Parameters: &archive.ResolvedParameters{Codec: sel.Codec, Level: sel.Level, Encryption: sel.Encryption, Parameters: sel.Parameters},
	}
}

func resolvedProperties(t *testing.T, plan archive.OperationPlan) (map[string]string, map[string]string) {
	t.Helper()
	sel, err := enginePropertiesFromPlan(archive.DefaultCatalog(), plan)
	if err != nil {
		t.Fatalf("enginePropertiesFromPlan: %v", err)
	}
	props := make(map[string]string, len(sel.Properties))
	for _, p := range sel.Properties {
		if _, dup := props[p.Key]; dup {
			t.Fatalf("duplicate property key %q", p.Key)
		}
		props[p.Key] = p.Value
	}
	omitted := make(map[string]string, len(sel.Omitted))
	for _, key := range sel.Omitted {
		omitted[key] = key
	}
	return props, omitted
}

func wantProps(t *testing.T, plan archive.OperationPlan, want map[string]string) {
	t.Helper()
	got, _ := resolvedProperties(t, plan)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("engine properties = %v, want %v", got, want)
	}
}

func TestWireEnginePropertiesCatalogTruth(t *testing.T) {
	auto := archive.AutoLevel()
	max, err := archive.ExplicitLevel(archive.LevelMaximum)
	if err != nil {
		t.Fatal(err)
	}
	ultra, err := archive.ExplicitLevel(archive.LevelUltra)
	if err != nil {
		t.Fatal(err)
	}
	store, err := archive.ExplicitLevel(archive.LevelStore)
	if err != nil {
		t.Fatal(err)
	}
	none := archive.Encryption{Mode: archive.EncryptionNone}

	// 7z Auto sends only the schema's AutoSendDefault memuse=80%; x and m
	// and every AutoOmit parameter stay omitted.
	got, omitted := resolvedProperties(t, resolvedCreatePlan(t, archive.Format7z, "", auto, none))
	if !reflect.DeepEqual(got, map[string]string{"memuse": "80%"}) {
		t.Fatalf("7z Auto properties = %v", got)
	}
	for _, key := range []string{"x", "m", "mt", "s", "d", "fb"} {
		if _, ok := omitted[key]; !ok {
			t.Fatalf("7z Auto omitted lacks %q: %v", key, omitted)
		}
	}
	if _, sent := omitted["memuse"]; sent {
		t.Fatalf("7z Auto omitted memuse although it is sent as default")
	}

	// Maximum is x=7 plus applicable Auto behavior, not a fixed parameter pack.
	wantProps(t, resolvedCreatePlan(t, archive.Format7z, "", max, none), map[string]string{"x": "7", "memuse": "80%"})
	// Ultra is x=9.
	wantProps(t, resolvedCreatePlan(t, archive.Format7z, "", ultra, none), map[string]string{"x": "9", "memuse": "80%"})

	// 7z maps the explicit method to 0=<method> while Zip uses m=<method>; the
	// same catalog resolution gives engine-ready keys for both.
	wantProps(t, resolvedCreatePlan(t, archive.Format7z, archive.CodecLZMA2, max, none),
		map[string]string{"x": "7", "0": "LZMA2", "memuse": "80%"})
	wantProps(t, resolvedCreatePlan(t, archive.FormatZip, archive.CodecDeflate, max, none),
		map[string]string{"x": "7", "m": "Deflate", "memuse": "80%"})

	// PPMd uses mem/o, not d/fb; 7z prefixes method-scoped parameter keys.
	wantProps(t, resolvedCreatePlan(t, archive.Format7z, archive.CodecPPMd, max, none,
		archive.Property{Key: "mem", Value: "64m"}, archive.Property{Key: "o", Value: "16"}),
		map[string]string{"x": "7", "0": "PPMd", "memuse": "80%", "0mem": "67108864b", "0o": "16"})

	// BZip2's block size stays a byte count; method parameters are 0d/0pass.
	wantProps(t, resolvedCreatePlan(t, archive.Format7z, archive.CodecBZip2, max, none,
		archive.Property{Key: "d", Value: "900000"}, archive.Property{Key: "pass", Value: "2"}),
		map[string]string{"x": "7", "0": "BZip2", "memuse": "80%", "0d": "900000b", "0pass": "2"})
	// Zip Deflate uses bare keys (fb/pass); pass is a legal pass count.
	wantProps(t, resolvedCreatePlan(t, archive.FormatZip, archive.CodecDeflate, max, none,
		archive.Property{Key: "fb", Value: "64"}, archive.Property{Key: "pass", Value: "3"}),
		map[string]string{"x": "7", "m": "Deflate", "memuse": "80%", "fb": "64", "pass": "3"})

	// Store 0: Auto level 0 is Store/Copy with only x=0; explicit Copy also
	// sends the format's method property; no compression parameters.
	wantProps(t, resolvedCreatePlan(t, archive.Format7z, "", store, none), map[string]string{"x": "0"})
	wantProps(t, resolvedCreatePlan(t, archive.FormatZip, "", store, none), map[string]string{"x": "0"})
	wantProps(t, resolvedCreatePlan(t, archive.Format7z, archive.CodecStore, store, none), map[string]string{"x": "0", "0": "Copy"})
	wantProps(t, resolvedCreatePlan(t, archive.FormatZip, archive.CodecStore, store, none), map[string]string{"x": "0", "m": "Copy"})

	// Native handlers per-schema high levels: Zstd/Brotli/Lizard accept their
	// own level domains without method or parameter properties.
	wantProps(t, resolvedCreatePlan(t, archive.FormatZstd, "", max, none), map[string]string{"x": "7"})
	wantProps(t, resolvedCreatePlan(t, archive.FormatBrotli, "", levelFor(t, 11), none), map[string]string{"x": "11"})
	wantProps(t, resolvedCreatePlan(t, archive.FormatLizard, "", levelFor(t, 49), none), map[string]string{"x": "49"})

	// Encryption typed fields are resolved by the catalog into engine props,
	// never as free-form parameters.
	enc := archive.Encryption{Mode: archive.EncryptionAES256, EncryptHeaders: true}
	wantProps(t, resolvedCreatePlan(t, archive.Format7z, "", max, enc), map[string]string{"x": "7", "memuse": "80%", "he": "on"})
	gotZip, _ := resolvedProperties(t, resolvedCreatePlan(t, archive.FormatZip, "", max, archive.Encryption{Mode: archive.EncryptionZipCrypto}))
	if gotZip["em"] != "ZipCrypto" {
		t.Fatalf("Zip ZipCrypto properties = %v", gotZip)
	}
}

func levelFor(t *testing.T, level archive.CompressionLevel) archive.LevelSelection {
	t.Helper()
	sel, err := archive.ExplicitLevel(level)
	if err != nil {
		t.Fatal(err)
	}
	return sel
}

func TestWireEnginePropertiesRejectsTamperedOrWrongDomain(t *testing.T) {
	cat := archive.DefaultCatalog()
	if _, err := enginePropertiesFromPlan(cat, archive.OperationPlan{Operation: archive.OperationExtract}); err == nil {
		t.Fatalf("extract plan accepted as create properties")
	}
	plan := resolvedCreatePlan(t, archive.Format7z, "", levelFor(t, 7), archive.Encryption{Mode: archive.EncryptionNone})
	// Tamper with a stored parameter state: re-resolution no longer matches.
	bad := plan
	params := *plan.Parameters
	params.Parameters = append([]archive.ParameterValue(nil), plan.Parameters.Parameters...)
	found := false
	for i := range params.Parameters {
		if params.Parameters[i].Key == "memuse" {
			params.Parameters[i].Value = "50%"
			found = true
		}
	}
	if !found {
		t.Fatalf("memuse parameter missing from resolved plan")
	}
	bad.Parameters = &params
	if _, err := enginePropertiesFromPlan(cat, bad); err == nil {
		t.Fatalf("tampered plan parameters accepted")
	}
	// Store with a parameter override is rejected by the catalog, not by a
	// second copy of the rules in the planner.
	if _, err := cat.Resolve(archive.Choice{Format: archive.Format7z, Level: levelFor(t, 0), Values: []archive.Property{{Key: "d", Value: "1m"}}}); err == nil {
		t.Fatalf("Store with compression parameter accepted")
	}
}

func TestCodecForEngineMethod(t *testing.T) {
	cases := []struct {
		raw   string
		want  archive.Codec
		known bool
	}{
		{"LZMA2:12", archive.CodecLZMA2, true},
		{"LZMA:24", archive.CodecLZMA, true},
		{"PPMD:o16:mem16", archive.CodecPPMd, true},
		{"PPMd", archive.CodecPPMd, true},
		{"BZip2", archive.CodecBZip2, true},
		{"Deflate", archive.CodecDeflate, true},
		{"Deflate64", archive.CodecDeflate64, true},
		{"ZSTD", archive.CodecZstd, true},
		{"Copy", archive.CodecStore, true},
		{"Store", archive.CodecStore, true},
		{"None", "", true},
		{"", "", true},
		{"SomeUnknownMethod", "", false},
		{"RarThing:1", "", false},
	}
	for _, tc := range cases {
		got, known := codecForEngineMethod(tc.raw)
		if got != tc.want || known != tc.known {
			t.Fatalf("codecForEngineMethod(%q) = %q, %v; want %q, %v", tc.raw, got, known, tc.want, tc.known)
		}
	}
}

func TestWireRuntimeSnapshotAndIdentity(t *testing.T) {
	raw := RawCapabilities{
		Formats: []RawFormat{
			{Name: "zstd", Extensions: []string{"zst"}, CanExtract: true, CanUpdate: true},
			{Name: "7z", Extensions: []string{"7z"}, CanExtract: true, CanUpdate: true},
			{Name: "cab", Extensions: []string{"cab"}, CanExtract: true},
		},
		Codecs: []RawCodec{
			{Name: "LZMA2", NumStreams: 1, CanEncode: true, CanDecode: true},
			{Name: "ZSTD", NumStreams: 1, CanEncode: true, CanDecode: true},
			{Name: "Copy", NumStreams: 1, CanEncode: true, CanDecode: true},
		},
		Hashers: []RawHasher{{Name: "CRC32", DigestSize: 4}, {Name: "SHA256", DigestSize: 32}},
	}
	snap := runtimeSnapshot(raw)
	if len(snap.Formats) != 3 || snap.Formats[0].Name != "7z" || snap.Formats[2].Name != "zstd" {
		t.Fatalf("normalized formats = %+v", snap.Formats)
	}
	if len(snap.Codecs) != 3 || snap.Codecs[0].Name != "Copy" || len(snap.Hashers) != 2 {
		t.Fatalf("normalized codecs/hashers = %+v / %+v", snap.Codecs, snap.Hashers)
	}
	// Normalization must copy, not alias, the raw slices.
	raw.Formats[0].Name = "mutated"
	if snap.Formats[2].Name != "zstd" {
		t.Fatalf("normalized snapshot aliases raw input")
	}

	manifest := EngineManifest{
		Protocol: 1, ABIVersion: 2,
		Upstream: UpstreamInfo{Repository: "repo", Tag: "7.0.1935.0", TagObject: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Commit: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", Version: "7.0.1935.0"},
		Patches:  []PatchInfo{{File: "0001.patch", SHA256: strings.Repeat("1", 64)}},
		Source:   SourceInfo{PreparedTreeCommit: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", PatchOverallSHA256: strings.Repeat("2", 64), MileMobilityCommit: "cccccccccccccccccccccccccccccccccccccccc", FileCount: 10},
		Platform: PlatformInfo{OS: "darwin", Arch: "arm64"}, BuildSchema: 1, BuiltAt: "t1",
		Artifacts: map[string]ArtifactInfo{"bin/engine-worker": {SHA256: strings.Repeat("3", 64), Bytes: 10}},
		Capabilities: RawCapabilities{
			Formats: []RawFormat{{Name: "7z", CanExtract: true, CanUpdate: true}, {Name: "cab", CanExtract: true}},
			Codecs:  []RawCodec{{Name: "LZMA2", NumStreams: 1, CanEncode: true, CanDecode: true}},
		},
	}
	build1, err := manifestBuildInfo(manifest)
	if err != nil {
		t.Fatalf("manifestBuildInfo: %v", err)
	}
	if build1.UpstreamTag != "7.0.1935.0" || build1.UpstreamCommit != manifest.Upstream.Commit || build1.Protocol != 1 || !strings.HasPrefix(build1.Patch, "sha256:") {
		t.Fatalf("build = %+v", build1)
	}
	if err := build1.Validate(); err != nil {
		t.Fatalf("build validation: %v", err)
	}
	// builtAt is not part of the identity: a rebuild timestamp alone must not
	// change Patch or SnapshotID.
	manifest2 := manifest
	manifest2.BuiltAt = "t2"
	build2, err := manifestBuildInfo(manifest2)
	if err != nil {
		t.Fatal(err)
	}
	if build2 != build1 {
		t.Fatalf("builtAt changed build identity: %+v vs %+v", build1, build2)
	}
	// A patch/artifact change does change the identity.
	manifest3 := manifest
	manifest3.Artifacts = map[string]ArtifactInfo{"bin/engine-worker": {SHA256: strings.Repeat("4", 64), Bytes: 10}}
	build3, err := manifestBuildInfo(manifest3)
	if err != nil {
		t.Fatal(err)
	}
	if build3.Patch == build1.Patch {
		t.Fatalf("artifact change did not change Patch")
	}
	snap1, err := capabilitySnapshotID(build1, manifest.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	snap2, err := capabilitySnapshotID(build1, manifest.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	if snap1 == "" || snap1 != snap2 {
		t.Fatalf("snapshot id unstable: %q vs %q", snap1, snap2)
	}
	changedCaps := manifest.Capabilities
	changedCaps.Formats = append(append([]RawFormat(nil), changedCaps.Formats...), RawFormat{Name: "zip", CanExtract: true})
	snap3, err := capabilitySnapshotID(build1, changedCaps)
	if err != nil {
		t.Fatal(err)
	}
	if snap3 == snap1 {
		t.Fatalf("capability change did not change SnapshotID")
	}
	// Stage gates change the published projection, not the build/snapshot
	// identity (a Create plan resolved under read-only published caps stays
	// usable when the write bridge is enabled for the same build).
	readCaps, err := projectCapabilities(manifest, build1, snap1, archive.StageGates{archive.GateRead: true})
	if err != nil {
		t.Fatal(err)
	}
	writeGates := archive.StageGates{archive.GateRead: true, archive.GateCreate: true, archive.GateNativeExtension: true}
	writeCaps, err := projectCapabilities(manifest, build1, snap1, writeGates)
	if err != nil {
		t.Fatal(err)
	}
	if readCaps.SnapshotID != snap1 || writeCaps.SnapshotID != snap1 {
		t.Fatalf("snapshot IDs differ by gates")
	}
	readFC, ok := readCaps.Format(archive.Format7z)
	if !ok || !readFC.Read || readFC.Write {
		t.Fatalf("read-only projection 7z = %+v ok=%v", readFC, ok)
	}
	writeFC, ok := writeCaps.Format(archive.Format7z)
	if !ok || !writeFC.Write || len(writeFC.WriteCodecs) != 1 || writeFC.WriteCodecs[0] != archive.CodecLZMA2 {
		t.Fatalf("write projection 7z = %+v ok=%v", writeFC, ok)
	}
	if _, ok := readCaps.Format(archive.FormatZstd); ok {
		t.Fatalf("zstd appeared although the fixture runtime has no zstd format")
	}
	cab, ok := readCaps.Format(archive.Format("cab"))
	if !ok || !cab.Read || cab.Write {
		t.Fatalf("runtime-only cab projection = %+v ok=%v", cab, ok)
	}
	// Zero gates advertise nothing.
	none, err := projectCapabilities(manifest, build1, snap1, archive.StageGates{})
	if err != nil {
		t.Fatal(err)
	}
	if len(none.Formats) != 0 {
		t.Fatalf("zero gates advertised %d formats", len(none.Formats))
	}
}
