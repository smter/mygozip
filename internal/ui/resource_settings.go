package appui

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"mygozip/internal/app"
	"mygozip/internal/resourcebudget"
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
	EditorHeading     string
	ModeLabel         string
	AutoDefaultsFmt   string
	CustomNote        string
	UnitsNote         string
	PerFileNote       string
	EditorApplyNote   string
	UnitBytes         string
	UnitMiB           string
	UnitGiB           string
	ErrMissing        string
	ErrNegative       string
	ErrInvalidNumber  string
	ErrOverflow       string
	ErrOutOfRange     string
	ErrInvalidUnit    string
	ErrInvalidMode    string
	ErrSaveFailed     string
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
			EditorHeading:     "资源配置（保存后需重启生效）",
			ModeLabel:         "模式",
			AutoDefaultsFmt:   "自动模式使用内置默认值：单任务 %s、共享 %s、并发暂存任务 %d、列表条目 %d、列表估算 %s、无额外单文件上限。这些仅为本进程内的逻辑预留上限，来自共享资源策略，不是操作系统内存、RSS 或磁盘配额。",
			CustomNote:        "自定义模式需填写全部五项上限；保存前会按共享资源策略严格校验。",
			UnitsNote:         "字节字段使用 Bytes、MiB（1024² 字节）或 GiB（1024³ 字节）整数单位，保存为精确字节数，不四舍五入。",
			PerFileNote:       "单文件上限填 0 或留空表示不设额外上限。",
			EditorApplyNote:   "保存只更新配置，不会在运行中改变当前生效值或正在运行的任务；重启 MyGoZip 后生效。",
			UnitBytes:         "字节",
			UnitMiB:           "MiB",
			UnitGiB:           "GiB",
			ErrMissing:        "请填写每个必填字段；单文件上限可留空或填 0。",
			ErrNegative:       "数值不能为负数。",
			ErrInvalidNumber:  "请输入仅含数字的整数（不要符号、空格、小数或指数）。",
			ErrOverflow:       "数值过大，无法精确保存。请减小数值或改用更大的单位。",
			ErrOutOfRange:     "资源上限超出支持范围：共享上限必须不小于单任务上限，且各字段必须在允许范围内。",
			ErrInvalidUnit:    "请选择 Bytes、MiB 或 GiB 单位。",
			ErrInvalidMode:    "请选择自动或自定义模式。",
			ErrSaveFailed:     "设置保存失败，原设置仍然有效。",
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
		EditorHeading:     "Resource limits (apply after restart)",
		ModeLabel:         "Mode",
		AutoDefaultsFmt:   "Auto uses the built-in defaults: %s per run, %s shared, %d concurrent staging runs, %d listing entries, %s listing estimate and no extra per-file cap. These are logical in-process reservation ceilings from the shared resource policy, not OS memory, RSS or disk quotas.",
		CustomNote:        "Custom requires all five limits; they are validated strictly against the shared resource policy before saving.",
		UnitsNote:         "Byte fields take whole numbers in Bytes, MiB (1024² bytes) or GiB (1024³ bytes) and are stored as exact bytes; nothing is rounded.",
		PerFileNote:       "Leave the per-file ceiling empty or 0 for no extra per-file cap.",
		EditorApplyNote:   "Saving only updates the configuration; it does not change the effective values or running tasks. Restart MyGoZip to apply it.",
		UnitBytes:         "Bytes",
		UnitMiB:           "MiB",
		UnitGiB:           "GiB",
		ErrMissing:        "Enter a value for every required field. The per-file ceiling may be empty or 0.",
		ErrNegative:       "Values cannot be negative.",
		ErrInvalidNumber:  "Enter whole numbers using digits only (no signs, spaces, decimals or exponents).",
		ErrOverflow:       "The value is too large to store exactly. Reduce it or choose a larger unit.",
		ErrOutOfRange:     "The resource limits are outside the supported range: shared must be at least per-run, and each field must stay within its allowed bounds.",
		ErrInvalidUnit:    "Choose Bytes, MiB or GiB.",
		ErrInvalidMode:    "Choose Auto or Custom.",
		ErrSaveFailed:     "The settings could not be saved. The previous settings remain in effect.",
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

// Resource editor constants and model. Byte values are always stored exactly
// in bytes; the editor only chooses a unit that divides the stored value
// exactly, so loading and saving an unedited value never rounds it.
const (
	resourceUnitBytes = "B"
	resourceUnitMiB   = "MiB"
	resourceUnitGiB   = "GiB"
	resourceByteMiB   = int64(1 << 20)
	resourceByteGiB   = int64(1 << 30)
)

