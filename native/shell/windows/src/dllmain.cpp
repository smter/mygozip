// DLL entry points and exports for MyGoZipShell.dll.
//
// There is no DllRegisterServer/DllUnregisterServer: registration is owned by
// the Go integration adapter (HKCU legacy handler) or the signed sparse MSIX
// package manifest (modern handler). The DLL never writes the registry.
#include <windows.h>
#include <objbase.h>
#include <shobjidl.h>

#include <new>

#include "class_factory.h"
#include "module.h"

namespace {

bool ClsidMatches(REFCLSID candidate, const CLSID& expected) {
  if (expected.Data1 == 0 && expected.Data2 == 0 && expected.Data3 == 0) return false;
  return IsEqualCLSID(candidate, expected);
}

}  // namespace

extern "C" BOOL WINAPI DllMain(HINSTANCE module, DWORD reason, LPVOID) {
  if (reason == DLL_PROCESS_ATTACH) {
    mygozip::shell::g_module = module;
    DisableThreadLibraryCalls(module);
  }
  return TRUE;
}

extern "C" HRESULT STDAPICALLTYPE DllGetClassObject(REFCLSID rclsid, REFIID riid, LPVOID* ppv) {
  if (ppv == nullptr) return E_POINTER;
  *ppv = nullptr;
  if (!IsEqualIID(riid, IID_IClassFactory) && !IsEqualIID(riid, IID_IUnknown)) {
    return E_NOINTERFACE;
  }
  mygozip::shell::ShellObjectKind kind;
  if (ClsidMatches(rclsid, mygozip::shell::LegacyContextMenuClsid())) {
    kind = mygozip::shell::ShellObjectKind::LegacyContextMenu;
  } else if (ClsidMatches(rclsid, mygozip::shell::ModernExplorerCommandClsid())) {
    kind = mygozip::shell::ShellObjectKind::ModernExplorerCommand;
  } else {
    return CLASS_E_CLASSNOTAVAILABLE;
  }
  mygozip::shell::ClassFactory* factory = new (std::nothrow) mygozip::shell::ClassFactory(kind);
  if (factory == nullptr) return E_OUTOFMEMORY;
  if (IsEqualIID(riid, IID_IClassFactory)) {
    *ppv = static_cast<IClassFactory*>(factory);
  } else {
    *ppv = static_cast<IUnknown*>(factory);
  }
  return S_OK;
}

extern "C" HRESULT STDAPICALLTYPE DllCanUnloadNow() {
  return mygozip::shell::ModuleObjectCount() == 0 ? S_OK : S_FALSE;
}
