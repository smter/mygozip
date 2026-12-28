#include "explorer_command.h"

#include <objbase.h>
#include <shlobj.h>

#include <cstring>
#include <memory>
#include <new>
#include <utility>
#include <vector>

#include "bridge.h"
#include "gather.h"
#include "menu_model.h"
#include "module.h"
#include "policy.h"
#include "selection.h"
#include "table_access.h"
#include "text.h"

namespace mygozip {
namespace shell {

namespace {

HRESULT DupWide(const std::wstring& value, LPWSTR* out) {
  if (out == nullptr) return E_POINTER;
  *out = nullptr;
  const std::size_t bytes = (value.size() + 1) * sizeof(wchar_t);
  wchar_t* buffer = static_cast<wchar_t*>(CoTaskMemAlloc(bytes));
  if (buffer == nullptr) return E_OUTOFMEMORY;
  std::memcpy(buffer, value.c_str(), bytes);
  *out = buffer;
  return S_OK;
}

class EnumExplorerCommands final : public IEnumExplorerCommand {
 public:
  explicit EnumExplorerCommands(std::vector<IExplorerCommand*> commands);
  HRESULT STDMETHODCALLTYPE QueryInterface(REFIID riid, void** ppv) override;
  ULONG STDMETHODCALLTYPE AddRef() override;
  ULONG STDMETHODCALLTYPE Release() override;

  HRESULT STDMETHODCALLTYPE Next(ULONG celt, IExplorerCommand** rgelt, ULONG* pceltFetched) override;
  HRESULT STDMETHODCALLTYPE Skip(ULONG celt) override;
  HRESULT STDMETHODCALLTYPE Reset() override;
  HRESULT STDMETHODCALLTYPE Clone(IEnumExplorerCommand** enumerator) override;