type resourceByteInput struct {
	value *ui.Signal[string]
	unit  *ui.Signal[string]
}

// resourceEditor is the transient editable state of the resource limits form.
// It is created from the persisted settings when the dialog opens and never
// mutates a settings or resource policy value by reference.
type resourceEditor struct {
	mode              *ui.Signal[string]
	maxRunBytes       *resourceByteInput
	sharedBytes       *resourceByteInput
	maxConcurrentRuns *ui.Signal[string]
	maxEntries        *ui.Signal[string]
	maxListingBytes   *resourceByteInput
	perFileBytes      *resourceByteInput
	err               *ui.Signal[string]
}

func newResourceByteInput(bytes int64) *resourceByteInput {
	value, unit := resourceByteDisplay(bytes)
	return &resourceByteInput{value: ui.NewSignal(value), unit: ui.NewSignal(unit)}
}

// resourceByteDisplay chooses the largest of GiB, MiB and bytes that divides
// bytes exactly, so an existing value is shown and saved back without any
// rounding. Zero and non-divisible values stay exact in bytes.
func resourceByteDisplay(bytes int64) (value, unit string) {
	switch {
	case bytes > 0 && bytes%resourceByteGiB == 0:
		return strconv.FormatInt(bytes/resourceByteGiB, 10), resourceUnitGiB
	case bytes > 0 && bytes%resourceByteMiB == 0:
		return strconv.FormatInt(bytes/resourceByteMiB, 10), resourceUnitMiB
	default:
		return strconv.FormatInt(bytes, 10), resourceUnitBytes
	}
}

func newResourceEditor(res settings.Resources) *resourceEditor {
	defaults := resourcebudget.DefaultPolicy()
	mode := string(settings.ResourceModeAuto)
	values := res
	if res.Mode == settings.ResourceModeCustom {
		mode = string(settings.ResourceModeCustom)
	} else {
		values = settings.Resources{
			Mode:              settings.ResourceModeCustom,
			MaxRunBytes:       defaults.MaxRunBytes,
			SharedBytes:       defaults.SharedBytes,
			MaxConcurrentRuns: defaults.MaxConcurrentRuns,
			MaxEntries:        defaults.MaxEntries,
			MaxListingBytes:   defaults.MaxListingBytes,
			PerFileBytes:      defaults.PerFileBytes,
		}
	}
	return &resourceEditor{
		mode:              ui.NewSignal(mode),
		maxRunBytes:       newResourceByteInput(values.MaxRunBytes),
		sharedBytes:       newResourceByteInput(values.SharedBytes),
		maxConcurrentRuns: ui.NewSignal(strconv.Itoa(values.MaxConcurrentRuns)),
		maxEntries:        ui.NewSignal(strconv.Itoa(values.MaxEntries)),
		maxListingBytes:   newResourceByteInput(values.MaxListingBytes),
		perFileBytes:      newResourceByteInput(values.PerFileBytes),
		err:               ui.NewSignal(""),
	}
}

func resourceUnitMultiplier(unit string) (uint64, bool) {
	switch unit {
	case resourceUnitBytes:
		return 1, true
	case resourceUnitMiB:
		return uint64(resourceByteMiB), true
	case resourceUnitGiB:
		return uint64(resourceByteGiB), true
	default:
		return 0, false
	}
}

func resourceDigits(raw string) bool {
	if raw == "" {
		return false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '9' {
			return false
		}
	}
	return true
}

// bytes parses one byte field as a whole number in its selected unit. It
// rejects negative, fractional, malformed and overflowing input instead of
// rounding or wrapping; required fields reject empty input while the optional
// per-file ceiling treats empty as zero (no extra cap).
func (f *resourceByteInput) bytes(required bool) (int64, string) {
	if f == nil || f.value == nil || f.unit == nil {
		return 0, "invalidNumber"
	}
	raw := strings.TrimSpace(f.value.Peek())
	if raw == "" {
		if required {
			return 0, "missing"
		}
		return 0, ""
	}
	if strings.HasPrefix(raw, "-") {
		return 0, "negative"
	}
	if !resourceDigits(raw) {
		return 0, "invalidNumber"
	}
	value, err := strconv.ParseUint(raw, 10, 64)
	if err != nil {
		return 0, "overflow"
	}
	multiplier, ok := resourceUnitMultiplier(f.unit.Peek())
	if !ok {
		return 0, "invalidUnit"
	}
	if value > uint64(math.MaxInt64)/multiplier {
		return 0, "overflow"
	}
	return int64(value) * int64(multiplier), ""
}

