/* Minimal winioctl.h for NanaZip.Codecs on POSIX. The WOF handler only
 * needs the WIM provider SHA-1 size; it parses the stream itself and never
 * issues a Win32 device control request. */
#ifndef MYGOZIP_NANAZIP_CODECS_POSIX_WINIOCTL_H
#define MYGOZIP_NANAZIP_CODECS_POSIX_WINIOCTL_H

#include <Windows.h>

#define WIM_PROVIDER_HASH_SIZE 20

#endif
