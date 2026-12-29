package sfxruntime

import (
	"fmt"
	"strings"
)

// langIndex returns 0 for English and 1 for Chinese.
func langIndex(lang string) int {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(lang)), "zh") {
		return 1
	}
	return 0
}

// Text returns a localized runtime/UI message for lang ("zh" or "en").
// Unknown keys return the key itself so a missing translation is visible.
func Text(lang, key string, args ...any) string {
	return text(lang, key, args...)
}

// text returns a localized message formatted with args. Unknown keys return the
// key itself so a missing translation is visible, never silently empty.
func text(lang, key string, args ...any) string {
	pair, ok := messages[key]
	if !ok {
		return key
	}
	s := pair[langIndex(lang)]
	if len(args) == 0 {
		return s
	}
	return fmt.Sprintf(s, args...)
}

var messages = map[string][2]string{
	// phases
	"phase.verify":       {"Verifying the self-extracting archive…", "正在校验自解压归档…"},
	"phase.prepare":      {"Preparing the private runtime…", "正在准备私有运行时…"},
	"phase.extract":      {"Extracting…", "正在解压…"},
	"phase.verifyOutput": {"Verifying the extracted files…", "正在校验解压结果…"},
	"phase.cleanup":      {"Cleaning up…", "正在清理…"},
	"phase.engine":       {"Starting the extraction engine…", "正在启动解压引擎…"},
	"phase.target":       {"Choose the target folder.", "请选择目标目录。"},

	// error messages by code
	"error.InvalidRequest":        {"The self-extracting archive host could not start.", "自解压归档宿主无法启动。"},
	"error.SelfInvalid":           {"This file is not a valid MyGoZip self-extracting archive, or it is damaged.", "此文件不是有效的 MyGoZip 自解压归档，或已损坏。"},
	"error.SelfArchMismatch":      {"This self-extracting archive was built for a different processor architecture.", "此自解压归档针对其他处理器架构构建。"},
	"error.ResourceMismatch":      {"The embedded runtime resources do not match the archive manifest.", "内嵌运行时资源与归档清单不匹配。"},
	"error.RuntimeMismatch":       {"The embedded runtime does not match the archive manifest.", "内嵌运行时与归档清单不匹配。"},
	"error.UnsafeStem":            {"The file name cannot be used safely for extraction; rename the file and try again.", "文件名无法安全用于解压，请重命名后重试。"},
	"error.UnsafeName":            {"A resource or archive entry name is not a safe Windows name (reserved device name or forbidden characters).", "资源或归档条目名称不是安全的 Windows 名称（保留设备名或非法字符）。"},
	"error.TempUnavailable":       {"A private temporary folder could not be created.", "无法创建私有临时目录。"},
	"error.TempInsecure":          {"The private temporary folder could not be verified.", "无法验证私有临时目录。"},
	"error.PayloadMismatch":       {"The archive payload is damaged or does not match the manifest.", "归档载荷已损坏或与清单不匹配。"},
	"error.EngineUnavailable":     {"The extraction engine could not be started.", "无法启动解压引擎。"},
	"error.ExtractionUnavailable": {"Safe extraction is not available in this build; nothing was extracted.", "此构建不支持安全解压，未解压任何内容。"},
	"error.UnsupportedPayload":    {"The payload is not a supported 7z SFX archive (only Copy, LZMA, LZMA2 and PPMd methods are allowed).", "载荷不是受支持的 7z SFX 归档（仅允许 Copy、LZMA、LZMA2 与 PPMd 方法）。"},
	"error.UnsafeTarget":          {"The chosen target folder is not a safe existing folder.", "所选目标目录不是安全的现有目录。"},
	"error.AlreadyRunning":        {"This self-extracting archive is already running.", "此自解压归档已在运行。"},
	"error.Cancelled":             {"Cancelled; no incomplete files were published.", "已取消，未发布不完整文件。"},
	"error.Conflict":              {"The target changed or conflicts; nothing was overwritten.", "目标已变化或存在冲突，未覆盖任何内容。"},
	"error.CleanupIncomplete":     {"Temporary files could not be fully removed.", "临时文件未能完全清理。"},
	"error.IO":                    {"A file operation failed.", "文件操作失败。"},
	"error.Unknown":               {"The extraction failed.", "解压失败。"},

	// UI labels
	"ui.title":            {"MyGoZip Self-Extracting Archive", "MyGoZip 自解压归档"},
	"ui.target":           {"Target folder:", "目标目录："},
	"ui.browse":           {"Browse…", "浏览…"},
	"ui.extract":          {"Extract", "解压"},
	"ui.cancel":           {"Cancel", "取消"},
	"ui.ok":               {"OK", "确定"},
	"ui.licenses":         {"Licenses…", "许可证…"},
	"ui.licensesTitle":    {"MyGoZip SFX licenses and notices", "MyGoZip SFX 许可证与声明"},
	"ui.licensesMissing":  {"License notices are not embedded in this build.", "此构建未嵌入许可证声明。"},
	"ui.close":            {"Close", "关闭"},
	"ui.passwordTitle":    {"Password", "密码"},
	"ui.passwordMessage":  {"Enter the password for this archive.", "请输入此归档的密码。"},
	"ui.passwordRetry":    {"The password was not accepted. Enter it again.", "密码未被接受，请重新输入。"},
	"ui.conflictTitle":    {"Existing files", "目标已存在"},
	"ui.conflictMessage":  {"The target already contains: %s\nNothing has been overwritten. Choose another folder, replace only the confirmed regular files, or cancel.", "目标已包含：%s\n尚未覆盖任何内容。请选择其他目录、仅替换已确认的普通文件，或取消。"},
	"ui.conflictChanged":  {"The target changed while preparing or publishing; nothing was overwritten. Choose another folder, replace only the confirmed regular files, or cancel.", "准备或发布期间目标已变化，未覆盖任何内容。请选择其他目录、仅替换已确认的普通文件，或取消。"},
	"ui.chooseAnother":    {"Choose Another Folder", "选择其他目录"},
	"ui.replace":          {"Replace Existing Files", "替换现有文件"},
	"ui.resultTitle":      {"Extraction finished", "解压完成"},
	"ui.resultCompleted":  {"Extracted %d file(s), %d folder(s), %d bytes to:\n%s", "已解压 %d 个文件、%d 个文件夹、%d 字节到：\n%s"},
	"ui.resultPartial":    {"Extraction finished with failures (%d file(s), %d folder(s), %d bytes to:\n%s). See the failure list.", "解压完成但有失败项（%d 个文件、%d 个文件夹、%d 字节到：\n%s）。请查看失败列表。"},
	"ui.resultCancelled":  {"Extraction was cancelled; no incomplete files were published.", "解压已取消，未发布不完整文件。"},
	"ui.warnings":         {"Warnings:", "警告："},
	"ui.failures":         {"Failures:", "失败项："},
	"ui.cleanupWarn":      {"Temporary files could not be fully removed:", "临时文件未能完全清理："},
	"ui.notes":            {"Notes:", "备注："},
	"ui.info":             {"%s\nFormat: %s\nTarget architecture: %s\nPayload: %d bytes\nEntries: %d", "%s\n格式：%s\n目标架构：%s\n载荷：%d 字节\n条目：%d"},
	"ui.entryUnknown":     {"unknown", "未知"},
	"ui.encrypted":        {"The archive is encrypted and may require a password.", "归档已加密，可能需要密码。"},
	"ui.certPresent":      {"An embedded certificate table is present (structure only; its signature is NOT verified).", "检测到内嵌证书表（仅结构存在；未验证其签名）。"},
	"ui.certAbsent":       {"No embedded certificate table; this file is unsigned or not verified.", "未检测到内嵌证书表；此文件未签名或未验证。"},
	"ui.errorTitle":       {"MyGoZip SFX error", "MyGoZip SFX 错误"},
	"ui.cancelling":       {"Cancelling…", "正在取消…"},
	"ui.args":             {"This self-extracting archive does not accept command-line options.", "此自解压归档不接受命令行参数。"},
	"ui.targetInvalid":    {"The target folder must be an existing real folder.", "目标目录必须是现有的真实目录。"},
	"ui.partialArtifacts": {"Published items:", "已发布项："},
	"ui.cleanupFailed":    {"Cleanup incomplete", "清理未完成"},

	// stale sweep notes
	"sweep.cleaned":         {"Cleaned %d stale MyGoZipSFX temporary folder(s).", "已清理 %d 个残留的 MyGoZipSFX 临时目录。"},
	"sweep.preserved":       {"Preserved temporary folder %s: %s", "保留临时目录 %s：%s"},
	"sweep.reason.noMarker": {"no valid marker", "无有效标记"},
	"sweep.reason.owner":    {"owner mismatch", "所有者不匹配"},
	"sweep.reason.alive":    {"process still alive", "进程仍存活"},
	"sweep.reason.identity": {"directory identity mismatch", "目录身份不匹配"},
	"sweep.reason.reparse":  {"directory is a reparse point", "目录是重解析点"},
	"sweep.reason.invalid":  {"invalid marker", "标记无效"},
	"sweep.reason.cleanup":  {"cleanup failed", "清理失败"},
}
