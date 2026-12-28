/*
 * POSIX compatibility layer for the NanaZip.Codecs module (macOS/Linux).
 *
 * NanaZip.Codecs is written against the Windows COM/7-Zip ABI. The engine
 * loads NanaZip.Codecs.so with dlopen(RTLD_LOCAL), so this header and its
 * companions in native/codecs-port reproduce only the Windows types and
 * entry points that the module actually calls. It is not a Windows API
 * emulation for arbitrary code.
 *
 * Layouts (GUID, IUnknown, PROPVARIANT, IInArchive, IHasher, IHashers) must
 * stay binary-compatible with NanaZip.Core's 7-Zip ABI. Those definitions
 * mirror NanaZip.Core/SevenZip/CPP/Common/MyWindows.h and 7-Zip v23.
 */

#ifndef MYGOZIP_NANAZIP_CODECS_POSIX_WINDOWS_H
#define MYGOZIP_NANAZIP_CODECS_POSIX_WINDOWS_H

#include <cstddef>
#include <cstdint>
#include <cstring>
#include <cwchar>
#include <cwctype>
#include <string>
#include <type_traits>

#ifndef WINAPI
#define WINAPI
#endif
#ifndef EXTERN_C
#ifdef __cplusplus
#define EXTERN_C extern "C"
#else
#define EXTERN_C extern
#endif
#endif
#ifndef STDMETHODCALLTYPE
#define STDMETHODCALLTYPE
#endif
#ifndef STDAPICALLTYPE
#define STDAPICALLTYPE
#endif
#ifndef STDAPI
#define STDAPI EXTERN_C HRESULT STDAPICALLTYPE
#endif

#ifndef _In_
#define _In_
#endif
#ifndef _Out_
#define _Out_
#endif
#ifndef _Inout_
#define _Inout_
#endif
#ifndef _In_opt_
#define _In_opt_
#endif
#ifndef _Out_opt_
#define _Out_opt_
#endif
#ifndef _Inout_opt_
#define _Inout_opt_
#endif
#ifndef _Outptr_
#define _Outptr_
#endif
#ifndef _Outptr_opt_
#define _Outptr_opt_
#endif
#ifndef _In_z_
#define _In_z_
#endif
#ifndef _In_opt_z_
#define _In_opt_z_
#endif
#ifndef UNREFERENCED_PARAMETER
#define UNREFERENCED_PARAMETER(x) (static_cast<void>(x))
#endif
#ifndef ARRAYSIZE
#define ARRAYSIZE(a) (sizeof(a) / sizeof((a)[0]))
#endif

typedef char CHAR;
typedef unsigned char UCHAR;
typedef unsigned char BYTE;
typedef short SHORT;
typedef unsigned short USHORT;
typedef unsigned short WORD;
typedef int BOOL;
typedef short VARIANT_BOOL;
#ifndef TRUE
#define TRUE 1
#endif
#ifndef FALSE
#define FALSE 0
#endif
typedef int32_t LONG;
typedef uint32_t ULONG;
typedef uint32_t DWORD;
typedef int32_t INT;
typedef uint32_t UINT;
typedef int32_t SCODE;
typedef int32_t HRESULT;
typedef int8_t INT8;
typedef uint8_t UINT8;
typedef int16_t INT16;
typedef uint16_t UINT16;
typedef int32_t INT32;
typedef uint32_t UINT32;
typedef int64_t INT64;
typedef uint64_t UINT64;
typedef int64_t LONGLONG;
typedef uint64_t ULONGLONG;
typedef size_t SIZE_T;
typedef size_t *PSIZE_T;
typedef long INT_PTR;
typedef unsigned long UINT_PTR;
typedef long LONG_PTR;
typedef unsigned long DWORD_PTR;
typedef bool BOOLEAN;
typedef void VOID;

typedef struct { int64_t QuadPart; } LARGE_INTEGER;
typedef struct { uint64_t QuadPart; } ULARGE_INTEGER;

