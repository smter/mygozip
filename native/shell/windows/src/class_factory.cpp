#include "class_factory.h"

#include <objbase.h>
#include <shobjidl.h>

#include <new>
#include <string>

#include "explorer_command.h"
#include "legacy_context_menu.h"
#include "module.h"
#include "table_access.h"
#include "text.h"

namespace mygozip {
namespace shell {

namespace {

CLSID ParseClsid(const char* guid) {
  CLSID result;
  result.Data1 = 0;
  result.Data2 = 0;
  result.Data3 = 0;
  for (BYTE& b : result.Data4) b = 0;
  if (guid == nullptr) return result;
  std::wstring wide;
  if (!Utf8ToWide(std::string(guid), &wide)) return result;
  if (wide.empty() || wide.front() != L'{') {
    wide = L"{" + wide + L"}";
  }
  CLSID parsed;
  if (FAILED(CLSIDFromString(wide.c_str(), &parsed))) return result;
  return parsed;
}

}  // namespace

const CLSID& LegacyContextMenuClsid() {
  static const CLSID clsid = ParseClsid(kLegacyContextMenuClsid);
  return clsid;
}

const CLSID& ModernExplorerCommandClsid() {
  static const CLSID clsid = ParseClsid(kModernExplorerCommandClsid);
  return clsid;
}

ClassFactory::ClassFactory(ShellObjectKind kind) : kind_(kind) { ModuleObjectCreated(); }

ClassFactory::~ClassFactory() { ModuleObjectDestroyed(); }

HRESULT STDMETHODCALLTYPE ClassFactory::QueryInterface(REFIID riid, void** ppv) {
  if (ppv == nullptr) return E_POINTER;
  *ppv = nullptr;
  if (riid == IID_IUnknown || riid == IID_IClassFactory) {
    *ppv = static_cast<IClassFactory*>(this);
    AddRef();
    return S_OK;
  }
  return E_NOINTERFACE;
}

ULONG STDMETHODCALLTYPE ClassFactory::AddRef() { return static_cast<ULONG>(InterlockedIncrement(&refCount_)); }

ULONG STDMETHODCALLTYPE ClassFactory::Release() {
  const LONG count = InterlockedDecrement(&refCount_);
  if (count == 0) {
    delete this;
    return 0;
  }
  return static_cast<ULONG>(count);
}

HRESULT STDMETHODCALLTYPE ClassFactory::CreateInstance(IUnknown* outer, REFIID riid, void** ppv) {
  if (ppv == nullptr) return E_POINTER;
  *ppv = nullptr;
  if (outer != nullptr) return CLASS_E_NOAGGREGATION;
  if (kind_ == ShellObjectKind::LegacyContextMenu) {
    LegacyContextMenu* object = new (std::nothrow) LegacyContextMenu();
    if (object == nullptr) return E_OUTOFMEMORY;
    const HRESULT hr = object->QueryInterface(riid, ppv);
    object->Release();
    return hr;
  }
  ExplorerCommandRoot* object = new (std::nothrow) ExplorerCommandRoot();
  if (object == nullptr) return E_OUTOFMEMORY;
  const HRESULT hr = object->QueryInterface(riid, ppv);
  object->Release();
  return hr;
}

HRESULT STDMETHODCALLTYPE ClassFactory::LockServer(BOOL lock) {
  if (lock) {
    ModuleObjectCreated();
  } else {
    ModuleObjectDestroyed();
  }
  return S_OK;
}

// DllGetClassObject / DllCanUnloadNow are defined in dllmain.cpp.

}  // namespace shell
}  // namespace mygozip
