// Converts shell selection objects into a Selection without executing any
// archive or password logic.
#pragma once

#include "selection.h"

struct IDataObject;
struct IShellItemArray;

namespace mygozip {
namespace shell {

bool GatherFromDataObject(IDataObject* data, Selection* out);
bool GatherFromShellItemArray(IShellItemArray* items, Selection* out);

}  // namespace shell
}  // namespace mygozip