func parseResourceInt(raw string, required bool) (int, string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		if required {
			return 0, "missing"
		}
		return 0, ""
	}
	if strings.HasPrefix(raw, "-") {
		return 0, "negative"
	}
	if !resourceDigits(raw) {
		return 0, "invalidNumber"
	}
	value, err := strconv.ParseUint(raw, 10, 64)
	if err != nil {
		return 0, "overflow"
	}
	maxInt := uint64(^uint(0) >> 1)
	if value > maxInt {
		return 0, "overflow"
	}
	return int(value), ""
}

// build turns the draft into a validated Resources value. Auto always yields
// a zeroed numeric configuration (the document serializes only its mode);
// Custom requires every numeric field and validates through
// settings.Resources.Validate. An error code is returned instead of a
// Resources value when anything is missing, malformed, overflowing or out of
// range, so the caller never saves a partial or rounded configuration.
func (e *resourceEditor) build() (settings.Resources, string) {
	if e == nil || e.mode == nil {
		return settings.Resources{}, "invalidMode"
	}
	switch settings.ResourceMode(e.mode.Peek()) {
	case settings.ResourceModeAuto:
		res := settings.Resources{Mode: settings.ResourceModeAuto}
		if err := res.Validate(); err != nil {
			return settings.Resources{}, "outOfRange"
		}
		return res, ""
	case settings.ResourceModeCustom:
	default:
		return settings.Resources{}, "invalidMode"
	}
	maxRun, code := e.maxRunBytes.bytes(true)
	if code != "" {
		return settings.Resources{}, code
	}
	shared, code := e.sharedBytes.bytes(true)
	if code != "" {
		return settings.Resources{}, code
	}
	slots, code := parseResourceInt(e.maxConcurrentRuns.Peek(), true)
	if code != "" {
		return settings.Resources{}, code
	}
	entries, code := parseResourceInt(e.maxEntries.Peek(), true)
	if code != "" {
		return settings.Resources{}, code
	}
	listing, code := e.maxListingBytes.bytes(true)
	if code != "" {
		return settings.Resources{}, code
	}
	perFile, code := e.perFileBytes.bytes(false)
	if code != "" {
		return settings.Resources{}, code
	}
	res := settings.Resources{
		Mode:              settings.ResourceModeCustom,
		MaxRunBytes:       maxRun,
		SharedBytes:       shared,
		MaxConcurrentRuns: slots,
		MaxEntries:        entries,
		MaxListingBytes:   listing,
		PerFileBytes:      perFile,
	}
	if err := res.Validate(); err != nil {
		return settings.Resources{}, "outOfRange"
	}
	return res, ""
}

func resourceUnitLabel(unit string, l resourceStrings) string {
	switch unit {
	case resourceUnitBytes:
		return l.UnitBytes
	case resourceUnitMiB:
		return l.UnitMiB
	case resourceUnitGiB:
		return l.UnitGiB
	default:
		return unit
	}
}

// resourceUnitOptionLabel is the unique accessible name of one unit radio
// button: the field label plus its unit, so each choice has its own control.
func resourceUnitOptionLabel(fieldLabel, unit string, l resourceStrings) string {
	return fieldLabel + " (" + resourceUnitLabel(unit, l) + ")"
}

func formatResourceQuantity(bytes int64) string {
	value, unit := resourceByteDisplay(bytes)
	return value + " " + unit
}

func resourceAutoDefaultsNote(l resourceStrings) string {
	p := resourcebudget.DefaultPolicy()
	return fmt.Sprintf(l.AutoDefaultsFmt,
		formatResourceQuantity(p.MaxRunBytes),
		formatResourceQuantity(p.SharedBytes),
		p.MaxConcurrentRuns,
		p.MaxEntries,
		formatResourceQuantity(p.MaxListingBytes))
}

