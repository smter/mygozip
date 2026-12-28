// Strict reader/validator for the non-sensitive shared shell policy.
//
// Contract (tmp/system-integration-core/CONTRACT.md, section B): one UTF-8 JSON
// object of at most kMaxPolicyBytes bytes with exactly the fields v,
// manifestVersion, language, legacyExtras, commandIDs. Unknown/duplicate keys,
// wrong types, nulls, missing fields, invalid language, empty/duplicate or
// unknown command IDs, legacy-only IDs without legacyExtras, and a
// manifestVersion that differs from the compiled table all make the menu fail
// closed (no menu is shown at all). Native code never writes the policy.
#pragma once

#include <cstddef>
#include <string>
#include <vector>

#include "table_access.h"

namespace mygozip {
namespace shell {

enum class Language { En = 0, ZhHans = 1 };

struct Policy {
  Language language = Language::En;
  bool legacyExtras = false;
  // Membership per compiled command index. Order comes from the generated
  // table (group/order), not from the policy array order.
  std::vector<unsigned char> enabled;

  bool Has(std::size_t commandIndex) const {
    return commandIndex < enabled.size() && enabled[commandIndex] != 0;
  }
};

enum class PolicyError {
  None = 0,
  TooLarge,
  InvalidUtf8,
  MalformedJson,
  InvalidSchema,
  InvalidVersion,
  InvalidManifestVersion,
  ManifestMismatch,
  InvalidLanguage,
  InvalidCommandList,
  UnknownCommand,
  DuplicateCommand,
  LegacyNotEnabled,
};

// Validates and parses one policy document. Bound is checked before parsing.
bool ParsePolicyUtf8(const std::string& json, Policy* out, PolicyError* error = nullptr);

// Converts the UTF-16 REG_SZ text (length excludes the terminator) to UTF-8,
// enforces the 4096-byte budget, then parses it. Exposed for tests.
bool DecodePolicyValue(const wchar_t* text, std::size_t length, Policy* out, PolicyError* error = nullptr);

// Reads HKCU\Software\MyGoZip\Integration\Policy (REG_SZ) with a raw byte
// bound before allocation, then validates it. Read-only; never writes.
bool LoadCurrentPolicy(Policy* out, PolicyError* error = nullptr);

const char* PolicyErrorName(PolicyError error);

}  // namespace shell
}  // namespace mygozip
