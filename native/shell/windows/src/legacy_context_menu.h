// Windows 10 legacy shell extension: IShellExtInit + IContextMenu.
//
// The handler only renders the generated table (filtered by the validated
// non-sensitive policy and the selection predicate) and forwards one opaque
// token to the app. It never opens archives, reads passwords, accesses the
// network, writes the registry, or runs any archive logic.
#pragma once

#include <windows.h>
#include <shobjidl.h>

#include <cstddef>
#include <vector>

#include "policy.h"
#include "selection.h"

namespace mygozip {
namespace shell {

class LegacyContextMenu final : public IContextMenu, public IShellExtInit {
 public:
  LegacyContextMenu();

  // IUnknown
  HRESULT STDMETHODCALLTYPE QueryInterface(REFIID riid, void** ppv) override;
  ULONG STDMETHODCALLTYPE AddRef() override;
  ULONG STDMETHODCALLTYPE Release() override;

  // IShellExtInit
  HRESULT STDMETHODCALLTYPE Initialize(PCIDLIST_ABSOLUTE pidlFolder, IDataObject* pdtobj, HKEY hkeyProgID) override;

  // IContextMenu
  HRESULT STDMETHODCALLTYPE QueryContextMenu(HMENU hmenu, UINT indexMenu, UINT idCmdFirst, UINT idCmdLast, UINT uFlags) override;
  HRESULT STDMETHODCALLTYPE InvokeCommand(CMINVOKECOMMANDINFO* pici) override;
  HRESULT STDMETHODCALLTYPE GetCommandString(UINT_PTR idCmd, UINT uType, UINT* pReserved, CHAR* pszName, UINT cchMax) override;

 private:
  ~LegacyContextMenu();
  struct Target {
    std::size_t commandIndex = 0;
    bool openWith = false;
    bool openTypeSelectable = false;
    std::size_t openTypeIndex = 0;
  };

  LONG refCount_ = 1;
  bool initialized_ = false;
  Selection selection_;
  std::vector<Target> targets_;
  Language lastLanguage_ = Language::En;
};

}  // namespace shell
}  // namespace mygozip
