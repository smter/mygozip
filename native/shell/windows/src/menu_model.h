// Pure menu-construction model: generated table + validated policy + selection
// facts -> ordered visible entries (commands, group separators, open-type
// submenu children). No Win32 menu or COM state here, so it is unit-testable.
#pragma once

#include <cstddef>
#include <string>
#include <vector>

#include "policy.h"
#include "selection.h"
#include "table_access.h"

namespace mygozip {
namespace shell {

struct OpenTypeItem {
  const OpenType* openType = nullptr;
  std::wstring label;
  bool selectable = false;  // generated verified flag; unverified entries are shown disabled only
};

struct MenuItem {
  enum class Kind { Command, Separator, OpenWithSubmenu };
  Kind kind = Kind::Command;
  std::size_t commandIndex = 0;
  std::wstring id;     // ASCII command ID; empty for Separator
  std::wstring label;  // localized label with placeholder substituted; empty for Separator
  int groupOrder = 0;
  std::vector<OpenTypeItem> openTypes;  // OpenWithSubmenu children (all 8 catalog entries; unverified selectable=false)
};

struct MenuModel {
  std::vector<MenuItem> items;
  bool Empty() const { return items.empty(); }
};

bool SelectionSatisfies(SelectionPredicate predicate, const Selection& selection);

std::wstring Localized(const LocalizedLabel& label, Language language);
std::wstring CommandLabel(const Command& command, const Selection& selection, Language language);
// Title for a flattened modern (win11.modern) open-with leaf: the command
// label, a localized colon, and the open-type label.
std::wstring OpenWithFlatLabel(const Command& command, const OpenType& openType, Language language);

// Localized reason shown as tooltip/help text for an open type whose
// generated verified flag is false. It is never executable and Invoke refuses
// it; the entry stays visible (disabled) so the full catalog is not silently
// deleted and can become available after a future core verification.
std::wstring DisabledOpenTypeReason(Language language);

// Filters commands by policy membership, legacy rule, and selection predicate
// in generated group/order; inserts separators between consecutive visible
// groups when the later group has separator_before. Returns false only for
// internal failure; an empty model (no visible commands) is also fail-closed
// and is reported as true with an empty items vector.
bool BuildMenuModel(const Policy& policy, const Selection& selection, Language language, MenuModel* out);

// Same filtering for the command list without a selection (used by
// IExplorerCommand::EnumSubCommands). Only policy/legacy filtering; predicates
// are evaluated later by GetState with the real selection.
bool BuildPolicyCommandList(const Policy& policy, std::vector<std::size_t>* out, int* outGroupOrder);

}  // namespace shell
}  // namespace mygozip
