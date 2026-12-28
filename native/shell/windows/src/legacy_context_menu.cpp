#include "legacy_context_menu.h"

#include <shlobj.h>

#include <new>
#include <utility>

#include "bridge.h"
#include "gather.h"
#include "menu_model.h"
#include "module.h"
#include "table_access.h"
#include "text.h"

// CMIC_MASK_UNICODE (shellapi/SEE_MASK_UNICODE) is 0x00004000.
constexpr UINT kCmicMaskUnicode = 0x00004000u;

namespace mygozip {
namespace shell {

LegacyContextMenu::LegacyContextMenu() { ModuleObjectCreated(); }

LegacyContextMenu::~LegacyContextMenu() { ModuleObjectDestroyed(); }

HRESULT STDMETHODCALLTYPE LegacyContextMenu::QueryInterface(REFIID riid, void** ppv) {
  if (ppv == nullptr) return E_POINTER;
  *ppv = nullptr;
  if (riid == IID_IUnknown || riid == IID_IContextMenu) {
    *ppv = static_cast<IContextMenu*>(this);
  } else if (riid == IID_IShellExtInit) {
    *ppv = static_cast<IShellExtInit*>(this);
  } else {
    return E_NOINTERFACE;
  }
  AddRef();
  return S_OK;
}

ULONG STDMETHODCALLTYPE LegacyContextMenu::AddRef() { return static_cast<ULONG>(InterlockedIncrement(&refCount_)); }

ULONG STDMETHODCALLTYPE LegacyContextMenu::Release() {
  const LONG count = InterlockedDecrement(&refCount_);
  if (count == 0) {
    delete this;
    return 0;
  }
  return static_cast<ULONG>(count);
}

HRESULT STDMETHODCALLTYPE LegacyContextMenu::Initialize(PCIDLIST_ABSOLUTE, IDataObject* pdtobj, HKEY) {
  try {
  targets_.clear();
  Selection selection;
  if (pdtobj != nullptr) GatherFromDataObject(pdtobj, &selection);
  selection_ = std::move(selection);
  initialized_ = true;
  return S_OK;
  } catch (const std::bad_alloc&) {
    return E_OUTOFMEMORY;
  } catch (...) {
    return E_FAIL;
  }
}

HRESULT STDMETHODCALLTYPE LegacyContextMenu::QueryContextMenu(HMENU hmenu, UINT indexMenu, UINT idCmdFirst, UINT idCmdLast, UINT uFlags) {
  try {
  targets_.clear();
  if (hmenu == nullptr) return E_INVALIDARG;
  if ((uFlags & CMF_DEFAULTONLY) != 0) return MAKE_HRESULT(SEVERITY_SUCCESS, FACILITY_NULL, 0);
  if (!initialized_ || !selection_.AnyFs()) return MAKE_HRESULT(SEVERITY_SUCCESS, FACILITY_NULL, 0);
  if (idCmdLast < idCmdFirst) return E_INVALIDARG;

  Policy policy;
  if (!LoadCurrentPolicy(&policy, nullptr)) return MAKE_HRESULT(SEVERITY_SUCCESS, FACILITY_NULL, 0);
  lastLanguage_ = policy.language;

  MenuModel model;
  if (!BuildMenuModel(policy, selection_, policy.language, &model) || model.Empty()) {
    return MAKE_HRESULT(SEVERITY_SUCCESS, FACILITY_NULL, 0);
  }

  const UINT capacity = idCmdLast - idCmdFirst + 1;
  HMENU root = CreatePopupMenu();
  if (root == nullptr) return E_OUTOFMEMORY;
  UINT used = 0;
  std::vector<Target> targets;
  bool ok = true;
  for (const MenuItem& item : model.items) {
    if (item.kind == MenuItem::Kind::Separator) {
      if (!AppendMenuW(root, MF_SEPARATOR, 0, nullptr)) {
        ok = false;
        break;
      }
      continue;
    }
    if (item.kind == MenuItem::Kind::OpenWithSubmenu) {
      HMENU sub = CreatePopupMenu();
      if (sub == nullptr) {
        ok = false;
        break;
      }
      bool subOk = true;
      for (const OpenTypeItem& openType : item.openTypes) {
        if (used >= capacity) {
          subOk = false;
          ok = false;
          break;
        }
        const UINT id = idCmdFirst + used;
        ++used;
        const UINT flags = MF_STRING | (openType.selectable ? 0u : MF_GRAYED);
        if (!AppendMenuW(sub, flags, id, openType.label.c_str())) {
          subOk = false;
          ok = false;
          break;
        }
        Target target;
        target.commandIndex = item.commandIndex;
        target.openWith = true;
        target.openTypeIndex = static_cast<std::size_t>(openType.openType - kOpenTypes);
        target.openTypeSelectable = openType.selectable;
        targets.push_back(target);
      }
      if (!subOk) {
        DestroyMenu(sub);
        break;
      }
      if (!AppendMenuW(root, MF_POPUP, reinterpret_cast<UINT_PTR>(sub), item.label.c_str())) {
        DestroyMenu(sub);
        ok = false;
        break;
      }
      continue;
    }
    if (used >= capacity) {
      ok = false;
      break;
    }
    const UINT id = idCmdFirst + used;
    ++used;
    if (!AppendMenuW(root, MF_STRING, id, item.label.c_str())) {
      ok = false;
      break;
    }
    Target target;
    target.commandIndex = item.commandIndex;
    targets.push_back(target);
  }
  if (!ok || used == 0 || !InsertMenuW(hmenu, indexMenu, MF_BYPOSITION | MF_POPUP, reinterpret_cast<UINT_PTR>(root), L"MyGoZip")) {
    DestroyMenu(root);
    return E_FAIL;
  }
  targets_ = std::move(targets);
  return MAKE_HRESULT(SEVERITY_SUCCESS, FACILITY_NULL, used);
  } catch (const std::bad_alloc&) {
    return E_OUTOFMEMORY;
  } catch (...) {
    return E_FAIL;
  }
}

HRESULT STDMETHODCALLTYPE LegacyContextMenu::InvokeCommand(CMINVOKECOMMANDINFO* pici) {
  try {
  if (pici == nullptr) return E_INVALIDARG;
  const HWND owner = pici->hwnd;
  UINT_PTR verb = 0;
  if ((pici->fMask & kCmicMaskUnicode) != 0) {
    const CMINVOKECOMMANDINFOEX* extended = reinterpret_cast<const CMINVOKECOMMANDINFOEX*>(pici);
    verb = reinterpret_cast<UINT_PTR>(extended->lpVerbW);
  } else {
    verb = reinterpret_cast<UINT_PTR>(pici->lpVerb);
  }
  // Offset 0 (MAKEINTRESOURCE(0), a null lpVerb value) is the first command.
  if ((verb >> 16) != 0) return E_INVALIDARG;
  const std::size_t offset = static_cast<std::size_t>(verb & 0xFFFF);
  if (offset >= targets_.size()) return E_INVALIDARG;
  const Target target = targets_[offset];
  if (target.commandIndex >= kCommandCount) return E_FAIL;

  Policy policy;
  const bool policyOk = LoadCurrentPolicy(&policy, nullptr);
  if (!policyOk) {
    ShowBridgeError(owner, lastLanguage_, BridgeError::UnknownCommand);
    return E_FAIL;
  }
  lastLanguage_ = policy.language;

  // Re-check the target against the freshly loaded policy and selection.
  MenuModel model;
  bool allowed = false;
  if (BuildMenuModel(policy, selection_, policy.language, &model)) {
    for (const MenuItem& item : model.items) {
      if (item.commandIndex != target.commandIndex) continue;
      if (item.kind == MenuItem::Kind::Command && !target.openWith) {
        allowed = true;
      } else if (item.kind == MenuItem::Kind::OpenWithSubmenu && target.openWith) {
        for (const OpenTypeItem& openType : item.openTypes) {
          if (static_cast<std::size_t>(openType.openType - kOpenTypes) == target.openTypeIndex) allowed = true;
        }
      }
      if (allowed) break;
    }
  }
  if (!allowed) {
    ShowBridgeError(owner, policy.language, BridgeError::UnknownCommand);
    return E_FAIL;
  }
  if (target.openWith) {
    if (target.openTypeIndex >= kOpenTypeCount) return E_FAIL;
    if (!target.openTypeSelectable || !kOpenTypes[target.openTypeIndex].verified) {
      // Unverified open types are shown disabled; never forward or execute them.
      ShowBridgeError(owner, policy.language, BridgeError::UnknownCommand);
      return E_FAIL;
    }
  }

  std::wstring commandId;
  if (!Utf8ToWide(std::string(kCommands[target.commandIndex].id), &commandId)) return E_FAIL;
  TokenRequest request;
  request.surface = L"win10.legacy";
  request.commandId = commandId;
  request.paths = selection_.paths;
  if (target.openWith) {
    if (target.openTypeIndex >= kOpenTypeCount) return E_FAIL;
    request.hasOpenTypeParam = true;
    if (!Utf8ToWide(std::string(kOpenTypes[target.openTypeIndex].value), &request.openType)) return E_FAIL;
  }

  BridgeError bridgeError = BridgeError::None;
  std::string token;
  if (selection_.oversize) {
    ShowBridgeError(owner, policy.language, BridgeError::TooManyPaths);
    return E_FAIL;
  }
  if (!BuildShellToken(request, &token, &bridgeError)) {
    ShowBridgeError(owner, policy.language, bridgeError);
    return E_FAIL;
  }
  std::wstring dllPath;
  std::wstring exePath;
  if (!GetDllPath(&dllPath) || !DeriveExePath(dllPath, &exePath)) {
    ShowBridgeError(owner, policy.language, BridgeError::LaunchFailed);
    return E_FAIL;
  }
  DWORD win32Error = 0;
  if (!LaunchApp(exePath, token, &bridgeError, &win32Error)) {
    ShowBridgeError(owner, policy.language, BridgeError::LaunchFailed, win32Error);
    return HRESULT_FROM_WIN32(win32Error != 0 ? win32Error : ERROR_GEN_FAILURE);
  }
  return S_OK;
  } catch (const std::bad_alloc&) {
    return E_OUTOFMEMORY;
  } catch (...) {
    return E_FAIL;
  }
}

HRESULT STDMETHODCALLTYPE LegacyContextMenu::GetCommandString(UINT_PTR idCmd, UINT uType, UINT*, CHAR* pszName, UINT cchMax) {
  try {
  const std::size_t offset = static_cast<std::size_t>(idCmd & 0xFFFF);
  if (pszName == nullptr || cchMax == 0) return E_INVALIDARG;
  const bool isWide = (uType & 0x0004) != 0;  // GCS_VERBW / GCS_HELPTEXTW / GCS_VALIDATEW
  const UINT baseType = uType & ~0x0004;
  // GCS_VALIDATEA/W (0x2)
  if (baseType == 0x2) {
    return offset < targets_.size() ? S_OK : E_FAIL;
  }
  // GCS_HELPTEXTA/W (0x1): only disabled unverified open types carry help text.
  if (baseType == 0x1) {
    if (offset >= targets_.size()) return E_NOTIMPL;
    const Target& target = targets_[offset];
    if (!target.openWith || target.openTypeIndex >= kOpenTypeCount) return E_NOTIMPL;
    if (target.openTypeSelectable && kOpenTypes[target.openTypeIndex].verified) return E_NOTIMPL;
    const std::wstring reason = DisabledOpenTypeReason(lastLanguage_);
    if (isWide) {
      LPWSTR out = reinterpret_cast<LPWSTR>(pszName);
      const std::size_t copy = reason.size() < static_cast<std::size_t>(cchMax - 1) ? reason.size() : static_cast<std::size_t>(cchMax - 1);
      for (std::size_t i = 0; i < copy; ++i) out[i] = reason[i];
      out[copy] = L'\0';
      return S_OK;
    }
    std::string ansi;
    if (!WideToUtf8(reason, &ansi)) return E_FAIL;
    const std::size_t copy = ansi.size() < static_cast<std::size_t>(cchMax - 1) ? ansi.size() : static_cast<std::size_t>(cchMax - 1);
    for (std::size_t i = 0; i < copy; ++i) pszName[i] = ansi[i];
    pszName[copy] = '\0';
    return S_OK;
  }
  return E_NOTIMPL;
  } catch (const std::bad_alloc&) {
    return E_OUTOFMEMORY;
  } catch (...) {
    return E_FAIL;
  }
}

}  // namespace shell
}  // namespace mygozip
