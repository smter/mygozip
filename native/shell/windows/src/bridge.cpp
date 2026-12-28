#include "bridge.h"

#include <windows.h>

#include <cstdio>

#include "text.h"
#include "test_hooks.h"

namespace mygozip {
namespace shell {

namespace {

bool PathHasControlCharacter(const std::wstring& path) {
  for (const wchar_t c : path) {
    const unsigned int cp = static_cast<unsigned int>(c);
    if (cp < 0x20 || (cp >= 0x7F && cp <= 0x9F)) return true;
  }
  return false;
}

const OpenType* FindVerifiedOpenType(const std::wstring& value) {
  std::string utf8;
  if (!WideToUtf8(value, &utf8)) return nullptr;
  const OpenType* openType = OpenTypeByValue(utf8.c_str());
  if (openType == nullptr || !openType->verified) return nullptr;
  return openType;
}

}  // namespace

bool BuildShellToken(const TokenRequest& request, std::string* outToken, BridgeError* error) {
  if (outToken == nullptr) return false;
  outToken->clear();
  auto fail = [error](BridgeError value) {
    if (error != nullptr) *error = value;
    return false;
  };
  if (error != nullptr) *error = BridgeError::None;

  std::string surface;
  if (!WideToUtf8(request.surface, &surface) || !IsKnownSurface(surface.c_str())) return fail(BridgeError::InvalidSurface);
  if (surface != "win10.legacy" && surface != "win11.modern") return fail(BridgeError::InvalidSurface);

  std::string commandId;
  if (!WideToUtf8(request.commandId, &commandId)) return fail(BridgeError::UnknownCommand);
  const std::size_t commandIndex = CommandIndexById(commandId.c_str());
  if (commandIndex >= kCommandCount) return fail(BridgeError::UnknownCommand);
  const Command& command = kCommands[commandIndex];
  std::string openTypeValue;
  if (command.params == ParamKind::OpenType) {
    if (!request.hasOpenTypeParam) return fail(BridgeError::InvalidParams);
    const OpenType* openType = FindVerifiedOpenType(request.openType);
    if (openType == nullptr) return fail(BridgeError::InvalidParams);
    openTypeValue = openType->value;
  } else {
    if (request.hasOpenTypeParam) return fail(BridgeError::InvalidParams);
  }

  if (request.paths.empty()) return fail(BridgeError::NoPaths);
  if (request.paths.size() > static_cast<std::size_t>(kMaxPaths)) return fail(BridgeError::TooManyPaths);
  std::vector<std::string> encodedPaths;
  encodedPaths.reserve(request.paths.size());
  std::size_t totalBytes = 0;
  for (const std::wstring& path : request.paths) {
    if (path.empty() || PathHasControlCharacter(path)) return fail(BridgeError::InvalidPath);
    std::string utf8;
    if (!WideToUtf8(path, &utf8) || utf8.empty()) return fail(BridgeError::InvalidPath);
    if (utf8.size() > static_cast<std::size_t>(kMaxPathBytes)) return fail(BridgeError::PathTooLong);
    totalBytes += utf8.size();
    if (totalBytes > static_cast<std::size_t>(kMaxTotalPathBytes)) return fail(BridgeError::PathsTooLarge);
    encodedPaths.push_back(std::move(utf8));
  }

  std::string payload;
  payload.reserve(256 + totalBytes);
  payload.append("{\"v\":");
  payload.append(std::to_string(kTokenVersion));
  payload.append(",\"surface\":");
  AppendJsonString(surface, &payload);
  payload.append(",\"command\":");
  AppendJsonString(commandId, &payload);
  payload.append(",\"paths\":[");
  for (std::size_t i = 0; i < encodedPaths.size(); ++i) {
    if (i != 0) payload.push_back(',');
    AppendJsonString(encodedPaths[i], &payload);
  }
  payload.push_back(']');
  if (command.params == ParamKind::OpenType) {
    payload.append(",\"params\":{\"openType\":");
    AppendJsonString(openTypeValue, &payload);
    payload.push_back('}');
  }
  payload.push_back('}');

  if (payload.size() > static_cast<std::size_t>(kMaxPayloadBytes)) return fail(BridgeError::PayloadTooLarge);
  const std::string token = Base64UrlUnpadded(payload);
  if (token.size() > static_cast<std::size_t>(kMaxTokenASCII)) return fail(BridgeError::TokenTooLarge);
  *outToken = token;
  return true;
}

bool BuildLaunchCommandLine(const std::wstring& exePath, const std::string& token, std::wstring* outCommandLine) {
  if (outCommandLine == nullptr) return false;
  outCommandLine->clear();
  if (exePath.empty() || exePath.find(L'"') != std::wstring::npos) return false;
  for (const wchar_t c : exePath) {
    if (c < 0x20) return false;
  }
  std::wstring tokenWide;
  if (!Utf8ToWide(token, &tokenWide) || tokenWide.empty()) return false;
  for (const wchar_t c : tokenWide) {
    const bool allowed = (c >= L'A' && c <= L'Z') || (c >= L'a' && c <= L'z') || (c >= L'0' && c <= L'9') || c == L'-' || c == L'_';
    if (!allowed) return false;
  }
  *outCommandLine = L"\"" + exePath + L"\" --mygozip-shell=" + tokenWide;
  return true;
}

bool DeriveExePath(const std::wstring& dllPath, std::wstring* outExePath) {
  if (outExePath == nullptr) return false;
  outExePath->clear();
  if (dllPath.empty() || dllPath.find(L'"') != std::wstring::npos) return false;
  auto stripTrailing = [](std::wstring* s) {
    while (!s->empty() && ((*s)[s->size() - 1] == L'\\' || (*s)[s->size() - 1] == L'/')) s->pop_back();
  };
  std::wstring dllDir = dllPath;
  const std::size_t lastSep = dllDir.find_last_of(L"\\/");
  if (lastSep == std::wstring::npos) return false;
  dllDir.resize(lastSep);
  stripTrailing(&dllDir);
  if (dllDir.empty()) return false;
  const std::size_t parentSep = dllDir.find_last_of(L"\\/");
  if (parentSep == std::wstring::npos) return false;
  std::wstring installDir = dllDir.substr(0, parentSep);
  stripTrailing(&installDir);
  if (installDir.empty()) return false;
  if (installDir.size() == 2 && installDir[1] == L':') return false;  // drive root has no app directory
  *outExePath = installDir + L"\\MyGoZip.exe";
  return true;
}

bool LaunchApp(const std::wstring& exePath, const std::string& token, BridgeError* error, DWORD* win32Error) {
  if (error != nullptr) *error = BridgeError::None;
  if (win32Error != nullptr) *win32Error = 0;
  std::wstring commandLine;
  if (!BuildLaunchCommandLine(exePath, token, &commandLine)) {
    if (error != nullptr) *error = BridgeError::LaunchFailed;
    return false;
  }
#if defined(MYGOZIP_SHELL_TESTING)
  if (TestLaunchCaptureEnabled()) {
    TestRecordLaunch(exePath.c_str(), commandLine.c_str());
    return true;
  }
#endif
  STARTUPINFOW startup;
  ZeroMemory(&startup, sizeof(startup));
  startup.cb = sizeof(startup);
  PROCESS_INFORMATION process;
  ZeroMemory(&process, sizeof(process));
  std::wstring mutableCommandLine = commandLine;
  // lpApplicationName is the derived, fixed install path; lpCommandLine only
  // contains that quoted path plus the opaque base64url token. No shell,
  // batch, cmd.exe, or user-controlled executable is involved.
  const BOOL ok = CreateProcessW(exePath.c_str(), &mutableCommandLine[0], nullptr, nullptr, FALSE, 0, nullptr, nullptr, &startup, &process);
  if (!ok) {
    const DWORD lastError = GetLastError();
    if (win32Error != nullptr) *win32Error = lastError;
    if (error != nullptr) *error = BridgeError::LaunchFailed;
    return false;
  }
  CloseHandle(process.hThread);
  CloseHandle(process.hProcess);
  return true;
}

namespace {

void AppendWin32ErrorText(std::wstring* out, DWORD win32Error) {
  if (win32Error == 0) return;
  wchar_t buffer[32];
  swprintf(buffer, 32, L" (%lu)", static_cast<unsigned long>(win32Error));
  out->append(buffer);
}

}  // namespace

std::wstring BridgeErrorMessage(BridgeError error, Language language, DWORD win32Error) {
  const bool zh = language == Language::ZhHans;
  std::wstring text;
  switch (error) {
    case BridgeError::NoPaths:
      text = zh ? L"MyGoZip：没有可传递给应用程序的文件系统项目。" : L"MyGoZip: there are no filesystem items to pass to the application.";
      break;
    case BridgeError::TooManyPaths:
      text = zh ? L"MyGoZip：选中的项目过多（最多 512 个）。请减少选择后重试。" : L"MyGoZip: too many items are selected (maximum 512). Select fewer items and try again.";
      break;
    case BridgeError::PathTooLong:
    case BridgeError::PathsTooLarge:
    case BridgeError::PayloadTooLarge:
    case BridgeError::TokenTooLarge:
      text = zh ? L"MyGoZip：选中的路径过长，无法传递给应用程序。请选择更少或更短的路径。" : L"MyGoZip: the selected paths are too long to pass to the application. Select fewer or shorter paths.";
      break;
    case BridgeError::InvalidPath:
      text = zh ? L"MyGoZip：选区中包含无法传递给应用程序的路径。" : L"MyGoZip: the selection contains a path that cannot be passed to the application.";
      break;
    case BridgeError::InvalidSurface:
    case BridgeError::UnknownCommand:
    case BridgeError::InvalidParams:
      text = zh ? L"MyGoZip：此构建不提供该操作。" : L"MyGoZip: this action is not available in this build.";
      break;
    case BridgeError::LaunchFailed:
      text = zh ? L"MyGoZip：无法启动应用程序" : L"MyGoZip: the application could not be started";
      AppendWin32ErrorText(&text, win32Error);
      text.append(zh ? L"。" : L".");
      break;
    case BridgeError::None:
    default:
      text = zh ? L"MyGoZip：操作无法完成。" : L"MyGoZip: the action could not be completed.";
      break;
  }
  return text;
}

void ShowBridgeError(HWND owner, Language language, BridgeError error, DWORD win32Error) {
  const std::wstring text = BridgeErrorMessage(error, language, win32Error);
#if defined(MYGOZIP_SHELL_TESTING)
  if (TestErrorCaptureEnabled()) {
    TestRecordError(text.c_str());
    return;
  }
#endif
  MessageBoxW(owner, text.c_str(), L"MyGoZip", MB_OK | MB_ICONERROR | MB_SETFOREGROUND);
}

}  // namespace shell
}  // namespace mygozip
