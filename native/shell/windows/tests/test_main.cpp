// Windows native shell extension test harness (Wine, x64).
//
// Two layers:
//  - pure tests link the same sources (policy/selection/menu/token) and call
//    them directly;
//  - COM tests LoadLibrary the test DLL (MyGoZipShellTest.dll, built from the
//    same sources with MYGOZIP_SHELL_TESTING hooks), call DllGetClassObject,
//    and drive the legacy IContextMenu and modern IExplorerCommand with fake
//    IDataObject / IShellItemArray selections. Invokes are captured by the
//    test hook instead of launching a real app.
// No registry writes, no package registration, no Explorer integration.
#include <windows.h>
#include <objbase.h>
#include <objidl.h>
#include <shlobj.h>
#include <shobjidl.h>

#include <cstdio>
#include <cstring>
#include <string>
#include <vector>

#include <guids.h>

#include "bridge.h"
#include "json_strict.h"
#include "menu_model.h"
#include "policy.h"
#include "selection.h"
#include "table_access.h"
#include "test_hooks.h"
#include "text.h"

using namespace mygozip::shell;

static int g_checks = 0;
static int g_failures = 0;

static std::string U8(const std::wstring& w) {
  std::string s;
  WideToUtf8(w, &s);
  return s;
}

static void Check(bool condition, const char* name) {
  ++g_checks;
  if (!condition) {
    ++g_failures;
    std::printf("FAIL: %s\n", name);
  }
}

static void CheckW(const std::wstring& got, const std::wstring& want, const char* name) {
  ++g_checks;
  if (got != want) {
    ++g_failures;
    std::printf("FAIL: %s\n  got : %s\n  want: %s\n", name, U8(got).c_str(), U8(want).c_str());
  }
}

static void CheckS(const std::string& got, const std::string& want, const char* name) {
  ++g_checks;
  if (got != want) {
    ++g_failures;
    std::printf("FAIL: %s\n  got : %s\n  want: %s\n", name, got.c_str(), want.c_str());
  }
}

static std::wstring W(const char* utf8) {
  std::wstring w;
  Utf8ToWide(std::string(utf8), &w);
  return w;
}

// ---------------------------------------------------------------------------
// Policy / JSON tests
// ---------------------------------------------------------------------------

static std::vector<std::string> AllNonLegacyIds() {
  std::vector<std::string> ids;
  for (std::size_t i = 0; i < kCommandCount; ++i) {
    if (!kCommands[i].legacy_only) ids.push_back(kCommands[i].id);
  }
  return ids;
}

static std::vector<std::string> AllIds() {
  std::vector<std::string> ids;
  for (std::size_t i = 0; i < kCommandCount; ++i) ids.push_back(kCommands[i].id);
  return ids;
}

static std::string PolicyJson(const std::string& lang, bool legacy, const std::vector<std::string>& ids, const std::string& manifest = kManifestVersion) {
  std::string out = "{\"v\":1,\"manifestVersion\":\"" + manifest + "\",\"language\":\"" + lang + "\",\"legacyExtras\":";
  out += legacy ? "true" : "false";
  out += ",\"commandIDs\":[";
  for (std::size_t i = 0; i < ids.size(); ++i) {
    if (i != 0) out += ",";
    out += "\"" + ids[i] + "\"";
  }
  out += "]}";
  return out;
}

static bool ParsePolicyOk(const std::string& json, Policy* out, PolicyError* err) {
  return ParsePolicyUtf8(json, out, err);
}

static void ExpectPolicyFail(const std::string& json, PolicyError expected, const char* name) {
  Policy p;
  PolicyError err = PolicyError::None;
  const bool ok = ParsePolicyUtf8(json, &p, &err);
  ++g_checks;
  if (ok) {
    ++g_failures;
    std::printf("FAIL: %s (expected failure %s but parsed)\n", name, PolicyErrorName(expected));
    return;
  }
  if (expected != PolicyError::None && err != expected) {
    ++g_failures;
    std::printf("FAIL: %s (error %s, want %s)\n", name, PolicyErrorName(err), PolicyErrorName(expected));
  }
}

static void TestPolicy() {
  Policy p;
  PolicyError err = PolicyError::None;
  const std::vector<std::string> nonLegacy = AllNonLegacyIds();
  Check(nonLegacy.size() == 17, "17 non-legacy IDs");
  Check(AllIds().size() == 20, "20 IDs");

  Check(ParsePolicyOk(PolicyJson("en", false, nonLegacy), &p, &err), "policy en 17 parses");
  Check(p.language == Language::En && !p.legacyExtras, "policy en flags");
  {
    int enabled = 0;
    for (auto v : p.enabled) enabled += v != 0;
    Check(enabled == 17, "policy enables 17");
    Check(!p.Has(CommandIndexById("archive.openWith")), "legacy openWith disabled");
  }

  Check(ParsePolicyOk(PolicyJson("zh-Hans", true, AllIds()), &p, &err), "policy zh-Hans all 20 parses");
  Check(p.language == Language::ZhHans && p.legacyExtras, "policy zh flags");

  // whitespace inside and around is JSON whitespace and counts toward 4096
  {
    const std::string base = PolicyJson("en", false, nonLegacy);
    Check(ParsePolicyOk(" \t\r\n" + base + " \n", &p, &err), "policy with surrounding whitespace");
    std::string spaced = "{\"v\": 1, \"manifestVersion\": \"" + std::string(kManifestVersion) + "\", \"language\": \"en\", \"legacyExtras\": false, \"commandIDs\": [\"archive.open\"]}";
    Check(ParsePolicyOk(spaced, &p, &err), "policy with inner whitespace");
    Check(base.size() < 4096, "canonical policy under limit");
    std::string exact = base + std::string(4096 - base.size(), ' ');
    Check(exact.size() == 4096, "exact 4096 constructed");
    Check(ParsePolicyOk(exact, &p, &err), "policy at exact 4096 bytes");
    std::string over = base + std::string(4097 - base.size(), ' ');
    ExpectPolicyFail(over, PolicyError::TooLarge, "policy 4097 bytes rejected");
    // whitespace counts: 4096 bytes of trailing whitespace + one more fails
    std::string spaces = std::string(4097, ' ');
    ExpectPolicyFail(spaces, PolicyError::TooLarge, "whitespace over budget rejected");
  }

  ExpectPolicyFail("", PolicyError::MalformedJson, "empty policy");
  ExpectPolicyFail("null", PolicyError::MalformedJson, "null root");
  ExpectPolicyFail("[]", PolicyError::MalformedJson, "array root");
  ExpectPolicyFail(PolicyJson("en", false, nonLegacy) + "{}", PolicyError::MalformedJson, "trailing object");
  ExpectPolicyFail(PolicyJson("en", false, nonLegacy) + " x", PolicyError::MalformedJson, "trailing garbage");
  ExpectPolicyFail("\xEF\xBB\xBF" + PolicyJson("en", false, nonLegacy), PolicyError::MalformedJson, "BOM rejected");
  {
    std::string dup = "{\"v\":1,\"v\":1," + PolicyJson("en", false, nonLegacy).substr(1);
    ExpectPolicyFail(dup, PolicyError::MalformedJson, "duplicate v key");
  }
  {
    std::string unknown = PolicyJson("en", false, nonLegacy);
    unknown.insert(unknown.size() - 1, ",\"extra\":1");
    ExpectPolicyFail(unknown, PolicyError::InvalidSchema, "unknown field");
  }
  {
    std::string missing = "{\"v\":1,\"language\":\"en\",\"legacyExtras\":false,\"commandIDs\":[\"archive.open\"]}";
    ExpectPolicyFail(missing, PolicyError::InvalidSchema, "missing manifestVersion");
  }
  {
    std::string nullField = "{\"v\":1,\"manifestVersion\":null,\"language\":\"en\",\"legacyExtras\":false,\"commandIDs\":[\"archive.open\"]}";
    ExpectPolicyFail(nullField, PolicyError::InvalidManifestVersion, "null manifestVersion");
    std::string nullLegacy = "{\"v\":1,\"manifestVersion\":\"" + std::string(kManifestVersion) + "\",\"language\":\"en\",\"legacyExtras\":null,\"commandIDs\":[\"archive.open\"]}";
    ExpectPolicyFail(nullLegacy, PolicyError::InvalidSchema, "null legacyExtras");
    std::string nullLang = "{\"v\":1,\"manifestVersion\":\"" + std::string(kManifestVersion) + "\",\"language\":null,\"legacyExtras\":false,\"commandIDs\":[\"archive.open\"]}";
    ExpectPolicyFail(nullLang, PolicyError::InvalidLanguage, "null language");
  }
  for (const char* v : {"2", "\"1\"", "1.0", "1e0", "true", "0", "-1"}) {
    std::string json = std::string("{\"v\":") + v + ",\"manifestVersion\":\"" + std::string(kManifestVersion) + "\",\"language\":\"en\",\"legacyExtras\":false,\"commandIDs\":[\"archive.open\"]}";
    Policy tmp;
    PolicyError e2 = PolicyError::None;
    const bool ok = ParsePolicyUtf8(json, &tmp, &e2);
    Check(!ok, (std::string("bad v rejected: ") + v).c_str());
  }
  {
    // manifestVersion validation
    ExpectPolicyFail(PolicyJson("en", false, nonLegacy, "sha256:deadbeef"), PolicyError::ManifestMismatch, "manifest mismatch");
    ExpectPolicyFail(PolicyJson("en", false, nonLegacy, ""), PolicyError::InvalidManifestVersion, "empty manifest");
    ExpectPolicyFail(PolicyJson("en", false, nonLegacy, std::string(257, 'a')), PolicyError::InvalidManifestVersion, "manifest too long");
    std::string ctrl = "{\"v\":1,\"manifestVersion\":\"sha256:" + std::string(64, 'a') + "\\u0001\",\"language\":\"en\",\"legacyExtras\":false,\"commandIDs\":[\"archive.open\"]}";
    ExpectPolicyFail(ctrl, PolicyError::InvalidManifestVersion, "control in manifestVersion");
  }
  ExpectPolicyFail(PolicyJson("fr", false, nonLegacy), PolicyError::InvalidLanguage, "unsupported language");
  ExpectPolicyFail(PolicyJson("EN", false, nonLegacy), PolicyError::InvalidLanguage, "language is case-sensitive");
  ExpectPolicyFail(PolicyJson("en", false, {}), PolicyError::InvalidCommandList, "empty commandIDs");
  {
    std::vector<std::string> idx = AllIds();  // 20
    std::vector<std::string> dupIds = nonLegacy;
    dupIds.push_back("archive.open");
    ExpectPolicyFail(PolicyJson("en", false, dupIds), PolicyError::DuplicateCommand, "duplicate command ID");
    ExpectPolicyFail(PolicyJson("en", false, {"archive.nope"}), PolicyError::UnknownCommand, "unknown command ID");
    ExpectPolicyFail(PolicyJson("en", false, {"archive.openWith"}), PolicyError::LegacyNotEnabled, "legacy-only without legacyExtras");
    Check(ParsePolicyOk(PolicyJson("en", true, {"archive.openWith"}), &p, &err), "legacy-only with legacyExtras");
    ExpectPolicyFail(PolicyJson("en", false, std::vector<std::string>(21, "archive.open")), PolicyError::InvalidCommandList, "too many command IDs");
    ExpectPolicyFail(PolicyJson("en", false, {"archive.open", "archive.open", "archive.open", "archive.open", "archive.open", "archive.open", "archive.open", "archive.open", "archive.open", "archive.open", "archive.open", "archive.open", "archive.open", "archive.open", "archive.open", "archive.open", "archive.open", "archive.open", "archive.open", "archive.open", "archive.open"}), PolicyError::InvalidCommandList, "21 command IDs rejected");
  }
  {
    // invalid UTF-8 and UTF-16
    std::string bad = PolicyJson("en", false, nonLegacy);
    bad.push_back(static_cast<char>(0xFF));
    ExpectPolicyFail(bad, PolicyError::InvalidUtf8, "invalid UTF-8 byte");
    wchar_t loneSurrogate[4] = {static_cast<wchar_t>(0xD800), L'{', L'}', 0};
    Policy tmp;
    PolicyError e2 = PolicyError::None;
    Check(!DecodePolicyValue(loneSurrogate, 3, &tmp, &e2) && e2 == PolicyError::InvalidUtf8, "invalid UTF-16 surrogate rejected");
    std::wstring wide;
    Utf8ToWide(PolicyJson("en", false, nonLegacy), &wide);
    Check(DecodePolicyValue(wide.data(), wide.size(), &tmp, &e2), "DecodePolicyValue accepts valid UTF-16");
    std::wstring huge(4097, L' ');
    Check(!DecodePolicyValue(huge.data(), huge.size(), &tmp, &e2) && e2 == PolicyError::TooLarge, "DecodePolicyValue rejects >4096 UTF-8 bytes");
  }
  {
    // test hook override and real (missing) registry path
    std::wstring wide;
    Utf8ToWide(PolicyJson("en", false, nonLegacy), &wide);
    TestSetPolicyOverride(wide.c_str(), true);
    Policy tmp;
    Check(LoadCurrentPolicy(&tmp, nullptr), "LoadCurrentPolicy sees test override");
    TestSetPolicyOverride(nullptr, false);
    Check(!LoadCurrentPolicy(&tmp, nullptr), "LoadCurrentPolicy fail-closed when registry value missing");
  }
}