typedef char *LPSTR;
typedef const char *LPCSTR;
typedef wchar_t WCHAR;
typedef const wchar_t *LPCWSTR;
typedef wchar_t *LPWSTR;
typedef const wchar_t *LPCWCH;
typedef wchar_t *LPWCH;
typedef WCHAR OLECHAR;
typedef OLECHAR *BSTR;
typedef const OLECHAR *LPCOLESTR;
typedef OLECHAR *LPOLESTR;
typedef const char *LPTSTR;
typedef char *PTSTR;
typedef void *PVOID;
typedef void *LPVOID;
typedef const void *LPCVOID;
typedef BYTE *PBYTE;
typedef BYTE *LPBYTE;
typedef const BYTE *LPCBYTE;
typedef int32_t *PINT32;
typedef uint32_t *PUINT32;
typedef int64_t *PINT64;
typedef uint64_t *PUINT64;
typedef DWORD *PDWORD;
typedef DWORD *LPDWORD;
typedef BOOL *PBOOL;
typedef BOOL *LPBOOL;
typedef LONG *PLONG;
typedef ULONG *PULONG;
typedef UINT *PUINT;
typedef INT *PINT;
typedef void **PPVOID;

typedef struct {
    DWORD dwLowDateTime;
    DWORD dwHighDateTime;
} FILETIME, *PFILETIME, *LPFILETIME;

typedef struct {
    WORD wYear;
    WORD wMonth;
    WORD wDayOfWeek;
    WORD wDay;
    WORD wHour;
    WORD wMinute;
    WORD wSecond;
    WORD wMilliseconds;
} SYSTEMTIME, *PSYSTEMTIME, *LPSYSTEMTIME;

/* Win32 image headers used by the NE/LE readers, matching winnt.h. */
#pragma pack(push, 2)
typedef struct _IMAGE_DOS_HEADER {
    WORD e_magic;
    WORD e_cblp;
    WORD e_cp;
    WORD e_crlc;
    WORD e_cparhdr;
    WORD e_minalloc;
    WORD e_maxalloc;
    WORD e_ss;
    WORD e_sp;
    WORD e_csum;
    WORD e_ip;
    WORD e_cs;
    WORD e_lfarlc;
    WORD e_ovno;
    WORD e_res[4];
    WORD e_oemid;
    WORD e_oeminfo;
    WORD e_res2[10];
    LONG e_lfanew;
} IMAGE_DOS_HEADER, *PIMAGE_DOS_HEADER;

typedef struct _IMAGE_OS2_HEADER {
    WORD ne_magic;
    CHAR ne_ver;
    CHAR ne_rev;
    WORD ne_enttab;
    WORD ne_cbenttab;
    LONG ne_crc;
    WORD ne_flags;
    WORD ne_autodata;
    WORD ne_heap;
    WORD ne_stack;
    LONG ne_csip;
    LONG ne_sssp;
    WORD ne_cseg;
    WORD ne_cmod;
    WORD ne_cbnrestab;
    WORD ne_segtab;
    WORD ne_rsrctab;
    WORD ne_restab;
    WORD ne_modtab;
    WORD ne_imptab;
    LONG ne_nrestab;
    WORD ne_cmovent;
    WORD ne_align;
    WORD ne_cres;
    BYTE ne_exetyp;
    BYTE ne_flagsothers;
    WORD ne_pretthunks;
    WORD ne_psegrefbytes;
    WORD ne_swaparea;
    WORD ne_expver;
} IMAGE_OS2_HEADER, *PIMAGE_OS2_HEADER;

typedef struct _IMAGE_VXD_HEADER {
    WORD e32_magic;
    BYTE e32_border;
    BYTE e32_worder;
    DWORD e32_level;
    WORD e32_cpu;
    WORD e32_os;
    DWORD e32_ver;
    DWORD e32_mflags;
    DWORD e32_mpages;
    DWORD e32_startobj;
    DWORD e32_eip;
    DWORD e32_stackobj;
    DWORD e32_esp;
    DWORD e32_pagesize;
    DWORD e32_lastpagesize;
    DWORD e32_fixupsize;
    DWORD e32_fixupsum;
    DWORD e32_ldrsize;
    DWORD e32_ldrsum;
    DWORD e32_objtab;
    DWORD e32_objcnt;
    DWORD e32_objmap;
    DWORD e32_itermap;
    DWORD e32_rsrctab;
    DWORD e32_rsrccnt;
    DWORD e32_restab;
    DWORD e32_enttab;
    DWORD e32_dirtab;
    DWORD e32_dircnt;
    DWORD e32_fpagetab;
    DWORD e32_frectab;
    DWORD e32_impmod;
    DWORD e32_impmodcnt;
    DWORD e32_impproc;
    DWORD e32_pagesum;
    DWORD e32_datapage;
    DWORD e32_preload;
    DWORD e32_nrestab;
    DWORD e32_cbnrestab;
    DWORD e32_nressum;
    DWORD e32_autodata;
    DWORD e32_debuginfo;
    DWORD e32_debuglen;
    DWORD e32_instpreload;
    DWORD e32_instdemand;
    DWORD e32_heapsize;
    BYTE e32_res3[12];
    DWORD e32_winresoff;
    DWORD e32_winreslen;
    WORD e32_devid;
    WORD e32_ddkver;
} IMAGE_VXD_HEADER, *PIMAGE_VXD_HEADER;
#pragma pack(pop)

