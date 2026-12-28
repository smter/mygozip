#include "test_hooks.h"

#if defined(MYGOZIP_SHELL_TESTING)

#include <windows.h>

namespace mygozip {
namespace shell {

namespace {
bool g_policyOverrideActive = false;
std::wstring g_policyOverrideText;
bool g_launchCaptureEnabled = false;
std::wstring g_lastLaunchExe;
std::wstring g_lastLaunchCommandLine;
bool g_errorCaptureEnabled = false;
std::wstring g_lastErrorText;
}  // namespace

bool TestPolicyOverrideActive() { return g_policyOverrideActive; }
const std::wstring& TestPolicyOverrideText() { return g_policyOverrideText; }
void TestSetPolicyOverride(const wchar_t* text, bool active) {
  g_policyOverrideActive = active;
  g_policyOverrideText = (active && text != nullptr) ? std::wstring(text) : std::wstring();
}

bool TestLaunchCaptureEnabled() { return g_launchCaptureEnabled; }
void TestSetLaunchCapture(bool enabled) {
  g_launchCaptureEnabled = enabled;
  g_lastLaunchExe.clear();
  g_lastLaunchCommandLine.clear();
}
void TestRecordLaunch(const wchar_t* exePath, const wchar_t* commandLine) {
  g_lastLaunchExe = exePath != nullptr ? exePath : L"";
  g_lastLaunchCommandLine = commandLine != nullptr ? commandLine : L"";
}
void TestClearLaunch() {
  g_lastLaunchExe.clear();
  g_lastLaunchCommandLine.clear();
}
const std::wstring& TestLastLaunchExe() { return g_lastLaunchExe; }
const std::wstring& TestLastLaunchCommandLine() { return g_lastLaunchCommandLine; }

bool TestErrorCaptureEnabled() { return g_errorCaptureEnabled; }
void TestSetErrorCapture(bool enabled) {
  g_errorCaptureEnabled = enabled;
  g_lastErrorText.clear();
}
void TestRecordError(const wchar_t* text) { g_lastErrorText = text != nullptr ? text : L""; }
void TestClearError() { g_lastErrorText.clear(); }
const std::wstring& TestLastErrorText() { return g_lastErrorText; }

}  // namespace shell
}  // namespace mygozip

extern "C" {

__declspec(dllexport) void MyGoZipShell_TestSetPolicyText(const wchar_t* text) {
  mygozip::shell::TestSetPolicyOverride(text, text != nullptr);
}

__declspec(dllexport) void MyGoZipShell_TestClearPolicyOverride() {
  mygozip::shell::TestSetPolicyOverride(nullptr, false);
}

__declspec(dllexport) void MyGoZipShell_TestSetLaunchCapture(int enabled) {
  mygozip::shell::TestSetLaunchCapture(enabled != 0);
}

__declspec(dllexport) const wchar_t* MyGoZipShell_TestLastLaunchExe() {
  return mygozip::shell::TestLastLaunchExe().c_str();
}

__declspec(dllexport) const wchar_t* MyGoZipShell_TestLastLaunchCommandLine() {
  return mygozip::shell::TestLastLaunchCommandLine().c_str();
}

__declspec(dllexport) void MyGoZipShell_TestSetErrorCapture(int enabled) {
  mygozip::shell::TestSetErrorCapture(enabled != 0);
}

__declspec(dllexport) const wchar_t* MyGoZipShell_TestLastErrorText() {
  return mygozip::shell::TestLastErrorText().c_str();
}

__declspec(dllexport) void MyGoZipShell_TestClearError() {
  mygozip::shell::TestClearError();
}

__declspec(dllexport) void MyGoZipShell_TestClearLaunch() {
  mygozip::shell::TestClearLaunch();
}

}  // extern "C"

#endif  // MYGOZIP_SHELL_TESTING