static void TestJsonParser() {
  JsonValue v;
  Check(ParseJsonStrict("{\"a\":1,\"b\":[true,false,null,\"x\"]}", &v) && v.type == JsonValue::Type::Object, "strict parser basic");
  Check(ParseJsonStrict("{\"s\":\"a\\\"b\\\\c\\u4e2d\"}", &v), "strict parser escapes");
  {
    const JsonValue* s = nullptr;
    for (const auto& kv : v.object) if (kv.first == "s") s = &kv.second;
    Check(s != nullptr && s->scalar == "a\"b\\c\xE4\xB8\xAD", "escape decoding");
  }
  Check(!ParseJsonStrict("{\"a\":1,\"a\":2}", &v), "duplicate nested keys rejected");
  Check(!ParseJsonStrict("{\"a\":1,}", &v), "trailing comma rejected");
  Check(!ParseJsonStrict("{\"a\":01}", &v), "leading zero rejected");
  Check(!ParseJsonStrict("{\"a\":+1}", &v), "plus sign rejected");
  Check(!ParseJsonStrict("{\"a\":.5}", &v), "leading dot rejected");
  Check(!ParseJsonStrict("{\"a\":\"\\uD800\"}", &v), "lone surrogate rejected");
  Check(ParseJsonStrict("{\"a\":\"\\uD83D\\uDE00\"}", &v), "surrogate pair accepted");
  Check(!ParseJsonStrict("{\"a\":\"\\uDC00\"}", &v), "lone low surrogate rejected");
  Check(!ParseJsonStrict("[[[[[[[[[1]]]]]]]]]", &v), "depth limit");
  Check(!ParseJsonStrict("", &v), "empty input");
  Check(!ParseJsonStrict("{\"a\":1} garbage", &v), "trailing garbage");
}

// ---------------------------------------------------------------------------
// Selection / menu model tests
// ---------------------------------------------------------------------------

static std::wstring g_tempDir;
static std::vector<std::wstring> g_createdFiles;
static std::vector<std::wstring> g_createdDirs;

static bool CreateFileAt(const std::wstring& path) {
  HANDLE h = CreateFileW(path.c_str(), GENERIC_WRITE, 0, nullptr, CREATE_ALWAYS, FILE_ATTRIBUTE_NORMAL, nullptr);
  if (h == INVALID_HANDLE_VALUE) return false;
  CloseHandle(h);
  g_createdFiles.push_back(path);
  return true;
}

static bool CreateDirAt(const std::wstring& path) {
  if (!CreateDirectoryW(path.c_str(), nullptr)) return false;
  g_createdDirs.push_back(path);
  return true;
}

static void CleanupTemp() {
  for (const auto& f : g_createdFiles) DeleteFileW(f.c_str());
  for (auto it = g_createdDirs.rbegin(); it != g_createdDirs.rend(); ++it) RemoveDirectoryW(it->c_str());
}

static Selection Sel(std::initializer_list<std::wstring> paths) {
  Selection s;
  s.paths.assign(paths.begin(), paths.end());
  return s;
}

static Policy DirectPolicy(Language lang, bool legacy, std::initializer_list<const char*> ids) {
  Policy p;
  p.language = lang;
  p.legacyExtras = legacy;
  p.enabled.assign(kCommandCount, 0);
  for (const char* id : ids) {
    const std::size_t idx = CommandIndexById(id);
    if (idx < kCommandCount) p.enabled[idx] = 1;
  }
  return p;
}

static Policy DirectPolicyAll(Language lang, bool legacy) {
  Policy p;
  p.language = lang;
  p.legacyExtras = legacy;
  p.enabled.assign(kCommandCount, legacy ? 1 : 0);
  // Non-legacy commands are always enabled; legacy-only only with legacy.
  for (std::size_t i = 0; i < kCommandCount; ++i) {
    if (!kCommands[i].legacy_only) p.enabled[i] = 1;
  }
  return p;
}

static bool IsSeparator(const MenuItem& item) { return item.kind == MenuItem::Kind::Separator; }

static void TestSelectionAndMenu() {
  const std::wstring archive1 = g_tempDir + L"\\report.tar.gz";
  const std::wstring archive2 = g_tempDir + L"\\other.7z";
  const std::wstring textFile = g_tempDir + L"\\note.txt";
  const std::wstring upperZip = g_tempDir + L"\\UPPER.ZIP";
  const std::wstring folder = g_tempDir + L"\\folder";
  const std::wstring fakeZipDir = g_tempDir + L"\\fake.zip";

  {
    Selection single = Sel({archive1});
    Check(single.AnyFs() && single.AllArchives() && single.SingleArchive() && single.SingleRegularFile(), "single archive facts");
    CheckW(single.ArchiveBase(), L"report.tar", "ArchiveBase strips one extension");
    CheckW(single.SelectionBase(), L"report.tar", "SelectionBase single file strips one extension");

    Selection txt = Sel({textFile});
    Check(txt.AnyFs() && !txt.AllArchives() && !txt.SingleArchive() && txt.SingleRegularFile(), "text file facts");

    Selection up = Sel({upperZip});
    Check(up.AllArchives(), "archive extension match is case-insensitive");

    Selection dir = Sel({folder});
    Check(dir.AnyFs() && !dir.AllArchives() && !dir.SingleRegularFile(), "directory facts");
    CheckW(dir.SelectionBase(), L"folder", "SelectionBase directory keeps name");

    Selection fake = Sel({fakeZipDir});
    Check(fake.AnyFs() && !fake.AllArchives() && !fake.SingleRegularFile(), "directory named .zip is not an archive");
    CheckW(fake.SelectionBase(), L"fake.zip", "SelectionBase directory named .zip keeps name");

    Selection missing = Sel({g_tempDir + L"\\missing.7z"});
    Check(missing.AnyFs() && !missing.AllArchives() && !missing.SingleRegularFile(), "missing file fails archive/file classification");

    Selection multi = Sel({archive1, archive2});
    Check(multi.AnyFs() && multi.AllArchives() && !multi.SingleArchive(), "multiple archives");
    // Parent folder name for SelectionBase; temp dir basename is non-empty.
    Check(!multi.SelectionBase().empty() && multi.SelectionBase().find(L'\\') == std::wstring::npos, "SelectionBase multi uses parent folder name");
    Check(multi.ArchiveBase().empty(), "ArchiveBase empty for multiple archives");

    Selection mixed = Sel({archive1, textFile});
    Check(mixed.AnyFs() && !mixed.AllArchives(), "mixed selection not all archives");

    Selection over;
    over.paths = {archive1};
    over.oversize = true;
    Check(over.AnyFs() && !over.AllArchives() && !over.SingleRegularFile(), "oversize selection facts");

    Selection nonFs = Sel({archive1});
    nonFs.nonFs = true;
    Check(!nonFs.AnyFs() && !nonFs.AllArchives() && !nonFs.SingleRegularFile(), "non-filesystem selection facts");

    Selection driveRootMulti = Sel({L"C:\\a.txt", L"C:\\b.txt"});
    Check(driveRootMulti.AnyFs() && driveRootMulti.SelectionBase().empty(), "multi selection in drive root has no parent folder name");
    Selection driveRootSingle = Sel({L"C:\\a.txt"});
    CheckW(driveRootSingle.SelectionBase(), L"a", "single selection in drive root base name");
  }

  // --- menu model: 17 commands default, separators only between groups ---
  {
    Policy p = DirectPolicyAll(Language::En, false);
    Selection single = Sel({archive1});
    MenuModel model;
    Check(BuildMenuModel(p, single, p.language, &model), "BuildMenuModel p17");
    Check(model.items.size() == 20, "p17 single archive: 17 commands + 3 separators");
    if (model.items.size() == 20) {
      Check(!IsSeparator(model.items[0]) && !IsSeparator(model.items[19]), "no leading/trailing separator");
      Check(IsSeparator(model.items[2]) && IsSeparator(model.items[7]) && IsSeparator(model.items[14]), "separator positions between groups");
      CheckW(model.items[0].label, W("Open archive…"), "open label");
      CheckW(model.items[6].label, W("Extract to “report.tar”"), "extract.to dynamic archive base label");
      CheckW(model.items[9].label, W("Add to “report.tar.7z”"), "create.7z dynamic label");
      CheckW(model.items[18].label, W("SHA-256"), "sha256 label");
      CheckW(model.items[19].label, W("All (*)"), "hash all label");
      CheckW(model.items[0].id, W("archive.open"), "item id");
    }
    MenuModel zh;
    Check(BuildMenuModel(p, single, Language::ZhHans, &zh) && zh.items.size() == 20, "zh menu size");
    if (zh.items.size() == 20) {
      CheckW(zh.items[0].label, W("打开归档…"), "zh open label");
      CheckW(zh.items[6].label, W("解压到“report.tar”文件夹"), "zh extract.to label");
      CheckW(zh.items[9].label, W("添加到“report.tar.7z”"), "zh create.7z label");
      CheckW(zh.items[19].label, W("全部（*）"), "zh hash all label");
    }
  }

  // --- legacy extras + openWith submenu (8 entries, verified flags) ---
  {
    Policy p = DirectPolicyAll(Language::En, true);
    Selection single = Sel({archive1});
    MenuModel model;
    BuildMenuModel(p, single, Language::En, &model);
    Check(model.items.size() == 24, "legacy extras: 20 commands + 4 separators");
    if (model.items.size() == 24) {
      Check(IsSeparator(model.items[20]), "separator before legacy group");
      const MenuItem& openWith = model.items[21];
      Check(openWith.kind == MenuItem::Kind::OpenWithSubmenu, "openWith is a submenu");
      CheckW(openWith.id, W("archive.openWith"), "openWith id");
      CheckW(openWith.label, W("Open with type"), "openWith label");
      Check(openWith.openTypes.size() == 8, "openWith has all 8 catalog types");
      if (openWith.openTypes.size() == 8) {
        CheckW(openWith.openTypes[0].label, W("Automatic"), "openType automatic label");
        Check(openWith.openTypes[1].label == W("All (*)") && !openWith.openTypes[1].selectable, "unverified * shown disabled");
        Check(openWith.openTypes[2].label == W("Compound (#)") && !openWith.openTypes[2].selectable, "unverified # shown disabled");
        Check(openWith.openTypes[3].label == W("Compound (with extension) (#:e)") && !openWith.openTypes[3].selectable, "unverified #:e shown disabled");
        Check(openWith.openTypes[4].label == W("7z") && openWith.openTypes[4].selectable, "7z selectable");
        Check(openWith.openTypes[7].label == W("rar (read-only)") && openWith.openTypes[7].selectable, "rar label/selectable");
        CheckS(openWith.openTypes[4].openType->value, "7z", "openType value 7z");
      }
      CheckW(model.items[22].label, W("SHA-256 → file.sha256"), "legacy sha256ToFile");
      CheckW(model.items[23].label, W("Checksum: Test"), "legacy checksum");
    }
  }

  // --- multi selection + directory selection dynamic labels/predicates ---
  {
    Policy p = DirectPolicyAll(Language::En, true);
    Selection multi = Sel({archive1, archive2});
    MenuModel model;
    BuildMenuModel(p, multi, Language::En, &model);
    bool hasExtractHere = false, hasExtractTo = false, hasOpenWith = false, hasChecksum = false;
    for (const auto& item : model.items) {
      if (item.id == W("archive.extract.here")) hasExtractHere = true;
      if (item.id == W("archive.extract.to")) {
        hasExtractTo = true;
        CheckW(item.label, W("Extract to “multiple archives”"), "extract.to multi fallback");
      }
      if (item.id == W("archive.openWith")) hasOpenWith = true;
      if (item.id == W("archive.test.checksum")) hasChecksum = true;
    }
    Check(!hasExtractHere, "extract.here hidden for multiple archives");
    Check(hasExtractTo, "extract.to shown for multiple archives");
    Check(!hasOpenWith, "openWith hidden for multiple archives");
    Check(!hasChecksum, "checksum hidden for multiple selection");

    Selection mixed = Sel({archive1, textFile});
    MenuModel mixedModel;
    BuildMenuModel(p, mixed, Language::En, &mixedModel);
    bool anyArchiveCmd = false;
    for (const auto& item : mixedModel.items) {
      if (!item.id.empty() && item.id.rfind(W("archive.extract"), 0) == 0) anyArchiveCmd = true;
      if (!item.id.empty() && (item.id == W("archive.test") || item.id == W("archive.openWith"))) anyArchiveCmd = true;
    }
    Check(!anyArchiveCmd, "archive commands hidden for mixed selection");

    Selection dir = Sel({folder});
    MenuModel dirModel;
    BuildMenuModel(p, dir, Language::En, &dirModel);
    bool hasCreate7z = false, hasExtract = false;
    for (const auto& item : dirModel.items) {
      if (item.id == W("archive.create.7z")) {
        hasCreate7z = true;
        CheckW(item.label, W("Add to “folder.7z”"), "create.7z directory label keeps name");
      }
      if (item.id == W("archive.extract")) hasExtract = true;
    }
    Check(hasCreate7z && !hasExtract, "directory selection: create shown, extract hidden");

    Selection txt = Sel({textFile});
    MenuModel txtModel;
    BuildMenuModel(p, txt, Language::En, &txtModel);
    bool hasOpen = false, hasChecksumTxt = false, hasExtractTxt = false;
    for (const auto& item : txtModel.items) {
      if (item.id == W("archive.open")) hasOpen = true;
      if (item.id == W("archive.test.checksum")) hasChecksumTxt = true;
      if (item.id == W("archive.extract")) hasExtractTxt = true;
    }
    Check(hasOpen && hasChecksumTxt && !hasExtractTxt, "regular file selection: open+checksum, no extract");
  }

  // --- policy subset + group separators collapse ---
  {
    Policy p = DirectPolicy(Language::En, true, {"archive.open", "archive.test.checksum"});
    Selection txt = Sel({textFile});
    MenuModel model;
    BuildMenuModel(p, txt, Language::En, &model);
    Check(model.items.size() == 3, "policy subset: 2 commands + separator");
    if (model.items.size() == 3) {
      CheckW(model.items[0].id, W("archive.open"), "subset first");
      Check(IsSeparator(model.items[1]), "subset separator between groups");
      CheckW(model.items[2].id, W("archive.test.checksum"), "subset last");
    }
    Policy onlyOpen = DirectPolicy(Language::En, false, {"archive.open"});
    MenuModel one;
    BuildMenuModel(onlyOpen, txt, Language::En, &one);
    Check(one.items.size() == 1 && one.items[0].id == W("archive.open"), "single command has no separator");
    Policy none = DirectPolicy(Language::En, false, {"archive.extract"});
    MenuModel empty;
    BuildMenuModel(none, txt, Language::En, &empty);
    Check(empty.Empty(), "policy command hidden by selection yields empty model (fail closed)");
  }

  // --- open type label fallback text for disabled entries ---
  Check(!DisabledOpenTypeReason(Language::En).empty() && !DisabledOpenTypeReason(Language::ZhHans).empty(), "disabled reason text");
}

