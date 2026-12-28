package archive_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"mygozip/internal/archive"
)

func catMust(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func catLevel(t *testing.T, level archive.CompressionLevel) archive.LevelSelection {
	t.Helper()
	selection, err := archive.ExplicitLevel(level)
	catMust(t, err)
	return selection
}

func catBuild() archive.BuildInfo {
	return archive.BuildInfo{UpstreamTag: "7.0.1935.0", UpstreamCommit: "b41904d1c7d5ea8401af91b107f8f6c9411d3df5", Patch: "catalog-test", Protocol: 1}
}

func catAllGates() archive.StageGates {
	gates := archive.StageGates{}
	for _, gate := range []archive.Gate{
		archive.GateRead, archive.GateExtractSafe, archive.GateCreate, archive.GateNativeExtension,
		archive.GateHash, archive.GateShare, archive.GateSplit, archive.GateSFX, archive.GateSplitShare,
		archive.GateSFXShare, archive.GateModify, archive.GateFileOps, archive.GateAppUI,
		archive.GateBenchmark, archive.GatePlatform, archive.GateVersionControl,
	} {
		gates[gate] = true
	}
	return gates
}

// catNativeRuntime mirrors the live 63 formats / 26 codecs / 17 hashers reported
// by the committed 1fcc03 macOS Core build. It is a test fixture, not a claim
// that the app is wired or that every handler is verified.
func catNativeRuntime() archive.RuntimeSnapshot {
	updates := map[string]bool{"7z": true, "bzip2": true, "gzip": true, "tar": true, "wim": true, "xz": true, "zip": true, "zstd": true}
	names := []string{"7z", "APFS", "APM", "AVB", "Ar", "Arj", "Base64", "COFF", "Cab", "Chm", "Compound", "Cpio", "CramFS", "Dmg", "ELF", "Ext", "FAT", "FLV", "GPT", "HFS", "Hxs", "IHex", "Iso", "LP", "LVM", "Lzh", "MBR", "MachO", "MsLZ", "Mub", "NTFS", "Nsis", "PE", "Ppmd", "QCOW", "Rar", "Rar5", "Rpm", "SWF", "SWFc", "Sparse", "Split", "SquashFS", "TE", "UEFIc", "UEFIf", "Udf", "VDI", "VHD", "VHDX", "VMDK", "Xar", "Z", "bzip2", "gzip", "lzip", "lzma", "lzma86", "tar", "wim", "xz", "zip", "zstd"}
	formats := make([]archive.RuntimeFormat, 0, len(names))
	for _, name := range names {
		formats = append(formats, archive.RuntimeFormat{Name: name, CanExtract: true, CanUpdate: updates[name], External: true})
	}
	codecs := []archive.RuntimeCodec{
		{Name: "ZSTD", NumStreams: 1, CanEncode: true, CanDecode: true},
		{Name: "BCJ2", NumStreams: 4, CanEncode: true, CanDecode: true},
		{Name: "BCJ", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: true},
		{Name: "PPC", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: true},
		{Name: "IA64", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: true},
		{Name: "ARM", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: true},
		{Name: "ARMT", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: true},
		{Name: "SPARC", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: true},
		{Name: "ARM64", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: true},
		{Name: "RISCV", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: true},
		{Name: "Swap2", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: true},
		{Name: "Swap4", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: true},
		{Name: "BZip2", NumStreams: 1, CanEncode: true, CanDecode: true},
		{Name: "Copy", NumStreams: 1, CanEncode: true, CanDecode: true},
		{Name: "Deflate64", NumStreams: 1, CanEncode: true, CanDecode: true},
		{Name: "Deflate", NumStreams: 1, CanEncode: true, CanDecode: true},
		{Name: "Delta", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: true},
		{Name: "LZMA2", NumStreams: 1, CanEncode: true, CanDecode: true},
		{Name: "LZMA", NumStreams: 1, CanEncode: true, CanDecode: true},
		{Name: "PPMD", NumStreams: 1, CanEncode: true, CanDecode: true},
		{Name: "Rar1", NumStreams: 1, CanEncode: false, CanDecode: true},
		{Name: "Rar2", NumStreams: 1, CanEncode: false, CanDecode: true},
		{Name: "Rar3", NumStreams: 1, CanEncode: false, CanDecode: true},
		{Name: "Rar5", NumStreams: 1, CanEncode: false, CanDecode: true},
		{Name: "7zAES", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: true},
		{Name: "AES256CBC", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: true},
	}
	hashers := []archive.RuntimeHasher{
		{Name: "BLAKE2sp", DigestSize: 32}, {Name: "CRC32", DigestSize: 4}, {Name: "SHA1", DigestSize: 20},
		{Name: "SHA256", DigestSize: 32}, {Name: "SHA3-224", DigestSize: 28}, {Name: "SHA3-256", DigestSize: 32},
		{Name: "SHA3-384", DigestSize: 48}, {Name: "SHA3-512", DigestSize: 64}, {Name: "SHAKE128", DigestSize: 32},
		{Name: "SHAKE256", DigestSize: 64}, {Name: "SHAKE128-256", DigestSize: 32}, {Name: "SHAKE256-512", DigestSize: 64},
		{Name: "SHA512-224", DigestSize: 28}, {Name: "SHA512-256", DigestSize: 32}, {Name: "SHA384", DigestSize: 48},
		{Name: "SHA512", DigestSize: 64}, {Name: "CRC64", DigestSize: 8},
	}
	return archive.RuntimeSnapshot{Formats: formats, Codecs: codecs, Hashers: hashers}
}

// catExtendedRuntime adds the ZS.Codecs module's native formats and encoders
// (Brotli, LZ4, LZ5, Lizard, and the Kanzi codec). It has no Kanzi archive format.
func catExtendedRuntime() archive.RuntimeSnapshot {
	runtime := catNativeRuntime()
	for _, name := range []string{"brotli", "lz4", "lz5", "lizard"} {
		runtime.Formats = append(runtime.Formats, archive.RuntimeFormat{Name: name, CanExtract: true, CanUpdate: true, External: true})
	}
	for _, name := range []string{"BROTLI", "LZ4", "LZ5", "LIZARD", "KANZI"} {
		runtime.Codecs = append(runtime.Codecs, archive.RuntimeCodec{Name: name, NumStreams: 1, CanEncode: true, CanDecode: true})
	}
	return runtime
}

func catCapabilities(t *testing.T, runtime archive.RuntimeSnapshot, platform archive.Platform, gates archive.StageGates) *archive.Capabilities {
	t.Helper()
	caps, err := archive.ProjectCapabilities(archive.ProjectInput{SnapshotID: "snap-cat-1", Build: catBuild(), Platform: platform, Runtime: runtime, Gates: gates})
	catMust(t, err)
	return &caps
}

func catResolve(t *testing.T, choice archive.Choice) archive.ResolvedSelection {
	t.Helper()
	resolved, err := archive.DefaultCatalog().Resolve(choice)
	catMust(t, err)
	return resolved
}

func catResolveErr(t *testing.T, choice archive.Choice) error {
	t.Helper()
	_, err := archive.DefaultCatalog().Resolve(choice)
	if err == nil {
		t.Fatal("Resolve succeeded, want error")
	}
	return err
}

func catPropMap(props []archive.Property) map[string]string {
	out := make(map[string]string, len(props))
	for _, property := range props {
		out[property.Key] = property.Value
	}
	return out
}

func catContains(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func catContainsCodec(values []archive.Codec, target archive.Codec) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func catKeys(specs []archive.ParameterSpec) []string {
	keys := make([]string, 0, len(specs))
	for _, spec := range specs {
		keys = append(keys, spec.Key)
	}
	return keys
}

func catWarnings(codes []string) map[string]bool {
	out := make(map[string]bool, len(codes))
	for _, code := range codes {
		out[code] = true
	}
	return out
}

func catWarningCodes(resolved archive.ResolvedSelection) map[string]bool {
	codes := make([]string, 0, len(resolved.Warnings))
	for _, warning := range resolved.Warnings {
		codes = append(codes, warning.Code)
	}
	return catWarnings(codes)
}

func TestCatalogSourceTruthDimensions(t *testing.T) {
	catalog := archive.DefaultCatalog()
	if got := len(catalog.FormatSourceTruths()); got != 14 {
		t.Fatalf("format source truths = %d, want 14", got)
	}
	sevenZip, ok := catalog.SourceTruth(archive.Format7z)
	if !ok || !sevenZip.GUIFormat || !sevenZip.NativeHandler || !sevenZip.NativeWrite || sevenZip.ReadOnly {
		t.Fatalf("7z source truth = %+v, %v", sevenZip, ok)
	}
	if !catContainsCodec(sevenZip.GUIMethods, archive.CodecLZMA2) || !catContainsCodec(sevenZip.ExternalMethods, archive.CodecZstd) {
		t.Fatalf("7z methods = %v external %v", sevenZip.GUIMethods, sevenZip.ExternalMethods)
	}
	zstd, ok := catalog.SourceTruth(archive.FormatZstd)
	if !ok || zstd.GUIFormat || !zstd.NativeHandler || !zstd.NativeWrite || zstd.HandlerName != "zstd" {
		t.Fatalf("zstd source truth = %+v, %v", zstd, ok)
	}
	rar, ok := catalog.SourceTruth(archive.FormatRar)
	if !ok || rar.GUIFormat || !rar.NativeHandler || rar.NativeWrite || !rar.ReadOnly {
		t.Fatalf("rar source truth = %+v, %v", rar, ok)
	}
	kanzi, ok := catalog.CodecSourceTruth(archive.CodecKanzi)
	if !ok || !kanzi.SevenZipGUI || kanzi.NativeFormat != "" || kanzi.NativeWrite {
		t.Fatalf("kanzi codec truth = %+v, %v (must have no native format)", kanzi, ok)
	}
	zstdCodec, ok := catalog.CodecSourceTruth(archive.CodecZstd)
	if !ok || zstdCodec.NativeFormat != archive.FormatZstd || zstdCodec.EngineName != "ZSTD" || zstdCodec.MethodName != "ZSTD" {
		t.Fatalf("zstd codec truth = %+v, %v", zstdCodec, ok)
	}
	ppmd, ok := catalog.CodecSourceTruth(archive.CodecPPMd)
	if !ok || ppmd.EngineName != "PPMD" || ppmd.MethodName != "PPMd" {
		t.Fatalf("ppmd codec truth = %+v, %v", ppmd, ok)
	}
	if _, ok := catalog.Method(archive.FormatZip, archive.CodecZstd); ok {
		t.Error("Zip must not advertise Zstd as an original GUI method")
	}
	if _, ok := catalog.Method(archive.FormatGZip, archive.CodecLZMA2); ok {
		t.Error("GZip must not advertise LZMA2 as a method")
	}
	for _, profile := range catalog.FormatProfiles() {
		if !profile.Writable {
			continue
		}
		if levels, ok := catalog.WriteLevels(profile.Format); !ok || levels.Empty() {
			t.Errorf("writable format %s has no write levels", profile.Format)
		}
	}
}

func TestCatalogLevelsMaximumUltra(t *testing.T) {
	catalog := archive.DefaultCatalog()
	cases := []struct {
		format archive.Format
		want   []archive.CompressionLevel
	}{
		{archive.Format7z, []archive.CompressionLevel{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}},
		{archive.FormatZip, []archive.CompressionLevel{0, 1, 3, 5, 7, 9}},
		{archive.FormatGZip, []archive.CompressionLevel{1, 5, 7, 9}},
		{archive.FormatBZip2, []archive.CompressionLevel{1, 3, 5, 7, 9}},
		{archive.FormatXZ, []archive.CompressionLevel{1, 2, 3, 4, 5, 6, 7, 8, 9}},
		{archive.FormatTar, []archive.CompressionLevel{0}},
		{archive.FormatWim, []archive.CompressionLevel{0}},
	}
	for _, tc := range cases {
		levels, ok := catalog.WriteLevels(tc.format)
		if !ok {
			t.Fatalf("%s write levels missing", tc.format)
		}
		if !reflect.DeepEqual(levels.Levels(), tc.want) {
			t.Errorf("%s levels = %v, want %v", tc.format, levels.Levels(), tc.want)
		}
	}
	for _, format := range []archive.Format{archive.FormatGZip, archive.FormatBZip2} {
		levels, _ := catalog.WriteLevels(format)
		if !levels.Contains(archive.LevelMaximum) || !levels.Contains(archive.LevelUltra) {
			t.Errorf("%s must allow Maximum(7) and Ultra(9): %v", format, levels.Levels())
		}
		options, ok := catalog.LevelOptions(format)
		if !ok {
			t.Fatalf("%s level options missing", format)
		}
		names := map[archive.CompressionLevel]string{}
		for _, option := range options {
			names[option.Level] = option.Name
		}
		if names[archive.LevelMaximum] != "Maximum" || names[archive.LevelUltra] != "Ultra" {
			t.Errorf("%s level names = %v", format, names)
		}
	}
	for _, format := range []archive.Format{archive.FormatTar, archive.FormatWim} {
		if !catalog.IsStoreLevel(format, catLevel(t, 0)) {
			t.Errorf("%s level 0 must be Store", format)
		}
	}
	if catalog.IsStoreLevel(archive.FormatGZip, catLevel(t, 0)) {
		t.Error("GZip level 0 is not a store level")
	}
	native := map[archive.Format]struct{ lo, hi archive.CompressionLevel }{
		archive.FormatZstd:   {0, 9},
		archive.FormatBrotli: {0, 11},
		archive.FormatLZ4:    {1, 12},
		archive.FormatLZ5:    {1, 15},
		archive.FormatLizard: {10, 49},
	}
	for format, bounds := range native {
		levels, ok := catalog.WriteLevels(format)
		if !ok {
			t.Fatalf("%s native levels missing", format)
		}
		if !levels.Contains(bounds.lo) || !levels.Contains(bounds.hi) {
			t.Errorf("%s native levels %v missing %d..%d", format, levels.Levels(), bounds.lo, bounds.hi)
		}
		if bounds.lo > 0 && levels.Contains(bounds.lo-1) {
			t.Errorf("%s must reject level %d", format, bounds.lo-1)
		}
	}
	if levels, _ := catalog.WriteLevels(archive.Format7z); levels.Contains(11) || levels.Contains(49) {
		t.Error("7z allowed levels must stay in 0..9")
	}
	if levels, _ := catalog.WriteLevels(archive.FormatRar); levels != 0 {
		t.Error("RAR is read-only and has no write levels")
	}
}

func TestResolveMaximumAndUltraSemantics(t *testing.T) {
	max := catResolve(t, archive.Choice{Format: archive.Format7z, Codec: archive.CodecLZMA2, Level: catLevel(t, 7), Encryption: archive.Encryption{Mode: archive.EncryptionNone}})
	props := catPropMap(max.Properties)
	if props["x"] != "7" || props["0"] != "LZMA2" || props["memuse"] != "80%" {
		t.Fatalf("Maximum 7z properties = %v", props)
	}
	for _, key := range []string{"0d", "0fb", "0s", "mt"} {
		if _, ok := props[key]; ok {
			t.Errorf("Maximum must not hard-code fixed parameter %q: %v", key, props)
		}
	}
	if len(max.Warnings) != 0 {
		t.Errorf("plain 7z LZMA2 warnings = %v", max.Warnings)
	}
	memUseAuto := false
	for _, parameter := range max.Parameters {
		if parameter.Key == "memuse" && parameter.State == archive.AutoSendDefault && parameter.Value == "80%" {
			memUseAuto = true
		}
	}
	if !memUseAuto {
		t.Errorf("memuse must be AutoSendDefault 80%%: %+v", max.Parameters)
	}
	if catContains(max.Omitted, "memuse") {
		t.Error("memuse auto default must not be in Omitted")
	}
	if !catContains(max.Omitted, "d") || !catContains(max.Omitted, "fb") {
		t.Errorf("auto method parameters must be omitted: %v", max.Omitted)
	}
	if catContains(max.Omitted, "x") || catContains(max.Omitted, "m") {
		t.Errorf("explicit level/method must not be omitted: %v", max.Omitted)
	}

	ultra := catResolve(t, archive.Choice{Format: archive.Format7z, Codec: archive.CodecLZMA2, Level: catLevel(t, 9), Encryption: archive.Encryption{Mode: archive.EncryptionNone}})
	ultraProps := catPropMap(ultra.Properties)
	if ultraProps["x"] != "9" || ultraProps["0"] != "LZMA2" {
		t.Fatalf("Ultra properties = %v", ultraProps)
	}
	if lvl, ok := catLevel(t, 7).Level(); !ok || !lvl.IsMaximum() || lvl.IsUltra() {
		t.Errorf("Maximum level lookup = %d, %v", lvl, ok)
	}
	if lvl, ok := catLevel(t, 9).Level(); !ok || !lvl.IsUltra() || lvl.IsMaximum() {
		t.Errorf("Ultra level lookup = %d, %v", lvl, ok)
	}
	if catLevel(t, 7).IsAuto() {
		t.Error("explicit level must not be Auto")
	}

	auto := catResolve(t, archive.Choice{Format: archive.Format7z, Encryption: archive.Encryption{Mode: archive.EncryptionNone}})
	autoProps := catPropMap(auto.Properties)
	if _, ok := autoProps["x"]; ok {
		t.Errorf("Auto level must omit x: %v", autoProps)
	}
	if _, ok := autoProps["0"]; ok {
		t.Errorf("Auto method must omit the method property: %v", autoProps)
	}
	if autoProps["memuse"] != "80%" {
		t.Errorf("Auto memuse must still send 80%%: %v", autoProps)
	}
	if auto.Method != archive.CodecLZMA2 {
		t.Errorf("7z Auto method = %q, want LZMA2", auto.Method)
	}
	if !catContains(auto.Omitted, "x") || !catContains(auto.Omitted, "m") {
		t.Errorf("Auto omitted = %v, want x and m", auto.Omitted)
	}

	custom := catResolve(t, archive.Choice{
		Format: archive.Format7z, Codec: archive.CodecLZMA2, Level: catLevel(t, 7),
		Encryption: archive.Encryption{Mode: archive.EncryptionNone},
		Values:     []archive.Property{{Key: "d", Value: "64MiB"}, {Key: "fb", Value: "64"}},
	})
	customProps := catPropMap(custom.Properties)
	if customProps["x"] != "7" || customProps["0"] != "LZMA2" || customProps["0d"] != "67108864b" || customProps["0fb"] != "64" || customProps["memuse"] != "80%" {
		t.Fatalf("custom 7z properties = %v", customProps)
	}
	if err := catResolveErr(t, archive.Choice{Format: archive.Format7z, Codec: archive.CodecLZMA2, Encryption: archive.Encryption{Mode: archive.EncryptionNone}, Values: []archive.Property{{Key: "pass", Value: "2"}}}); !errors.Is(err, archive.ErrUnsupported) {
		t.Errorf("7z LZMA2 pass error = %v, want ErrUnsupported (pass is not an LZMA parameter)", err)
	}
	for _, level := range []archive.CompressionLevel{11, 49} {
		if err := catResolveErr(t, archive.Choice{Format: archive.Format7z, Codec: archive.CodecLZMA2, Level: catLevel(t, level), Encryption: archive.Encryption{Mode: archive.EncryptionNone}}); !errors.Is(err, archive.ErrUnsupported) {
			t.Errorf("7z level %d error = %v, want ErrUnsupported", level, err)
		}
	}
}

func TestResolveFormatSpecificParametersAndUnits(t *testing.T) {
	// GZip and BZip2 allow Ultra 9; only their one method is available.
	gzip := catResolve(t, archive.Choice{Format: archive.FormatGZip, Codec: archive.CodecDeflate, Level: catLevel(t, 9), Encryption: archive.Encryption{Mode: archive.EncryptionNone}})
	gzipProps := catPropMap(gzip.Properties)
	if gzipProps["x"] != "9" || gzipProps["m"] != "Deflate" || gzipProps["memuse"] != "80%" {
		t.Fatalf("gzip Ultra properties = %v", gzipProps)
	}
	if _, ok := gzipProps["d"]; ok {
		t.Errorf("gzip Deflate has no dictionary parameter: %v", gzipProps)
	}
	if err := catResolveErr(t, archive.Choice{Format: archive.FormatGZip, Codec: archive.CodecLZMA2, Encryption: archive.Encryption{Mode: archive.EncryptionNone}}); !errors.Is(err, archive.ErrUnsupported) {
		t.Errorf("gzip LZMA2 error = %v, want ErrUnsupported", err)
	}
	if err := catResolveErr(t, archive.Choice{Format: archive.FormatGZip, Level: catLevel(t, 0), Encryption: archive.Encryption{Mode: archive.EncryptionNone}}); !errors.Is(err, archive.ErrUnsupported) {
		t.Errorf("gzip Store 0 error = %v, want ErrUnsupported", err)
	}

	bzip2 := catResolve(t, archive.Choice{
		Format: archive.FormatBZip2, Level: catLevel(t, 9),
		Encryption: archive.Encryption{Mode: archive.EncryptionNone},
		Values:     []archive.Property{{Key: "d", Value: "900000B"}, {Key: "pass", Value: "2"}},
	})
	bzip2Props := catPropMap(bzip2.Properties)
	if bzip2Props["x"] != "9" || bzip2Props["d"] != "900000b" || bzip2Props["pass"] != "2" || bzip2Props["memuse"] != "80%" {
		t.Fatalf("bzip2 Ultra properties = %v", bzip2Props)
	}
	if err := catResolveErr(t, archive.Choice{Format: archive.FormatBZip2, Level: catLevel(t, 7), Encryption: archive.Encryption{Mode: archive.EncryptionNone}, Values: []archive.Property{{Key: "d", Value: "1MiB"}}}); !errors.Is(err, archive.ErrInvalid) {
		t.Errorf("bzip2 1MiB block error = %v, want ErrInvalid (byte step units)", err)
	}
	if err := catResolveErr(t, archive.Choice{Format: archive.FormatBZip2, Level: catLevel(t, 7), Encryption: archive.Encryption{Mode: archive.EncryptionNone}, Values: []archive.Property{{Key: "d", Value: "450000"}}}); !errors.Is(err, archive.ErrInvalid) {
		t.Errorf("bzip2 450000 block error = %v, want ErrInvalid", err)
	}
	if err := catResolveErr(t, archive.Choice{Format: archive.FormatBZip2, Level: catLevel(t, 7), Encryption: archive.Encryption{Mode: archive.EncryptionNone}, Values: []archive.Property{{Key: "fb", Value: "64"}}}); !errors.Is(err, archive.ErrUnsupported) {
		t.Errorf("bzip2 fb error = %v, want ErrUnsupported", err)
	}

	// PPMd uses mem and o, not d/fb. Zip maps parameters bare, 7z prefixes 0.
	ppmd := catResolve(t, archive.Choice{
		Format: archive.FormatZip, Codec: archive.CodecPPMd, Level: catLevel(t, 7),
		Encryption: archive.Encryption{Mode: archive.EncryptionNone},
		Values:     []archive.Property{{Key: "mem", Value: "64MiB"}, {Key: "o", Value: "16"}},
	})
	ppmdProps := catPropMap(ppmd.Properties)
	if ppmdProps["m"] != "PPMd" || ppmdProps["mem"] != "67108864b" || ppmdProps["o"] != "16" {
		t.Fatalf("zip PPMd properties = %v", ppmdProps)
	}
	for _, key := range []string{"d", "fb"} {
		if err := catResolveErr(t, archive.Choice{Format: archive.FormatZip, Codec: archive.CodecPPMd, Level: catLevel(t, 7), Encryption: archive.Encryption{Mode: archive.EncryptionNone}, Values: []archive.Property{{Key: key, Value: "64"}}}); !errors.Is(err, archive.ErrUnsupported) {
			t.Errorf("zip PPMd %s error = %v, want ErrUnsupported", key, err)
		}
	}
	sevenPpmd := catResolve(t, archive.Choice{
		Format: archive.Format7z, Codec: archive.CodecPPMd, Level: catLevel(t, 7),
		Encryption: archive.Encryption{Mode: archive.EncryptionNone},
		Values:     []archive.Property{{Key: "mem", Value: "64MiB"}, {Key: "o", Value: "16"}},
	})
	sevenPpmdProps := catPropMap(sevenPpmd.Properties)
	if sevenPpmdProps["0"] != "PPMd" || sevenPpmdProps["0mem"] != "67108864b" || sevenPpmdProps["0o"] != "16" {
		t.Fatalf("7z PPMd properties = %v", sevenPpmdProps)
	}

	// Deflate/BZip2 pass is a pass count. Zip Deflate maps to bare pass; 7z BZip2
	// maps to 0pass and 0d; the dictionary is a byte block size.
	zipDeflate := catResolve(t, archive.Choice{
		Format: archive.FormatZip, Codec: archive.CodecDeflate, Level: catLevel(t, 7),
		Encryption: archive.Encryption{Mode: archive.EncryptionNone},
		Values:     []archive.Property{{Key: "pass", Value: "3"}, {Key: "fb", Value: "64"}, {Key: "mc", Value: "48"}},
	})
	zipDeflateProps := catPropMap(zipDeflate.Properties)
	if zipDeflateProps["m"] != "Deflate" || zipDeflateProps["pass"] != "3" || zipDeflateProps["fb"] != "64" || zipDeflateProps["mc"] != "48" {
		t.Fatalf("zip Deflate properties = %v", zipDeflateProps)
	}
	if err := catResolveErr(t, archive.Choice{Format: archive.FormatZip, Codec: archive.CodecDeflate, Level: catLevel(t, 7), Encryption: archive.Encryption{Mode: archive.EncryptionNone}, Values: []archive.Property{{Key: "d", Value: "32KiB"}}}); !errors.Is(err, archive.ErrUnsupported) {
		t.Errorf("zip Deflate dictionary error = %v, want ErrUnsupported (fixed 32 KiB window)", err)
	}
	sevenBZip2 := catResolve(t, archive.Choice{
		Format: archive.Format7z, Codec: archive.CodecBZip2, Level: catLevel(t, 7),
		Encryption: archive.Encryption{Mode: archive.EncryptionNone},
		Values:     []archive.Property{{Key: "d", Value: "900000B"}, {Key: "pass", Value: "2"}},
	})
	sevenBZip2Props := catPropMap(sevenBZip2.Properties)
	if sevenBZip2Props["0"] != "BZip2" || sevenBZip2Props["0d"] != "900000b" || sevenBZip2Props["0pass"] != "2" {
		t.Fatalf("7z BZip2 properties = %v", sevenBZip2Props)
	}

	// External 7z Zstd maps to 0=ZSTD and 0d/0b; internal zstd levels never appear.
	zstd := catResolve(t, archive.Choice{
		Format: archive.Format7z, Codec: archive.CodecZstd, Level: catLevel(t, 7),
		Encryption: archive.Encryption{Mode: archive.EncryptionNone},
		Values:     []archive.Property{{Key: "d", Value: "1MiB"}, {Key: "b", Value: "4MiB"}},
	})
	zstdProps := catPropMap(zstd.Properties)
	if zstdProps["0"] != "ZSTD" || zstdProps["0d"] != "1048576b" || zstdProps["0b"] != "4194304b" {
		t.Fatalf("7z Zstd properties = %v", zstdProps)
	}
	if _, ok := zstdProps["zstd"]; ok {
		t.Errorf("no internal zstd level may be sent: %v", zstdProps)
	}
	if !catWarningCodes(zstd)[archive.WarningNonstandardMethod] {
		t.Errorf("7z Zstd warnings = %v, want nonstandardMethod", zstd.Warnings)
	}
	if err := catResolveErr(t, archive.Choice{Format: archive.FormatZip, Codec: archive.CodecZstd, Encryption: archive.Encryption{Mode: archive.EncryptionNone}}); !errors.Is(err, archive.ErrUnsupported) {
		t.Errorf("Zip Zstd error = %v, want ErrUnsupported", err)
	}

	// Native handlers accept their own higher level domains and never apply the
	// 7z method mapping. They carry a nonstandard format warning instead.
	brotli := catResolve(t, archive.Choice{Format: archive.FormatBrotli, Level: catLevel(t, 11), Encryption: archive.Encryption{Mode: archive.EncryptionNone}})
	if props := catPropMap(brotli.Properties); props["x"] != "11" || len(props) != 1 {
		t.Fatalf("brotli level 11 properties = %v", props)
	}
	if !catWarningCodes(brotli)[archive.WarningNonstandardFormat] {
		t.Errorf("brotli warnings = %v, want nonstandardFormat", brotli.Warnings)
	}
	if err := catResolveErr(t, archive.Choice{Format: archive.FormatBrotli, Level: catLevel(t, 12), Encryption: archive.Encryption{Mode: archive.EncryptionNone}}); !errors.Is(err, archive.ErrUnsupported) {
		t.Errorf("brotli level 12 error = %v, want ErrUnsupported", err)
	}
	lizard := catResolve(t, archive.Choice{Format: archive.FormatLizard, Level: catLevel(t, 49), Encryption: archive.Encryption{Mode: archive.EncryptionNone}})
	if props := catPropMap(lizard.Properties); props["x"] != "49" {
		t.Fatalf("lizard level 49 properties = %v", props)
	}
	if err := catResolveErr(t, archive.Choice{Format: archive.FormatLizard, Level: catLevel(t, 7), Encryption: archive.Encryption{Mode: archive.EncryptionNone}}); !errors.Is(err, archive.ErrUnsupported) {
		t.Errorf("lizard level 7 error = %v, want ErrUnsupported", err)
	}
	if levels, _ := archive.DefaultCatalog().WriteLevels(archive.FormatLZ4); !levels.Contains(12) || !levels.Contains(1) || levels.Contains(0) {
		t.Errorf("LZ4 levels = %v, want 1..12", levels.Levels())
	}
	if levels, _ := archive.DefaultCatalog().WriteLevels(archive.FormatLZ5); !levels.Contains(15) || !levels.Contains(1) {
		t.Errorf("LZ5 levels = %v, want 1..15", levels.Levels())
	}
}

func TestResolveStoreRuleDisablesCompressionParameters(t *testing.T) {
	store := catResolve(t, archive.Choice{Format: archive.Format7z, Level: catLevel(t, 0), Encryption: archive.Encryption{Mode: archive.EncryptionNone}})
	storeProps := catPropMap(store.Properties)
	if len(storeProps) != 1 || storeProps["x"] != "0" {
		t.Fatalf("7z Store Auto properties = %v, want only x=0", storeProps)
	}
	if store.Method != archive.CodecStore || len(store.Parameters) != 0 {
		t.Fatalf("7z Store Auto = method %q params %+v, want Copy and no params", store.Method, store.Parameters)
	}
	if !catContains(store.Omitted, "m") {
		t.Fatalf("7z Store Auto omitted = %v, want m", store.Omitted)
	}
	if catContains(store.Omitted, "memuse") {
		t.Errorf("Store must not list memuse as an omitted applicable parameter: %v", store.Omitted)
	}

	explicitCopy := catResolve(t, archive.Choice{Format: archive.Format7z, Codec: archive.CodecStore, Level: catLevel(t, 0), Encryption: archive.Encryption{Mode: archive.EncryptionNone}})
	if props := catPropMap(explicitCopy.Properties); props["x"] != "0" || props["0"] != "Copy" || len(props) != 2 {
		t.Fatalf("7z Store Copy properties = %v", props)
	}
	autoLevelCopy := catResolve(t, archive.Choice{Format: archive.Format7z, Codec: archive.CodecStore, Encryption: archive.Encryption{Mode: archive.EncryptionNone}})
	if props := catPropMap(autoLevelCopy.Properties); props["0"] != "Copy" || len(props) != 1 {
		t.Fatalf("7z Auto-level Copy properties = %v", props)
	}
	if !catContains(autoLevelCopy.Omitted, "x") {
		t.Errorf("7z Auto-level Copy omitted = %v", autoLevelCopy.Omitted)
	}

	if err := catResolveErr(t, archive.Choice{Format: archive.Format7z, Codec: archive.CodecLZMA2, Level: catLevel(t, 0), Encryption: archive.Encryption{Mode: archive.EncryptionNone}}); !errors.Is(err, archive.ErrUnsupported) {
		t.Errorf("7z level 0 + LZMA2 error = %v, want ErrUnsupported", err)
	}
	if err := catResolveErr(t, archive.Choice{Format: archive.Format7z, Codec: archive.CodecStore, Level: catLevel(t, 5), Encryption: archive.Encryption{Mode: archive.EncryptionNone}}); !errors.Is(err, archive.ErrInvalid) {
		t.Errorf("7z level 5 + Copy error = %v, want ErrInvalid", err)
	}
	if err := catResolveErr(t, archive.Choice{Format: archive.Format7z, Level: catLevel(t, 0), Encryption: archive.Encryption{Mode: archive.EncryptionNone}, Values: []archive.Property{{Key: "d", Value: "64MiB"}}}); !errors.Is(err, archive.ErrInvalid) {
		t.Errorf("7z Store + d error = %v, want ErrInvalid", err)
	}
	if err := catResolveErr(t, archive.Choice{Format: archive.Format7z, Level: catLevel(t, 0), Encryption: archive.Encryption{Mode: archive.EncryptionNone}, Values: []archive.Property{{Key: "memuse", Value: "80%"}}}); !errors.Is(err, archive.ErrInvalid) {
		t.Errorf("7z Store + memuse error = %v, want ErrInvalid", err)
	}

	zipStore := catResolve(t, archive.Choice{Format: archive.FormatZip, Level: catLevel(t, 0), Encryption: archive.Encryption{Mode: archive.EncryptionNone}})
	if props := catPropMap(zipStore.Properties); len(props) != 1 || props["x"] != "0" {
		t.Fatalf("zip Store Auto properties = %v, want only x=0", props)
	}
	if err := catResolveErr(t, archive.Choice{Format: archive.FormatZip, Codec: archive.CodecDeflate, Level: catLevel(t, 0), Encryption: archive.Encryption{Mode: archive.EncryptionNone}}); !errors.Is(err, archive.ErrUnsupported) {
		t.Errorf("zip level 0 + Deflate error = %v, want ErrUnsupported", err)
	}
	if err := catResolveErr(t, archive.Choice{Format: archive.FormatTar, Codec: archive.CodecStore, Level: catLevel(t, 0), Encryption: archive.Encryption{Mode: archive.EncryptionNone}}); !errors.Is(err, archive.ErrUnsupported) {
		t.Errorf("tar explicit Store method error = %v, want ErrUnsupported (no method choice)", err)
	}
	tarAuto := catResolve(t, archive.Choice{Format: archive.FormatTar, Encryption: archive.Encryption{Mode: archive.EncryptionNone}})
	if len(tarAuto.Properties) != 0 || tarAuto.Method != archive.CodecStore {
		t.Fatalf("tar Auto properties = %v method %q, want empty/Copy", tarAuto.Properties, tarAuto.Method)
	}
	if !catContains(tarAuto.Omitted, "x") || !catContains(tarAuto.Omitted, "m") {
		t.Errorf("tar Auto omitted = %v, want x and m", tarAuto.Omitted)
	}
	tarStore := catResolve(t, archive.Choice{Format: archive.FormatTar, Level: catLevel(t, 0), Encryption: archive.Encryption{Mode: archive.EncryptionNone}})
	if props := catPropMap(tarStore.Properties); props["x"] != "0" || len(props) != 1 {
		t.Fatalf("tar Store properties = %v", props)
	}
	if err := catResolveErr(t, archive.Choice{Format: archive.FormatTar, Level: catLevel(t, 7), Encryption: archive.Encryption{Mode: archive.EncryptionNone}}); !errors.Is(err, archive.ErrUnsupported) {
		t.Errorf("tar level 7 error = %v, want ErrUnsupported", err)
	}

	catalog := archive.DefaultCatalog()
	if method, ok := catalog.StoreMethod(archive.Format7z); !ok || method != archive.CodecStore {
		t.Errorf("7z StoreMethod = %q, %v", method, ok)
	}
	if _, ok := catalog.StoreMethod(archive.FormatZstd); ok {
		t.Error("native Zstd level 0 is not Store")
	}
	if !catalog.IsStoreOnlyMethod(archive.FormatZip, archive.CodecStore) || catalog.IsStoreOnlyMethod(archive.FormatZstd, archive.CodecStore) || catalog.IsStoreOnlyMethod(archive.Format7z, archive.CodecDeflate) {
		t.Error("IsStoreOnlyMethod mapping is wrong")
	}
	if catalog.LevelAcceptsParameters(archive.Format7z, catLevel(t, 0)) {
		t.Error("7z Store must not accept compression parameters")
	}
	if !catalog.LevelAcceptsParameters(archive.Format7z, catLevel(t, 7)) {
		t.Error("7z Maximum must accept compression parameters")
	}
	if !catalog.LevelAcceptsParameters(archive.FormatZstd, catLevel(t, 0)) || catalog.IsStoreLevel(archive.FormatZstd, catLevel(t, 0)) {
		t.Error("native Zstd level 0 is a compression level, not Store")
	}
	zstdNative := catResolve(t, archive.Choice{Format: archive.FormatZstd, Level: catLevel(t, 0), Encryption: archive.Encryption{Mode: archive.EncryptionNone}})
	if props := catPropMap(zstdNative.Properties); props["x"] != "0" || len(props) != 1 {
		t.Fatalf("native zstd level 0 properties = %v, want x=0 only", props)
	}
}

func TestResolveEncryptionDefaultsAndConflicts(t *testing.T) {
	catalog := archive.DefaultCatalog()
	sevenDefault, ok := catalog.DefaultEncryption(archive.Format7z, true)
	if !ok || sevenDefault.Mode != archive.EncryptionAES256 || !sevenDefault.EncryptHeaders {
		t.Fatalf("7z product encryption default = %+v, %v", sevenDefault, ok)
	}
	zipDefault, ok := catalog.DefaultEncryption(archive.FormatZip, true)
	if !ok || zipDefault.Mode != archive.EncryptionAES256 || zipDefault.EncryptHeaders {
		t.Fatalf("zip product encryption default = %+v, %v", zipDefault, ok)
	}
	gzipDefault, _ := catalog.DefaultEncryption(archive.FormatGZip, true)
	if gzipDefault.Mode != archive.EncryptionNone {
		t.Fatalf("gzip encryption default = %+v", gzipDefault)
	}
	sevenOff, _ := catalog.DefaultEncryption(archive.Format7z, false)
	if sevenOff.Mode != archive.EncryptionNone {
		t.Fatalf("7z no-password default = %+v", sevenOff)
	}

	seven := catResolve(t, archive.Choice{Format: archive.Format7z, Codec: archive.CodecLZMA2, Level: catLevel(t, 7), Encryption: sevenDefault})
	if props := catPropMap(seven.Properties); props["he"] != "on" {
		t.Fatalf("7z header-encrypted properties = %v", props)
	}
	if _, ok := catPropMap(seven.Properties)["em"]; ok {
		t.Error("7z must not send the Zip em property")
	}
	if !catWarningCodes(seven)[archive.WarningReceiverEncryption] {
		t.Errorf("7z encryption warnings = %v, want receiverEncryptionSupport", seven.Warnings)
	}
	sevenNoHeaders := catResolve(t, archive.Choice{Format: archive.Format7z, Codec: archive.CodecLZMA2, Level: catLevel(t, 7), Encryption: archive.Encryption{Mode: archive.EncryptionAES256}})
	if props := catPropMap(sevenNoHeaders.Properties); props["he"] != "off" {
		t.Fatalf("7z headers-off properties = %v", props)
	}
	if !catWarningCodes(sevenNoHeaders)[archive.WarningHeaderEncryptionOff] {
		t.Errorf("7z headers-off warnings = %v, want headerEncryptionOff", sevenNoHeaders.Warnings)
	}

	zipAES := catResolve(t, archive.Choice{Format: archive.FormatZip, Codec: archive.CodecDeflate, Level: catLevel(t, 7), Encryption: archive.Encryption{Mode: archive.EncryptionAES256}})
	if props := catPropMap(zipAES.Properties); props["em"] != "AES256" {
		t.Fatalf("zip AES properties = %v", props)
	}
	zipCrypto := catResolve(t, archive.Choice{Format: archive.FormatZip, Codec: archive.CodecDeflate, Level: catLevel(t, 7), Encryption: archive.Encryption{Mode: archive.EncryptionZipCrypto}})
	if props := catPropMap(zipCrypto.Properties); props["em"] != "ZipCrypto" {
		t.Fatalf("zip ZipCrypto properties = %v", props)
	}
	if !catWarningCodes(zipCrypto)[archive.WarningWeakEncryption] {
		t.Errorf("zip ZipCrypto warnings = %v, want weakEncryption", zipCrypto.Warnings)
	}
	if err := catResolveErr(t, archive.Choice{Format: archive.FormatZip, Codec: archive.CodecDeflate, Level: catLevel(t, 7), Encryption: archive.Encryption{Mode: archive.EncryptionAES256, EncryptHeaders: true}}); !errors.Is(err, archive.ErrUnsupported) {
		t.Errorf("zip header encryption error = %v, want ErrUnsupported", err)
	}
	if err := catResolveErr(t, archive.Choice{Format: archive.FormatGZip, Level: catLevel(t, 7), Encryption: archive.Encryption{Mode: archive.EncryptionAES256}}); !errors.Is(err, archive.ErrUnsupported) {
		t.Errorf("gzip AES error = %v, want ErrUnsupported", err)
	}
	if err := catResolveErr(t, archive.Choice{Format: archive.Format7z, Level: catLevel(t, 7), Encryption: archive.Encryption{Mode: archive.EncryptionNone, EncryptHeaders: true}}); !errors.Is(err, archive.ErrInvalid) {
		t.Errorf("header encryption without AES error = %v, want ErrInvalid", err)
	}
	if err := catResolveErr(t, archive.Choice{Format: archive.Format7z, Codec: archive.CodecLZMA2, Level: catLevel(t, 7), Encryption: archive.Encryption{Mode: archive.EncryptionNone}, Values: []archive.Property{{Key: "he", Value: "on"}}}); !errors.Is(err, archive.ErrInvalid) {
		t.Errorf("expert he override error = %v, want ErrInvalid typed-field conflict", err)
	}
	if err := catResolveErr(t, archive.Choice{Format: archive.FormatZip, Codec: archive.CodecDeflate, Level: catLevel(t, 7), Encryption: archive.Encryption{Mode: archive.EncryptionNone}, Values: []archive.Property{{Key: "em", Value: "AES256"}}}); !errors.Is(err, archive.ErrInvalid) {
		t.Errorf("expert em override error = %v, want ErrInvalid typed-field conflict", err)
	}
}

func TestResolveCredentialChannelsAndReservedKeys(t *testing.T) {
	for _, key := range []string{"password", "passwd", "pwd", "secret", "p", "-p", "-phunter2", "--password=x", "password=hunter2"} {
		err := catResolveErr(t, archive.Choice{
			Format: archive.Format7z, Codec: archive.CodecLZMA2, Level: catLevel(t, 7),
			Encryption: archive.Encryption{Mode: archive.EncryptionNone},
			Values:     []archive.Property{{Key: key, Value: "hunter2"}},
		})
		if !errors.Is(err, archive.ErrCredentialParameter) {
			t.Errorf("credential key %q error = %v, want ErrCredentialParameter", key, err)
		}
		if strings.Contains(err.Error(), "hunter2") {
			t.Errorf("credential key %q leaked its value: %v", key, err)
		}
	}
	for _, key := range []string{"x", "m"} {
		err := catResolveErr(t, archive.Choice{Format: archive.Format7z, Level: catLevel(t, 7), Encryption: archive.Encryption{Mode: archive.EncryptionNone}, Values: []archive.Property{{Key: key, Value: "7"}}})
		if !errors.Is(err, archive.ErrInvalid) {
			t.Errorf("reserved key %q error = %v, want ErrInvalid", key, err)
		}
	}
	// pass is legal for BZip2 and Deflate and must not be treated as a password.
	for _, tc := range []struct {
		choice archive.Choice
		value  string
	}{
		{archive.Choice{Format: archive.FormatZip, Codec: archive.CodecBZip2, Level: catLevel(t, 7), Encryption: archive.Encryption{Mode: archive.EncryptionNone}, Values: []archive.Property{{Key: "pass", Value: "2"}}}, "2"},
		{archive.Choice{Format: archive.FormatZip, Codec: archive.CodecDeflate, Level: catLevel(t, 7), Encryption: archive.Encryption{Mode: archive.EncryptionNone}, Values: []archive.Property{{Key: "pass", Value: "2"}}}, "2"},
		{archive.Choice{Format: archive.FormatGZip, Codec: archive.CodecDeflate, Level: catLevel(t, 7), Encryption: archive.Encryption{Mode: archive.EncryptionNone}, Values: []archive.Property{{Key: "pass", Value: "2"}}}, "2"},
	} {
		resolved := catResolve(t, tc.choice)
		if props := catPropMap(resolved.Properties); props["pass"] != tc.value {
			t.Errorf("pass for %s = %v", tc.choice.Format, props)
		}
	}
	if err := catResolveErr(t, archive.Choice{Format: archive.Format7z, Codec: archive.CodecLZMA2, Level: catLevel(t, 7), Encryption: archive.Encryption{Mode: archive.EncryptionNone}, Values: []archive.Property{{Key: "d", Value: "64MiB"}, {Key: "d", Value: "32MiB"}}}); !errors.Is(err, archive.ErrInvalid) {
		t.Errorf("duplicate parameter error = %v, want ErrInvalid", err)
	}
}

func TestParameterSchemasAndKnownDefaults(t *testing.T) {
	catalog := archive.DefaultCatalog()
	specs, err := catalog.ParameterSpecs(archive.Format7z, archive.CodecPPMd)
	catMust(t, err)
	if got := catKeys(specs); !reflect.DeepEqual(got, []string{"memuse", "mt", "s", "mem", "o"}) {
		t.Fatalf("7z PPMd specs = %v", got)
	}
	specs, err = catalog.ParameterSpecs(archive.FormatZip, archive.CodecDeflate)
	catMust(t, err)
	if got := catKeys(specs); !reflect.DeepEqual(got, []string{"memuse", "mt", "fb", "pass", "a", "mc"}) {
		t.Fatalf("zip Deflate specs = %v", got)
	}
	specs, err = catalog.ParameterSpecs(archive.Format7z, archive.CodecBZip2)
	catMust(t, err)
	if got := catKeys(specs); !reflect.DeepEqual(got, []string{"memuse", "mt", "s", "d", "pass"}) {
		t.Fatalf("7z BZip2 specs = %v", got)
	}
	memUse, ok := findCatSpec(specs, "memuse")
	if !ok || memUse.Auto != archive.AutoSendDefault || memUse.DefaultValue != "80%" || memUse.Tier != archive.ParameterDedicated {
		t.Fatalf("memuse spec = %+v, %v", memUse, ok)
	}
	dict, ok := findCatSpec(specs, "d")
	if !ok || dict.Unit != archive.UnitBytes || dict.Min != 100000 || dict.Max != 900000 || dict.Step != 100000 {
		t.Fatalf("bzip2 d spec = %+v, %v", dict, ok)
	}
	pass, ok := findCatSpec(specs, "pass")
	if !ok || pass.Kind != archive.ParameterUint || pass.Max != 10 || pass.Tier != archive.ParameterExpert {
		t.Fatalf("bzip2 pass spec = %+v, %v", pass, ok)
	}
	empty, err := catalog.ParameterSpecs(archive.FormatTar, "")
	catMust(t, err)
	if len(empty) != 0 {
		t.Fatalf("tar specs = %+v, want none", empty)
	}
	if _, err := catalog.ParameterSpecs(archive.FormatRar, ""); !errors.Is(err, archive.ErrUnsupported) {
		t.Errorf("rar specs error = %v, want ErrUnsupported", err)
	}
	if _, err := catalog.ParameterSpecs(archive.FormatGZip, archive.CodecLZMA2); !errors.Is(err, archive.ErrUnsupported) {
		t.Errorf("gzip LZMA2 specs error = %v, want ErrUnsupported", err)
	}

	key, err := catalog.ParameterPropertyKey(archive.Format7z, "d", archive.CodecLZMA2)
	catMust(t, err)
	if key != "0d" {
		t.Errorf("7z d property key = %q, want 0d", key)
	}
	key, err = catalog.ParameterPropertyKey(archive.Format7z, "memuse", archive.CodecLZMA2)
	catMust(t, err)
	if key != "memuse" {
		t.Errorf("7z memuse property key = %q, want bare memuse", key)
	}
	key, err = catalog.ParameterPropertyKey(archive.FormatZip, "d", archive.CodecBZip2)
	catMust(t, err)
	if key != "d" {
		t.Errorf("zip d property key = %q, want d", key)
	}
	if _, err := catalog.ParameterPropertyKey(archive.FormatZip, "d", archive.CodecDeflate); !errors.Is(err, archive.ErrUnsupported) {
		t.Errorf("zip Deflate d property error = %v, want ErrUnsupported", err)
	}
	prop, err := catalog.MethodProperty(archive.Format7z, archive.CodecLZMA2)
	catMust(t, err)
	if prop != (archive.Property{Key: "0", Value: "LZMA2"}) {
		t.Errorf("7z method property = %+v", prop)
	}
	prop, err = catalog.MethodProperty(archive.FormatZip, archive.CodecDeflate)
	catMust(t, err)
	if prop != (archive.Property{Key: "m", Value: "Deflate"}) {
		t.Errorf("zip method property = %+v", prop)
	}
	prop, err = catalog.MethodProperty(archive.Format7z, archive.CodecZstd)
	catMust(t, err)
	if prop != (archive.Property{Key: "0", Value: "ZSTD"}) {
		t.Errorf("7z Zstd method property = %+v", prop)
	}
	if _, err := catalog.MethodProperty(archive.FormatTar, archive.CodecStore); !errors.Is(err, archive.ErrUnsupported) {
		t.Errorf("tar method property error = %v, want ErrUnsupported", err)
	}

	known := catalog.KnownDefaults(archive.Format7z, archive.CodecLZMA2, 7)
	if len(known) != 3 {
		t.Fatalf("7z LZMA2 level 7 known defaults = %+v", known)
	}
	byKey := map[string]archive.KnownDefault{}
	for _, item := range known {
		byKey[item.Key] = item
	}
	if byKey["d"].Value != "134217728b" || byKey["fb"].Value != "64" || byKey["s"].Value != "17179869184b" {
		t.Errorf("7z LZMA2 level 7 defaults = %+v", byKey)
	}
	for _, item := range known {
		if !strings.Contains(item.Basis, "not benchmarked") {
			t.Errorf("known default %+v must be marked source-derived/not benchmarked", item)
		}
	}
	bzip2Known := catalog.KnownDefaults(archive.FormatBZip2, "", 7)
	for _, item := range bzip2Known {
		if item.Key == "d" && (item.Value != "900000b" || item.Unit != archive.UnitBytes) {
			t.Errorf("bzip2 dictionary default = %+v, want 900000b bytes", item)
		}
	}
	zipKnown := catalog.KnownDefaults(archive.FormatZip, archive.CodecDeflate, 7)
	for _, item := range zipKnown {
		if item.Key == "d" && (item.Value != "32768b" || item.Settable) {
			t.Errorf("zip Deflate fixed window default = %+v", item)
		}
	}
}

func findCatSpec(specs []archive.ParameterSpec, key string) (archive.ParameterSpec, bool) {
	for _, spec := range specs {
		if spec.Key == key {
			return spec, true
		}
	}
	return archive.ParameterSpec{}, false
}

func TestProjectCapabilitiesRuntimeIntersection(t *testing.T) {
	runtime := catNativeRuntime()
	if len(runtime.Formats) != 63 || len(runtime.Codecs) != 26 || len(runtime.Hashers) != 17 {
		t.Fatalf("native fixture counts = %d/%d/%d, want 63/26/17", len(runtime.Formats), len(runtime.Codecs), len(runtime.Hashers))
	}
	caps := catCapabilities(t, runtime, archive.PlatformMacOS, catAllGates())
	check := func(format archive.Format) (archive.FormatCapability, bool) {
		fc, ok := caps.Format(format)
		if !ok {
			t.Fatalf("format %s missing from capabilities", format)
		}
		return fc, true
	}
	seven, _ := check(archive.Format7z)
	if !seven.Read || !seven.Write || !seven.WriteLevels.Contains(7) || !seven.WriteLevels.Contains(9) {
		t.Errorf("7z capability = %+v", seven)
	}
	for _, codec := range []archive.Codec{archive.CodecLZMA2, archive.CodecLZMA, archive.CodecPPMd, archive.CodecBZip2, archive.CodecZstd, archive.CodecStore} {
		if !catContainsCodec(seven.WriteCodecs, codec) {
			t.Errorf("7z compiled codecs %v miss %s", seven.WriteCodecs, codec)
		}
	}
	for _, codec := range []archive.Codec{archive.CodecBrotli, archive.CodecLZ4, archive.CodecLZ5, archive.CodecLizard, archive.CodecKanzi} {
		if catContainsCodec(seven.WriteCodecs, codec) {
			t.Errorf("7z must not advertise unbuilt codec %s: %v", codec, seven.WriteCodecs)
		}
	}
	zip, _ := check(archive.FormatZip)
	if want := []archive.Codec{archive.CodecDeflate, archive.CodecDeflate64, archive.CodecBZip2, archive.CodecLZMA, archive.CodecPPMd, archive.CodecStore}; !reflect.DeepEqual(zip.WriteCodecs, want) {
		t.Errorf("zip codecs = %v, want %v", zip.WriteCodecs, want)
	}
	if !reflect.DeepEqual(zip.WriteLevels.Levels(), []archive.CompressionLevel{0, 1, 3, 5, 7, 9}) {
		t.Errorf("zip levels = %v", zip.WriteLevels.Levels())
	}
	gzip, _ := check(archive.FormatGZip)
	if !reflect.DeepEqual(gzip.WriteCodecs, []archive.Codec{archive.CodecDeflate}) || !gzip.WriteLevels.Contains(9) {
		t.Errorf("gzip capability = %+v", gzip)
	}
	bzip2, _ := check(archive.FormatBZip2)
	if !reflect.DeepEqual(bzip2.WriteCodecs, []archive.Codec{archive.CodecBZip2}) || !bzip2.WriteLevels.Contains(9) {
		t.Errorf("bzip2 capability = %+v", bzip2)
	}
	xz, _ := check(archive.FormatXZ)
	if !reflect.DeepEqual(xz.WriteCodecs, []archive.Codec{archive.CodecLZMA2}) || xz.WriteLevels.Contains(0) {
		t.Errorf("xz capability = %+v", xz)
	}
	for _, format := range []archive.Format{archive.FormatTar, archive.FormatWim} {
		fc, _ := check(format)
		if len(fc.WriteCodecs) != 0 || !reflect.DeepEqual(fc.WriteLevels.Levels(), []archive.CompressionLevel{0}) {
			t.Errorf("%s capability = %+v, want store-only with no method choice", format, fc)
		}
	}
	for _, format := range []archive.Format{archive.FormatRar, archive.FormatRar5} {
		fc, _ := check(format)
		if !fc.Read || fc.Write || len(fc.WriteCodecs) != 0 || !fc.WriteLevels.Empty() {
			t.Errorf("%s must be read-only: %+v", format, fc)
		}
	}
	cab, _ := check(archive.Format("cab"))
	if !cab.Read || cab.Write {
		t.Errorf("runtime-only cab = %+v, want read-only", cab)
	}
	zstd, _ := check(archive.FormatZstd)
	if !zstd.Read || !zstd.Write || len(zstd.WriteCodecs) != 0 {
		t.Errorf("zstd native capability = %+v", zstd)
	}
	if !reflect.DeepEqual(zstd.WriteLevels.Levels(), []archive.CompressionLevel{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}) {
		t.Errorf("zstd native levels = %v", zstd.WriteLevels.Levels())
	}
	for _, format := range []archive.Format{archive.FormatBrotli, archive.FormatLZ4, archive.FormatLZ5, archive.FormatLizard} {
		if _, ok := caps.Format(format); ok {
			t.Errorf("unbuilt native extension %s must not appear in capabilities", format)
		}
	}
	if _, ok := caps.Format(archive.Format("kanzi")); ok {
		t.Error("Kanzi is a codec candidate, not a native format")
	}

	// The extended ZS.Codecs build adds native handlers and 7z codecs; Kanzi
	// stays a codec without creating a native format.
	extended := catCapabilities(t, catExtendedRuntime(), archive.PlatformMacOS, catAllGates())
	sevenExt, _ := extended.Format(archive.Format7z)
	if !catContainsCodec(sevenExt.WriteCodecs, archive.CodecBrotli) || !catContainsCodec(sevenExt.WriteCodecs, archive.CodecLizard) || !catContainsCodec(sevenExt.WriteCodecs, archive.CodecKanzi) {
		t.Errorf("extended 7z codecs = %v", sevenExt.WriteCodecs)
	}
	for _, format := range []archive.Format{archive.FormatBrotli, archive.FormatLZ4, archive.FormatLZ5, archive.FormatLizard} {
		fc, ok := extended.Format(format)
		if !ok || !fc.Read || !fc.Write {
			t.Errorf("extended native %s capability = %+v, %v", format, fc, ok)
		}
	}
	brotli, _ := extended.Format(archive.FormatBrotli)
	if !reflect.DeepEqual(brotli.WriteLevels.Levels(), []archive.CompressionLevel{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11}) {
		t.Errorf("brotli native levels = %v", brotli.WriteLevels.Levels())
	}
	lizard, _ := extended.Format(archive.FormatLizard)
	if lizard.WriteLevels.Contains(9) || !lizard.WriteLevels.Contains(10) || !lizard.WriteLevels.Contains(49) {
		t.Errorf("lizard native levels = %v", lizard.WriteLevels.Levels())
	}
	if _, ok := extended.Format(archive.Format("kanzi")); ok {
		t.Error("Kanzi must not become a native format even when its codec is compiled")
	}
}

func TestProjectCapabilitiesGatesAndPlatform(t *testing.T) {
	runtime := catNativeRuntime()
	if caps, err := archive.ProjectCapabilities(archive.ProjectInput{SnapshotID: "s", Build: catBuild(), Platform: archive.PlatformMacOS, Runtime: runtime, Gates: nil}); err != nil || len(caps.Formats) != 0 || caps.SupportsSafeExtract {
		t.Fatalf("nil gates = %d formats, safeExtract=%v, %v; want no formats and false", len(caps.Formats), caps.SupportsSafeExtract, err)
	}
	readOnly := catCapabilities(t, runtime, archive.PlatformMacOS, archive.StageGates{archive.GateRead: true})
	if len(readOnly.Formats) == 0 {
		t.Fatal("GateRead should expose readable formats")
	}
	if readOnly.SupportsSafeExtract {
		t.Error("GateRead alone must not advertise safe extraction")
	}
	for _, fc := range readOnly.Formats {
		if fc.Write {
			t.Errorf("GateRead alone must not advertise write: %+v", fc)
		}
		if !fc.Read {
			t.Errorf("GateRead format without read: %+v", fc)
		}
	}
	createOnly := catCapabilities(t, runtime, archive.PlatformMacOS, archive.StageGates{archive.GateRead: true, archive.GateCreate: true})
	seven, ok := createOnly.Format(archive.Format7z)
	if !ok || !seven.Write || !seven.Read {
		t.Fatalf("GateRead+GateCreate 7z = %+v, %v", seven, ok)
	}
	zstd, ok := createOnly.Format(archive.FormatZstd)
	if !ok || !zstd.Read || zstd.Write {
		t.Fatalf("zstd without GateNativeExtension = %+v, %v; want read-only", zstd, ok)
	}
	zip, _ := createOnly.Format(archive.FormatZip)
	if !zip.Write || !catContainsCodec(zip.WriteCodecs, archive.CodecStore) {
		t.Errorf("zip create capability = %+v", zip)
	}
	if createOnly.SupportsSafeExtract {
		t.Error("GateRead+GateCreate must not advertise safe extraction")
	}
	extractOnly := catCapabilities(t, runtime, archive.PlatformMacOS, archive.StageGates{archive.GateRead: true, archive.GateExtractSafe: true})
	if !extractOnly.SupportsSafeExtract {
		t.Error("GateRead+GateExtractSafe should advertise safe extraction")
	}
	if len(extractOnly.Formats) == 0 {
		t.Fatal("GateRead+GateExtractSafe should expose readable formats")
	}
	for _, fc := range extractOnly.Formats {
		if fc.Write {
			t.Errorf("GateRead+GateExtractSafe must not advertise write: %+v", fc)
		}
		if !fc.Read {
			t.Errorf("GateRead+GateExtractSafe format without read: %+v", fc)
		}
	}
	onlyExtract := catCapabilities(t, runtime, archive.PlatformMacOS, archive.StageGates{archive.GateExtractSafe: true})
	if onlyExtract.SupportsSafeExtract || len(onlyExtract.Formats) != 0 {
		t.Errorf("GateExtractSafe without GateRead = %d formats, safeExtract=%v; want none and false", len(onlyExtract.Formats), onlyExtract.SupportsSafeExtract)
	}
	if all := catCapabilities(t, runtime, archive.PlatformMacOS, catAllGates()); !all.SupportsSafeExtract {
		t.Error("all gates should advertise safe extraction")
	}
	if emptyRuntime, err := archive.ProjectCapabilities(archive.ProjectInput{SnapshotID: "s", Build: catBuild(), Platform: archive.PlatformMacOS, Runtime: archive.RuntimeSnapshot{}, Gates: catAllGates()}); err != nil || emptyRuntime.SupportsSafeExtract {
		t.Errorf("empty runtime = safeExtract %v, err %v; want false and nil", emptyRuntime.SupportsSafeExtract, err)
	}
	extensionOnly := catCapabilities(t, catExtendedRuntime(), archive.PlatformMacOS, archive.StageGates{archive.GateRead: true, archive.GateCreate: true, archive.GateNativeExtension: true})
	for _, format := range []archive.Format{archive.FormatZstd, archive.FormatBrotli, archive.FormatLZ4, archive.FormatLZ5, archive.FormatLizard} {
		fc, ok := extensionOnly.Format(format)
		if !ok || !fc.Write {
			t.Errorf("native extension %s with Gates = %+v, %v", format, fc, ok)
		}
	}
	for _, platform := range []archive.Platform{archive.PlatformWindows, archive.PlatformMacOS} {
		if _, err := archive.ProjectCapabilities(archive.ProjectInput{SnapshotID: "s", Build: catBuild(), Platform: platform, Runtime: runtime, Gates: catAllGates()}); err != nil {
			t.Errorf("platform %s error = %v", platform, err)
		}
	}
	for _, platform := range []archive.Platform{"", "linux"} {
		if _, err := archive.ProjectCapabilities(archive.ProjectInput{SnapshotID: "s", Build: catBuild(), Platform: platform, Runtime: runtime, Gates: catAllGates()}); !errors.Is(err, archive.ErrUnsupported) {
			t.Errorf("platform %q error = %v, want ErrUnsupported", platform, err)
		}
	}
	if _, err := archive.ProjectCapabilities(archive.ProjectInput{SnapshotID: "", Build: catBuild(), Platform: archive.PlatformMacOS, Runtime: runtime}); !errors.Is(err, archive.ErrInvalid) {
		t.Errorf("empty snapshot error = %v, want ErrInvalid", err)
	}
	if _, err := archive.ProjectCapabilities(archive.ProjectInput{SnapshotID: "s", Build: archive.BuildInfo{}, Platform: archive.PlatformMacOS, Runtime: runtime}); !errors.Is(err, archive.ErrInvalid) {
		t.Errorf("invalid build error = %v, want ErrInvalid", err)
	}
}

func TestOpenTypesAndRuntimeNameMapping(t *testing.T) {
	openTypes := archive.OpenTypes()
	if len(openTypes) != 8 {
		t.Fatalf("open types = %d, want 8", len(openTypes))
	}
	want := []string{"", "*", "#", "#:e", "7z", "zip", "cab", "rar"}
	for i, openType := range openTypes {
		if openType.Value != want[i] {
			t.Errorf("open type %d = %q, want %q", i, openType.Value, want[i])
		}
	}
	unverified := 0
	for _, openType := range openTypes {
		if !openType.Verified {
			unverified++
		}
	}
	if unverified != 3 {
		t.Errorf("unverified open types = %d, want 3 (* # #:e)", unverified)
	}
	if openTypes[6].Format != archive.Format("cab") || openTypes[7].Format != archive.FormatRar {
		t.Errorf("open type formats = %+v", openTypes)
	}
	cases := map[string]archive.Format{
		"7z": archive.Format7z, "Rar": archive.FormatRar, "Rar5": archive.FormatRar5, "zstd": archive.FormatZstd,
		"brotli": archive.FormatBrotli, "lz4": archive.FormatLZ4, "lz5": archive.FormatLZ5, "lizard": archive.FormatLizard,
		"Cab": archive.Format("cab"), "zip": archive.FormatZip, "gzip": archive.FormatGZip, "bzip2": archive.FormatBZip2,
	}
	for name, wantFormat := range cases {
		got, ok := archive.FormatForRuntimeName(name)
		if !ok || got != wantFormat {
			t.Errorf("FormatForRuntimeName(%q) = %q, %v; want %q", name, got, ok, wantFormat)
		}
	}
	if _, ok := archive.FormatForRuntimeName("bad name!"); ok {
		t.Error("invalid runtime format name must fail closed")
	}
}

func TestProductDefaultsSFXAndEngineNames(t *testing.T) {
	defaults := archive.ProductDefaultsValue()
	if defaults.FirstFormat != archive.Format7z || defaults.FirstCodec != archive.CodecLZMA2 || defaults.FirstLevel != archive.LevelNormal {
		t.Errorf("first-run defaults = %+v", defaults)
	}
	if defaults.ZipEncryption != archive.EncryptionAES256 || !defaults.SevenZipEncryptHeaders {
		t.Errorf("encryption defaults = %+v", defaults)
	}
	if defaults.ClaimsDefaultAssociations {
		t.Error("product must not claim default file associations")
	}
	if defaults.UpdateMode != archive.UpdateAddAndReplace || defaults.PathMode != "relative" {
		t.Errorf("update defaults = %+v", defaults)
	}
	if modes := archive.UpdateModes(); len(modes) != 4 || modes[0] != archive.UpdateAddAndReplace || modes[3] != archive.UpdateSynchronize {
		t.Errorf("update modes = %v", modes)
	}
	sfx := archive.DefaultCatalog().SFXSupportFor(archive.Format7z)
	if !sfx.Supported || sfx.TargetPlatform != archive.PlatformWindows || !reflect.DeepEqual(sfx.Methods, []archive.Codec{archive.CodecStore, archive.CodecLZMA, archive.CodecLZMA2, archive.CodecPPMd}) {
		t.Errorf("7z SFX support = %+v", sfx)
	}
	if archive.DefaultCatalog().SFXSupportFor(archive.FormatZip).Supported {
		t.Error("ZIP must not support SFX")
	}
	catalog := archive.DefaultCatalog()
	for format, wantName := range map[archive.Format]string{
		archive.Format7z: "7z", archive.FormatZip: "zip", archive.FormatZstd: "zstd", archive.FormatBrotli: "brotli",
		archive.FormatRar: "Rar", archive.FormatRar5: "Rar5", archive.FormatLizard: "lizard",
	} {
		got, ok := catalog.FormatEngineName(format)
		if !ok || got != wantName {
			t.Errorf("FormatEngineName(%s) = %q, %v; want %q", format, got, ok, wantName)
		}
	}
	for codec, wantName := range map[archive.Codec]string{
		archive.CodecStore: "Copy", archive.CodecPPMd: "PPMD", archive.CodecZstd: "ZSTD", archive.CodecKanzi: "KANZI",
	} {
		got, ok := catalog.CodecEngineName(codec)
		if !ok || got != wantName {
			t.Errorf("CodecEngineName(%s) = %q, %v; want %q", codec, got, ok, wantName)
		}
	}
	if _, ok := catalog.FormatEngineName(archive.Format("cab")); ok {
		t.Error("runtime-only format has no static handler name mapping")
	}
}

func TestRuntimeSnapshotJSONShape(t *testing.T) {
	payload := `{"formats":[{"name":"zstd","canExtract":true,"canUpdate":true,"isHashHandler":false,"external":true}],"codecs":[{"name":"ZSTD","numStreams":1,"canEncode":true,"canDecode":true,"isFilter":false}],"hashers":[{"name":"CRC32","digestSize":4}]}`
	var runtime archive.RuntimeSnapshot
	if err := json.Unmarshal([]byte(payload), &runtime); err != nil {
		t.Fatalf("unmarshal runtime: %v", err)
	}
	if len(runtime.Formats) != 1 || runtime.Formats[0].Name != "zstd" || !runtime.Formats[0].CanUpdate {
		t.Fatalf("runtime formats = %+v", runtime.Formats)
	}
	if !runtime.HasHasher("crc32") || runtime.HasHasher("SHA256") {
		t.Errorf("HasHasher mismatch: %+v", runtime.Hashers)
	}
}
