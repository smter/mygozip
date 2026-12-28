#include "selection.h"

#include <windows.h>

#include "table_access.h"
#include "text.h"

namespace mygozip {
namespace shell {

namespace {

bool IsSeparator(wchar_t c) { return c == L'\\' || c == L'/'; }

}  // namespace

std::wstring Selection::FinalComponent(const std::wstring& path) {
  std::size_t end = path.size();
  while (end > 0 && IsSeparator(path[end - 1])) --end;
  std::size_t begin = end;
  while (begin > 0 && !IsSeparator(path[begin - 1])) --begin;
  return path.substr(begin, end - begin);
}

std::wstring Selection::ParentFolderName(const std::wstring& path) {
  // Name of the directory that contains the final path component. A drive
  // root or UNC share root has no usable folder name and yields empty.
  std::size_t end = path.size();
  while (end > 0 && IsSeparator(path[end - 1])) --end;
  if (end == 0) return L"";
  std::size_t lastStart = end;
  while (lastStart > 0 && !IsSeparator(path[lastStart - 1])) --lastStart;
  if (lastStart == 0) return L"";
  std::size_t parentEnd = lastStart - 1;  // exclusive
  while (parentEnd > 0 && IsSeparator(path[parentEnd - 1])) --parentEnd;
  if (parentEnd == 0) return L"";
  std::size_t begin = parentEnd;
  while (begin > 0 && !IsSeparator(path[begin - 1])) --begin;
  const std::wstring name = path.substr(begin, parentEnd - begin);
  if (name.empty()) return L"";
  if (name.size() == 2 && name[1] == L':') return L"";  // drive root "C:"
  return name;
}

std::wstring Selection::StripOneFinalExtension(const std::wstring& name) {
  const std::size_t dot = name.find_last_of(L'.');
  if (dot == std::wstring::npos || dot == 0) return name;
  return name.substr(0, dot);
}

bool Selection::MatchesReadableExtension(const std::wstring& finalComponent) {
  if (finalComponent.empty()) return false;
  for (std::size_t i = 0; i < kReadableExtensionCount; ++i) {
    const char* token = kReadableExtensions[i];
    if (token == nullptr || token[0] == '\0') continue;
    std::wstring wideToken;
    if (!Utf8ToWide(std::string(token), &wideToken)) continue;
    if (finalComponent.size() <= wideToken.size()) continue;
    const std::size_t dotIndex = finalComponent.size() - wideToken.size() - 1;
    if (finalComponent[dotIndex] != L'.') continue;
    if (EqualsIgnoreAsciiCase(finalComponent.substr(dotIndex + 1), wideToken)) return true;
  }
  return false;
}

bool Selection::HasReadableArchiveExtension(const std::wstring& path) {
  return MatchesReadableExtension(FinalComponent(path));
}

void Selection::EnsureAttributes() const {
  if (attrsLoaded_) return;
  attrsLoaded_ = true;
  attrs_.assign(paths.size(), kUnknown);
  for (std::size_t i = 0; i < paths.size(); ++i) {
    const DWORD attributes = GetFileAttributesW(paths[i].c_str());
    if (attributes == INVALID_FILE_ATTRIBUTES) {
      attrs_[i] = kMissing;
    } else if ((attributes & FILE_ATTRIBUTE_DIRECTORY) != 0) {
      attrs_[i] = kDirectory;
    } else {
      attrs_[i] = kFile;
    }
  }
}

std::uint8_t Selection::AttributeState(std::size_t index) const {
  EnsureAttributes();
  if (index >= attrs_.size()) return kUnknown;
  return attrs_[index];
}

bool Selection::IsDirectory(std::size_t index) const {
  return AttributeState(index) == kDirectory;
}

bool Selection::AllArchives() const {
  if (nonFs || oversize || paths.empty()) return false;
  EnsureAttributes();
  for (std::size_t i = 0; i < paths.size(); ++i) {
    if (attrs_[i] != kFile) return false;  // must exist and not be a directory
    if (!HasReadableArchiveExtension(paths[i])) return false;
  }
  return true;
}

bool Selection::SingleRegularFile() const {
  if (nonFs || oversize || paths.size() != 1) return false;
  return AttributeState(0) == kFile;
}

std::wstring Selection::ArchiveBase() const {
  if (!SingleArchive()) return L"";
  const std::wstring name = FinalComponent(paths[0]);
  if (name.empty()) return L"";
  return StripOneFinalExtension(name);
}

std::wstring Selection::SelectionBase() const {
  if (nonFs || paths.empty()) return L"";
  if (paths.size() == 1) {
    const std::wstring name = FinalComponent(paths[0]);
    if (name.empty()) return L"";
    if (IsDirectory(0)) return name;
    return StripOneFinalExtension(name);
  }
  const std::wstring parentName = ParentFolderName(paths[0]);
  return parentName;
}

}  // namespace shell
}  // namespace mygozip