// ---------------------------------------------------------------------------
// Token / launch tests
// ---------------------------------------------------------------------------

static bool Base64UrlDecode(const std::string& in, std::string* out) {
  out->clear();
  auto val = [](char c) -> int {
    if (c >= 'A' && c <= 'Z') return c - 'A';
    if (c >= 'a' && c <= 'z') return c - 'a' + 26;
    if (c >= '0' && c <= '9') return c - '0' + 52;
    if (c == '-') return 62;
    if (c == '_') return 63;
    return -1;
  };
  if (in.size() % 4 == 1) return false;
  std::vector<int> vals;
  for (char c : in) {
    const int v = val(c);
    if (v < 0) return false;
    vals.push_back(v);
  }
  std::size_t i = 0;
  while (i < vals.size()) {
    const std::size_t remaining = vals.size() - i;
    if (remaining >= 4) {
      const unsigned int v = (vals[i] << 18) | (vals[i + 1] << 12) | (vals[i + 2] << 6) | vals[i + 3];
      out->push_back(static_cast<char>((v >> 16) & 0xFF));
      out->push_back(static_cast<char>((v >> 8) & 0xFF));
      out->push_back(static_cast<char>(v & 0xFF));
      i += 4;
    } else if (remaining == 2) {
      const unsigned int v = (vals[i] << 18) | (vals[i + 1] << 12);
      out->push_back(static_cast<char>((v >> 16) & 0xFF));
      i += 2;
    } else if (remaining == 3) {
      const unsigned int v = (vals[i] << 18) | (vals[i + 1] << 12) | (vals[i + 2] << 6);
      out->push_back(static_cast<char>((v >> 16) & 0xFF));
      out->push_back(static_cast<char>((v >> 8) & 0xFF));
      i += 3;
    } else {
      return false;
    }
  }
  return true;
}

static void TestToken() {
  // exact payload/token for a simple ASCII request
  {
    TokenRequest req;
    req.surface = L"win10.legacy";
    req.commandId = W("archive.extract.smart");
    req.paths = {L"C:\\Users\\x\\a.7z"};
    std::string token;
    BridgeError err = BridgeError::None;
    Check(BuildShellToken(req, &token, &err), "simple token builds");
    std::string payload;
    Check(Base64UrlDecode(token, &payload), "token is valid unpadded base64url");
    CheckS(payload, "{\"v\":1,\"surface\":\"win10.legacy\",\"command\":\"archive.extract.smart\",\"paths\":[\"C:\\\\Users\\\\x\\\\a.7z\"]}", "compact token payload exact");
    Check(token.find('=') == std::string::npos && token.find('+') == std::string::npos && token.find('/') == std::string::npos, "token charset has no padding/+/");
    CheckS(Base64UrlUnpadded(payload), token, "base64url encoder round trip");
  }
  // unicode + quote escaping and decoded path round trip
  {
    TokenRequest req;
    req.surface = L"win11.modern";
    req.commandId = W("archive.create.7z");
    req.paths = {W("C:\\Users\\x\\文 件\\a \"q\" \\ b.txt")};
    std::string token;
    Check(BuildShellToken(req, &token, nullptr), "unicode/escape token builds");
    std::string payload;
    Base64UrlDecode(token, &payload);
    JsonValue root;
    Check(ParseJsonStrict(payload, &root) && root.type == JsonValue::Type::Object, "payload is valid strict JSON");
    std::string gotPath;
    for (const auto& kv : root.object) {
      if (kv.first == "paths" && kv.second.type == JsonValue::Type::Array && kv.second.array.size() == 1) gotPath = kv.second.array[0].scalar;
    }
    CheckS(gotPath, "C:\\Users\\x\\文 件\\a \"q\" \\ b.txt", "escaped unicode path round trip");
  }
  // openWith params
  {
    TokenRequest req;
    req.surface = L"win10.legacy";
    req.commandId = W("archive.openWith");
    req.paths = {L"C:\\x\\a.7z"};
    req.hasOpenTypeParam = true;
    req.openType = L"7z";
    std::string token;
    Check(BuildShellToken(req, &token, nullptr), "openWith token builds");
    std::string payload;
    Base64UrlDecode(token, &payload);
    Check(payload.find("\"params\":{\"openType\":\"7z\"}") != std::string::npos, "openWith params encoded");
    req.openType = L"";
    Check(BuildShellToken(req, &token, nullptr), "openWith empty openType builds");
    Base64UrlDecode(token, &payload);
    Check(payload.find("\"params\":{\"openType\":\"\"}") != std::string::npos, "openWith empty openType encoded explicitly");
    for (const wchar_t* unverified : {L"*", L"#", L"#:e"}) {
      req.openType = unverified;
      BridgeError err = BridgeError::None;
      Check(!BuildShellToken(req, &token, &err) && err == BridgeError::InvalidParams, "unverified openType refused");
    }
    req.openType = L"xz";
    Check(!BuildShellToken(req, &token, nullptr), "unknown openType refused");
    req.hasOpenTypeParam = false;
    Check(!BuildShellToken(req, &token, nullptr), "openWith without params refused");
    TokenRequest other;
    other.surface = L"win10.legacy";
    other.commandId = W("archive.open");
    other.paths = {L"C:\\x\\a.7z"};
    other.hasOpenTypeParam = true;
    other.openType = L"7z";
    Check(!BuildShellToken(other, &token, nullptr), "non-openWith with params refused");
  }
  // surface/command/path validation
  {
    TokenRequest req;
    req.surface = L"mac.finder";
    req.commandId = W("archive.open");
    req.paths = {L"C:\\x\\a.7z"};
    std::string token;
    BridgeError err = BridgeError::None;
    Check(!BuildShellToken(req, &token, &err) && err == BridgeError::InvalidSurface, "Windows bridge rejects mac surface");
  }
  {
    TokenRequest req;
    req.surface = L"win10.legacy";
    req.commandId = W("archive.nope");
    req.paths = {L"C:\\x\\a.7z"};
    std::string token;
    BridgeError err = BridgeError::None;
    Check(!BuildShellToken(req, &token, &err) && err == BridgeError::UnknownCommand, "unknown command refused");
  }
  {
    TokenRequest req;
    req.surface = L"win10.legacy";
    req.commandId = W("archive.open");
    std::string token;
    BridgeError err = BridgeError::None;
    Check(!BuildShellToken(req, &token, &err) && err == BridgeError::NoPaths, "empty paths refused");
    req.paths = {L""};
    Check(!BuildShellToken(req, &token, &err) && err == BridgeError::InvalidPath, "empty path refused");
    req.paths = {L"C:\\bad\npath"};
    Check(!BuildShellToken(req, &token, &err) && err == BridgeError::InvalidPath, "control character path refused");
    req.paths = {std::wstring(4096, L'a')};
    Check(BuildShellToken(req, &token, &err), "4096-byte path accepted");
    req.paths = {std::wstring(4097, L'a')};
    Check(!BuildShellToken(req, &token, &err) && err == BridgeError::PathTooLong, "4097-byte path refused");
    req.paths = std::vector<std::wstring>(512, L"A");
    Check(BuildShellToken(req, &token, &err), "512 paths accepted");
    req.paths = std::vector<std::wstring>(513, L"A");
    Check(!BuildShellToken(req, &token, &err) && err == BridgeError::TooManyPaths, "513 paths refused");
    // total path bytes: 8 * 2048 = 16384 ok; +1 refused
    req.paths.clear();
    for (int i = 0; i < 8; ++i) req.paths.push_back(L"C:\\" + std::wstring(2045, L'a'));
    Check(BuildShellToken(req, &token, &err), "total 16384 path bytes accepted");
    req.paths[7].push_back(L'a');
    Check(!BuildShellToken(req, &token, &err) && err == BridgeError::PathsTooLarge, "total 16385 path bytes refused");
    // backslash-heavy paths inflate the JSON past MaxPayloadBytes
    req.paths.clear();
    for (int i = 0; i < 4; ++i) req.paths.push_back(L"C:" + std::wstring(4094, L'\\'));
    Check(!BuildShellToken(req, &token, &err) && (err == BridgeError::PayloadTooLarge || err == BridgeError::TokenTooLarge), "payload over 18000 bytes refused");
  }
  // launch command line + exe derivation
  {
    std::wstring cmd;
    Check(BuildLaunchCommandLine(L"C:\\Program Files\\MyGoZip\\MyGoZip.exe", "abc_-123", &cmd), "command line builds");
    CheckW(cmd, L"\"C:\\Program Files\\MyGoZip\\MyGoZip.exe\" --mygozip-shell=abc_-123", "command line exact single argument");
    Check(!BuildLaunchCommandLine(L"C:\\bad\"exe\\x.exe", "abc", &cmd), "exe path with quote refused");
    Check(!BuildLaunchCommandLine(L"C:\\x\\MyGoZip.exe", "abc=def", &cmd), "token with invalid char refused");
    std::wstring exe;
    Check(DeriveExePath(L"C:\\Users\\x\\AppData\\Local\\Programs\\MyGoZip\\shell\\MyGoZipShell.dll", &exe), "derive exe from local app dir");
    CheckW(exe, L"C:\\Users\\x\\AppData\\Local\\Programs\\MyGoZip\\MyGoZip.exe", "derived exe path");
    Check(DeriveExePath(L"\\\\server\\share\\MyGoZip\\shell\\MyGoZipShell.dll", &exe), "derive exe from UNC");
    CheckW(exe, L"\\\\server\\share\\MyGoZip\\MyGoZip.exe", "UNC derived exe path");
    Check(!DeriveExePath(L"C:\\MyGoZipShell.dll", &exe), "no parent dir refused");
    Check(!DeriveExePath(L"C:\\shell\\MyGoZipShell.dll", &exe), "drive-root install refused");
    Check(!DeriveExePath(L"", &exe), "empty dll path refused");
    // launch capture (test build)
    TestSetLaunchCapture(true);
    BridgeError err = BridgeError::None;
    Check(LaunchApp(L"C:\\x\\MyGoZip.exe", "tok", &err, nullptr), "LaunchApp capture mode");
    CheckW(TestLastLaunchExe(), L"C:\\x\\MyGoZip.exe", "captured exe");
    CheckW(TestLastLaunchCommandLine(), L"\"C:\\x\\MyGoZip.exe\" --mygozip-shell=tok", "captured command line");
    TestSetLaunchCapture(false);
  }
}

