// Windows Shell Bridge token emission and direct app launch.
//
// The token is the versioned shellbridge request (tmp/system-integration-core/
// CONTRACT.md section A): compact UTF-8 JSON -> unpadded base64url, at most
// kMaxTokenASCII characters and kMaxPayloadBytes decoded bytes. Only
// archive.openWith carries params.openType (an openTypes value from the
// generated table; unverified values are refused). cwd is never inferred or
// synthesized. The app is launched directly with CreateProcessW and the
// single opaque argument --mygozip-shell=<token>; no shell, batch, or
// PowerShell is involved. The token is a request, not an authorization.
#pragma once

#include <windows.h>

#include <cstddef>
#include <string>
#include <vector>

#include "policy.h"
#include "table_access.h"

namespace mygozip {
namespace shell {

enum class BridgeError {
  None = 0,
  InvalidSurface,
  UnknownCommand,
  InvalidParams,
  NoPaths,
  TooManyPaths,
  PathTooLong,
  PathsTooLarge,
  InvalidPath,
  PayloadTooLarge,
  TokenTooLarge,
  LaunchFailed,
};

struct TokenRequest {
  std::wstring surface;          // "win10.legacy" or "win11.modern"
  std::wstring commandId;        // generated table command ID
  std::vector<std::wstring> paths;
  bool hasOpenTypeParam = false; // true only for archive.openWith
  std::wstring openType;         // validated against kOpenTypes ("" allowed)
};

// Builds the opaque token. Enforces token/payload/path limits before emitting;
// never truncates or drops paths silently.
bool BuildShellToken(const TokenRequest& request, std::string* outToken, BridgeError* error = nullptr);

// Quotes the executable path and appends the single token argument.
bool BuildLaunchCommandLine(const std::wstring& exePath, const std::string& token, std::wstring* outCommandLine);

// Derives <install>\MyGoZip.exe from <install>\shell\MyGoZipShell.dll.
bool DeriveExePath(const std::wstring& dllPath, std::wstring* outExePath);

// Launches the app directly (no shell). In a test build with launch capture
// enabled, records the exact executable and command line instead.
bool LaunchApp(const std::wstring& exePath, const std::string& token, BridgeError* error = nullptr, DWORD* win32Error = nullptr);

// Localized user-facing error text for a bridge failure.
std::wstring BridgeErrorMessage(BridgeError error, Language language, DWORD win32Error = 0);
void ShowBridgeError(HWND owner, Language language, BridgeError error, DWORD win32Error = 0);

}  // namespace shell
}  // namespace mygozip