 private:
  ~EnumExplorerCommands();
  LONG refCount_ = 1;
  std::vector<IExplorerCommand*> commands_;
  std::size_t index_ = 0;
};

class ExplorerCommandLeaf final : public IExplorerCommand {
 public:
  ExplorerCommandLeaf(std::size_t commandIndex, bool openTypeLeaf, std::size_t openTypeIndex, std::shared_ptr<const Policy> policy, bool separatorBefore);
  ~ExplorerCommandLeaf();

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
  LONG refCount_ = 1;
  std::size_t commandIndex_ = 0;
  bool openTypeLeaf_ = false;
  std::size_t openTypeIndex_ = 0;
  std::shared_ptr<const Policy> policy_;
  bool separatorBefore_ = false;
};

ExplorerCommandLeaf::ExplorerCommandLeaf(std::size_t commandIndex, bool openTypeLeaf, std::size_t openTypeIndex, std::shared_ptr<const Policy> policy, bool separatorBefore)
    : commandIndex_(commandIndex), openTypeLeaf_(openTypeLeaf), openTypeIndex_(openTypeIndex), policy_(std::move(policy)), separatorBefore_(separatorBefore) {
  ModuleObjectCreated();
}

ExplorerCommandLeaf::~ExplorerCommandLeaf() { ModuleObjectDestroyed(); }

HRESULT STDMETHODCALLTYPE ExplorerCommandLeaf::QueryInterface(REFIID riid, void** ppv) {
  if (ppv == nullptr) return E_POINTER;
  *ppv = nullptr;
  if (riid == IID_IUnknown || riid == IID_IExplorerCommand) {
    *ppv = static_cast<IExplorerCommand*>(this);
    AddRef();
    return S_OK;
  }
  return E_NOINTERFACE;
}

ULONG STDMETHODCALLTYPE ExplorerCommandLeaf::AddRef() { return static_cast<ULONG>(InterlockedIncrement(&refCount_)); }

ULONG STDMETHODCALLTYPE ExplorerCommandLeaf::Release() {
  const LONG count = InterlockedDecrement(&refCount_);
  if (count == 0) {
    delete this;
    return 0;
  }
  return static_cast<ULONG>(count);
}

HRESULT STDMETHODCALLTYPE ExplorerCommandLeaf::GetTitle(IShellItemArray* items, LPWSTR* name) {
  try {
  if (name == nullptr) return E_POINTER;
  *name = nullptr;
  if (commandIndex_ >= kCommandCount || policy_ == nullptr) return E_FAIL;
  const Command& command = kCommands[commandIndex_];
  const Language language = policy_->language;
  std::wstring label;
  if (openTypeLeaf_) {
    if (openTypeIndex_ >= kOpenTypeCount) return E_FAIL;
    label = OpenWithFlatLabel(command, kOpenTypes[openTypeIndex_], language);
  } else if (command.label_argument == LabelArgument::None) {
    label = Localized(command.label, language);
  } else {
    Selection selection;
    if (items != nullptr) GatherFromShellItemArray(items, &selection);
    label = CommandLabel(command, selection, language);
    if (label.empty()) label = Localized(command.label, language);
  }
  if (label.empty()) return E_FAIL;
  return DupWide(label, name);
  } catch (const std::bad_alloc&) {
    return E_OUTOFMEMORY;
  } catch (...) {
    return E_FAIL;
  }
}

HRESULT STDMETHODCALLTYPE ExplorerCommandLeaf::GetIcon(IShellItemArray*, LPWSTR* icon) {
  if (icon == nullptr) return E_POINTER;
  *icon = nullptr;
  return E_NOTIMPL;
}

HRESULT STDMETHODCALLTYPE ExplorerCommandLeaf::GetToolTip(IShellItemArray*, LPWSTR* tooltip) {
  try {
  if (tooltip == nullptr) return E_POINTER;
  *tooltip = nullptr;
  if (!openTypeLeaf_ || openTypeIndex_ >= kOpenTypeCount || policy_ == nullptr) return E_NOTIMPL;
  if (kOpenTypes[openTypeIndex_].verified) return E_NOTIMPL;
  return DupWide(DisabledOpenTypeReason(policy_->language), tooltip);
  } catch (const std::bad_alloc&) {
    return E_OUTOFMEMORY;
  } catch (...) {
    return E_FAIL;
  }
}

HRESULT STDMETHODCALLTYPE ExplorerCommandLeaf::GetCanonicalName(GUID* canonicalName) {
  if (canonicalName == nullptr) return E_POINTER;
  *canonicalName = GUID_NULL;
  return S_OK;
}

HRESULT STDMETHODCALLTYPE ExplorerCommandLeaf::GetState(IShellItemArray* items, BOOL, EXPCMDSTATE* state) {
  try {
  if (state == nullptr) return E_POINTER;
  *state = ECS_HIDDEN;
  if (commandIndex_ >= kCommandCount || policy_ == nullptr || items == nullptr) return S_OK;
  const Command& command = kCommands[commandIndex_];
  if (!policy_->Has(commandIndex_)) return S_OK;
  if (command.legacy_only && !policy_->legacyExtras) return S_OK;
  if (openTypeLeaf_ && openTypeIndex_ >= kOpenTypeCount) return S_OK;
  Selection selection;
  if (!GatherFromShellItemArray(items, &selection)) return S_OK;
  if (!SelectionSatisfies(command.selection, selection)) return S_OK;
  if (openTypeLeaf_ && !kOpenTypes[openTypeIndex_].verified) {
    // The full catalog stays visible; unverified open types are disabled,
    // never enabled, and Invoke refuses them.
    *state = ECS_DISABLED;
  } else {
    *state = ECS_ENABLED;
  }
  return S_OK;
  } catch (const std::bad_alloc&) {
    return E_OUTOFMEMORY;
  } catch (...) {
    return E_FAIL;
  }
}

HRESULT STDMETHODCALLTYPE ExplorerCommandLeaf::Invoke(IShellItemArray* items, IBindCtx*) {
  try {
  if (commandIndex_ >= kCommandCount || policy_ == nullptr) return E_FAIL;
  const Language language = policy_->language;
  const Command& command = kCommands[commandIndex_];
  Selection selection;
  if (items == nullptr || !GatherFromShellItemArray(items, &selection)) {
    ShowBridgeError(nullptr, language, BridgeError::NoPaths);
    return E_FAIL;
  }
  if (!policy_->Has(commandIndex_)) {
    ShowBridgeError(nullptr, language, BridgeError::UnknownCommand);
    return E_FAIL;
  }
  if (command.legacy_only && !policy_->legacyExtras) {
    ShowBridgeError(nullptr, language, BridgeError::UnknownCommand);
    return E_FAIL;
  }
  if (openTypeLeaf_ && openTypeIndex_ >= kOpenTypeCount) return E_FAIL;
  if (!SelectionSatisfies(command.selection, selection)) {
    ShowBridgeError(nullptr, language, BridgeError::UnknownCommand);
    return E_FAIL;
  }
  if (openTypeLeaf_ && !kOpenTypes[openTypeIndex_].verified) {
    // Unverified open types are displayed disabled and must never be invoked.
    ShowBridgeError(nullptr, language, BridgeError::UnknownCommand);
    return E_FAIL;
  }
  TokenRequest request;
  request.surface = L"win11.modern";
  if (!Utf8ToWide(std::string(command.id), &request.commandId)) return E_FAIL;
  request.paths = selection.paths;
  if (openTypeLeaf_) {
    if (openTypeIndex_ >= kOpenTypeCount || !kOpenTypes[openTypeIndex_].verified) return E_FAIL;
    request.hasOpenTypeParam = true;
    if (!Utf8ToWide(std::string(kOpenTypes[openTypeIndex_].value), &request.openType)) return E_FAIL;
  }
  if (selection.oversize) {
    ShowBridgeError(nullptr, language, BridgeError::TooManyPaths);
    return E_FAIL;
  }
  BridgeError bridgeError = BridgeError::None;
  std::string token;
  if (!BuildShellToken(request, &token, &bridgeError)) {
    ShowBridgeError(nullptr, language, bridgeError);
    return E_FAIL;
  }
  std::wstring dllPath;
  std::wstring exePath;
  if (!GetDllPath(&dllPath) || !DeriveExePath(dllPath, &exePath)) {
    ShowBridgeError(nullptr, language, BridgeError::LaunchFailed);
    return E_FAIL;
  }
  DWORD win32Error = 0;
  if (!LaunchApp(exePath, token, &bridgeError, &win32Error)) {
    ShowBridgeError(nullptr, language, BridgeError::LaunchFailed, win32Error);
    return HRESULT_FROM_WIN32(win32Error != 0 ? win32Error : ERROR_GEN_FAILURE);
  }
  return S_OK;
  } catch (const std::bad_alloc&) {
    return E_OUTOFMEMORY;
  } catch (...) {
    return E_FAIL;
  }
}

HRESULT STDMETHODCALLTYPE ExplorerCommandLeaf::GetFlags(EXPCMDFLAGS* flags) {
  if (flags == nullptr) return E_POINTER;
  *flags = separatorBefore_ ? ECF_SEPARATORBEFORE : ECF_DEFAULT;
  return S_OK;
}

HRESULT STDMETHODCALLTYPE ExplorerCommandLeaf::EnumSubCommands(IEnumExplorerCommand** enumerator) {
  if (enumerator == nullptr) return E_POINTER;
  *enumerator = nullptr;
  return E_NOTIMPL;
}

EnumExplorerCommands::EnumExplorerCommands(std::vector<IExplorerCommand*> commands) : commands_(std::move(commands)) {
  ModuleObjectCreated();
  for (IExplorerCommand* command : commands_) {
    if (command != nullptr) command->AddRef();
  }
}

EnumExplorerCommands::~EnumExplorerCommands() {
  for (IExplorerCommand* command : commands_) {
    if (command != nullptr) command->Release();
  }
  ModuleObjectDestroyed();
}

HRESULT STDMETHODCALLTYPE EnumExplorerCommands::QueryInterface(REFIID riid, void** ppv) {
  if (ppv == nullptr) return E_POINTER;
  *ppv = nullptr;
  if (riid == IID_IUnknown || riid == IID_IEnumExplorerCommand) {
    *ppv = static_cast<IEnumExplorerCommand*>(this);
    AddRef();
    return S_OK;
  }
  return E_NOINTERFACE;
}

ULONG STDMETHODCALLTYPE EnumExplorerCommands::AddRef() { return static_cast<ULONG>(InterlockedIncrement(&refCount_)); }

ULONG STDMETHODCALLTYPE EnumExplorerCommands::Release() {
  const LONG count = InterlockedDecrement(&refCount_);
  if (count == 0) {
    delete this;
    return 0;
  }
  return static_cast<ULONG>(count);
}

HRESULT STDMETHODCALLTYPE EnumExplorerCommands::Next(ULONG celt, IExplorerCommand** rgelt, ULONG* pceltFetched) {
  try {
  if (rgelt == nullptr) return E_POINTER;
  if (celt == 0) {
    if (pceltFetched != nullptr) *pceltFetched = 0;
    return S_OK;
  }
  ULONG fetched = 0;
  while (fetched < celt && index_ < commands_.size()) {
    IExplorerCommand* command = commands_[index_];
    if (command != nullptr) command->AddRef();
    rgelt[fetched] = command;
    ++fetched;
    ++index_;
  }
  if (pceltFetched != nullptr) *pceltFetched = fetched;
  return fetched == celt ? S_OK : S_FALSE;
  } catch (const std::bad_alloc&) {
    return E_OUTOFMEMORY;
  } catch (...) {
    return E_FAIL;
  }
}

HRESULT STDMETHODCALLTYPE EnumExplorerCommands::Skip(ULONG celt) {
  try {
  const std::size_t remaining = commands_.size() - index_;
  if (celt > remaining) {
    index_ = commands_.size();
    return S_FALSE;
  }
  index_ += celt;
  return S_OK;
  } catch (const std::bad_alloc&) {
    return E_OUTOFMEMORY;
  } catch (...) {
    return E_FAIL;
  }
}

HRESULT STDMETHODCALLTYPE EnumExplorerCommands::Reset() {
  try {
  index_ = 0;
  return S_OK;
  } catch (const std::bad_alloc&) {
    return E_OUTOFMEMORY;
  } catch (...) {
    return E_FAIL;
  }
}

HRESULT STDMETHODCALLTYPE EnumExplorerCommands::Clone(IEnumExplorerCommand** enumerator) {
  try {
  if (enumerator == nullptr) return E_POINTER;
  *enumerator = nullptr;
  EnumExplorerCommands* copy = new (std::nothrow) EnumExplorerCommands(commands_);
  if (copy == nullptr) return E_OUTOFMEMORY;
  copy->index_ = index_;
  *enumerator = static_cast<IEnumExplorerCommand*>(copy);
  return S_OK;
  } catch (const std::bad_alloc&) {
    return E_OUTOFMEMORY;
  } catch (...) {
    return E_FAIL;
  }
}

}  // namespace

ExplorerCommandRoot::ExplorerCommandRoot() { ModuleObjectCreated(); }

ExplorerCommandRoot::~ExplorerCommandRoot() { ModuleObjectDestroyed(); }

HRESULT STDMETHODCALLTYPE ExplorerCommandRoot::QueryInterface(REFIID riid, void** ppv) {
  if (ppv == nullptr) return E_POINTER;
  *ppv = nullptr;
  if (riid == IID_IUnknown || riid == IID_IExplorerCommand) {
    *ppv = static_cast<IExplorerCommand*>(this);
    AddRef();
    return S_OK;
  }
  return E_NOINTERFACE;
}

ULONG STDMETHODCALLTYPE ExplorerCommandRoot::AddRef() { return static_cast<ULONG>(InterlockedIncrement(&refCount_)); }

ULONG STDMETHODCALLTYPE ExplorerCommandRoot::Release() {
  const LONG count = InterlockedDecrement(&refCount_);
  if (count == 0) {
    delete this;
    return 0;
  }
  return static_cast<ULONG>(count);
}

HRESULT STDMETHODCALLTYPE ExplorerCommandRoot::GetTitle(IShellItemArray*, LPWSTR* name) {
  if (name == nullptr) return E_POINTER;
  return DupWide(L"MyGoZip", name);
}

HRESULT STDMETHODCALLTYPE ExplorerCommandRoot::GetIcon(IShellItemArray*, LPWSTR* icon) {
  if (icon == nullptr) return E_POINTER;
  *icon = nullptr;
  return E_NOTIMPL;
}

HRESULT STDMETHODCALLTYPE ExplorerCommandRoot::GetToolTip(IShellItemArray*, LPWSTR* tooltip) {
  if (tooltip == nullptr) return E_POINTER;
  *tooltip = nullptr;
  return E_NOTIMPL;
}

HRESULT STDMETHODCALLTYPE ExplorerCommandRoot::GetCanonicalName(GUID* canonicalName) {
  if (canonicalName == nullptr) return E_POINTER;
  *canonicalName = GUID_NULL;
  return S_OK;
}

HRESULT STDMETHODCALLTYPE ExplorerCommandRoot::GetState(IShellItemArray* items, BOOL, EXPCMDSTATE* state) {
  try {
  if (state == nullptr) return E_POINTER;
  *state = ECS_HIDDEN;
  if (items == nullptr) return S_OK;
  Policy policy;
  if (!LoadCurrentPolicy(&policy, nullptr)) return S_OK;
  Selection selection;
  if (!GatherFromShellItemArray(items, &selection)) return S_OK;
  MenuModel model;
  if (!BuildMenuModel(policy, selection, policy.language, &model) || model.Empty()) return S_OK;
  *state = ECS_ENABLED;
  return S_OK;
  } catch (const std::bad_alloc&) {
    return E_OUTOFMEMORY;
  } catch (...) {
    return E_FAIL;
  }
}

HRESULT STDMETHODCALLTYPE ExplorerCommandRoot::Invoke(IShellItemArray*, IBindCtx*) { return E_NOTIMPL; }

HRESULT STDMETHODCALLTYPE ExplorerCommandRoot::GetFlags(EXPCMDFLAGS* flags) {
  if (flags == nullptr) return E_POINTER;
  *flags = ECF_HASSUBCOMMANDS;
  return S_OK;
}

HRESULT STDMETHODCALLTYPE ExplorerCommandRoot::EnumSubCommands(IEnumExplorerCommand** enumerator) {
  try {
  if (enumerator == nullptr) return E_POINTER;
  *enumerator = nullptr;
  Policy policy;
  std::vector<IExplorerCommand*> leaves;
  if (LoadCurrentPolicy(&policy, nullptr)) {
    std::shared_ptr<const Policy> snapshot = std::make_shared<Policy>(policy);
    std::vector<std::size_t> indices;
    if (BuildPolicyCommandList(policy, &indices, nullptr)) {
      bool haveAny = false;
      int lastGroupOrder = 0;
      bool pendingSeparator = false;
      for (std::size_t index : indices) {
        if (index >= kCommandCount) continue;
        const Command& command = kCommands[index];
        const Group* group = GroupById(command.group);
        if (group == nullptr) continue;
        if (haveAny && group->order != lastGroupOrder && group->separator_before) pendingSeparator = true;
        if (command.params == ParamKind::OpenType) {
          // Explorer does not support nested subcommands inside an
          // IExplorerCommand root's subcommands, so verified open types are
          // flattened into direct children with the combined label.
          bool emitted = false;
          for (std::size_t i = 0; i < kOpenTypeCount; ++i) {
            // All 8 catalog open types are presented; unverified ones are
            // disabled by GetState and never invoked (not silently deleted).
            ExplorerCommandLeaf* leaf = new (std::nothrow) ExplorerCommandLeaf(index, true, i, snapshot, !emitted && pendingSeparator);
            if (leaf == nullptr) break;
            leaves.push_back(static_cast<IExplorerCommand*>(leaf));
            emitted = true;
          }
          if (emitted) {
            haveAny = true;
            lastGroupOrder = group->order;
            pendingSeparator = false;
          }
        } else {
          ExplorerCommandLeaf* leaf = new (std::nothrow) ExplorerCommandLeaf(index, false, 0, snapshot, pendingSeparator);
          if (leaf == nullptr) continue;
          leaves.push_back(static_cast<IExplorerCommand*>(leaf));
          haveAny = true;
          lastGroupOrder = group->order;
          pendingSeparator = false;
        }
      }
    }
  }
  EnumExplorerCommands* result = new (std::nothrow) EnumExplorerCommands(leaves);
  if (result == nullptr) {
    for (IExplorerCommand* leaf : leaves) {
      if (leaf != nullptr) leaf->Release();
    }
    return E_OUTOFMEMORY;
  }
  // EnumExplorerCommands took its own references; release the construction
  // references held by this function.
  for (IExplorerCommand* leaf : leaves) {
    if (leaf != nullptr) leaf->Release();
  }
  *enumerator = static_cast<IEnumExplorerCommand*>(result);
  return S_OK;
  } catch (const std::bad_alloc&) {
    return E_OUTOFMEMORY;
  } catch (...) {
    return E_FAIL;
  }
}

}  // namespace shell
}  // namespace mygozip
