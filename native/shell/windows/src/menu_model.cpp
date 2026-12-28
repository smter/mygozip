#include "menu_model.h"

#include <algorithm>
#include <utility>

#include "text.h"

namespace mygozip {
namespace shell {

namespace {

bool ToWide(const char* utf8, std::wstring* out) {
  out->clear();
  if (utf8 == nullptr) return false;
  return Utf8ToWide(std::string(utf8), out);
}

std::size_t ReplaceAll(std::wstring* text, const std::wstring& from, const std::wstring& to) {
  std::size_t count = 0;
  if (from.empty()) return 0;
  std::size_t pos = 0;
  while ((pos = text->find(from, pos)) != std::wstring::npos) {
    text->replace(pos, from.size(), to);
    pos += to.size();
    ++count;
  }
  return count;
}

bool BuildOpenTypeItems(const Command& command, Language language, std::vector<OpenTypeItem>* out) {
  out->clear();
  if (command.params != ParamKind::OpenType) return false;
  for (std::size_t i = 0; i < kOpenTypeCount; ++i) {
    const OpenType& openType = kOpenTypes[i];
    std::wstring label;
    if (!ToWide(language == Language::ZhHans ? openType.label.zh_hans : openType.label.en, &label)) continue;
    if (label.empty()) {
      // Fall back to the literal value only for non-empty values; the empty
      // automatic value always has a label in the generated table.
      if (!ToWide(openType.value, &label) || label.empty()) continue;
    }
    OpenTypeItem item;
    item.openType = &openType;
    item.label = std::move(label);
    item.selectable = openType.verified;
    out->push_back(std::move(item));
  }
  return !out->empty();
}

struct Candidate {
  std::size_t index;
  int groupOrder;
  int commandOrder;
  const Group* group;
};

}  // namespace

bool SelectionSatisfies(SelectionPredicate predicate, const Selection& selection) {
  switch (predicate) {
    case SelectionPredicate::Any:
      return selection.AnyFs();
    case SelectionPredicate::AllArchives:
      return selection.AllArchives();
    case SelectionPredicate::SingleArchive:
      return selection.SingleArchive();
    case SelectionPredicate::SingleRegularFile:
      return selection.SingleRegularFile();
  }
  return false;
}

std::wstring Localized(const LocalizedLabel& label, Language language) {
  std::wstring out;
  const char* text = language == Language::ZhHans ? label.zh_hans : label.en;
  if (!ToWide(text, &out)) return L"";
  return out;
}

std::wstring CommandLabel(const Command& command, const Selection& selection, Language language) {
  std::wstring label = Localized(command.label, language);
  if (label.empty()) return L"";
  if (command.label_argument == LabelArgument::None) return label;

  std::wstring argument;
  switch (command.label_argument) {
    case LabelArgument::ArchiveBase:
      argument = selection.ArchiveBase();
      break;
    case LabelArgument::SelectionBase:
      argument = selection.SelectionBase();
      break;
    case LabelArgument::None:
    default:
      break;
  }
  if (argument.empty()) {
    // The generated localized fallback replaces the placeholder itself (it
    // is not a complete label); the template keeps its quoting/frame.
    argument = Localized(command.label_fallback, language);
  }
  if (argument.empty()) return L"";
  ReplaceAll(&label, L"%s", argument);
  return label;
}

std::wstring DisabledOpenTypeReason(Language language) {
  return language == Language::ZhHans
             ? L"此构建不可用：该打开类型尚未验证，无法执行。"
             : L"Not available in this build: this open type is not verified yet.";
}

std::wstring OpenWithFlatLabel(const Command& command, const OpenType& openType, Language language) {
  std::wstring commandLabel = Localized(command.label, language);
  std::wstring openTypeLabel = Localized(openType.label, language);
  if (openTypeLabel.empty()) {
    if (!ToWide(openType.value, &openTypeLabel)) openTypeLabel.clear();
  }
  if (commandLabel.empty()) return openTypeLabel;
  if (openTypeLabel.empty()) return commandLabel;
  return commandLabel + (language == Language::ZhHans ? L"\uFF1A" : L": ") + openTypeLabel;
}

bool BuildPolicyCommandList(const Policy& policy, std::vector<std::size_t>* out, int* outGroupOrder) {
  if (out == nullptr) return false;
  out->clear();
  if (outGroupOrder != nullptr) *outGroupOrder = 0;
  std::vector<Candidate> candidates;
  candidates.reserve(kCommandCount);
  for (std::size_t i = 0; i < kCommandCount; ++i) {
    const Command& command = kCommands[i];
    const Group* group = GroupById(command.group);
    if (group == nullptr) continue;  // unknown group: fail closed for this entry
    candidates.push_back(Candidate{i, group->order, command.order, group});
  }
  std::stable_sort(candidates.begin(), candidates.end(), [](const Candidate& a, const Candidate& b) {
    if (a.groupOrder != b.groupOrder) return a.groupOrder < b.groupOrder;
    return a.commandOrder < b.commandOrder;
  });
  for (const Candidate& candidate : candidates) {
    const Command& command = kCommands[candidate.index];
    if (!policy.Has(candidate.index)) continue;
    if (command.legacy_only && !policy.legacyExtras) continue;
    out->push_back(candidate.index);
  }
  if (!out->empty() && outGroupOrder != nullptr) {
    *outGroupOrder = candidates.front().groupOrder;
  }
  return true;
}

bool BuildMenuModel(const Policy& policy, const Selection& selection, Language language, MenuModel* out) {
  if (out == nullptr) return false;
  out->items.clear();
  std::vector<Candidate> candidates;
  candidates.reserve(kCommandCount);
  for (std::size_t i = 0; i < kCommandCount; ++i) {
    const Command& command = kCommands[i];
    const Group* group = GroupById(command.group);
    if (group == nullptr) continue;
    candidates.push_back(Candidate{i, group->order, command.order, group});
  }
  std::stable_sort(candidates.begin(), candidates.end(), [](const Candidate& a, const Candidate& b) {
    if (a.groupOrder != b.groupOrder) return a.groupOrder < b.groupOrder;
    return a.commandOrder < b.commandOrder;
  });

  bool haveVisible = false;
  int lastGroupOrder = 0;
  for (const Candidate& candidate : candidates) {
    const Command& command = kCommands[candidate.index];
    if (!policy.Has(candidate.index)) continue;
    if (command.legacy_only && !policy.legacyExtras) continue;
    if (!SelectionSatisfies(command.selection, selection)) continue;

    MenuItem item;
    item.commandIndex = candidate.index;
    item.id = std::wstring();  // filled from ASCII id below
    {
      std::wstring id;
      if (!ToWide(command.id, &id) || id.empty()) continue;
      item.id = id;
    }
    item.groupOrder = candidate.groupOrder;
    item.label = CommandLabel(command, selection, language);
    if (item.label.empty()) continue;

    if (command.params == ParamKind::OpenType) {
      if (!BuildOpenTypeItems(command, language, &item.openTypes)) continue;
      item.kind = MenuItem::Kind::OpenWithSubmenu;
    } else {
      item.kind = MenuItem::Kind::Command;
    }

    if (haveVisible && candidate.groupOrder != lastGroupOrder && candidate.group != nullptr && candidate.group->separator_before) {
      MenuItem separator;
      separator.kind = MenuItem::Kind::Separator;
      separator.groupOrder = candidate.groupOrder;
      out->items.push_back(std::move(separator));
    }
    out->items.push_back(std::move(item));
    haveVisible = true;
    lastGroupOrder = candidate.groupOrder;
  }
  return true;
}

}  // namespace shell
}  // namespace mygozip