#define IMAGE_DOS_SIGNATURE 0x5A4D
#define IMAGE_OS2_SIGNATURE 0x454E
#define IMAGE_OS2_SIGNATURE_LE 0x454C
#define IMAGE_VXD_SIGNATURE 0x454C

#ifndef MAXLONGLONG
#define MAXLONGLONG 0x7FFFFFFFFFFFFFFFLL
#endif

#ifndef MAX_PATH
#define MAX_PATH 260
#endif

#define CP_ACP 0
#define CP_OEMCP 1
#define CP_UTF8 65001

typedef unsigned short VARTYPE;
typedef WORD PROPVAR_PAD1;
typedef WORD PROPVAR_PAD2;
typedef WORD PROPVAR_PAD3;

enum VARENUM {
    VT_EMPTY = 0,
    VT_NULL = 1,
    VT_I2 = 2,
    VT_I4 = 3,
    VT_R4 = 4,
    VT_R8 = 5,
    VT_CY = 6,
    VT_DATE = 7,
    VT_BSTR = 8,
    VT_DISPATCH = 9,
    VT_ERROR = 10,
    VT_BOOL = 11,
    VT_VARIANT = 12,
    VT_UNKNOWN = 13,
    VT_DECIMAL = 14,
    VT_I1 = 16,
    VT_UI1 = 17,
    VT_UI2 = 18,
    VT_UI4 = 19,
    VT_I8 = 20,
    VT_UI8 = 21,
    VT_INT = 22,
    VT_UINT = 23,
    VT_VOID = 24,
    VT_HRESULT = 25,
    VT_FILETIME = 64,
};

typedef struct tagPROPVARIANT {
    VARTYPE vt;
    PROPVAR_PAD1 wReserved1;
    PROPVAR_PAD2 wReserved2;
    PROPVAR_PAD3 wReserved3;
    union {
        CHAR cVal;
        UCHAR bVal;
        SHORT iVal;
        USHORT uiVal;
        LONG lVal;
        ULONG ulVal;
        INT intVal;
        UINT uintVal;
        LARGE_INTEGER hVal;
        ULARGE_INTEGER uhVal;
        VARIANT_BOOL boolVal;
        SCODE scode;
        FILETIME filetime;
        BSTR bstrVal;
    };
} PROPVARIANT;

typedef PROPVARIANT tagVARIANT;
typedef tagVARIANT VARIANT;
typedef VARIANT VARIANTARG;
typedef PROPVARIANT *LPPROPVARIANT;
typedef const PROPVARIANT &REFPROPVARIANT;

#define VARIANT_TRUE ((VARIANT_BOOL)-1)
#define VARIANT_FALSE ((VARIANT_BOOL)0)

#define S_OK ((HRESULT)0x00000000L)
#define S_FALSE ((HRESULT)0x00000001L)
#define E_NOTIMPL ((HRESULT)0x80004001L)
#define E_NOINTERFACE ((HRESULT)0x80004002L)
#define E_POINTER ((HRESULT)0x80004003L)
#define E_ABORT ((HRESULT)0x80004004L)
#define E_FAIL ((HRESULT)0x80004005L)
#define E_UNEXPECTED ((HRESULT)0x8000FFFFL)
#define E_OUTOFMEMORY ((HRESULT)0x8007000EL)
#define E_INVALIDARG ((HRESULT)0x80070057L)
#define CLASS_E_CLASSNOTAVAILABLE ((HRESULT)0x80040111L)
#define STG_E_INVALIDFUNCTION ((HRESULT)0x80030001L)

