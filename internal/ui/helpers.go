package appui

import (
	"strconv"
	"strings"

	"mygozip/internal/archive"
	"mygozip/internal/command"
)

func itoa(n int) string { return strconv.Itoa(n) }

// tf returns a binding-friendly translator for labels that follow the UI
// language. Never call c.tr directly in a view body; pass c.tf or a closure.
func (c *Controller) tf(key string, args ...any) func() string {
	return func() string { return c.tr(key, args...) }
}

// formatName renders a format in the current language. Call it from dialog
// bodies (open-time) or tables rebuilt on language change.
func (c *Controller) formatName(f archive.Format) string {
	if pair, ok := messages["fmt."+string(f)]; ok {
		if c.lang.Peek() == langZh {
			return pair[0]
		}
		return pair[1]
	}
	return strings.ToUpper(string(f))
}

// codecName renders a method in the current language.
func (c *Controller) codecName(codec archive.Codec) string {
	if pair, ok := messages["codec."+string(codec)]; ok {
		if c.lang.Peek() == langZh {
			return pair[0]
		}
		return pair[1]
	}
	return string(codec)
}

// levelLabel renders an explicit compression level. Maximum (7) and Ultra (9)
// never share a label.
func (c *Controller) levelLabel(level archive.CompressionLevel) string {
	switch level {
	case archive.LevelStore, archive.LevelFastest, archive.LevelNormal, archive.LevelMaximum, archive.LevelUltra:
		return c.trPeek("level." + itoa(int(level)))
	}
	if level <= 9 {
		return c.trPeek("level." + itoa(int(level)))
	}
	return c.trPeek("level.n", int(level))
}

// levelLabelAt is levelLabel for a plain int selection value.
func (c *Controller) levelLabelAt(level int) string {
	if level < 0 || level > 255 {
		return c.trPeek("level.auto")
	}
	return c.levelLabel(archive.CompressionLevel(level))
}

func (c *Controller) paramLabel(key string) string {
	if _, ok := messages["param."+key]; ok {
		return c.trPeek("param." + key)
	}
	return c.trPeek("param.unknown", key)
}

// paramUnitHint shows the value syntax a parameter accepts.
func (c *Controller) paramUnitHint(spec archive.ParameterSpec) string {
	switch spec.Kind {
	case archive.ParameterEnum:
		return strings.Join(spec.Enum, " / ")
	case archive.ParameterSize:
		return "B / K / M / G"
	case archive.ParameterSizeOrPercent:
		return "% / M / G"
	}
	return c.trPeek("param.unit.count")
}

// paramAutoText describes what Auto means for one parameter, per its schema:
// omit (leave it to the handler) or sendDefault (the original default value).
func (c *Controller) paramAutoText(spec archive.ParameterSpec) string {
	if spec.Auto == archive.AutoSendDefault {
		return c.trPeek("param.autoSend", spec.DefaultValue)
	}
	return c.trPeek("param.autoOmit")
}

// formatExt returns the default archive file extension for a create format.
func formatExt(f archive.Format) string {
	switch f {
	case archive.Format7z:
		return "7z"
	case archive.FormatZip:
		return "zip"
	case archive.FormatGZip:
		return "gz"
	case archive.FormatBZip2:
		return "bz2"
	case archive.FormatXZ:
		return "xz"
	case archive.FormatTar:
		return "tar"
	case archive.FormatWim:
		return "wim"
	case archive.FormatZstd:
		return "zst"
	case archive.FormatBrotli:
		return "br"
	case archive.FormatLZ4:
		return "lz4"
	case archive.FormatLZ5:
		return "lz5"
	case archive.FormatLizard:
		return "liz"
	}
	return string(f)
}

// formatFromExt maps an archive filename's extension to a format for tree and
// type labels only; capability checks always use the live snapshot.
func formatFromExt(ext string) (archive.Format, bool) {
	switch strings.ToLower(ext) {
	case "7z":
		return archive.Format7z, true
	case "zip":
		return archive.FormatZip, true
	case "gz", "gzip", "tgz":
		return archive.FormatGZip, true
	case "bz2", "bzip2", "tbz2":
		return archive.FormatBZip2, true
	case "xz", "txz":
		return archive.FormatXZ, true
	case "tar":
		return archive.FormatTar, true
	case "wim":
		return archive.FormatWim, true
	case "rar":
		return archive.FormatRar, true
	case "zst":
		return archive.FormatZstd, true
	case "br":
		return archive.FormatBrotli, true
	case "lz4":
		return archive.FormatLZ4, true
	case "lz5":
		return archive.FormatLZ5, true
	case "liz":
		return archive.FormatLizard, true
	}
	return "", false
}

