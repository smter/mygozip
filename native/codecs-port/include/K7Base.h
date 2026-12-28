/*
 * POSIX subset of NanaZip's K7Base public interface used by NanaZip.Codecs.
 *
 * The Windows K7BaseHash API is backed by BCrypt. On POSIX this module
 * implements the same handles and algorithms with real hash code:
 * MD2/MD4/MD5 in native/codecs-port/src/k7base_hash_posix.cpp, and
 * SHA-1/SHA-256/SHA-384/SHA-512 from 7-Zip's public-domain C sources.
 * The declaration order and enum values copy NanaZip/K7Base/K7Base.h (MIT).
 */

#ifndef K7_BASE
#define K7_BASE

#include <Mile.Mobility.Portable.Types.h>

#ifndef EXTERN_C
#ifdef __cplusplus
#define EXTERN_C extern "C"
#else
#define EXTERN_C extern
#endif
#endif

#ifndef _In_
#define _In_
#define _Out_
#define _Inout_
#define _In_opt_
#define _Out_opt_
#define _Inout_opt_
#endif

#ifndef K7_BASE_HASH
#define K7_BASE_HASH

typedef enum _K7_BASE_HASH_ALGORITHM_TYPE {
    K7_BASE_HASH_ALGORITHM_MD2 = 0,
    K7_BASE_HASH_ALGORITHM_MD4 = 1,
    K7_BASE_HASH_ALGORITHM_MD5 = 2,
    K7_BASE_HASH_ALGORITHM_SHA1 = 3,
    K7_BASE_HASH_ALGORITHM_SHA256 = 4,
    K7_BASE_HASH_ALGORITHM_SHA384 = 5,
    K7_BASE_HASH_ALGORITHM_SHA512 = 6,
    K7_BASE_HASH_ALGORITHM_MAXIMUM
} K7_BASE_HASH_ALGORITHM_TYPE, *PK7_BASE_HASH_ALGORITHM_TYPE;

MO_DECLARE_HANDLE(K7_BASE_HASH_HANDLE);
typedef K7_BASE_HASH_HANDLE *PK7_BASE_HASH_HANDLE;

EXTERN_C MO_RESULT MOAPI K7BaseHashCreate(
    _Inout_ PK7_BASE_HASH_HANDLE HashHandle,
    _In_ K7_BASE_HASH_ALGORITHM_TYPE Algorithm,
    _In_opt_ MO_POINTER SecretBuffer,
    _In_ MO_UINT32 SecretSize);

EXTERN_C MO_RESULT MOAPI K7BaseHashDestroy(
    _Inout_opt_ K7_BASE_HASH_HANDLE HashHandle);

EXTERN_C MO_RESULT MOAPI K7BaseHashUpdate(
    _Inout_ K7_BASE_HASH_HANDLE HashHandle,
    _In_ MO_POINTER InputBuffer,
    _In_ MO_UINT32 InputSize);

EXTERN_C MO_RESULT MOAPI K7BaseHashFinal(
    _Inout_ K7_BASE_HASH_HANDLE HashHandle,
    _Out_ MO_POINTER OutputBuffer,
    _In_ MO_UINT32 OutputSize);

EXTERN_C MO_RESULT MOAPI K7BaseHashGetSize(
    _In_ K7_BASE_HASH_HANDLE HashHandle,
    _Out_ PMO_UINT32 HashSize);

EXTERN_C MO_RESULT MOAPI K7BaseHashDuplicate(
    _In_ K7_BASE_HASH_HANDLE SourceHashHandle,
    _Out_ PK7_BASE_HASH_HANDLE DestinationHashHandle);

#endif /* !K7_BASE_HASH */

#ifndef K7_BASE_POLICIES
#define K7_BASE_POLICIES

EXTERN_C MO_BOOL MOAPI K7BaseGetAllowedHandlerPolicy(
    _In_ MO_CONSTANT_STRING Name);
EXTERN_C MO_BOOL MOAPI K7BaseGetAllowedCodecPolicy(
    _In_ MO_CONSTANT_STRING Name);
EXTERN_C MO_UINT32 MOAPI K7BaseGetWriteZoneIdExtractPolicy();
EXTERN_C MO_RESULT MOAPI K7BaseDisableDynamicCodeGeneration();
EXTERN_C MO_RESULT MOAPI K7BaseDisableChildProcessCreation();
EXTERN_C MO_RESULT MOAPI K7BaseInitialize();

#endif /* !K7_BASE_POLICIES */

#endif /* !K7_BASE */
