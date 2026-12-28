// Windows-only link shims for the C ABI engine library.
//
// On Windows the NanaZip module directory comes from the executable path in
// Windows/DLL.cpp, and the console UI (excluded from this engine) normally
// defines g_hInstance and Set_ModuleDirPrefix_From_ProgArg0. The engine keeps
// the module directory lookup working by supplying both here; the POSIX
// argument-based hint is a no-op on Windows, so the worker must live in the
// same directory as NanaZip.Core.dll.
#ifdef _WIN32
#include <Windows.h>

HINSTANCE g_hInstance = NULL;

void Set_ModuleDirPrefix_From_ProgArg0(const char *)
{
}
#endif
