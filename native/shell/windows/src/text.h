#pragma once

#include <cstddef>
#include <string>

namespace mygozip {
namespace shell {

// Converts UTF-16 (wchar_t on Windows) to UTF-8. Returns false for invalid
// surrogate pairs or when the input cannot be converted.
bool WideToUtf8(const wchar_t* text, std::size_t length, std::string* out);
bool WideToUtf8(const std::wstring& text, std::string* out);

// Converts UTF-8 to UTF-16. Returns false for invalid UTF-8.
bool Utf8ToWide(const std::string& text, std::wstring* out);

// Unpadded base64url (RFC 4648 section 5) over arbitrary bytes.
std::string Base64UrlUnpadded(const std::string& bytes);

// Appends a compact JSON string literal (including quotes) for valid UTF-8
// input. Escapes quote, backslash and C0 control characters; leaves other
// UTF-8 bytes untouched.
void AppendJsonString(const std::string& utf8, std::string* out);

// Returns true when s is valid UTF-8.
bool IsValidUtf8(const std::string& s);

// ASCII-only case-insensitive equality (used for extensions and file names).
bool EqualsIgnoreAsciiCase(const std::wstring& a, const std::wstring& b);
bool EqualsIgnoreAsciiCase(const std::string& a, const std::string& b);

// ASCII lowercases a wide string in place.
void LowerAscii(std::wstring* s);

}  // namespace shell
}  // namespace mygozip
