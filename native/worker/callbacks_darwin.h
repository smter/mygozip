#ifndef MYGOZIP_WORKER_CALLBACKS_H
#define MYGOZIP_WORKER_CALLBACKS_H

#include <stdint.h>
#include "NanaZipEngine.h"

#ifdef __cplusplus
extern "C" {
#endif

void mygo_fill_callbacks(NZCallbacks *callbacks, void *context);
void mygo_fill_output_callbacks(NZOutputCallbacks *callbacks, void *context);

#ifdef __cplusplus
}
#endif

#endif