// createFormatOptions lists the formats the create dialog offers. When the
// live build publishes writable formats they are the only offers; otherwise
// the static GUI-format catalog is shown for parameter inspection only, with
// previewOnly true so no write is attempted.
func (c *Controller) createFormatOptions() (formats []archive.Format, previewOnly bool) {
	caps := c.svc.Capabilities()
	for _, fc := range caps.Formats {
		if fc.Write {
			formats = append(formats, fc.Format)
		}
	}
	if len(formats) > 0 {
		// Common GUI formats first, then extended native formats.
		cat := archive.DefaultCatalog()
		gui := make([]archive.Format, 0, len(formats))
		ext := make([]archive.Format, 0, len(formats))
		for _, f := range formats {
			profile, _ := cat.FormatProfile(f)
			if profile.Group == archive.FormatGroupExtension {
				ext = append(ext, f)
			} else {
				gui = append(gui, f)
			}
		}
		return append(gui, ext...), false
	}
	cat := archive.DefaultCatalog()
	for _, p := range cat.FormatProfiles() {
		if p.Group == archive.FormatGroupGUI && p.Writable && !p.ReadOnly {
			formats = append(formats, p.Format)
		}
	}
	return formats, true
}

// levelsFor returns the allowed explicit levels for a format.
func (c *Controller) levelsFor(format archive.Format) []archive.CompressionLevel {
	caps := c.svc.Capabilities()
	if fc, ok := caps.Format(format); ok && fc.Write && !fc.WriteLevels.Empty() {
		return fc.WriteLevels.Levels()
	}
	cat := archive.DefaultCatalog()
	if opts, ok := cat.LevelOptions(format); ok {
		out := make([]archive.CompressionLevel, 0, len(opts))
		for _, o := range opts {
			out = append(out, o.Level)
		}
		return out
	}
	return nil
}

// methodsFor returns the selectable compression methods for a format, never
// including Store (level 0 expresses it) and never unverified codecs.
func (c *Controller) methodsFor(format archive.Format) []archive.Codec {
	cat := archive.DefaultCatalog()
	caps := c.svc.Capabilities()
	var raw []archive.Codec
	if fc, ok := caps.Format(format); ok && fc.Write && len(fc.WriteCodecs) > 0 {
		raw = append(raw, fc.WriteCodecs...)
	} else if truth, ok := cat.SourceTruth(format); ok && len(truth.GUIMethods) > 0 {
		raw = append(raw, truth.GUIMethods...)
	} else if profile, ok := cat.FormatProfile(format); ok {
		raw = append(raw, profile.Methods...)
	}
	out := make([]archive.Codec, 0, len(raw))
	for _, codec := range raw {
		if codec == archive.CodecStore {
			continue
		}
		dup := false
		for _, seen := range out {
			if seen == codec {
				dup = true
				break
			}
		}
		if !dup {
			out = append(out, codec)
		}
	}
	return out
}

// autoMethodFor returns the method a format uses when no method is chosen.
func (c *Controller) autoMethodFor(format archive.Format) archive.Codec {
	if profile, ok := archive.DefaultCatalog().FormatProfile(format); ok {
		return profile.AutoMethod
	}
	return ""
}

// effectiveMethod resolves the method a parameter schema applies to.
func (c *Controller) effectiveMethod(format archive.Format, method string) archive.Codec {
	if method != "" {
		return archive.Codec(method)
	}
	return c.autoMethodFor(format)
}

// specsFor returns the parameter schema for a format and method; the catalog is
// the only source of applicable keys, types and Auto semantics.
func (c *Controller) specsFor(format archive.Format, method string) ([]archive.ParameterSpec, error) {
	return archive.DefaultCatalog().ParameterSpecs(format, c.effectiveMethod(format, method))
}

