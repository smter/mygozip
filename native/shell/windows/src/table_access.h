// Single access point for the compiled shell menu table.
//
// Production builds include the unified generated header from task-153 at
// native/shell/generated/shell_menu_win.h. There is deliberately NO fallback
// table in normal builds: if the generated header is missing, compilation
// fails. Only a build with -DMYGOZIP_SHELL_TESTING includes the private test
// fixture header (generated into tmp/windows-native-shell/fixture and passed
// on the include path); it mirrors the generated symbols and is never part of
// a shipped DLL.
#pragma once

#if defined(MYGOZIP_SHELL_USE_GENERATED)
#include "../../generated/shell_menu_win.h"
#elif defined(MYGOZIP_SHELL_TESTING)
#include "fixture_shell_menu_win.h"
#else
#include "../../generated/shell_menu_win.h"
#endif

#include <cstddef>
#include <cstring>

namespace mygozip {
namespace shell {

inline std::size_t CommandIndexById(const char* id) {
  if (id == nullptr) return kCommandCount;
  for (std::size_t i = 0; i < kCommandCount; ++i) {
    if (std::strcmp(kCommands[i].id, id) == 0) return i;
  }
  return kCommandCount;
}

inline const OpenType* OpenTypeByValue(const char* value) {
  if (value == nullptr) return nullptr;
  for (std::size_t i = 0; i < kOpenTypeCount; ++i) {
    if (std::strcmp(kOpenTypes[i].value, value) == 0) return &kOpenTypes[i];
  }
  return nullptr;
}

inline const Group* GroupById(const char* id) {
  if (id == nullptr) return nullptr;
  for (std::size_t i = 0; i < kGroupCount; ++i) {
    if (std::strcmp(kGroups[i].id, id) == 0) return &kGroups[i];
  }
  return nullptr;
}

inline bool IsKnownSurface(const char* id) {
  if (id == nullptr) return false;
  for (std::size_t i = 0; i < kSurfaceCount; ++i) {
    if (std::strcmp(kSurfaces[i].id, id) == 0) return true;
  }
  return false;
}

}  // namespace shell
}  // namespace mygozip
