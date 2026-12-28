package appui

import (
	"strconv"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"mygozip/internal/app"
	"mygozip/internal/settings"
)

// resourceStrings holds the UI-owned text of the read-only resource budget
// section. Keeping them with this new component avoids editing the shared
// message catalog; a later settings-dialog integration may move them there.
type resourceStrings struct {
	Heading           string
	EffectiveTitle    string
	ConfiguredMode    string
	ModeAuto          string
	ModeCustom        string
	ModeUnknown       string
	LabelMaxSlots     string
	LabelRunBytes     string
	LabelSharedBytes  string
	LabelMaxEntries   string
	LabelListingBytes string
	LabelPerFileBytes string
	NoPerFilePath     string
	LogicalOnlyNote   string
	RestartRequired   string
	ConfiguredInvalid string
	MatchesEffective  string
}

func resourceStringsFor(lang string) resourceStrings {
	if lang == langZh {
		return resourceStrings{
			Heading:           "资源预算",
			EffectiveTitle:    "当前会话生效值（启动时固定）",
			ConfiguredMode:    "已保存配置模式：",
			ModeAuto:          "自动（内置默认值）",
			ModeCustom:        "自定义",
			ModeUnknown:       "未知",
			LabelMaxSlots:     "并发暂存任务数",
			LabelRunBytes:     "单任务上限",
			LabelSharedBytes:  "共享上限",
			LabelMaxEntries:   "列表条目上限",
			LabelListingBytes: "列表估算上限",
			LabelPerFileBytes: "单文件上限",
			NoPerFilePath:     "未设置额外单文件上限",
			LogicalOnlyNote:   "仅为本进程内的逻辑预留上限，不是操作系统内存、RSS 或磁盘配额，也不覆盖其他进程。",
			RestartRequired:   "已保存的资源配置与当前生效值不同。重启 MyGoZip 后生效；本会话仍使用上面的生效值。",
			ConfiguredInvalid: "已保存的资源配置无效，不会生效。请修正后重启。",
			MatchesEffective:  "已保存的资源配置与当前生效值一致。",
		}
	}
	return resourceStrings{
		Heading:           "Resource budget",
		EffectiveTitle:    "Effective for this session (fixed at startup)",
		ConfiguredMode:    "Configured mode: ",
		ModeAuto:          "Auto (built-in defaults)",
		ModeCustom:        "Custom",
		ModeUnknown:       "Unknown",
		LabelMaxSlots:     "Concurrent staging runs",
		LabelRunBytes:     "Per-run ceiling",
		LabelSharedBytes:  "Shared ceiling",
		LabelMaxEntries:   "Listing entries",
		LabelListingBytes: "Listing estimate",
		LabelPerFileBytes: "Per-file ceiling",
		NoPerFilePath:     "no extra per-file cap",
		LogicalOnlyNote:   "Logical in-process reservation ceilings only. These are not OS memory, RSS or disk quotas, and other processes are not covered.",
		RestartRequired:   "Saved resource settings differ from the values in effect. Restart MyGoZip to apply them; this session keeps using the effective values above.",
		ConfiguredInvalid: "The saved resource configuration is invalid and will not be applied. Correct it before restarting.",
		MatchesEffective:  "Saved resource settings match the effective values.",
	}
}

// resourceSettingsSection renders the read-only resource budget section: the
// fixed effective policy of this session and the saved mode, plus an explicit
// restart-required or invalid hint when the saved configuration differs. It
// has no editors and never displays a saved configuration as already applied:
// the engine and shared ledger keep their startup values until a restart.
func resourceSettingsSection(status app.ResourceStatus, lang string) ui.Element {
	l := resourceStringsFor(lang)
	return ui.Column().Style(s.Gap(6)).Children(func() {
		ui.Text(l.Heading).Style(s.FontSize(13), s.FontWeight(s.Semibold))
		ui.Text(l.EffectiveTitle).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
		mode := l.ModeUnknown
		switch status.Configured.Mode {
		case settings.ResourceModeAuto:
			mode = l.ModeAuto
		case settings.ResourceModeCustom:
			mode = l.ModeCustom
		}
		ui.Text(l.ConfiguredMode + mode).Style(s.FontSize(12))
		resourceSettingsRow(l.LabelMaxSlots, strconv.Itoa(status.Effective.MaxConcurrentRuns))
		resourceSettingsRow(l.LabelRunBytes, formatSize(status.Effective.MaxRunBytes))
		resourceSettingsRow(l.LabelSharedBytes, formatSize(status.Effective.SharedBytes))
		resourceSettingsRow(l.LabelMaxEntries, strconv.Itoa(status.Effective.MaxEntries))
		resourceSettingsRow(l.LabelListingBytes, formatSize(status.Effective.MaxListingBytes))
		perFile := l.NoPerFilePath
		if status.Effective.PerFileBytes > 0 {
			perFile = formatSize(status.Effective.PerFileBytes)
		}
		resourceSettingsRow(l.LabelPerFileBytes, perFile)
		ui.Text(l.LogicalOnlyNote).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted), s.MaxLines(4))
		switch {
		case status.ConfiguredInvalid:
			ui.Text(l.ConfiguredInvalid).Style(s.FontSize(12), s.TextColor(s.Palette.Warning), s.MaxLines(3))
		case status.RestartRequired:
			ui.Text(l.RestartRequired).Style(s.FontSize(12), s.TextColor(s.Palette.Warning), s.MaxLines(3))
		default:
			ui.Text(l.MatchesEffective).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
		}
		ui.Divider()
	})
}

func resourceSettingsRow(label, value string) {
	ui.Row().Style(s.Width(s.Fill), s.Gap(12), s.Align(s.Center)).Children(func() {
		ui.Text(label).Style(s.FontSize(12), s.Width(180), s.NoShrink(true))
		ui.Text(value).Style(s.FontSize(12))
	})
}
