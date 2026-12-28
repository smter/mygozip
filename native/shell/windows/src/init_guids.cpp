// Instantiates the COM interface IDs referenced by the DLL. Kept in exactly
// one translation unit so the linker does not depend on libuuid providing
// them.
#include <initguid.h>

#include <windows.h>
#include <objbase.h>
#include <objidl.h>
#include <shlobj.h>
#include <shobjidl.h>
#include <unknwn.h>
