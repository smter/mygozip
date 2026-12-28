package appui

import (
	"strings"

	"mygozip/internal/archive"
	"mygozip/internal/command"
)

// ShellLabel is one UI-owned two-language label. Generator code copies these
// strings into native tables; callers must not invent a second label table.
type ShellLabel struct {
	En     string
	ZhHans string
}

func shellLabelFromKey(key string) ShellLabel {
	pair, ok := messages[key]
	if !ok {
		return ShellLabel{}
	}
	return ShellLabel{En: pair[1], ZhHans: pair[0]}
}

func shellCommandLabelKey(id command.ID) string {
	switch id {
	case command.IDArchiveExtractTo:
		return "cmd.archive.extract.to"
	case command.IDArchiveCreate7z, command.IDArchiveCreate7zAndShare:
		return "cmd.archive.create.7z"
	case command.IDArchiveCreateZip, command.IDArchiveCreateZipAndShare:
		return "cmd.archive.create.zip"
	default:
		return cmdLabelKey(string(id))
	}
}

// ShellCommandLabels returns the localized label templates for exactly the
// shell command metadata owned by internal/command. Dynamic labels contain
// one literal %s placeholder; the metadata's LabelArgument defines its value.
func ShellCommandLabels() map[string]ShellLabel {
	out := make(map[string]ShellLabel, len(command.ShellCommands()))
	for _, record := range command.ShellCommands() {
		out[string(record.ID)] = shellLabelFromKey(shellCommandLabelKey(record.ID))
	}
	return out
}

var shellGroupLabels = map[string]ShellLabel{
	string(command.ShellGroupOpenTest):     {En: "Open and test", ZhHans: "打开与测试"},
	string(command.ShellGroupExtract):      {En: "Extract", ZhHans: "解压"},
	string(command.ShellGroupAddShare):     {En: "Add and share", ZhHans: "添加与分享"},
	string(command.ShellGroupVerify):       {En: "Verify", ZhHans: "校验"},
	string(command.ShellGroupLegacyExtras): {En: "Legacy extras", ZhHans: "兼容旧版额外项"},
}

// ShellGroupLabels returns group labels keyed by command.ShellGroupID.
func ShellGroupLabels() map[string]ShellLabel {
	out := make(map[string]ShellLabel, len(shellGroupLabels))
	for key, label := range shellGroupLabels {
		out[key] = label
	}
	return out
}

var shellFallbackLabels = map[string]ShellLabel{
	string(command.ShellLabelArgumentNone):          {},
	string(command.ShellLabelArgumentArchiveBase):   {En: "multiple archives", ZhHans: "多个归档"},
	string(command.ShellLabelArgumentSelectionBase): {En: "Archive", ZhHans: "归档"},
}

// ShellFallbackLabels returns placeholder fallback labels keyed by
// command.ShellLabelArgument.
func ShellFallbackLabels() map[string]ShellLabel {
	out := make(map[string]ShellLabel, len(shellFallbackLabels))
	for key, label := range shellFallbackLabels {
		out[key] = label
	}
	return out
}

func shellOpenTypeLabelKey(value string) string {
	switch value {
	case "":
		return "sub.openWith.auto"
	case "*":
		return "sub.openWith.star"
	case "#":
		return "sub.openWith.hash"
	case "#:e":
		return "sub.openWith.hashExt"
	case "7z":
		return "sub.openWith.7z"
	case "zip":
		return "sub.openWith.zip"
	case "cab":
		return "sub.openWith.cab"
	case "rar":
		return "sub.openWith.rar"
	default:
		return ""
	}
}

// ShellOpenTypeLabels returns the localized labels for every archive catalog
// open type, keyed by its stable value (including the empty automatic value).
func ShellOpenTypeLabels() map[string]ShellLabel {
	openTypes := archive.OpenTypes()
	out := make(map[string]ShellLabel, len(openTypes))
	for _, openType := range openTypes {
		key := shellOpenTypeLabelKey(openType.Value)
		if key == "" {
			out[openType.Value] = ShellLabel{}
			continue
		}
		out[openType.Value] = shellLabelFromKey(key)
	}
	return out
}

// ShellOpenFilterExtensions returns a defensive copy of the existing UI open
// dialog filter list. It is deliberately reference/cross-check material only:
// it is not the catalog-readable registration list and must not narrow it.
func ShellOpenFilterExtensions() []string {
	return append([]string(nil), archiveExtensions()...)
}

// ShellArchiveFormatForExtension asks the existing UI classifier which catalog
// format an extension represents. The generator uses it to cross-check its
// own catalog-readable simple-extension mapping, never as a second source.
func ShellArchiveFormatForExtension(extension string) (archive.Format, bool) {
	if extension == "" || strings.ToLower(extension) != extension || strings.Contains(extension, ".") {
		return "", false
	}
	return archiveFormatForName("placeholder." + extension)
}
