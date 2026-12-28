// Production-DLL smoke check (no test hooks). Loads MyGoZipShell.dll, verifies
// the export surface has no test hooks, creates both COM classes through
// DllGetClassObject, and checks fail-closed behaviour with no policy present in
// the private Wine prefix (legacy QueryContextMenu inserts nothing; modern
// root is hidden and enumerates no subcommands). It never writes HKCU.
#include <windows.h>
#include <objbase.h>
#include <objidl.h>
#include <shlobj.h>
#include <shobjidl.h>

#include <cstdio>
#include <cstring>
#include <string>
#include <vector>

#include <guids.h>

using namespace mygozip::shell;

static int g_checks = 0;
static int g_failures = 0;
static void Check(bool cond, const char* name) {
  ++g_checks;
  if (!cond) {
    ++g_failures;
    std::printf("FAIL: %s\n", name);
  }
}

class MinimalDataObject final : public IDataObject {
 public:
  explicit MinimalDataObject(const std::wstring& path) : path_(path) {}
  HRESULT STDMETHODCALLTYPE QueryInterface(REFIID riid, void** ppv) override {
    if (ppv == nullptr) return E_POINTER;
    if (riid == IID_IUnknown || riid == IID_IDataObject) {
      *ppv = static_cast<IDataObject*>(this);
      AddRef();
      return S_OK;
    }
    *ppv = nullptr;
    return E_NOINTERFACE;
  }
  ULONG STDMETHODCALLTYPE AddRef() override { return static_cast<ULONG>(InterlockedIncrement(&ref_)); }
  ULONG STDMETHODCALLTYPE Release() override {
    const LONG c = InterlockedDecrement(&ref_);
    if (c == 0) delete this;
    return static_cast<ULONG>(c);
  }
  HRESULT STDMETHODCALLTYPE GetData(FORMATETC* format, STGMEDIUM* medium) override {
    if (format == nullptr || medium == nullptr) return E_POINTER;
    if (format->cfFormat != CF_HDROP || format->tymed != TYMED_HGLOBAL) return DV_E_FORMATETC;
    const std::size_t bytes = sizeof(DROPFILES) + (path_.size() + 2) * sizeof(wchar_t);
    HGLOBAL h = GlobalAlloc(GHND, bytes);
    if (h == nullptr) return E_OUTOFMEMORY;
    DROPFILES* drop = static_cast<DROPFILES*>(GlobalLock(h));
    if (drop == nullptr) {
      GlobalFree(h);
      return E_OUTOFMEMORY;
    }
    drop->pFiles = sizeof(DROPFILES);
    drop->fWide = TRUE;
    wchar_t* out = reinterpret_cast<wchar_t*>(reinterpret_cast<BYTE*>(drop) + sizeof(DROPFILES));
    std::memcpy(out, path_.c_str(), (path_.size() + 1) * sizeof(wchar_t));
    out[path_.size() + 1] = L'\0';
    GlobalUnlock(h);
    medium->tymed = TYMED_HGLOBAL;
    medium->hGlobal = h;
    medium->pUnkForRelease = nullptr;
    return S_OK;
  }
  HRESULT STDMETHODCALLTYPE GetDataHere(FORMATETC*, STGMEDIUM*) override { return E_NOTIMPL; }
  HRESULT STDMETHODCALLTYPE QueryGetData(FORMATETC*) override { return E_NOTIMPL; }
  HRESULT STDMETHODCALLTYPE GetCanonicalFormatEtc(FORMATETC*, FORMATETC*) override { return E_NOTIMPL; }
  HRESULT STDMETHODCALLTYPE SetData(FORMATETC*, STGMEDIUM*, BOOL) override { return E_NOTIMPL; }
  HRESULT STDMETHODCALLTYPE EnumFormatEtc(DWORD, IEnumFORMATETC**) override { return E_NOTIMPL; }
  HRESULT STDMETHODCALLTYPE DAdvise(FORMATETC*, DWORD, IAdviseSink*, DWORD*) override { return OLE_E_ADVISENOTSUPPORTED; }
  HRESULT STDMETHODCALLTYPE DUnadvise(DWORD) override { return OLE_E_ADVISENOTSUPPORTED; }
  HRESULT STDMETHODCALLTYPE EnumDAdvise(IEnumSTATDATA**) override { return OLE_E_ADVISENOTSUPPORTED; }

 private:
  LONG ref_ = 1;
  std::wstring path_;
};