// ---------------------------------------------------------------------------
// Fake shell objects + DLL COM tests
// ---------------------------------------------------------------------------

class FakeDataObject final : public IDataObject {
 public:
  explicit FakeDataObject(const std::vector<std::wstring>& paths) : paths_(paths) {}
  HRESULT STDMETHODCALLTYPE QueryInterface(REFIID riid, void** ppv) override {
    if (ppv == nullptr) return E_POINTER;
    if (riid == IID_IUnknown || riid == IID_IDataObject) {
      *ppv = static_cast<IDataObject*>(this);
      AddRef();
      return S_OK;
    }
    *ppv = nullptr;
    return E_NOINTERFACE;
  }
  ULONG STDMETHODCALLTYPE AddRef() override { return static_cast<ULONG>(InterlockedIncrement(&ref_)); }
  ULONG STDMETHODCALLTYPE Release() override {
    const LONG c = InterlockedDecrement(&ref_);
    if (c == 0) delete this;
    return static_cast<ULONG>(c);
  }
  HRESULT STDMETHODCALLTYPE GetData(FORMATETC* format, STGMEDIUM* medium) override {
    if (format == nullptr || medium == nullptr) return E_POINTER;
    if (format->cfFormat != CF_HDROP || format->tymed != TYMED_HGLOBAL) return DV_E_FORMATETC;
    medium->tymed = TYMED_HGLOBAL;
    medium->hGlobal = MakeHDrop(paths_);
    medium->pUnkForRelease = nullptr;
    return medium->hGlobal != nullptr ? S_OK : E_OUTOFMEMORY;
  }
  HRESULT STDMETHODCALLTYPE GetDataHere(FORMATETC*, STGMEDIUM*) override { return E_NOTIMPL; }
  HRESULT STDMETHODCALLTYPE QueryGetData(FORMATETC* format) override {
    return format != nullptr && format->cfFormat == CF_HDROP && format->tymed == TYMED_HGLOBAL ? S_OK : DV_E_FORMATETC;
  }
  HRESULT STDMETHODCALLTYPE GetCanonicalFormatEtc(FORMATETC*, FORMATETC*) override { return E_NOTIMPL; }
  HRESULT STDMETHODCALLTYPE SetData(FORMATETC*, STGMEDIUM*, BOOL) override { return E_NOTIMPL; }
  HRESULT STDMETHODCALLTYPE EnumFormatEtc(DWORD, IEnumFORMATETC**) override { return E_NOTIMPL; }
  HRESULT STDMETHODCALLTYPE DAdvise(FORMATETC*, DWORD, IAdviseSink*, DWORD*) override { return OLE_E_ADVISENOTSUPPORTED; }
  HRESULT STDMETHODCALLTYPE DUnadvise(DWORD) override { return OLE_E_ADVISENOTSUPPORTED; }
  HRESULT STDMETHODCALLTYPE EnumDAdvise(IEnumSTATDATA**) override { return OLE_E_ADVISENOTSUPPORTED; }

 private:
  static HGLOBAL MakeHDrop(const std::vector<std::wstring>& paths) {
    std::size_t chars = 0;
    for (const auto& p : paths) chars += p.size() + 1;
    const std::size_t bytes = sizeof(DROPFILES) + (chars + 1) * sizeof(wchar_t);
    HGLOBAL h = GlobalAlloc(GHND, bytes);
    if (h == nullptr) return nullptr;
    DROPFILES* drop = static_cast<DROPFILES*>(GlobalLock(h));
    if (drop == nullptr) {
      GlobalFree(h);
      return nullptr;
    }
    drop->pFiles = sizeof(DROPFILES);
    drop->fWide = TRUE;
    wchar_t* out = reinterpret_cast<wchar_t*>(reinterpret_cast<BYTE*>(drop) + sizeof(DROPFILES));
    for (const auto& p : paths) {
      std::memcpy(out, p.c_str(), (p.size() + 1) * sizeof(wchar_t));
      out += p.size() + 1;
    }
    *out = L'\0';
    GlobalUnlock(h);
    return h;
  }
  LONG ref_ = 1;
  std::vector<std::wstring> paths_;
};

class FakeShellItem final : public IShellItem {
 public:
  explicit FakeShellItem(const std::wstring& path) : path_(path) {}
  HRESULT STDMETHODCALLTYPE QueryInterface(REFIID riid, void** ppv) override {
    if (ppv == nullptr) return E_POINTER;
    if (riid == IID_IUnknown || riid == IID_IShellItem) {
      *ppv = static_cast<IShellItem*>(this);
      AddRef();
      return S_OK;
    }
    *ppv = nullptr;
    return E_NOINTERFACE;
  }
  ULONG STDMETHODCALLTYPE AddRef() override { return static_cast<ULONG>(InterlockedIncrement(&ref_)); }
  ULONG STDMETHODCALLTYPE Release() override {
    const LONG c = InterlockedDecrement(&ref_);
    if (c == 0) delete this;
    return static_cast<ULONG>(c);
  }
  HRESULT STDMETHODCALLTYPE BindToHandler(IBindCtx*, REFGUID, REFIID, void**) override { return E_NOTIMPL; }
  HRESULT STDMETHODCALLTYPE GetParent(IShellItem**) override { return E_NOTIMPL; }
  HRESULT STDMETHODCALLTYPE GetDisplayName(SIGDN sigdn, LPWSTR* name) override {
    if (name == nullptr) return E_POINTER;
    if (sigdn != SIGDN_FILESYSPATH) return E_NOTIMPL;
    const std::size_t bytes = (path_.size() + 1) * sizeof(wchar_t);
    wchar_t* buffer = static_cast<wchar_t*>(CoTaskMemAlloc(bytes));
    if (buffer == nullptr) return E_OUTOFMEMORY;
    std::memcpy(buffer, path_.c_str(), bytes);
    *name = buffer;
    return S_OK;
  }
  HRESULT STDMETHODCALLTYPE GetAttributes(SFGAOF, SFGAOF*) override { return E_NOTIMPL; }
  HRESULT STDMETHODCALLTYPE Compare(IShellItem*, SICHINTF, int*) override { return E_NOTIMPL; }

 private:
  LONG ref_ = 1;
  std::wstring path_;
};

class FakeShellItemArray final : public IShellItemArray {
 public:
  explicit FakeShellItemArray(const std::vector<std::wstring>& paths) : paths_(paths) {}
  HRESULT STDMETHODCALLTYPE QueryInterface(REFIID riid, void** ppv) override {
    if (ppv == nullptr) return E_POINTER;
    if (riid == IID_IUnknown || riid == IID_IShellItemArray) {
      *ppv = static_cast<IShellItemArray*>(this);
      AddRef();
      return S_OK;
    }
    *ppv = nullptr;
    return E_NOINTERFACE;
  }
  ULONG STDMETHODCALLTYPE AddRef() override { return static_cast<ULONG>(InterlockedIncrement(&ref_)); }
  ULONG STDMETHODCALLTYPE Release() override {
    const LONG c = InterlockedDecrement(&ref_);
    if (c == 0) delete this;
    return static_cast<ULONG>(c);
  }
  HRESULT STDMETHODCALLTYPE BindToHandler(IBindCtx*, REFGUID, REFIID, void**) override { return E_NOTIMPL; }
  HRESULT STDMETHODCALLTYPE GetPropertyStore(GETPROPERTYSTOREFLAGS, REFIID, void**) override { return E_NOTIMPL; }
  HRESULT STDMETHODCALLTYPE GetPropertyDescriptionList(REFPROPERTYKEY, REFIID, void**) override { return E_NOTIMPL; }
  HRESULT STDMETHODCALLTYPE GetAttributes(SIATTRIBFLAGS, SFGAOF, SFGAOF*) override { return E_NOTIMPL; }
  HRESULT STDMETHODCALLTYPE GetCount(DWORD* count) override {
    if (count == nullptr) return E_POINTER;
    *count = static_cast<DWORD>(paths_.size());
    return S_OK;
  }
  HRESULT STDMETHODCALLTYPE GetItemAt(DWORD index, IShellItem** item) override {
    if (item == nullptr) return E_POINTER;
    if (index >= paths_.size()) return E_FAIL;
    *item = new (std::nothrow) FakeShellItem(paths_[index]);
    return *item != nullptr ? S_OK : E_OUTOFMEMORY;
  }
  HRESULT STDMETHODCALLTYPE EnumItems(IEnumShellItems**) override { return E_NOTIMPL; }

 private:
  LONG ref_ = 1;
  std::vector<std::wstring> paths_;
};

using DllGetClassObjectFn = HRESULT(STDAPICALLTYPE*)(REFCLSID, REFIID, LPVOID*);
using DllCanUnloadNowFn = HRESULT(STDAPICALLTYPE*)();

struct DllApi {
  HMODULE module = nullptr;
  DllGetClassObjectFn getClassObject = nullptr;
  DllCanUnloadNowFn canUnloadNow = nullptr;
  void (*setPolicyText)(const wchar_t*) = nullptr;
  void (*clearPolicy)() = nullptr;
  void (*setLaunchCapture)(int) = nullptr;
  const wchar_t* (*lastLaunchExe)() = nullptr;
  const wchar_t* (*lastLaunchCmd)() = nullptr;
  void (*clearLaunch)() = nullptr;
  void (*setErrorCapture)(int) = nullptr;
  const wchar_t* (*lastErrorText)() = nullptr;
  void (*clearError)() = nullptr;

  void SetPolicy(const std::string& json) {
    std::wstring wide;
    Utf8ToWide(json, &wide);
    setPolicyText(wide.c_str());
  }
  void ClearPolicy() { clearPolicy(); }
  std::wstring LastLaunchExe() const { return lastLaunchExe() != nullptr ? std::wstring(lastLaunchExe()) : std::wstring(); }
  std::wstring LastLaunchCmd() const { return lastLaunchCmd() != nullptr ? std::wstring(lastLaunchCmd()) : std::wstring(); }
  std::wstring LastError() const { return lastErrorText() != nullptr ? std::wstring(lastErrorText()) : std::wstring(); }
};

