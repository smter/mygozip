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

extern int goNzOutputBegin(void *context, uint32_t index, uint32_t kind,
                           const char *linkTarget, char *error, uint32_t errorSize);
extern int goNzOutputWrite(void *context, const uint8_t *data, uint64_t size,
                           char *error, uint32_t errorSize);
extern int goNzOutputEnd(void *context, uint32_t index, char *error, uint32_t errorSize);
extern void goNzOutputAbort(void *context, uint32_t index);
extern int goNzOutputSeek(void *context, int64_t offset, uint32_t origin,
                          uint64_t *newPosition, char *error, uint32_t errorSize);
extern int goNzOutputTruncate(void *context, uint64_t size, char *error, uint32_t errorSize);

static int cb_output_begin(void *context, uint32_t index, uint32_t kind,
                           const char *linkTarget, char *error, uint32_t errorSize)
{
    return goNzOutputBegin(context, index, kind, linkTarget, error, errorSize);
}

static int cb_output_write(void *context, const uint8_t *data, uint64_t size,
                           char *error, uint32_t errorSize)
{
    return goNzOutputWrite(context, data, size, error, errorSize);
}

static int cb_output_end(void *context, uint32_t index, char *error, uint32_t errorSize)
{
    return goNzOutputEnd(context, index, error, errorSize);
}

static void cb_output_abort(void *context, uint32_t index)
{
    goNzOutputAbort(context, index);
}

static int cb_output_seek(void *context, int64_t offset, uint32_t origin,
                          uint64_t *newPosition, char *error, uint32_t errorSize)
{
    return goNzOutputSeek(context, offset, origin, newPosition, error, errorSize);
}

static int cb_output_truncate(void *context, uint64_t size, char *error, uint32_t errorSize)
{
    return goNzOutputTruncate(context, size, error, errorSize);
}

void mygo_fill_output_callbacks(NZOutputCallbacks *callbacks, void *context)
{
    callbacks->structSize = (uint32_t)sizeof(NZOutputCallbacks);
    callbacks->version = NZ_OUTPUT_CALLBACKS_VERSION;
    callbacks->context = context;
    callbacks->begin_item = cb_output_begin;
    callbacks->write_item = cb_output_write;
    callbacks->end_item = cb_output_end;
    callbacks->abort_item = cb_output_abort;
    callbacks->seek_item = cb_output_seek;
    callbacks->truncate_item = cb_output_truncate;
}
