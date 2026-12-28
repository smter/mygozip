// Windows 11 modern shell extension: IExplorerCommand.
//
// Registered through a signed sparse MSIX (windows.comServer +
// windows.fileExplorerContextMenus) for the win11.modern surface. The command
// only renders the generated table filtered by the validated policy and the
// selection predicate and forwards one opaque token to the app. Every
// leaf/root GetState and Invoke re-reads the current bounded policy and the
// current selection; no permission state is cached at enumeration time. It
// never reads archives/passwords, accesses the network, or writes the registry.
#pragma once

#include <windows.h>
#include <shobjidl.h>

#include <cstddef>

namespace mygozip {
namespace shell {

class ExplorerCommandRoot final : public IExplorerCommand {
 public:
  ExplorerCommandRoot();

  HRESULT STDMETHODCALLTYPE QueryInterface(REFIID riid, void** ppv) override;
  ULONG STDMETHODCALLTYPE AddRef() override;
  ULONG STDMETHODCALLTYPE Release() override;

  HRESULT STDMETHODCALLTYPE GetTitle(IShellItemArray* items, LPWSTR* name) override;
  HRESULT STDMETHODCALLTYPE GetIcon(IShellItemArray* items, LPWSTR* icon) override;
  HRESULT STDMETHODCALLTYPE GetToolTip(IShellItemArray* items, LPWSTR* tooltip) override;
  HRESULT STDMETHODCALLTYPE GetCanonicalName(GUID* canonicalName) override;
  HRESULT STDMETHODCALLTYPE GetState(IShellItemArray* items, BOOL okToBeSlow, EXPCMDSTATE* state) override;
  HRESULT STDMETHODCALLTYPE Invoke(IShellItemArray* items, IBindCtx* bindCtx) override;
  HRESULT STDMETHODCALLTYPE GetFlags(EXPCMDFLAGS* flags) override;
  HRESULT STDMETHODCALLTYPE EnumSubCommands(IEnumExplorerCommand** enumerator) override;

 private:
  ~ExplorerCommandRoot();
  LONG refCount_ = 1;
};

}  // namespace shell
}  // namespace mygozip
