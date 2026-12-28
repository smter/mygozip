// Selection facts used by the lightweight native menu filter.
//
// The DLL does not inspect archive contents, read archives, or implement
// command availability. It only classifies the shell selection (is it a
// non-empty filesystem selection, are the items readable-archive extensions
// per the generated table, is a single item a directory) and applies the
// generated selection predicate. The app re-resolves the real command.
#pragma once

#include <cstddef>
#include <cstdint>
#include <string>
#include <vector>

namespace mygozip {
namespace shell {

class Selection {
 public:
  std::vector<std::wstring> paths;
  bool oversize = false;  // more than kMaxPaths selected items
  bool nonFs = false;     // at least one item has no filesystem path

  std::size_t Count() const { return paths.size(); }
  bool AnyFs() const { return !nonFs && !paths.empty(); }
  bool AllArchives() const;
  bool SingleArchive() const { return !oversize && !nonFs && paths.size() == 1 && AllArchives(); }
  bool SingleRegularFile() const;

  // Placeholder arguments from the generator contract. Return an empty
  // string when the argument cannot be determined (caller uses fallback).
  std::wstring ArchiveBase() const;
  std::wstring SelectionBase() const;

 private:
  enum : std::uint8_t { kUnknown = 0, kMissing = 1, kFile = 2, kDirectory = 3 };
  mutable bool attrsLoaded_ = false;
  mutable std::vector<std::uint8_t> attrs_;

  void EnsureAttributes() const;
  std::uint8_t AttributeState(std::size_t index) const;
  bool IsDirectory(std::size_t index) const;
  static std::wstring FinalComponent(const std::wstring& path);
  static std::wstring ParentFolderName(const std::wstring& path);
  static std::wstring StripOneFinalExtension(const std::wstring& name);
  static bool MatchesReadableExtension(const std::wstring& finalComponent);
  static bool HasReadableArchiveExtension(const std::wstring& path);
};

}  // namespace shell
}  // namespace mygozip