#define ERROR_FILE_CORRUPT 1392L
#define ERROR_HANDLE_EOF 38L
#define ERROR_NEGATIVE_SEEK 131L
#define ERROR_NOT_ENOUGH_MEMORY 8L
#define HRESULT_FROM_WIN32(x) \
    ((HRESULT)(((x) & 0x0000FFFFUL) | 0x80070000UL))

#define SUCCEEDED(hr) (((HRESULT)(hr)) >= 0)
#define FAILED(hr) (((HRESULT)(hr)) < 0)

typedef struct {
    uint32_t Data1;
    uint16_t Data2;
    uint16_t Data3;
    uint8_t Data4[8];
} GUID;

typedef GUID CLSID;
typedef GUID IID;

inline bool operator==(const GUID &a, const GUID &b) {
    return std::memcmp(&a, &b, sizeof(GUID)) == 0;
}
inline bool operator!=(const GUID &a, const GUID &b) {
    return !(a == b);
}

#define REFGUID const GUID &
#define REFCLSID REFGUID
#define REFIID REFGUID

typedef unsigned long PROPID;

#define STDMETHOD_(t, f) virtual t STDMETHODCALLTYPE f
#define STDMETHOD(f) STDMETHOD_(HRESULT, f)
#define STDMETHODIMP_(t) t STDMETHODCALLTYPE
#define STDMETHODIMP STDMETHODIMP_(HRESULT)
#define PURE = 0

#undef MIDL_INTERFACE
#define MIDL_INTERFACE(x) struct

#ifndef EXTERN_C_BEGIN
#define EXTERN_C_BEGIN
#define EXTERN_C_END

#define GUID_DEFINED 1

inline const GUID GUID_NULL = {0x00000000, 0x0000, 0x0000, {0, 0, 0, 0, 0, 0, 0, 0}};

/* Registry value types used by the RegistryHive reader. */
#define REG_NONE 0
#define REG_SZ 1
#define REG_EXPAND_SZ 2
#define REG_BINARY 3
#define REG_DWORD 4
#define REG_DWORD_BIG_ENDIAN 5
#define REG_LINK 6
#define REG_MULTI_SZ 7
#define REG_RESOURCE_LIST 8
#define REG_FULL_RESOURCE_DESCRIPTOR 9
#define REG_RESOURCE_REQUIREMENTS_LIST 10
#define REG_QWORD 11

/* File attribute bits used by the WOF reader. */
#define FILE_ATTRIBUTE_READONLY 0x00000001U
#define FILE_ATTRIBUTE_HIDDEN 0x00000002U
#define FILE_ATTRIBUTE_SYSTEM 0x00000004U
#define FILE_ATTRIBUTE_DIRECTORY 0x00000010U
#define FILE_ATTRIBUTE_ARCHIVE 0x00000020U
#define FILE_ATTRIBUTE_NORMAL 0x00000080U
#define FILE_ATTRIBUTE_TEMPORARY 0x00000100U
#define FILE_ATTRIBUTE_SPARSE_FILE 0x00000200U
#define FILE_ATTRIBUTE_REPARSE_POINT 0x00000400U
#define FILE_ATTRIBUTE_COMPRESSED 0x00000800U
#define FILE_ATTRIBUTE_OFFLINE 0x00001000U
#define FILE_ATTRIBUTE_NOT_CONTENT_INDEXED 0x00002000U
#define FILE_ATTRIBUTE_ENCRYPTED 0x00004000U

/* MSVC CRT helpers used by the handlers. */
inline int _wcsnicmp(const wchar_t* Left, const wchar_t* Right, std::size_t Count)
{
    for (std::size_t Index = 0; Index < Count; ++Index)
    {
        wchar_t A = ::towlower(Left[Index]);
        wchar_t B = ::towlower(Right[Index]);
        if (A != B)
        {
            return A < B ? -1 : 1;
        }
        if (!A)
        {
            return 0;
        }
    }
    return 0;
}

inline int _wcsicmp(const wchar_t* Left, const wchar_t* Right)
{
    return ::_wcsnicmp(Left, Right, static_cast<std::size_t>(-1));
}

