#pragma once

#include <windows.h>

#include <string>

namespace mygozip {
namespace shell {

extern HINSTANCE g_module;

// Returns the full path of the DLL that contains this module.
bool GetDllPath(std::wstring* out);
// Live COM objects and class factories (DllCanUnloadNow).
void ModuleObjectCreated();
void ModuleObjectDestroyed();
LONG ModuleObjectCount();

}  // namespace shell
}  // namespace mygozip