func resourceEditorError(code string, l resourceStrings) string {
	switch code {
	case "missing":
		return l.ErrMissing
	case "negative":
		return l.ErrNegative
	case "invalidNumber":
		return l.ErrInvalidNumber
	case "overflow":
		return l.ErrOverflow
	case "outOfRange":
		return l.ErrOutOfRange
	case "invalidUnit":
		return l.ErrInvalidUnit
	case "invalidMode":
		return l.ErrInvalidMode
	case "saveFailed":
		return l.ErrSaveFailed
	default:
		return l.ErrInvalidNumber
	}
}

// resourceSettingsEditor renders the editable resource limits form: Auto or
// Custom mode, all five required limits plus the optional per-file ceiling,
// explicit Bytes/MiB/GiB units for byte fields, Auto default source text and
// the localized validation/save error. It never presents the current
// effective policy as changed: Save persists configuration only and a later
// restart applies it.
func resourceSettingsEditor(ed *resourceEditor, lang string) ui.Element {
	l := resourceStringsFor(lang)
	custom := func() bool { return ed.mode.Get() == string(settings.ResourceModeCustom) }
	return ui.Column().Style(s.Gap(8)).Children(func() {
		ui.Text(l.EditorHeading).Style(s.FontSize(13), s.FontWeight(s.Semibold))
		ui.Row().Style(s.Gap(12), s.Align(s.Center)).Children(func() {
			ui.Text(l.ModeLabel).Style(s.Width(180), s.NoShrink(true), s.FontSize(12))
			ui.RadioGroup(func() {
				ui.Radio(ed.mode, string(settings.ResourceModeAuto), l.ModeAuto)
				ui.Radio(ed.mode, string(settings.ResourceModeCustom), l.ModeCustom)
			}).Style(s.Direction(s.Horizontal), s.Gap(16))
		})
		ui.Show(func() bool { return ed.mode.Get() == string(settings.ResourceModeAuto) }, func() {
			ui.Text(resourceAutoDefaultsNote(l)).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted), s.MaxLines(5))
		})
		ui.Show(custom, func() {
			ui.Text(l.CustomNote).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted), s.MaxLines(3))
		})
		resourceEditorIntRow(l.LabelMaxSlots, ed.maxConcurrentRuns, custom)
		resourceEditorByteRow(ed.maxRunBytes, l.LabelRunBytes, l, custom)
		resourceEditorByteRow(ed.sharedBytes, l.LabelSharedBytes, l, custom)
		resourceEditorIntRow(l.LabelMaxEntries, ed.maxEntries, custom)
		resourceEditorByteRow(ed.maxListingBytes, l.LabelListingBytes, l, custom)
		resourceEditorByteRow(ed.perFileBytes, l.LabelPerFileBytes, l, custom)
		ui.Text(l.UnitsNote).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted), s.MaxLines(3))
		ui.Text(l.PerFileNote).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted), s.MaxLines(2))
		ui.Show(func() bool { return ed.err.Get() != "" }, func() {
			ui.Text(func() string { return resourceEditorError(ed.err.Get(), l) }).Style(s.FontSize(12), s.TextColor(s.Palette.Warning), s.MaxLines(4))
		})
		ui.Text(l.EditorApplyNote).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted), s.MaxLines(3))
		ui.Divider()
	})
}

func resourceEditorIntRow(label string, value *ui.Signal[string], enabled func() bool) {
	ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
		ui.Text(label).Style(s.Width(180), s.NoShrink(true), s.FontSize(12))
		ui.TextInput(value).Label(label).Style(s.Width(160)).Disabled(func() bool { return !enabled() })
	})
}

func resourceEditorByteRow(field *resourceByteInput, label string, l resourceStrings, enabled func() bool) {
	ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
		ui.Text(label).Style(s.Width(180), s.NoShrink(true), s.FontSize(12))
		ui.TextInput(field.value).Label(label).Style(s.Width(130)).Disabled(func() bool { return !enabled() })
		resourceUnitChoices(field, label, l, enabled)
	})
}

func resourceUnitChoices(field *resourceByteInput, fieldLabel string, l resourceStrings, enabled func() bool) {
	ui.RadioGroup(func() {
		for _, unit := range []string{resourceUnitBytes, resourceUnitMiB, resourceUnitGiB} {
			u := unit
			ui.RadioBase(field.unit, u).Label(resourceUnitOptionLabel(fieldLabel, u, l)).Disabled(func() bool { return !enabled() }).Children(func() {
				ui.Text(resourceUnitLabel(u, l)).Style(s.FontSize(12))
			})
		}
	}).Style(s.Direction(s.Horizontal), s.Gap(8))
}