#ifndef IS_HIGH_SURROGATE
#define IS_HIGH_SURROGATE(Ch) ((Ch) >= 0xD800 && (Ch) <= 0xDBFF)
#define IS_LOW_SURROGATE(Ch) ((Ch) >= 0xDC00 && (Ch) <= 0xDFFF)
#endif
#define CSTR_LESS_THAN 1
#define CSTR_EQUAL 2
#define CSTR_GREATER_THAN 3
EXTERN_C int WINAPI CompareStringOrdinal(
    LPCWCH String1,
    int Count1,
    LPCWCH String2,
    int Count2,
    BOOL IgnoreCase);

EXTERN_C int WINAPI StringFromGUID2(REFGUID Guid, LPOLESTR Text, int MaxLength);
EXTERN_C BOOL WINAPI TzSpecificLocalTimeToSystemTime(
    const void* TimeZoneInformation,
    const SYSTEMTIME* LocalTime,
    SYSTEMTIME* UniversalTime);

#endif

/* Forward declaration; specializations live after the interface definitions. */
template <typename T>
const GUID &NzUuid();

struct IUnknown {
    virtual HRESULT STDMETHODCALLTYPE QueryInterface(
        REFIID iid,
        void **outObject) = 0;
    virtual ULONG STDMETHODCALLTYPE AddRef() = 0;
    virtual ULONG STDMETHODCALLTYPE Release() = 0;

    /* Mirrors the MSVC-only IID_PPV_ARGS convenience used by several handlers. */
    template <typename T>
    HRESULT QueryInterface(T **outObject) {
        return QueryInterface(NzUuid<T>(), reinterpret_cast<void **>(outObject));
    }
};
typedef IUnknown *LPUNKNOWN;

typedef enum tagSTREAM_SEEK {
    STREAM_SEEK_SET = 0,
    STREAM_SEEK_CUR = 1,
    STREAM_SEEK_END = 2
} STREAM_SEEK;

EXTERN_C BSTR SysAllocStringByteLen(LPCSTR psz, UINT len);
EXTERN_C BSTR SysAllocStringLen(const OLECHAR *sz, UINT len);
EXTERN_C BSTR SysAllocString(const OLECHAR *sz);
EXTERN_C void SysFreeString(BSTR bstr);
EXTERN_C UINT SysStringByteLen(BSTR bstr);
EXTERN_C UINT SysStringLen(BSTR bstr);
EXTERN_C HRESULT VariantClear(VARIANTARG *prop);
EXTERN_C HRESULT VariantCopy(VARIANTARG *dest, const VARIANTARG *src);
EXTERN_C HRESULT PropVariantClear(PROPVARIANT *prop);

EXTERN_C DWORD GetLastError();
EXTERN_C void SetLastError(DWORD dwCode);
DWORD GetTickCount();
EXTERN_C LONG CompareFileTime(const FILETIME *ft1, const FILETIME *ft2);
BOOL WINAPI FileTimeToLocalFileTime(const FILETIME *fileTime, FILETIME *localFileTime);
BOOL WINAPI LocalFileTimeToFileTime(const FILETIME *localFileTime, FILETIME *fileTime);
BOOL WINAPI FileTimeToSystemTime(const FILETIME *fileTime, SYSTEMTIME *systemTime);
EXTERN_C BOOL WINAPI SystemTimeToFileTime(const SYSTEMTIME *systemTime, FILETIME *fileTime);
VOID WINAPI GetSystemTimeAsFileTime(FILETIME *fileTime);

EXTERN_C BOOL WINAPI IsValidCodePage(UINT codePage);
EXTERN_C int WINAPI MultiByteToWideChar(
    UINT codePage,
    DWORD flags,
    LPCSTR multiByteStr,
    int cbMultiByte,
    LPWSTR wideCharStr,
    int cchWideChar);
EXTERN_C int WINAPI WideCharToMultiByte(
    UINT codePage,
    DWORD flags,
    LPCWCH wideCharStr,
    int cchWideChar,
    LPSTR multiByteStr,
    int cbMultiByte,
    LPCSTR defaultChar,
    LPBOOL usedDefaultChar);

#endif /* MYGOZIP_NANAZIP_CODECS_POSIX_WINDOWS_H */
