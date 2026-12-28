#include "policy.h"

#include <windows.h>

#include <cstdint>
#include <cstring>

#include "json_strict.h"
#include "text.h"
#include "test_hooks.h"

namespace mygozip {
namespace shell {

namespace {

constexpr wchar_t kPolicyKeyPath[] = L"Software\\MyGoZip\\Integration";
constexpr wchar_t kPolicyValueName[] = L"Policy";
// A 4096-byte UTF-8 policy has at most 4096 UTF-16 code units (an ASCII byte
// is one unit; non-ASCII code points use at least two UTF-8 bytes per unit).
// Add the terminator and convert to bytes. Raw data above this bound is
// rejected before allocating the buffer.
constexpr std::size_t kMaxPolicyWideChars = static_cast<std::size_t>(kMaxPolicyBytes) + 1;
constexpr std::size_t kMaxPolicyRawBytes = kMaxPolicyWideChars * sizeof(wchar_t);

bool HasControlCodePoint(const std::string& s) {
  const unsigned char* p = reinterpret_cast<const unsigned char*>(s.data());
  const std::size_t n = s.size();
  std::size_t i = 0;
  while (i < n) {
    std::uint32_t cp = 0;
    const unsigned char c = p[i];
    if (c < 0x80) {
      cp = c;
      i += 1;
    } else if ((c & 0xE0) == 0xC0) {
      if (i + 1 >= n) return true;
      cp = ((c & 0x1F) << 6) | (p[i + 1] & 0x3F);
      i += 2;
    } else if ((c & 0xF0) == 0xE0) {
      if (i + 2 >= n) return true;
      cp = ((c & 0x0F) << 12) | ((p[i + 1] & 0x3F) << 6) | (p[i + 2] & 0x3F);
      i += 3;
    } else if ((c & 0xF8) == 0xF0) {
      if (i + 3 >= n) return true;
      cp = ((c & 0x07) << 18) | ((p[i + 1] & 0x3F) << 12) | ((p[i + 2] & 0x3F) << 6) | (p[i + 3] & 0x3F);
      i += 4;
    } else {
      return true;
    }
    if (cp < 0x20 || (cp >= 0x7F && cp <= 0x9F)) return true;
  }
  return false;
}

// Mirrors Go validIdentifier: non-empty, bounded bytes, valid UTF-8, no NUL or
// control code points.
bool ValidIdentifier(const std::string& s, std::size_t maxBytes) {
  if (s.empty() || s.size() > maxBytes) return false;
  if (!IsValidUtf8(s)) return false;
  return !HasControlCodePoint(s);
}

const JsonValue* FindField(const JsonValue& object, const char* key) {
  for (const auto& kv : object.object) {
    if (kv.first == key) return &kv.second;
  }
  return nullptr;
}

void SetPolicyError(PolicyError* error, PolicyError value) {
  if (error != nullptr) *error = value;
}

enum class RawPolicyStatus { Ok, Missing, UnsupportedType, TooLarge, Error };

RawPolicyStatus ReadPolicyRegistryUtf16(std::wstring* text) {
  text->clear();
  HKEY key = nullptr;
  LONG rc = RegOpenKeyExW(HKEY_CURRENT_USER, kPolicyKeyPath, 0, KEY_QUERY_VALUE, &key);
  if (rc == ERROR_FILE_NOT_FOUND) return RawPolicyStatus::Missing;
  if (rc != ERROR_SUCCESS) return RawPolicyStatus::Error;

  DWORD type = 0;
  DWORD bytes = 0;
  rc = RegQueryValueExW(key, kPolicyValueName, nullptr, &type, nullptr, &bytes);
  if (rc == ERROR_FILE_NOT_FOUND) {
    RegCloseKey(key);
    return RawPolicyStatus::Missing;
  }
  if (rc != ERROR_SUCCESS) {
    RegCloseKey(key);
    return RawPolicyStatus::Error;
  }
  if (type != REG_SZ) {
    RegCloseKey(key);
    return RawPolicyStatus::UnsupportedType;
  }
  if (bytes > kMaxPolicyRawBytes) {
    RegCloseKey(key);
    return RawPolicyStatus::TooLarge;
  }
  if (bytes == 0 || (bytes % sizeof(wchar_t)) != 0) {
    RegCloseKey(key);
    return RawPolicyStatus::Error;
  }
  std::vector<wchar_t> buffer(bytes / sizeof(wchar_t) + 1, L'\0');
  DWORD actual = bytes;
  rc = RegQueryValueExW(key, kPolicyValueName, nullptr, &type, reinterpret_cast<LPBYTE>(buffer.data()), &actual);
  RegCloseKey(key);
  if (rc == ERROR_MORE_DATA) return RawPolicyStatus::TooLarge;
  if (rc != ERROR_SUCCESS) return RawPolicyStatus::Error;
  if (type != REG_SZ || actual != bytes || actual == 0 || (actual % sizeof(wchar_t)) != 0) return RawPolicyStatus::Error;
  const std::size_t units = actual / sizeof(wchar_t);
  if (buffer[units - 1] != L'\0') return RawPolicyStatus::Error;
  for (std::size_t i = 0; i + 1 < units; ++i) {
    if (buffer[i] == L'\0') return RawPolicyStatus::Error;  // embedded NUL
  }
  text->assign(buffer.data(), units - 1);
  return RawPolicyStatus::Ok;
}

}  // namespace

const char* PolicyErrorName(PolicyError error) {
  switch (error) {
    case PolicyError::None: return "none";
    case PolicyError::TooLarge: return "tooLarge";
    case PolicyError::InvalidUtf8: return "invalidUtf8";
    case PolicyError::MalformedJson: return "malformedJson";
    case PolicyError::InvalidSchema: return "invalidSchema";
    case PolicyError::InvalidVersion: return "invalidVersion";
    case PolicyError::InvalidManifestVersion: return "invalidManifestVersion";
    case PolicyError::ManifestMismatch: return "manifestMismatch";
    case PolicyError::InvalidLanguage: return "invalidLanguage";
    case PolicyError::InvalidCommandList: return "invalidCommandList";
    case PolicyError::UnknownCommand: return "unknownCommand";
    case PolicyError::DuplicateCommand: return "duplicateCommand";
    case PolicyError::LegacyNotEnabled: return "legacyNotEnabled";
  }
  return "unknown";
}

bool ParsePolicyUtf8(const std::string& json, Policy* out, PolicyError* error) {
  SetPolicyError(error, PolicyError::None);
  if (out == nullptr) return false;
  if (json.size() > static_cast<std::size_t>(kMaxPolicyBytes)) {
    SetPolicyError(error, PolicyError::TooLarge);
    return false;
  }
  if (!IsValidUtf8(json)) {
    SetPolicyError(error, PolicyError::InvalidUtf8);
    return false;
  }
  JsonValue root;
  if (!ParseJsonStrict(json, &root) || root.type != JsonValue::Type::Object) {
    SetPolicyError(error, PolicyError::MalformedJson);
    return false;
  }

  static const char* const kAllowed[] = {"v", "manifestVersion", "language", "legacyExtras", "commandIDs"};
  for (const auto& kv : root.object) {
    bool known = false;
    for (const char* key : kAllowed) {
      if (kv.first == key) {
        known = true;
        break;
      }
    }
    if (!known) {
      SetPolicyError(error, PolicyError::InvalidSchema);
      return false;
    }
  }
  const JsonValue* v = FindField(root, "v");
  const JsonValue* manifest = FindField(root, "manifestVersion");
  const JsonValue* language = FindField(root, "language");
  const JsonValue* legacy = FindField(root, "legacyExtras");
  const JsonValue* commands = FindField(root, "commandIDs");
  if (v == nullptr || manifest == nullptr || language == nullptr || legacy == nullptr || commands == nullptr) {
    SetPolicyError(error, PolicyError::InvalidSchema);
    return false;
  }
  if (v->type != JsonValue::Type::Number || v->scalar != "1") {
    SetPolicyError(error, PolicyError::InvalidVersion);
    return false;
  }
  if (manifest->type != JsonValue::Type::String) {
    SetPolicyError(error, PolicyError::InvalidManifestVersion);
    return false;
  }
  if (!ValidIdentifier(manifest->scalar, 256)) {
    SetPolicyError(error, PolicyError::InvalidManifestVersion);
    return false;
  }
  if (manifest->scalar != kManifestVersion) {
    SetPolicyError(error, PolicyError::ManifestMismatch);
    return false;
  }
  if (language->type != JsonValue::Type::String) {
    SetPolicyError(error, PolicyError::InvalidLanguage);
    return false;
  }
  Language parsedLanguage;
  if (language->scalar == "en") {
    parsedLanguage = Language::En;
  } else if (language->scalar == "zh-Hans") {
    parsedLanguage = Language::ZhHans;
  } else {
    SetPolicyError(error, PolicyError::InvalidLanguage);
    return false;
  }
  if (legacy->type != JsonValue::Type::Bool) {
    SetPolicyError(error, PolicyError::InvalidSchema);
    return false;
  }
  const bool legacyExtras = legacy->boolean;
  if (commands->type != JsonValue::Type::Array) {
    SetPolicyError(error, PolicyError::InvalidCommandList);
    return false;
  }
  if (commands->array.empty() || commands->array.size() > kCommandCount) {
    SetPolicyError(error, PolicyError::InvalidCommandList);
    return false;
  }

  Policy result;
  result.language = parsedLanguage;
  result.legacyExtras = legacyExtras;
  result.enabled.assign(kCommandCount, 0);
  for (const JsonValue& item : commands->array) {
    if (item.type != JsonValue::Type::String || !ValidIdentifier(item.scalar, 64)) {
      SetPolicyError(error, PolicyError::InvalidCommandList);
      return false;
    }
    const std::size_t index = CommandIndexById(item.scalar.c_str());
    if (index >= kCommandCount) {
      SetPolicyError(error, PolicyError::UnknownCommand);
      return false;
    }
    if (result.enabled[index] != 0) {
      SetPolicyError(error, PolicyError::DuplicateCommand);
      return false;
    }
    if (kCommands[index].legacy_only && !legacyExtras) {
      SetPolicyError(error, PolicyError::LegacyNotEnabled);
      return false;
    }
    result.enabled[index] = 1;
  }
  *out = std::move(result);
  return true;
}

bool DecodePolicyValue(const wchar_t* text, std::size_t length, Policy* out, PolicyError* error) {
  if (text == nullptr) {
    SetPolicyError(error, PolicyError::MalformedJson);
    return false;
  }
  std::string utf8;
  if (!WideToUtf8(text, length, &utf8)) {
    SetPolicyError(error, PolicyError::InvalidUtf8);
    return false;
  }
  return ParsePolicyUtf8(utf8, out, error);
}

bool LoadCurrentPolicy(Policy* out, PolicyError* error) {
#if defined(MYGOZIP_SHELL_TESTING)
  if (TestPolicyOverrideActive()) {
    const std::wstring& text = TestPolicyOverrideText();
    return DecodePolicyValue(text.data(), text.size(), out, error);
  }
#endif
  std::wstring raw;
  switch (ReadPolicyRegistryUtf16(&raw)) {
    case RawPolicyStatus::Ok:
      return DecodePolicyValue(raw.data(), raw.size(), out, error);
    case RawPolicyStatus::Missing:
      SetPolicyError(error, PolicyError::InvalidSchema);
      return false;
    case RawPolicyStatus::TooLarge:
      SetPolicyError(error, PolicyError::TooLarge);
      return false;
    case RawPolicyStatus::UnsupportedType:
      SetPolicyError(error, PolicyError::InvalidSchema);
      return false;
    case RawPolicyStatus::Error:
    default:
      SetPolicyError(error, PolicyError::InvalidSchema);
      return false;
  }
}

}  // namespace shell
}  // namespace mygozip
