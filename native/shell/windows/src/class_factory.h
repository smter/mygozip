#pragma once

#include <windows.h>
#include <objbase.h>
#include <unknwn.h>

namespace mygozip {
namespace shell {

enum class ShellObjectKind { LegacyContextMenu, ModernExplorerCommand };

// Class factory for the two generated CLSIDs: the legacy IContextMenu handler
// (win10.legacy) and the modern IExplorerCommand handler (win11.modern).
class ClassFactory final : public IClassFactory {
 public:
  explicit ClassFactory(ShellObjectKind kind);

  HRESULT STDMETHODCALLTYPE QueryInterface(REFIID riid, void** ppv) override;
  ULONG STDMETHODCALLTYPE AddRef() override;
  ULONG STDMETHODCALLTYPE Release() override;
  HRESULT STDMETHODCALLTYPE CreateInstance(IUnknown* outer, REFIID riid, void** ppv) override;
  HRESULT STDMETHODCALLTYPE LockServer(BOOL lock) override;

 private:
  ~ClassFactory();
  LONG refCount_ = 1;
  ShellObjectKind kind_;
};

// Returns the parsed CLSID for a generated GUID string, or a zero GUID when
// the generated/identity value is malformed (fail closed: no class).
const CLSID& LegacyContextMenuClsid();
const CLSID& ModernExplorerCommandClsid();

}  // namespace shell
}  // namespace mygozip
