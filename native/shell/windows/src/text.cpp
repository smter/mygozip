#include "text.h"

#include <windows.h>

#include <cstdio>
#include <vector>

namespace mygozip {
namespace shell {

namespace {

bool IsContinuation(unsigned char c) { return (c & 0xC0) == 0x80; }

}  // namespace

bool IsValidUtf8(const std::string& s) {
  const unsigned char* p = reinterpret_cast<const unsigned char*>(s.data());
  const std::size_t n = s.size();
  std::size_t i = 0;
  while (i < n) {
    const unsigned char c = p[i];
    if (c < 0x80) {
      ++i;
    } else if (c >= 0xC2 && c <= 0xDF) {
      if (i + 1 >= n || !IsContinuation(p[i + 1])) return false;
      i += 2;
    } else if (c == 0xE0) {
      if (i + 2 >= n || p[i + 1] < 0xA0 || p[i + 1] > 0xBF || !IsContinuation(p[i + 2])) return false;
      i += 3;
    } else if ((c >= 0xE1 && c <= 0xEC) || (c >= 0xEE && c <= 0xEF)) {
      if (i + 2 >= n || !IsContinuation(p[i + 1]) || !IsContinuation(p[i + 2])) return false;
      i += 3;
    } else if (c == 0xED) {
      if (i + 2 >= n || p[i + 1] < 0x80 || p[i + 1] > 0x9F || !IsContinuation(p[i + 2])) return false;
      i += 3;
    } else if (c == 0xF0) {
      if (i + 3 >= n || p[i + 1] < 0x90 || p[i + 1] > 0xBF || !IsContinuation(p[i + 2]) || !IsContinuation(p[i + 3])) return false;
      i += 4;
    } else if (c >= 0xF1 && c <= 0xF3) {
      if (i + 3 >= n || !IsContinuation(p[i + 1]) || !IsContinuation(p[i + 2]) || !IsContinuation(p[i + 3])) return false;
      i += 4;
    } else if (c == 0xF4) {
      if (i + 3 >= n || p[i + 1] < 0x80 || p[i + 1] > 0x8F || !IsContinuation(p[i + 2]) || !IsContinuation(p[i + 3])) return false;
      i += 4;
    } else {
      return false;
    }
  }
  return true;
}

bool WideToUtf8(const wchar_t* text, std::size_t length, std::string* out) {
  out->clear();
  if (length == 0) return true;
  if (length > static_cast<std::size_t>(INT_MAX)) return false;
  const int chars = static_cast<int>(length);
  const int needed = WideCharToMultiByte(CP_UTF8, WC_ERR_INVALID_CHARS, text, chars, nullptr, 0, nullptr, nullptr);
  if (needed <= 0) {
    if (GetLastError() == ERROR_NO_UNICODE_TRANSLATION) return false;
    return false;
  }
  std::string buffer(static_cast<std::size_t>(needed), '\0');
  const int written = WideCharToMultiByte(CP_UTF8, WC_ERR_INVALID_CHARS, text, chars, &buffer[0], needed, nullptr, nullptr);
  if (written != needed) return false;
  *out = buffer;
  return true;
}

bool WideToUtf8(const std::wstring& text, std::string* out) {
  return WideToUtf8(text.data(), text.size(), out);
}

bool Utf8ToWide(const std::string& text, std::wstring* out) {
  out->clear();
  if (text.empty()) return true;
  if (!IsValidUtf8(text)) return false;
  if (text.size() > static_cast<std::size_t>(INT_MAX)) return false;
  const int bytes = static_cast<int>(text.size());
  const int needed = MultiByteToWideChar(CP_UTF8, MB_ERR_INVALID_CHARS, text.data(), bytes, nullptr, 0);
  if (needed <= 0) return false;
  std::wstring buffer(static_cast<std::size_t>(needed), L'\0');
  const int written = MultiByteToWideChar(CP_UTF8, MB_ERR_INVALID_CHARS, text.data(), bytes, &buffer[0], needed);
  if (written != needed) return false;
  *out = buffer;
  return true;
}

std::string Base64UrlUnpadded(const std::string& bytes) {
  static const char kAlphabet[] = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_";
  std::string out;
  out.reserve(((bytes.size() + 2) / 3) * 4);
  std::size_t i = 0;
  while (i + 3 <= bytes.size()) {
    const unsigned int v = (static_cast<unsigned char>(bytes[i]) << 16) | (static_cast<unsigned char>(bytes[i + 1]) << 8) | static_cast<unsigned char>(bytes[i + 2]);
    out.push_back(kAlphabet[(v >> 18) & 0x3F]);
    out.push_back(kAlphabet[(v >> 12) & 0x3F]);
    out.push_back(kAlphabet[(v >> 6) & 0x3F]);
    out.push_back(kAlphabet[v & 0x3F]);
    i += 3;
  }
  const std::size_t rem = bytes.size() - i;
  if (rem == 1) {
    const unsigned int v = static_cast<unsigned char>(bytes[i]) << 16;
    out.push_back(kAlphabet[(v >> 18) & 0x3F]);
    out.push_back(kAlphabet[(v >> 12) & 0x3F]);
  } else if (rem == 2) {
    const unsigned int v = (static_cast<unsigned char>(bytes[i]) << 16) | (static_cast<unsigned char>(bytes[i + 1]) << 8);
    out.push_back(kAlphabet[(v >> 18) & 0x3F]);
    out.push_back(kAlphabet[(v >> 12) & 0x3F]);
    out.push_back(kAlphabet[(v >> 6) & 0x3F]);
  }
  return out;
}

void AppendJsonString(const std::string& utf8, std::string* out) {
  out->push_back('"');
  for (std::size_t i = 0; i < utf8.size(); ++i) {
    const unsigned char c = static_cast<unsigned char>(utf8[i]);
    switch (c) {
      case '"': out->append("\\\""); break;
      case '\\': out->append("\\\\"); break;
      case '\b': out->append("\\b"); break;
      case '\f': out->append("\\f"); break;
      case '\n': out->append("\\n"); break;
      case '\r': out->append("\\r"); break;
      case '\t': out->append("\\t"); break;
      default:
        if (c < 0x20) {
          char buf[7];
          std::snprintf(buf, sizeof(buf), "\\u%04x", static_cast<unsigned int>(c));
          out->append(buf);
        } else {
          out->push_back(static_cast<char>(c));
        }
    }
  }
  out->push_back('"');
}

bool EqualsIgnoreAsciiCase(const std::wstring& a, const std::wstring& b) {
  if (a.size() != b.size()) return false;
  for (std::size_t i = 0; i < a.size(); ++i) {
    wchar_t x = a[i];
    wchar_t y = b[i];
    if (x >= L'A' && x <= L'Z') x = static_cast<wchar_t>(x - L'A' + L'a');
    if (y >= L'A' && y <= L'Z') y = static_cast<wchar_t>(y - L'A' + L'a');
    if (x != y) return false;
  }
  return true;
}

bool EqualsIgnoreAsciiCase(const std::string& a, const std::string& b) {
  if (a.size() != b.size()) return false;
  for (std::size_t i = 0; i < a.size(); ++i) {
    unsigned char x = static_cast<unsigned char>(a[i]);
    unsigned char y = static_cast<unsigned char>(b[i]);
    if (x >= 'A' && x <= 'Z') x = static_cast<unsigned char>(x - 'A' + 'a');
    if (y >= 'A' && y <= 'Z') y = static_cast<unsigned char>(y - 'A' + 'a');
    if (x != y) return false;
  }
  return true;
}

void LowerAscii(std::wstring* s) {
  for (wchar_t& c : *s) {
    if (c >= L'A' && c <= L'Z') c = static_cast<wchar_t>(c - L'A' + L'a');
  }
}

}  // namespace shell
}  // namespace mygozip