// encryptionProfile returns the encryption choices and product defaults.
func (c *Controller) encryptionProfile(format archive.Format) (supports []archive.EncryptionSupport, productDefault archive.Encryption, ok bool) {
	supports, productDefault, _, ok = archive.DefaultCatalog().EncryptionProfile(format)
	return supports, productDefault, ok
}

func supportsHeaderEncryption(supports []archive.EncryptionSupport, mode archive.EncryptionMode) bool {
	for _, s := range supports {
		if s.Mode == mode {
			return s.HeaderEncryption
		}
	}
	return false
}

// warningText maps a catalog/plan warning code to localized text. Unknown codes
// fall back to the safe engine message.
func (c *Controller) warningText(w archive.Warning, format archive.Format, method archive.Codec) string {
	switch w.Code {
	case "receiverEncryptionSupport":
		return c.trPeek("create.receiverWarning")
	case "weakEncryption":
		return c.trPeek("create.weakEncryption")
	case "headerEncryptionOff":
		return c.trPeek("create.encryptNamesOff")
	case "nonstandardMethod":
		name := c.codecName(method)
		if method == "" {
			name = c.trPeek("create.method")
		}
		return c.trPeek("create.warningNonstandard", name)
	case "nonstandardFormat":
		return c.trPeek("create.warningExtension", c.formatName(format))
	case "targetExists":
		return c.trPeek("create.pathExists")
	case "emptyArchive":
		return c.trPeek("extract.previewSmartEmpty")
	}
	if w.Message != "" {
		return w.Message
	}
	return w.Code
}

// createBaseNameFromInputs proposes the base archive name from the selected
// inputs: the single item's base name, or the folder's name when several are
// chosen. The user can edit the resulting path.
func createBaseNameFromInputs(inputs []string, dir string) string {
	if len(inputs) == 1 {
		base := strings.TrimSuffix(strings.TrimRight(inputs[0], "/"), "")
		base = base[strings.LastIndexAny(base, "/\\")+1:]
		if base == "" {
			return "archive"
		}
		return strings.TrimSuffix(base, "."+extensionOf(base))
	}
	if len(inputs) > 1 {
		base := strings.TrimRight(dir, "/")
		base = base[strings.LastIndexAny(base, "/\\")+1:]
		if base != "" {
			return base
		}
	}
	return "archive"
}

// createCommandFor maps the initiating command, format and share choice to the
// stable command ID recorded on the task. A preset .7z/.zip keeps its target
// format; share choices use the matching *.andShare IDs.
func createCommandFor(id command.ID, format archive.Format, share bool) command.ID {
	if share {
		switch format {
		case archive.Format7z:
			return command.IDArchiveCreate7zAndShare
		case archive.FormatZip:
			return command.IDArchiveCreateZipAndShare
		}
		return command.IDArchiveCreateAndShare
	}
	switch id {
	case command.IDArchiveCreate7z, command.IDArchiveCreate7zAndShare:
		return command.IDArchiveCreate7z
	case command.IDArchiveCreateZip, command.IDArchiveCreateZipAndShare:
		return command.IDArchiveCreateZip
	}
	switch format {
	case archive.Format7z:
		return command.IDArchiveCreate7z
	case archive.FormatZip:
		return command.IDArchiveCreateZip
	}
	return command.IDArchiveCreate
}

func isAndShareCommand(id command.ID) bool {
	switch id {
	case command.IDArchiveCreateAndShare, command.IDArchiveCreate7zAndShare, command.IDArchiveCreateZipAndShare:
		return true
	}
	return false
}

func andShareForFormat(format archive.Format) command.ID {
	switch format {
	case archive.Format7z:
		return command.IDArchiveCreate7zAndShare
	case archive.FormatZip:
		return command.IDArchiveCreateZipAndShare
	}
	return command.IDArchiveCreateAndShare
}

func levelAllowed(levels []archive.CompressionLevel, level int) bool {
	for _, l := range levels {
		if int(l) == level {
			return true
		}
	}
	return false
}

func methodAllowed(codecs []archive.Codec, method string) bool {
	if method == "" {
		return true
	}
	for _, m := range codecs {
		if string(m) == method {
			return true
		}
	}
	return false
}
