// Minimal strict JSON reader for the shared shell policy.
//
// Strictness mirrors the Go reference parser (internal/integration/policy.go
// plus rejectDuplicateKeys): valid UTF-8, one top-level value, no trailing
// non-whitespace, no duplicate object keys, no nulls accepted by the policy
// schema, no BOM, no comments, no unquoted special values beyond the three
// JSON literals. Depth is bounded because the policy is at most 4096 bytes.
#pragma once

#include <string>
#include <utility>
#include <vector>

namespace mygozip {
namespace shell {

struct JsonValue {
  enum class Type { Null, Bool, Number, String, Array, Object };
  Type type = Type::Null;
  bool boolean = false;
  std::string scalar;  // decoded string, or the raw token for a number
  std::vector<JsonValue> array;
  std::vector<std::pair<std::string, JsonValue>> object;
};

// Parses exactly one JSON value and optional surrounding JSON whitespace.
// Returns false on any syntax error, duplicate key, invalid UTF-8, or depth
// beyond the fixed limit. Never throws.
bool ParseJsonStrict(const std::string& input, JsonValue* out);

}  // namespace shell
}  // namespace mygozip
