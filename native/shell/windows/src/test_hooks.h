// Test-only overrides. Compiled only when MYGOZIP_SHELL_TESTING is defined;
// production sources never reference these symbols.
#pragma once

#include <string>

namespace mygozip {
namespace shell {

#if defined(MYGOZIP_SHELL_TESTING)
bool TestPolicyOverrideActive();
const std::wstring& TestPolicyOverrideText();
void TestSetPolicyOverride(const wchar_t* text, bool active);

bool TestLaunchCaptureEnabled();
void TestSetLaunchCapture(bool enabled);
void TestRecordLaunch(const wchar_t* exePath, const wchar_t* commandLine);
void TestClearLaunch();
const std::wstring& TestLastLaunchExe();
const std::wstring& TestLastLaunchCommandLine();

bool TestErrorCaptureEnabled();
void TestSetErrorCapture(bool enabled);
void TestRecordError(const wchar_t* text);
void TestClearError();
const std::wstring& TestLastErrorText();
#endif

}  // namespace shell
}  // namespace mygozip