template <typename T>
static T Proc(HMODULE module, const char* name) {
  return reinterpret_cast<T>(reinterpret_cast<void*>(GetProcAddress(module, name)));
}

static bool LoadApi(const std::wstring& dllPath, DllApi* api) {
  api->module = LoadLibraryW(dllPath.c_str());
  if (api->module == nullptr) {
    std::printf("LoadLibrary failed for %s error=%lu\n", U8(dllPath).c_str(), static_cast<unsigned long>(GetLastError()));
    return false;
  }
  api->getClassObject = Proc<DllGetClassObjectFn>(api->module, "DllGetClassObject");
  api->canUnloadNow = Proc<DllCanUnloadNowFn>(api->module, "DllCanUnloadNow");
  api->setPolicyText = Proc<void (*)(const wchar_t*)>(api->module, "MyGoZipShell_TestSetPolicyText");
  api->clearPolicy = Proc<void (*)()>(api->module, "MyGoZipShell_TestClearPolicyOverride");
  api->setLaunchCapture = Proc<void (*)(int)>(api->module, "MyGoZipShell_TestSetLaunchCapture");
  api->lastLaunchExe = Proc<const wchar_t* (*)()>(api->module, "MyGoZipShell_TestLastLaunchExe");
  api->lastLaunchCmd = Proc<const wchar_t* (*)()>(api->module, "MyGoZipShell_TestLastLaunchCommandLine");
  api->clearLaunch = Proc<void (*)()>(api->module, "MyGoZipShell_TestClearLaunch");
  api->setErrorCapture = Proc<void (*)(int)>(api->module, "MyGoZipShell_TestSetErrorCapture");
  api->lastErrorText = Proc<const wchar_t* (*)()>(api->module, "MyGoZipShell_TestLastErrorText");
  api->clearError = Proc<void (*)()>(api->module, "MyGoZipShell_TestClearError");
  return api->getClassObject && api->canUnloadNow && api->setPolicyText && api->clearPolicy && api->setLaunchCapture && api->lastLaunchExe && api->lastLaunchCmd && api->clearLaunch && api->setErrorCapture && api->lastErrorText && api->clearError;
}

static IClassFactory* MakeFactory(const DllApi& api, REFCLSID clsid) {
  IClassFactory* factory = nullptr;
  const HRESULT hr = api.getClassObject(clsid, IID_IClassFactory, reinterpret_cast<void**>(&factory));
  if (FAILED(hr) || factory == nullptr) return nullptr;
  return factory;
}

// ---- menu reading helpers ----

struct MenuSnapshot {
  struct Entry {
    bool separator = false;
    UINT id = 0;
    bool grayed = false;
    std::wstring text;
    std::vector<Entry> children;
  };
  std::vector<Entry> entries;
};

static bool ReadMenu(HMENU menu, std::vector<MenuSnapshot::Entry>* out) {
  const int count = GetMenuItemCount(menu);
  for (int i = 0; i < count; ++i) {
    wchar_t buffer[1024];
    buffer[0] = 0;
    MENUITEMINFOW info;
    ZeroMemory(&info, sizeof(info));
    info.cbSize = sizeof(info);
    info.fMask = MIIM_FTYPE | MIIM_STRING | MIIM_ID | MIIM_SUBMENU | MIIM_STATE;
    info.dwTypeData = buffer;
    info.cch = 1023;
    if (!GetMenuItemInfoW(menu, static_cast<UINT>(i), TRUE, &info)) return false;
    MenuSnapshot::Entry entry;
    entry.separator = (info.fType & MF_SEPARATOR) != 0;
    entry.grayed = (info.fState & MFS_GRAYED) != 0;
    entry.id = info.wID;
    entry.text = buffer;
    if (info.hSubMenu != nullptr) {
      if (!ReadMenu(info.hSubMenu, &entry.children)) return false;
    }
    out->push_back(std::move(entry));
  }
  return true;
}

static const MenuSnapshot::Entry* FindEntry(const std::vector<MenuSnapshot::Entry>& entries, const std::wstring& text) {
  for (const auto& e : entries) {
    if (!e.separator && e.text == text) return &e;
  }
  return nullptr;
}

static const MenuSnapshot::Entry* FindChild(const MenuSnapshot::Entry& parent, const std::wstring& text) {
  return FindEntry(parent.children, text);
}

static std::vector<MenuSnapshot::Entry> QueryLegacyMenu(IContextMenu* menu, UINT idFirst, UINT idLast, HRESULT* hrOut) {
  if (menu == nullptr) {
    if (hrOut != nullptr) *hrOut = E_FAIL;
    return {};
  }
  HMENU host = CreatePopupMenu();
  HRESULT hr = menu->QueryContextMenu(host, 0, idFirst, idLast, CMF_NORMAL);
  if (hrOut != nullptr) *hrOut = hr;
  std::vector<MenuSnapshot::Entry> entries;
  if (SUCCEEDED(hr) && hr != S_OK) ReadMenu(host, &entries);
  else if (SUCCEEDED(hr)) ReadMenu(host, &entries);
  DestroyMenu(host);
  return entries;
}

static HRESULT InvokeLegacy(IContextMenu* menu, UINT id) {
  if (menu == nullptr) return E_FAIL;
  CMINVOKECOMMANDINFO info;
  ZeroMemory(&info, sizeof(info));
  info.cbSize = sizeof(info);
  info.fMask = 0;
  info.lpVerb = reinterpret_cast<LPCSTR>(static_cast<UINT_PTR>(id));
  return menu->InvokeCommand(&info);
}

struct LegacyHandle {
  IShellExtInit* init = nullptr;
  IContextMenu* menu = nullptr;
};

static bool CreateLegacy(const DllApi& api, IDataObject* data, LegacyHandle* out) {
  IClassFactory* factory = MakeFactory(api, kLegacyContextMenuClsidGuid);
  if (factory == nullptr) return false;
  const HRESULT hr = factory->CreateInstance(nullptr, IID_IShellExtInit, reinterpret_cast<void**>(&out->init));
  factory->Release();
  if (FAILED(hr) || out->init == nullptr) return false;
  const HRESULT hr2 = out->init->QueryInterface(IID_IContextMenu, reinterpret_cast<void**>(&out->menu));
  if (FAILED(hr2) || out->menu == nullptr) {
    out->init->Release();
    out->init = nullptr;
    return false;
  }
  out->init->Initialize(nullptr, data, nullptr);
  return true;
}

static void ReleaseLegacy(LegacyHandle* handle) {
  if (handle->menu != nullptr) handle->menu->Release();
  if (handle->init != nullptr) handle->init->Release();
  handle->menu = nullptr;
  handle->init = nullptr;
}

static std::vector<IExplorerCommand*> EnumerateModern(IExplorerCommand* root) {
  std::vector<IExplorerCommand*> leaves;
  IEnumExplorerCommand* enumerator = nullptr;
  if (FAILED(root->EnumSubCommands(&enumerator)) || enumerator == nullptr) return leaves;
  for (;;) {
    IExplorerCommand* leaf = nullptr;
    ULONG fetched = 0;
    const HRESULT hr = enumerator->Next(1, &leaf, &fetched);
    if (hr != S_OK || fetched != 1 || leaf == nullptr) break;
    leaves.push_back(leaf);
  }
  enumerator->Release();
  return leaves;
}

static void ReleaseAll(std::vector<IExplorerCommand*>& leaves) {
  for (IExplorerCommand* leaf : leaves) {
    if (leaf != nullptr) leaf->Release();
  }
  leaves.clear();
}

static std::wstring ModernTitle(IExplorerCommand* command, IShellItemArray* items, bool* ok) {
  LPWSTR title = nullptr;
  const HRESULT hr = command->GetTitle(items, &title);
  if (ok != nullptr) *ok = SUCCEEDED(hr) && title != nullptr;
  std::wstring result = title != nullptr ? std::wstring(title) : std::wstring();
  if (title != nullptr) CoTaskMemFree(title);
  return result;
}

static EXPCMDSTATE ModernState(IExplorerCommand* command, IShellItemArray* items) {
  EXPCMDSTATE state = ECS_HIDDEN;
  command->GetState(items, FALSE, &state);
  return state;
}

static EXPCMDFLAGS ModernFlags(IExplorerCommand* command) {
  EXPCMDFLAGS flags = ECF_DEFAULT;
  command->GetFlags(&flags);
  return flags;
}

static IExplorerCommand* FindModernLeaf(const std::vector<IExplorerCommand*>& leaves, IShellItemArray* items, const std::wstring& title) {
  for (IExplorerCommand* leaf : leaves) {
    bool ok = false;
    const std::wstring t = ModernTitle(leaf, items, &ok);
    if (ok && t == title) return leaf;
  }
  return nullptr;
}

static bool StartsWith(const std::wstring& s, const std::wstring& prefix) {
  return s.size() >= prefix.size() && s.compare(0, prefix.size(), prefix) == 0;
}

static std::string ExtractTokenFromLaunchCommandLine(const std::wstring& commandLine) {
  const std::wstring marker = L"--mygozip-shell=";
  const std::size_t pos = commandLine.find(marker);
  if (pos == std::wstring::npos) return "";
  std::wstring tokenWide = commandLine.substr(pos + marker.size());
  std::string token;
  WideToUtf8(tokenWide, &token);
  return token;
}

static std::string JsonFieldString(const JsonValue& root, const char* key) {
  for (const auto& kv : root.object) {
    if (kv.first == key && kv.second.type == JsonValue::Type::String) return kv.second.scalar;
  }
  return "";
}

