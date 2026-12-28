#include "callbacks_darwin.h"
#include <stdlib.h>

extern char *goNzPassword(void *context);
extern int goNzProgress(void *context, uint64_t completed, uint64_t total, const char *path);
extern int goNzOverwrite(void *context, const char *existingPath, uint64_t existingSize,
                         double existingModified, const char *incomingPath,
                         uint64_t incomingSize, double incomingModified);
extern void goNzFailure(void *context, const char *path, const char *message);

// C wrappers keep the Go exported signatures simple (int instead of _Bool and
// a flattened NZFileStamp) and live in a separate C translation unit so the
// Go export preamble stays declaration-only.
static char *cb_password(void *context)
{
    return goNzPassword(context);
}

static bool cb_progress(void *context, uint64_t completed, uint64_t total, const char *path)
{
    return goNzProgress(context, completed, total, path) != 0;
}

static NZOverwriteAnswer cb_overwrite(void *context, const char *existingPath,
                                      NZFileStamp existing, const char *archivePath,
                                      NZFileStamp incoming)
{
    return (NZOverwriteAnswer)goNzOverwrite(context, existingPath, existing.size,
                                             existing.modified, archivePath, incoming.size,
                                             incoming.modified);
}

static void cb_failure(void *context, const char *path, const char *message)
{
    goNzFailure(context, path, message);
}

void mygo_fill_callbacks(NZCallbacks *callbacks, void *context)
{
    callbacks->context = context;
    callbacks->password = cb_password;
    callbacks->progress = cb_progress;
    callbacks->overwrite = cb_overwrite;
    callbacks->failure = cb_failure;
}