int main(int argc, char** argv) {
  CoInitializeEx(nullptr, COINIT_APARTMENTTHREADED);
  std::wstring dllPath;
  if (argc > 1) {
    const int len = MultiByteToWideChar(CP_UTF8, 0, argv[1], -1, nullptr, 0);
    dllPath.assign(static_cast<std::size_t>(len > 0 ? len - 1 : 0), L'\0');
    if (len > 0) MultiByteToWideChar(CP_UTF8, 0, argv[1], -1, &dllPath[0], len);
  } else {
    wchar_t exe[32768];
    const DWORD n = GetModuleFileNameW(nullptr, exe, 32767);
    std::wstring exePath(exe, n);
    const std::size_t pos = exePath.find_last_of(L"\\/");
    dllPath = exePath.substr(0, pos + 1) + L"MyGoZipShell.dll";
  }
  HMODULE module = LoadLibraryW(dllPath.c_str());
  Check(module != nullptr, "production DLL loads");
  if (module == nullptr) {
    std::printf("LoadLibrary error=%lu path=%ls\n", static_cast<unsigned long>(GetLastError()), dllPath.c_str());
    return 2;
  }
  auto getClassObject = reinterpret_cast<HRESULT(STDAPICALLTYPE*)(REFCLSID, REFIID, LPVOID*)>(reinterpret_cast<void*>(GetProcAddress(module, "DllGetClassObject")));
  auto canUnloadNow = reinterpret_cast<HRESULT(STDAPICALLTYPE*)()>(reinterpret_cast<void*>(GetProcAddress(module, "DllCanUnloadNow")));
  Check(getClassObject != nullptr && canUnloadNow != nullptr, "production exports DllGetClassObject/DllCanUnloadNow");
  Check(GetProcAddress(module, "MyGoZipShell_TestSetPolicyText") == nullptr, "production DLL has no policy test hook");
  Check(GetProcAddress(module, "MyGoZipShell_TestSetLaunchCapture") == nullptr, "production DLL has no launch capture hook");
  Check(GetProcAddress(module, "DllRegisterServer") == nullptr, "production DLL has no DllRegisterServer");

  // Unknown CLSID is rejected.
  {
    IClassFactory* junk = nullptr;
    const HRESULT hr = getClassObject(kLegacyContextMenuClsidGuid, IID_IClassFactory, nullptr);
    Check(FAILED(hr), "null ppv rejected");
    (void)junk;
  }

  // Legacy class: no policy in the private prefix -> no menu inserted.
  {
    IClassFactory* factory = nullptr;
    const HRESULT cr = getClassObject(kLegacyContextMenuClsidGuid, IID_IClassFactory, reinterpret_cast<void**>(&factory));
    Check(SUCCEEDED(cr) && factory != nullptr, "legacy factory created");
    if (factory != nullptr) {
      IShellExtInit* init = nullptr;
      Check(SUCCEEDED(factory->CreateInstance(nullptr, IID_IShellExtInit, reinterpret_cast<void**>(&init))) && init != nullptr, "legacy handler created");
      if (init != nullptr) {
        IContextMenu* menu = nullptr;
        Check(SUCCEEDED(init->QueryInterface(IID_IContextMenu, reinterpret_cast<void**>(&menu))) && menu != nullptr, "legacy IContextMenu available");
        if (menu != nullptr) {
          MinimalDataObject* data = new MinimalDataObject(L"C:\\x\\a.7z");
          init->Initialize(nullptr, data, nullptr);
          HMENU host = CreatePopupMenu();
          const HRESULT qr = menu->QueryContextMenu(host, 0, 100, 200, CMF_NORMAL);
          Check(SUCCEEDED(qr) && HRESULT_CODE(qr) == 0, "legacy no-policy QueryContextMenu inserts no commands");
          Check(GetMenuItemCount(host) == 0, "legacy no-policy host menu unchanged");
          DestroyMenu(host);
          data->Release();
          menu->Release();
        }
        init->Release();
      }
      factory->Release();
    }
  }

  // Modern class: no policy -> hidden root, empty enumeration, title OK.
  {
    IClassFactory* factory = nullptr;
    const HRESULT cr = getClassObject(kModernExplorerCommandClsidGuid, IID_IClassFactory, reinterpret_cast<void**>(&factory));
    Check(SUCCEEDED(cr) && factory != nullptr, "modern factory created");
    if (factory != nullptr) {
      IExplorerCommand* root = nullptr;
      Check(SUCCEEDED(factory->CreateInstance(nullptr, IID_IExplorerCommand, reinterpret_cast<void**>(&root))) && root != nullptr, "modern root created");
      if (root != nullptr) {
        LPWSTR title = nullptr;
        Check(SUCCEEDED(root->GetTitle(nullptr, &title)) && title != nullptr && std::wstring(title) == L"MyGoZip", "modern root title");
        if (title != nullptr) CoTaskMemFree(title);
        EXPCMDSTATE state = ECS_ENABLED;
        Check(SUCCEEDED(root->GetState(nullptr, FALSE, &state)) && state == ECS_HIDDEN, "modern no-policy state hidden");
        IEnumExplorerCommand* enumCmd = nullptr;
        Check(SUCCEEDED(root->EnumSubCommands(&enumCmd)) && enumCmd != nullptr, "modern empty enumeration returned");
        if (enumCmd != nullptr) {
          IExplorerCommand* leaf = nullptr;
          ULONG fetched = 1;
          Check(enumCmd->Next(1, &leaf, &fetched) == S_FALSE && fetched == 0 && leaf == nullptr, "modern no-policy enumerates no leaves");
          enumCmd->Release();
        }
        root->Release();
      }
      factory->Release();
    }
  }

  HRESULT hr = S_FALSE;
  for (int i = 0; i < 10 && hr != S_OK; ++i) hr = canUnloadNow();
  Check(hr == S_OK, "production DllCanUnloadNow S_OK after release");
  FreeLibrary(module);
  CoUninitialize();
  std::printf("prod-smoke checks=%d failures=%d\n", g_checks, g_failures);
  if (g_failures != 0) {
    std::printf("RESULT: FAIL\n");
    return 1;
  }
  std::printf("RESULT: PASS\n");
  return 0;
}