static void TestLegacyCom(DllApi& api, const std::wstring& dllPath) {
  const std::wstring archive1 = g_tempDir + L"\\report.tar.gz";
  const std::wstring archive2 = g_tempDir + L"\\other.7z";
  const std::wstring textFile = g_tempDir + L"\\note.txt";
  const std::vector<std::string> nonLegacy = AllNonLegacyIds();

  // ---- default 17, single archive, en ----
  {
    api.SetPolicy(PolicyJson("en", false, nonLegacy));
    api.setLaunchCapture(1);
    api.setErrorCapture(1);
    api.clearLaunch();
    api.clearError();
    FakeDataObject data({archive1});
    LegacyHandle h;
    Check(CreateLegacy(api, &data, &h), "legacy handler created (default policy)");
    HRESULT hr = E_FAIL;
    auto entries = QueryLegacyMenu(h.menu, 100, 200, &hr);
    Check(SUCCEEDED(hr) && HRESULT_CODE(hr) == 17, "legacy QueryContextMenu reports 17 command IDs");
    Check(entries.size() == 1, "legacy root MyGoZip inserted");
    if (entries.size() == 1) {
      CheckW(entries[0].text, W("MyGoZip"), "legacy root label");
      auto& children = entries[0].children;
      // 17 commands + 3 separators
      Check(children.size() == 20, "legacy submenu 17 commands + 3 separators");
      int separators = 0;
      for (const auto& e : children) separators += e.separator ? 1 : 0;
      Check(separators == 3, "legacy separators count");
      if (children.size() == 20) {
        Check(!children[0].separator && !children[19].separator, "legacy no leading/trailing separator");
        CheckW(children[0].text, W("Open archive…"), "legacy first label");
        CheckW(children[6].text, W("Extract to “report.tar”"), "legacy extract.to label");
        Check(children[0].id >= 100 && children[0].id <= 200, "legacy command id in range");
      }
      const MenuSnapshot::Entry* smart = FindChild(entries[0], W("Extract Here (Smart)"));
      Check(smart != nullptr, "legacy smart extract entry found");
      if (smart != nullptr) {
        api.clearLaunch();
        const HRESULT ih = InvokeLegacy(h.menu, smart->id - 100);
        Check(ih == S_OK, "legacy invoke smart returns S_OK");
        const std::wstring cmdLine = api.LastLaunchCmd();
        const std::wstring exe = api.LastLaunchExe();
        Check(StartsWith(cmdLine, L"\"" + exe + L"\" --mygozip-shell="), "legacy launch command line is direct quoted exe + single token arg");
        // Derive expected exe from the DLL path (same rule the DLL uses).
        std::wstring expectedExe;
        DeriveExePath(dllPath, &expectedExe);
        CheckW(exe, expectedExe, "legacy launch exe derived from DLL path");
        Check(exe.find(L"\\MyGoZip.exe") != std::wstring::npos, "legacy launch exe is MyGoZip.exe");
        const std::string token = ExtractTokenFromLaunchCommandLine(cmdLine);
        Check(!token.empty(), "legacy token present");
        std::string payload;
        Check(Base64UrlDecode(token, &payload), "legacy token decodes");
        JsonValue root;
        Check(ParseJsonStrict(payload, &root) && root.type == JsonValue::Type::Object, "legacy token payload is valid JSON");
        CheckS(JsonFieldString(root, "surface"), "win10.legacy", "legacy token surface");
        CheckS(JsonFieldString(root, "command"), "archive.extract.smart", "legacy token command");
        bool pathsOk = false;
        for (const auto& kv : root.object) {
          if (kv.first == "paths" && kv.second.type == JsonValue::Type::Array && kv.second.array.size() == 1) {
            std::string expected;
            WideToUtf8(archive1, &expected);
            pathsOk = kv.second.array[0].scalar == expected;
          }
          Check(kv.first != "cwd", "legacy token omits cwd");
        }
        Check(pathsOk, "legacy token carries selected absolute path");
      }
    }
    ReleaseLegacy(&h);
  }

  // ---- zh-Hans labels ----
  {
    api.SetPolicy(PolicyJson("zh-Hans", false, nonLegacy));
    FakeDataObject data({archive1});
    LegacyHandle h;
    CreateLegacy(api, &data, &h);
    HRESULT hr = E_FAIL;
    auto entries = QueryLegacyMenu(h.menu, 100, 200, &hr);
    if (entries.size() == 1 && !entries[0].children.empty()) {
      CheckW(entries[0].children[0].text, W("打开归档…"), "legacy zh first label");
    } else {
      Check(false, "legacy zh menu present");
    }
    ReleaseLegacy(&h);
  }

  // ---- legacy extras with openWith nested submenu, disabled unverified types, invoke of verified ----
  {
    api.SetPolicy(PolicyJson("en", true, AllIds()));
    api.setLaunchCapture(1);
    api.clearLaunch();
    FakeDataObject data({archive1});
    LegacyHandle h;
    CreateLegacy(api, &data, &h);
    HRESULT hr = E_FAIL;
    auto entries = QueryLegacyMenu(h.menu, 100, 400, &hr);
    Check(entries.size() == 1, "legacy extras root present");
    if (entries.size() == 1) {
      const auto& children = entries[0].children;
      // 20 commands + 4 separators = 24
      Check(children.size() == 24, "legacy extras submenu has 20 commands + 4 separators");
      const MenuSnapshot::Entry* openWith = FindChild(entries[0], W("Open with type"));
      Check(openWith != nullptr, "legacy openWith submenu present");
      if (openWith != nullptr) {
        Check(openWith->children.size() == 8, "legacy openWith has 8 catalog types");
        const MenuSnapshot::Entry* automatic = FindChild(*openWith, W("Automatic"));
        const MenuSnapshot::Entry* star = FindChild(*openWith, W("All (*)"));
        const MenuSnapshot::Entry* sevenZip = FindChild(*openWith, W("7z"));
        Check(automatic != nullptr && !automatic->grayed, "legacy automatic enabled");
        Check(star != nullptr && star->grayed, "legacy unverified * disabled (grayed)");
        Check(sevenZip != nullptr && !sevenZip->grayed, "legacy 7z enabled");
        const MenuSnapshot::Entry* compound = FindChild(*openWith, W("Compound (#)"));
        const MenuSnapshot::Entry* compoundExt = FindChild(*openWith, W("Compound (with extension) (#:e)"));
        Check(compound != nullptr && compound->grayed && compoundExt != nullptr && compoundExt->grayed, "legacy unverified # and #:e disabled");
        // help text on disabled unverified entry
        if (compound != nullptr) {
          wchar_t help[512];
          ZeroMemory(help, sizeof(help));
          const HRESULT gh = h.menu->GetCommandString(compound->id - 100, GCS_HELPTEXTW, nullptr, reinterpret_cast<LPSTR>(help), 512);
          Check(SUCCEEDED(gh) && std::wstring(help) == DisabledOpenTypeReason(Language::En), "legacy GetCommandString help text for disabled type");
        }
        // invoking a disabled unverified type is refused, no launch
        if (star != nullptr) {
          api.clearLaunch();
          api.clearError();
          const HRESULT ih = InvokeLegacy(h.menu, star->id - 100);
          Check(FAILED(ih), "legacy invoke of unverified open type refused");
          Check(api.LastLaunchCmd().empty(), "legacy unverified open type does not launch");
          Check(!api.LastError().empty(), "legacy unverified open type shows error");
        }
        // invoke verified 7z
        if (sevenZip != nullptr) {
          api.clearLaunch();
          api.clearError();
          const HRESULT ih = InvokeLegacy(h.menu, sevenZip->id - 100);
          Check(ih == S_OK, "legacy invoke 7z openWith succeeds");
          const std::string token = ExtractTokenFromLaunchCommandLine(api.LastLaunchCmd());
          std::string payload;
          Base64UrlDecode(token, &payload);
          JsonValue root;
          ParseJsonStrict(payload, &root);
          CheckS(JsonFieldString(root, "command"), "archive.openWith", "legacy openWith command");
          bool paramsOk = false;
          for (const auto& kv : root.object) {
            if (kv.first == "params" && kv.second.type == JsonValue::Type::Object) {
              for (const auto& p : kv.second.object) {
                if (p.first == "openType") paramsOk = p.second.scalar == "7z";
              }
            }
          }
          Check(paramsOk, "legacy openWith params.openType=7z");
        }
      }
    }
    ReleaseLegacy(&h);
  }

  // ---- invalid / missing policy fail closed (no menu inserted) ----
  {
    const std::vector<std::string> invalids = {
        "",
        "{}",
        PolicyJson("en", false, nonLegacy, "sha256:0000"),
        PolicyJson("en", false, {"archive.openWith"}),
        PolicyJson("fr", false, nonLegacy),
        PolicyJson("en", false, nonLegacy) + "x",
        std::string(4100, ' '),
    };
    for (const std::string& bad : invalids) {
      api.SetPolicy(bad);
      FakeDataObject data({archive1});
      LegacyHandle h;
      CreateLegacy(api, &data, &h);
      HRESULT hr = E_FAIL;
      auto entries = QueryLegacyMenu(h.menu, 100, 200, &hr);
      Check(SUCCEEDED(hr) && HRESULT_CODE(hr) == 0 && entries.empty(), "legacy invalid policy inserts no menu");
      ReleaseLegacy(&h);
    }
    api.ClearPolicy();
    FakeDataObject data({archive1});
    LegacyHandle h;
    CreateLegacy(api, &data, &h);
    HRESULT hr = E_FAIL;
    auto entries = QueryLegacyMenu(h.menu, 100, 200, &hr);
    Check(SUCCEEDED(hr) && HRESULT_CODE(hr) == 0 && entries.empty(), "legacy missing policy inserts no menu");
    ReleaseLegacy(&h);
  }

  // ---- policy subset ----
  {
    api.SetPolicy(PolicyJson("en", false, {"archive.open"}));
    FakeDataObject data({archive1});
    LegacyHandle h;
    CreateLegacy(api, &data, &h);
    HRESULT hr = E_FAIL;
    auto entries = QueryLegacyMenu(h.menu, 100, 200, &hr);
    Check(entries.size() == 1 && entries[0].children.size() == 1, "legacy subset policy has one command");
    if (entries.size() == 1 && entries[0].children.size() == 1) {
      CheckW(entries[0].children[0].text, W("Open archive…"), "legacy subset command label");
    }
    ReleaseLegacy(&h);
  }

  // ---- non-archive selection hides extract/test ----
  {
    api.SetPolicy(PolicyJson("en", false, nonLegacy));
    FakeDataObject data({textFile});
    LegacyHandle h;
    CreateLegacy(api, &data, &h);
    HRESULT hr = E_FAIL;
    auto entries = QueryLegacyMenu(h.menu, 100, 200, &hr);
    Check(entries.size() == 1, "legacy text selection root present");
    if (entries.size() == 1) {
      Check(FindChild(entries[0], W("Extract files…")) == nullptr, "legacy text selection hides extract");
      Check(FindChild(entries[0], W("Test archive")) == nullptr, "legacy text selection hides test");
      Check(FindChild(entries[0], W("Open archive…")) != nullptr, "legacy text selection keeps open");
    }
    ReleaseLegacy(&h);
  }

  // ---- oversize selection: menu still builds for any-selection commands, invoke shows error and does not launch ----
  {
    api.SetPolicy(PolicyJson("en", false, nonLegacy));
    api.setLaunchCapture(1);
    api.clearLaunch();
    api.clearError();
    std::vector<std::wstring> many;
    for (int i = 0; i < 513; ++i) many.push_back(g_tempDir + L"\\missing" + std::to_wstring(i) + L".7z");
    FakeDataObject data(many);
    LegacyHandle h;
    CreateLegacy(api, &data, &h);
    HRESULT hr = E_FAIL;
    auto entries = QueryLegacyMenu(h.menu, 100, 200, &hr);
    Check(entries.size() == 1, "legacy oversize root present");
    if (entries.size() == 1) {
      const MenuSnapshot::Entry* open = FindChild(entries[0], W("Open archive…"));
      Check(open != nullptr, "legacy oversize keeps open command");
      Check(FindChild(entries[0], W("Extract files…")) == nullptr, "legacy oversize hides archive-only commands");
      if (open != nullptr) {
        const HRESULT ih = InvokeLegacy(h.menu, open->id - 100);
        Check(FAILED(ih), "legacy oversize invoke fails");
        Check(api.LastLaunchCmd().empty(), "legacy oversize does not launch truncated token");
        Check(!api.LastError().empty(), "legacy oversize shows clear error");
      }
    }
    ReleaseLegacy(&h);
  }

  // ---- command-line info / launch capture cleanup ----
  api.setLaunchCapture(0);
  api.setErrorCapture(0);
}

