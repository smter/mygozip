#include "gather.h"

#include <windows.h>
#include <objidl.h>
#include <shlobj.h>
#include <shobjidl.h>
#include <shellapi.h>

#include <algorithm>

#include "table_access.h"

namespace mygozip {
namespace shell {

bool GatherFromDataObject(IDataObject* data, Selection* out) {
  if (out == nullptr) return false;
  *out = Selection();
  if (data == nullptr) return false;
  FORMATETC fe;
  fe.cfFormat = static_cast<CLIPFORMAT>(CF_HDROP);
  fe.ptd = nullptr;
  fe.dwAspect = DVASPECT_CONTENT;
  fe.lindex = -1;
  fe.tymed = TYMED_HGLOBAL;
  STGMEDIUM stg;
  stg.tymed = TYMED_NULL;
  if (data->GetData(&fe, &stg) != S_OK) return false;
  if (stg.tymed != TYMED_HGLOBAL || stg.hGlobal == nullptr) {
    ReleaseStgMedium(&stg);
    return false;
  }
  HDROP drop = static_cast<HDROP>(stg.hGlobal);
  const UINT rawCount = DragQueryFileW(drop, 0xFFFFFFFFu, nullptr, 0);
  if (rawCount == 0) {
    ReleaseStgMedium(&stg);
    return false;
  }
  const std::size_t limit = std::min<std::size_t>(rawCount, static_cast<std::size_t>(kMaxPaths) + 1);
  out->oversize = rawCount > static_cast<UINT>(kMaxPaths);
  for (std::size_t i = 0; i < limit; ++i) {
    const UINT needed = DragQueryFileW(drop, static_cast<UINT>(i), nullptr, 0);
    if (needed == 0) {
      out->nonFs = true;
      continue;
    }
    std::wstring path(static_cast<std::size_t>(needed) + 1, L'\0');
    const UINT written = DragQueryFileW(drop, static_cast<UINT>(i), &path[0], needed + 1);
    if (written == 0 || written > needed) {
      out->nonFs = true;
      continue;
    }
    path.resize(written);
    out->paths.push_back(std::move(path));
  }
  ReleaseStgMedium(&stg);
  return true;
}

bool GatherFromShellItemArray(IShellItemArray* items, Selection* out) {
  if (out == nullptr) return false;
  *out = Selection();
  if (items == nullptr) return false;
  DWORD count = 0;
  if (FAILED(items->GetCount(&count)) || count == 0) return false;
  out->oversize = count > static_cast<DWORD>(kMaxPaths);
  const std::size_t limit = std::min<std::size_t>(count, static_cast<std::size_t>(kMaxPaths) + 1);
  for (std::size_t i = 0; i < limit; ++i) {
    IShellItem* item = nullptr;
    if (FAILED(items->GetItemAt(static_cast<DWORD>(i), &item)) || item == nullptr) {
      out->nonFs = true;
      continue;
    }
    PWSTR name = nullptr;
    const HRESULT hr = item->GetDisplayName(SIGDN_FILESYSPATH, &name);
    if (FAILED(hr) || name == nullptr) {
      out->nonFs = true;
      item->Release();
      continue;
    }
    std::wstring path(name);
    CoTaskMemFree(name);
    item->Release();
    if (path.empty()) {
      out->nonFs = true;
      continue;
    }
    out->paths.push_back(std::move(path));
  }
  return true;
}

}  // namespace shell
}  // namespace mygozip
