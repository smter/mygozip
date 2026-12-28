#include "module.h"

#include <vector>

namespace mygozip {
namespace shell {

HINSTANCE g_module = nullptr;

namespace {
volatile LONG g_objectCount = 0;
}  // namespace

void ModuleObjectCreated() { InterlockedIncrement(&g_objectCount); }
void ModuleObjectDestroyed() { InterlockedDecrement(&g_objectCount); }
LONG ModuleObjectCount() { return InterlockedCompareExchange(const_cast<LONG*>(&g_objectCount), 0, 0); }

bool GetDllPath(std::wstring* out) {
  if (out == nullptr) return false;
  out->clear();
  std::vector<wchar_t> buffer(MAX_PATH, L'\0');
  for (;;) {
    const DWORD written = GetModuleFileNameW(g_module, buffer.data(), static_cast<DWORD>(buffer.size()));
    if (written == 0) return false;
    if (written < buffer.size()) {
      out->assign(buffer.data(), written);
      return !out->empty();
    }
    if (buffer.size() >= 32768) return false;
    buffer.resize(buffer.size() * 2);
  }
}

}  // namespace shell
}  // namespace mygozip