static void TestModernCom(DllApi& api, const std::wstring& dllPath) {
  const std::wstring archive1 = g_tempDir + L"\\report.tar.gz";
  const std::wstring archive2 = g_tempDir + L"\\other.7z";
  const std::vector<std::string> nonLegacy = AllNonLegacyIds();

  IClassFactory* factory = MakeFactory(api, kModernExplorerCommandClsidGuid);
  Check(factory != nullptr, "modern class factory available");
  if (factory == nullptr) return;
  IExplorerCommand* root = nullptr;
  const HRESULT cr = factory->CreateInstance(nullptr, IID_IExplorerCommand, reinterpret_cast<void**>(&root));
  factory->Release();
  Check(SUCCEEDED(cr) && root != nullptr, "modern root created");
  if (root == nullptr) return;

  {
    LPWSTR title = nullptr;
    Check(SUCCEEDED(root->GetTitle(nullptr, &title)) && title != nullptr && std::wstring(title) == L"MyGoZip", "modern root title MyGoZip");
    if (title != nullptr) CoTaskMemFree(title);
    EXPCMDFLAGS flags = ECF_DEFAULT;
    Check(SUCCEEDED(root->GetFlags(&flags)) && flags == ECF_HASSUBCOMMANDS, "modern root has subcommands flag");
  }

  // ---- default 17 with single archive ----
  {
    api.SetPolicy(PolicyJson("en", false, nonLegacy));
    api.setLaunchCapture(1);
    api.setErrorCapture(1);
    api.clearLaunch();
    api.clearError();
    FakeShellItemArray* items = new FakeShellItemArray({archive1});
    EXPCMDSTATE rootState = ModernState(root, items);
    Check(rootState == ECS_ENABLED, "modern root enabled for archive selection");
    auto leaves = EnumerateModern(root);
    Check(leaves.size() == 17, "modern default has 17 leaves");
    if (leaves.size() == 17) {
      bool ok = false;
      CheckW(ModernTitle(leaves[0], items, &ok), W("Open archive…"), "modern first leaf title");
      Check(ok, "modern first leaf title ok");
      Check(ModernState(leaves[0], items) == ECS_ENABLED, "modern open enabled");
      // group separator flags: first leaf default, group starts separator-before
      Check(ModernFlags(leaves[0]) == ECF_DEFAULT, "modern first leaf no separator flag");
      // find leaves by title for flags & invoke
      IExplorerCommand* smart = FindModernLeaf(leaves, items, W("Extract Here (Smart)"));
      Check(smart != nullptr, "modern smart leaf found");
      IExplorerCommand* extractDialog = FindModernLeaf(leaves, items, W("Extract files…"));
      Check(extractDialog != nullptr && ModernFlags(extractDialog) == ECF_SEPARATORBEFORE, "modern group start (extract) has separator-before flag");
      if (smart != nullptr) {
        Check(ModernFlags(smart) == ECF_DEFAULT, "modern non-first extract leaf has no separator flag");
        api.clearLaunch();
        const HRESULT ih = smart->Invoke(items, nullptr);
        Check(ih == S_OK, "modern invoke smart succeeds");
        const std::wstring exe = api.LastLaunchExe();
        const std::wstring cmdLine = api.LastLaunchCmd();
        Check(StartsWith(cmdLine, L"\"" + exe + L"\" --mygozip-shell="), "modern launch command line direct quoted exe + token");
        std::wstring expectedExe;
        DeriveExePath(dllPath, &expectedExe);
        CheckW(exe, expectedExe, "modern launch exe derived from DLL path");
        const std::string token = ExtractTokenFromLaunchCommandLine(cmdLine);
        std::string payload;
        Check(Base64UrlDecode(token, &payload), "modern token decodes");
        JsonValue obj;
        Check(ParseJsonStrict(payload, &obj), "modern token payload valid JSON");
        CheckS(JsonFieldString(obj, "surface"), "win11.modern", "modern token surface");
        CheckS(JsonFieldString(obj, "command"), "archive.extract.smart", "modern token command");
      }
      // no openWith when legacyExtras=false
      Check(FindModernLeaf(leaves, items, W("Open with type: 7z")) == nullptr, "modern default hides openWith leaves");
      // extract.here enabled for single archive
      IExplorerCommand* here = FindModernLeaf(leaves, items, W("Extract Here"));
      Check(here != nullptr && ModernState(here, items) == ECS_ENABLED, "modern extract.here enabled for single archive");
    }
    ReleaseAll(leaves);
    items->Release();
  }

  // ---- two archives: extract.here hidden, extract.to fallback label ----
  {
    FakeShellItemArray* items = new FakeShellItemArray({archive1, archive2});
    auto leaves = EnumerateModern(root);
    Check(leaves.size() == 17, "modern multi leaves 17");
    IExplorerCommand* here = FindModernLeaf(leaves, items, W("Extract Here"));
    Check(here != nullptr && ModernState(here, items) == ECS_HIDDEN, "modern extract.here hidden for multiple archives");
    IExplorerCommand* to = FindModernLeaf(leaves, items, W("Extract to “multiple archives”"));
    Check(to != nullptr && ModernState(to, items) == ECS_ENABLED, "modern extract.to multi fallback title and enabled");
    IExplorerCommand* toSingle = FindModernLeaf(leaves, items, W("Extract to “report.tar”"));
    Check(toSingle == nullptr, "modern extract.to single-title not present for multi selection");
    ReleaseAll(leaves);
    items->Release();
  }

  // ---- legacy extras flattened: all 8 open types, verified enabled, unverified disabled + tooltip + invoke refusal ----
  {
    api.SetPolicy(PolicyJson("en", true, AllIds()));
    FakeShellItemArray* items = new FakeShellItemArray({archive1});
    auto leaves = EnumerateModern(root);
    // 17 + 8 openWith leaves + 2 other legacy = 27
    Check(leaves.size() == 27, "modern legacyExtras flattens 8 openWith leaves (27 total)");
    IExplorerCommand* flat7z = FindModernLeaf(leaves, items, W("Open with type: 7z"));
    IExplorerCommand* flatStar = FindModernLeaf(leaves, items, W("Open with type: All (*)"));
    IExplorerCommand* flatAuto = FindModernLeaf(leaves, items, W("Open with type: Automatic"));
    IExplorerCommand* flatRar = FindModernLeaf(leaves, items, W("Open with type: rar (read-only)"));
    IExplorerCommand* shaFile = FindModernLeaf(leaves, items, W("SHA-256 → file.sha256"));
    IExplorerCommand* checksum = FindModernLeaf(leaves, items, W("Checksum: Test"));
    Check(flatAuto != nullptr && ModernState(flatAuto, items) == ECS_ENABLED, "modern flat automatic enabled");
    Check(flat7z != nullptr && ModernState(flat7z, items) == ECS_ENABLED, "modern flat 7z enabled");
    Check(flatRar != nullptr && ModernState(flatRar, items) == ECS_ENABLED, "modern flat rar enabled");
    Check(flatStar != nullptr && ModernState(flatStar, items) == ECS_DISABLED, "modern flat unverified * disabled (present)");
    Check(FindModernLeaf(leaves, items, W("Open with type: Compound (#)")) != nullptr, "modern flat unverified # present");
    Check(FindModernLeaf(leaves, items, W("Open with type: Compound (with extension) (#:e)")) != nullptr, "modern flat unverified #:e present");
    Check(flatStar != nullptr && ModernFlags(flatStar) == ECF_DEFAULT, "modern flat non-first open type leaf no separator flag");
    if (flatAuto != nullptr) {
      Check(ModernFlags(flatAuto) == ECF_SEPARATORBEFORE, "modern legacy group separator-before on first openWith leaf");
    }
    Check(shaFile != nullptr && ModernState(shaFile, items) == ECS_ENABLED, "modern legacy sha256ToFile enabled for regular file");
    Check(checksum != nullptr && ModernState(checksum, items) == ECS_ENABLED, "modern legacy checksum enabled");
    // disabled unverified tooltip has reason; enabled has none
    if (flatStar != nullptr) {
      LPWSTR tip = nullptr;
      const HRESULT th = flatStar->GetToolTip(items, &tip);
      Check(SUCCEEDED(th) && tip != nullptr && std::wstring(tip) == DisabledOpenTypeReason(Language::En), "modern disabled open type tooltip reason");
      if (tip != nullptr) CoTaskMemFree(tip);
    }
    if (flat7z != nullptr) {
      LPWSTR tip = nullptr;
      flat7z->GetToolTip(items, &tip);
      Check(tip == nullptr, "modern enabled open type has no disabled tooltip");
    }
    // invoking unverified flat leaf refused, no launch
    if (flatStar != nullptr) {
      api.clearLaunch();
      api.clearError();
      const HRESULT ih = flatStar->Invoke(items, nullptr);
      Check(FAILED(ih), "modern unverified open type invoke refused");
      Check(api.LastLaunchCmd().empty(), "modern unverified open type does not launch");
      Check(!api.LastError().empty(), "modern unverified open type shows error");
    }
    // invoking verified flat leaf carries params.openType
    if (flatRar != nullptr) {
      api.clearLaunch();
      api.clearError();
      const HRESULT ih = flatRar->Invoke(items, nullptr);
      Check(ih == S_OK, "modern verified open type invoke succeeds");
      const std::string token = ExtractTokenFromLaunchCommandLine(api.LastLaunchCmd());
      std::string payload;
      Base64UrlDecode(token, &payload);
      JsonValue obj;
      ParseJsonStrict(payload, &obj);
      CheckS(JsonFieldString(obj, "command"), "archive.openWith", "modern flat openWith command id");
      CheckS(JsonFieldString(obj, "surface"), "win11.modern", "modern flat openWith surface");
      bool rarOk = false;
      for (const auto& kv : obj.object) {
        if (kv.first == "params" && kv.second.type == JsonValue::Type::Object) {
          for (const auto& p : kv.second.object) {
            if (p.first == "openType") rarOk = p.second.scalar == "rar";
          }
        }
      }
      Check(rarOk, "modern flat openWith params.openType=rar");
    }
    // zh titles
    api.SetPolicy(PolicyJson("zh-Hans", true, AllIds()));
    auto zhLeaves = EnumerateModern(root);
    FakeShellItemArray* zhItems = new FakeShellItemArray({archive1});
    Check(FindModernLeaf(zhLeaves, zhItems, W("按类型打开：7z")) != nullptr, "modern zh flattened openWith label with fullwidth colon");
    ReleaseAll(zhLeaves);
    zhItems->Release();
    ReleaseAll(leaves);
    items->Release();
  }

  // ---- invalid / missing policy: root hidden, empty enumeration ----
  {
    const std::vector<std::string> invalids = {"", "{}", PolicyJson("en", false, {"archive.openWith"}), PolicyJson("en", false, nonLegacy, "sha256:0000")};
    for (const std::string& bad : invalids) {
      api.SetPolicy(bad);
      FakeShellItemArray* items = new FakeShellItemArray({archive1});
      Check(ModernState(root, items) == ECS_HIDDEN, "modern invalid policy root hidden");
      auto leaves = EnumerateModern(root);
      Check(leaves.empty(), "modern invalid policy empty enumeration");
      ReleaseAll(leaves);
      items->Release();
    }
    api.ClearPolicy();
    FakeShellItemArray* items = new FakeShellItemArray({archive1});
    Check(ModernState(root, items) == ECS_HIDDEN, "modern missing policy root hidden");
    items->Release();
  }

  // ---- selection predicate filtering in GetState; title fallback with null items ----
  {
    api.SetPolicy(PolicyJson("en", false, nonLegacy));
    FakeShellItemArray* text = new FakeShellItemArray({g_tempDir + L"\\note.txt"});
    auto leaves = EnumerateModern(root);
    IExplorerCommand* extract = FindModernLeaf(leaves, text, W("Extract files…"));
    Check(extract != nullptr && ModernState(extract, text) == ECS_HIDDEN, "modern extract hidden for non-archive");
    IExplorerCommand* open = FindModernLeaf(leaves, text, W("Open archive…"));
    Check(open != nullptr && ModernState(open, text) == ECS_ENABLED, "modern open enabled for non-archive");
    // GetState with null items is hidden (fail closed)
    Check(ModernState(open, nullptr) == ECS_HIDDEN, "modern GetState with null selection hidden");
    // extract.to is filtered out by GetState for non-archive selection; its
    // title falls back to the generated fallback replacement.
    IExplorerCommand* to = FindModernLeaf(leaves, text, W("Extract to “multiple archives”"));
    Check(to != nullptr && ModernState(to, text) == ECS_HIDDEN, "modern extract.to hidden for non-archive text selection");
    ReleaseAll(leaves);
    text->Release();
  }

  // ---- fresh policy per leaf: no permission state cached at enumeration ----
  {
    api.setLaunchCapture(1);
    api.setErrorCapture(1);
    api.SetPolicy(PolicyJson("en", false, nonLegacy));
    FakeShellItemArray* archiveItems = new FakeShellItemArray({archive1});
    auto cached = EnumerateModern(root);
    Check(cached.size() == 17, "fresh policy: baseline 17 cached leaves");
    IExplorerCommand* cachedSmart = FindModernLeaf(cached, archiveItems, W("Extract Here (Smart)"));
    IExplorerCommand* cachedOpen = FindModernLeaf(cached, archiveItems, W("Open archive…"));
    Check(cachedSmart != nullptr && cachedOpen != nullptr, "fresh policy: cached leaves found");
    if (cachedSmart != nullptr) {
      Check(ModernState(cachedSmart, archiveItems) == ECS_ENABLED, "fresh policy: baseline cached leaf enabled");
    }
    // Clearing the policy must hide every already-enumerated leaf and refuse Invoke.
    api.ClearPolicy();
    int hiddenAfterClear = 0;
    int launchedAfterClear = 0;
    int refusedAfterClear = 0;
    for (IExplorerCommand* leaf : cached) {
      if (ModernState(leaf, archiveItems) == ECS_HIDDEN) ++hiddenAfterClear;
      api.clearLaunch();
      api.clearError();
      const HRESULT ih = leaf->Invoke(archiveItems, nullptr);
      if (FAILED(ih)) ++refusedAfterClear;
      if (ih == S_OK || !api.LastLaunchCmd().empty()) ++launchedAfterClear;
    }
    Check(hiddenAfterClear == 17, "fresh policy: cleared policy hides every cached modern leaf");
    Check(launchedAfterClear == 0, "fresh policy: cleared policy cached-leaf Invoke never launches");
    Check(refusedAfterClear == 17, "fresh policy: cleared policy cached-leaf Invoke refuses every leaf");
    Check(!api.LastError().empty(), "fresh policy: refusal shows an error");
    // Corrupt / wrong-version / trailing-garbage / unsupported-language policies.
    const std::vector<std::string> badPolicies = {
        "",
        "{",
        "{}",
        PolicyJson("en", false, nonLegacy, "sha256:0000000000000000000000000000000000000000000000000000000000000000"),
        PolicyJson("fr", false, nonLegacy),
        PolicyJson("en", false, nonLegacy) + "x",
    };
    if (cachedSmart != nullptr) {
      for (const std::string& bad : badPolicies) {
        api.SetPolicy(bad);
        Check(ModernState(cachedSmart, archiveItems) == ECS_HIDDEN, "fresh policy: invalid/current-mismatch policy hides cached leaf");
        api.clearLaunch();
        api.clearError();
        Check(FAILED(cachedSmart->Invoke(archiveItems, nullptr)) && api.LastLaunchCmd().empty() && !api.LastError().empty(), "fresh policy: invalid policy Invoke refused no launch");
      }
    }
    // Revoked ID versus still-listed ID under a new valid policy.
    api.SetPolicy(PolicyJson("en", false, {"archive.open"}));
    if (cachedOpen != nullptr) {
      Check(ModernState(cachedOpen, archiveItems) == ECS_ENABLED, "fresh policy: still-listed cached leaf enabled");
    }
    if (cachedSmart != nullptr) {
      Check(ModernState(cachedSmart, archiveItems) == ECS_HIDDEN, "fresh policy: revoked ID hides cached leaf");
      api.clearLaunch();
      api.clearError();
      Check(FAILED(cachedSmart->Invoke(archiveItems, nullptr)) && api.LastLaunchCmd().empty() && !api.LastError().empty(), "fresh policy: revoked ID cached-leaf Invoke refused no launch");
    }
    if (cachedOpen != nullptr) {
      api.clearLaunch();
      api.clearError();
      const HRESULT ih = cachedOpen->Invoke(archiveItems, nullptr);
      Check(ih == S_OK && !api.LastLaunchCmd().empty(), "fresh policy: still-listed cached leaf invokes");
      const std::string token = ExtractTokenFromLaunchCommandLine(api.LastLaunchCmd());
      std::string payload;
      Base64UrlDecode(token, &payload);
      JsonValue obj;
      Check(ParseJsonStrict(payload, &obj) && JsonFieldString(obj, "command") == "archive.open", "fresh policy: still-listed layer token command current");
    }
    // Language change is reflected by the cached leaf's GetTitle.
    api.SetPolicy(PolicyJson("zh-Hans", false, nonLegacy));
    if (cachedOpen != nullptr) {
      bool ok = false;
      CheckW(ModernTitle(cachedOpen, archiveItems, &ok), W("打开归档…"), "fresh policy: cached leaf title uses current language");
      Check(ok, "fresh policy: current-language title ok");
    }
    // Current selection is re-evaluated on the cached leaf.
    api.SetPolicy(PolicyJson("en", false, nonLegacy));
    FakeShellItemArray* textItems = new FakeShellItemArray({g_tempDir + L"\\note.txt"});
    if (cachedSmart != nullptr) {
      Check(ModernState(cachedSmart, textItems) == ECS_HIDDEN, "fresh policy: cached archive leaf hidden for current non-archive selection");
      api.clearLaunch();
      api.clearError();
      Check(FAILED(cachedSmart->Invoke(textItems, nullptr)) && api.LastLaunchCmd().empty() && !api.LastError().empty(), "fresh policy: selection mismatch Invoke refused no launch");
    }
    textItems->Release();
    archiveItems->Release();
    ReleaseAll(cached);
  }
  {
    // Legacy extras enabled at enumeration; then downgrade legacyExtras without
    // re-enumerating. Cached openWith/legacy leaves must hide/refuse.
    api.setLaunchCapture(1);
    api.setErrorCapture(1);
    api.SetPolicy(PolicyJson("en", true, AllIds()));
    FakeShellItemArray* archiveItems = new FakeShellItemArray({archive1});
    auto cached = EnumerateModern(root);
    Check(cached.size() == 27, "fresh policy: legacy baseline 27 cached leaves");
    IExplorerCommand* autoLeaf = FindModernLeaf(cached, archiveItems, W("Open with type: Automatic"));
    IExplorerCommand* sevenZip = FindModernLeaf(cached, archiveItems, W("Open with type: 7z"));
    IExplorerCommand* star = FindModernLeaf(cached, archiveItems, W("Open with type: All (*)"));
    IExplorerCommand* shaFile = FindModernLeaf(cached, archiveItems, W("SHA-256 → file.sha256"));
    IExplorerCommand* checksum = FindModernLeaf(cached, archiveItems, W("Checksum: Test"));
    Check(autoLeaf != nullptr && ModernState(autoLeaf, archiveItems) == ECS_ENABLED, "fresh policy: verified open type leaf enabled");
    Check(sevenZip != nullptr && ModernState(sevenZip, archiveItems) == ECS_ENABLED, "fresh policy: 7z open type leaf enabled");
    Check(star != nullptr && ModernState(star, archiveItems) == ECS_DISABLED, "fresh policy: unverified open type leaf disabled");
    Check(shaFile != nullptr && ModernState(shaFile, archiveItems) == ECS_ENABLED, "fresh policy: legacy sha256ToFile leaf enabled");
    if (sevenZip != nullptr) {
      api.clearLaunch();
      api.clearError();
      Check(sevenZip->Invoke(archiveItems, nullptr) == S_OK && !api.LastLaunchCmd().empty(), "fresh policy: verified open type cached leaf invokes");
    }
    if (star != nullptr) {
      api.clearLaunch();
      api.clearError();
      Check(FAILED(star->Invoke(archiveItems, nullptr)) && api.LastLaunchCmd().empty(), "fresh policy: unverified open type cached leaf never launches");
    }
    // Non-legacy policy: all legacy-only cached leaves hidden and refused.
    api.SetPolicy(PolicyJson("en", false, nonLegacy));
    IExplorerCommand* legacyLeaves[] = {autoLeaf, sevenZip, star, shaFile, checksum};
    for (IExplorerCommand* leaf : legacyLeaves) {
      if (leaf == nullptr) {
        Check(false, "fresh policy: legacy leaf present for downgrade");
        continue;
      }
      Check(ModernState(leaf, archiveItems) == ECS_HIDDEN, "fresh policy: legacy cached leaf hidden after legacyExtras=false policy");
      api.clearLaunch();
      api.clearError();
      Check(FAILED(leaf->Invoke(archiveItems, nullptr)) && api.LastLaunchCmd().empty() && !api.LastError().empty(), "fresh policy: legacy cached leaf Invoke refused after legacyExtras=false no launch");
    }
    // An invalid legacy-only-without-legacyExtras policy hides/refuses too.
    api.SetPolicy(PolicyJson("en", false, {"archive.openWith"}));
    if (sevenZip != nullptr) {
      Check(ModernState(sevenZip, archiveItems) == ECS_HIDDEN, "fresh policy: invalid legacy policy hides cached openWith leaf");
      api.clearLaunch();
      api.clearError();
      Check(FAILED(sevenZip->Invoke(archiveItems, nullptr)) && api.LastLaunchCmd().empty(), "fresh policy: invalid legacy policy refuses cached openWith Invoke");
    }
    // Re-enabled with legacyExtras=true in the current policy (same cached leaf).
    api.SetPolicy(PolicyJson("en", true, {"archive.openWith"}));
    if (sevenZip != nullptr) {
      Check(ModernState(sevenZip, archiveItems) == ECS_ENABLED, "fresh policy: cached openWith leaf re-enabled by current legacy policy");
      FakeShellItemArray* multiItems = new FakeShellItemArray({archive1, archive2});
      Check(ModernState(sevenZip, multiItems) == ECS_HIDDEN, "fresh policy: openWith cached leaf hidden for current multiple-archive selection");
      api.clearLaunch();
      api.clearError();
      Check(FAILED(sevenZip->Invoke(multiItems, nullptr)) && api.LastLaunchCmd().empty() && !api.LastError().empty(), "fresh policy: openWith selection mismatch refused no launch");
      multiItems->Release();
    }
    archiveItems->Release();
    ReleaseAll(cached);
    api.setLaunchCapture(0);
    api.setErrorCapture(0);
  }

  root->Release();
}

static void TestUnload(const DllApi& api) {
  // All objects/factories created by the COM tests must be released here.
  if (api.canUnloadNow == nullptr) return;
  // Allow a few immediate-retry iterations in case a transient reference is
  // being released by a different thread (this harness is single-threaded).
  HRESULT hr = S_FALSE;
  for (int i = 0; i < 10; ++i) {
    hr = api.canUnloadNow();
    if (hr == S_OK) break;
  }
  Check(hr == S_OK, "DllCanUnloadNow returns S_OK after all objects released");
}

int main(int argc, char** argv) {
  (void)argc;
  (void)argv;
  CoInitializeEx(nullptr, COINIT_APARTMENTTHREADED);

  // Temp directory and fixtures.
  wchar_t tempPath[MAX_PATH];
  if (GetTempPathW(MAX_PATH, tempPath) == 0) {
    std::printf("FATAL: GetTempPathW failed\n");
    return 2;
  }
  g_tempDir = std::wstring(tempPath) + L"mygozip-shell-test-" + std::to_wstring(GetCurrentProcessId()) + L"-" + std::to_wstring(GetTickCount());
  if (!CreateDirectoryW(g_tempDir.c_str(), nullptr)) {
    std::printf("FATAL: cannot create temp dir %s\n", U8(g_tempDir).c_str());
    return 2;
  }
  g_createdDirs.push_back(g_tempDir);
  CreateFileAt(g_tempDir + L"\\report.tar.gz");
  CreateFileAt(g_tempDir + L"\\other.7z");
  CreateFileAt(g_tempDir + L"\\note.txt");
  CreateFileAt(g_tempDir + L"\\UPPER.ZIP");
  CreateDirAt(g_tempDir + L"\\folder");
  CreateDirAt(g_tempDir + L"\\fake.zip");

  TestPolicy();
  TestJsonParser();
  TestSelectionAndMenu();
  TestToken();

  // Locate MyGoZipShellTest.dll next to this executable.
  wchar_t exePath[32768];
  const DWORD exeLen = GetModuleFileNameW(nullptr, exePath, 32767);
  std::wstring dllPath;
  if (exeLen > 0) {
    std::wstring exe(exePath, exeLen);
    const std::size_t pos = exe.find_last_of(L"\\/");
    if (pos != std::wstring::npos) {
      dllPath = exe.substr(0, pos + 1) + L"MyGoZipShellTest.dll";
    }
  }
  DllApi api;
  const bool loaded = !dllPath.empty() && LoadApi(dllPath, &api);
  Check(loaded, "test DLL loaded with all exports");
  if (loaded) {
    // DllCanUnloadNow should be S_FALSE while a factory/object is held.
    IClassFactory* held = MakeFactory(api, kLegacyContextMenuClsidGuid);
    Check(held != nullptr, "held class factory");
    if (held != nullptr) {
      Check(api.canUnloadNow() == S_FALSE, "DllCanUnloadNow S_FALSE while factory held");
      held->Release();
      HRESULT hr = S_FALSE;
      for (int i = 0; i < 10 && hr != S_OK; ++i) hr = api.canUnloadNow();
      Check(hr == S_OK, "DllCanUnloadNow S_OK after factory released");
    }
    TestLegacyCom(api, dllPath);
    TestModernCom(api, dllPath);
    TestUnload(api);
    FreeLibrary(api.module);
  }

  CleanupTemp();
  CoUninitialize();
  std::printf("checks=%d failures=%d\n", g_checks, g_failures);
  if (g_failures != 0) {
    std::printf("RESULT: FAIL\n");
    return 1;
  }
  std::printf("RESULT: PASS\n");
  return 0;
}
