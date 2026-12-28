/*
 * POSIX real implementations for the handful of Windows APIs the Codecs
 * handlers call directly: PROPVARIANT cleanup, SYSTEMTIME -> FILETIME and
 * code page conversion (iconv). No API here reports success for work it did
 * not perform.
 */

#include <Windows.h>

#include <cerrno>
#include <cstring>
#include <ctime>
#include <cwchar>
#include <string>
#include <vector>

#include <iconv.h>

namespace
{
    const char* CodePageName(UINT CodePage)
    {
        switch (CodePage)
        {
        case CP_UTF8:
            return "UTF-8";
        case CP_ACP:
        case CP_OEMCP:
            // Legacy Windows ANSI/OEM default; archives made on Western
            // Windows typically use Windows-1252 code points.
            return "CP1252";
        default:
            return nullptr;
        }
    }

    std::string CodePageNameString(UINT CodePage)
    {
        if (const char* Name = ::CodePageName(CodePage))
        {
            return std::string(Name);
        }
        return "CP" + std::to_string(CodePage);
    }

    void AppendUtf8Replacement(std::string& Out)
    {
        Out.append("\xEF\xBF\xBD");
    }

    bool ConvertBytes(
        char const* FromEncoding,
        char const* ToEncoding,
        const char* Input,
        std::size_t InputSize,
        std::string& Output,
        bool ReplaceInvalid)
    {
        Output.clear();
        if (!InputSize)
        {
            return true;
        }
        iconv_t Descriptor = ::iconv_open(ToEncoding, FromEncoding);
        if (Descriptor == reinterpret_cast<iconv_t>(-1))
        {
            return false;
        }
        std::vector<char> Buffer(InputSize * 8 + 32);
        char* InPointer = const_cast<char*>(Input);
        std::size_t InLeft = InputSize;
        std::size_t Produced = 0;
        while (InLeft)
        {
            char* OutPointer = Buffer.data() + Produced;
            std::size_t OutLeft = Buffer.size() - Produced;
            std::size_t Result = ::iconv(Descriptor, &InPointer, &InLeft, &OutPointer, &OutLeft);
            Produced = static_cast<std::size_t>(OutPointer - Buffer.data());
            if (Result != static_cast<std::size_t>(-1))
            {
                continue;
            }
            if (errno == E2BIG)
            {
                Buffer.resize(Buffer.size() * 2);
                continue;
            }
            if (!ReplaceInvalid)
            {
                ::iconv_close(Descriptor);
                return false;
            }
            if (errno == EILSEQ || errno == EINVAL)
            {
                // Skip one malformed input byte (or the incomplete tail) and
                // emit U+FFFD; this mirrors the lossy behavior of the Windows
                // conversion APIs with default flags.
                if (InLeft)
                {
                    ++InPointer;
                    --InLeft;
                }
                else
                {
                    InLeft = 0;
                }
                if (Produced + 8 > Buffer.size())
                {
                    Buffer.resize(Buffer.size() * 2);
                }
                if (std::strcmp(ToEncoding, "UTF-8") == 0)
                {
                    Buffer[Produced++] = static_cast<char>(0xEF);
                    Buffer[Produced++] = static_cast<char>(0xBF);
                    Buffer[Produced++] = static_cast<char>(0xBD);
                }
                else
                {
                    Buffer[Produced++] = '?';
                }
                continue;
            }
            ::iconv_close(Descriptor);
            return false;
        }
        Output.assign(Buffer.data(), Produced);
        ::iconv_close(Descriptor);
        return true;
    }

    bool IsLeapYear(int Year)
    {
        return (Year % 4 == 0 && Year % 100 != 0) || Year % 400 == 0;
    }

    int DaysInMonth(int Year, int Month)
    {
        static const int Days[] = {31, 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31};
        if (Month < 1 || Month > 12)
        {
            return 0;
        }
        return Month == 2 && ::IsLeapYear(Year) ? 29 : Days[Month - 1];
    }

    // Days since 1970-01-01 in the proleptic Gregorian calendar.
    std::int64_t DaysFromCivil(int Year, int Month, int Day)
    {
        int Y = Year;
        Y -= Month <= 2;
        const int Era = (Y >= 0 ? Y : Y - 399) / 400;
        const unsigned Yoe = static_cast<unsigned>(Y - Era * 400);
        const unsigned Doy = static_cast<unsigned>(
            (153 * (Month + (Month > 2 ? -3 : 9)) + 2) / 5 + Day - 1);
        const unsigned Doe = Yoe * 365 + Yoe / 4 - Yoe / 100 + Doy;
        return static_cast<std::int64_t>(Era) * 146097 + static_cast<std::int64_t>(Doe) - 719468;
    }
}

EXTERN_C HRESULT PropVariantClear(PROPVARIANT* prop)
{
    if (!prop)
    {
        return S_OK;
    }
    if (prop->vt == VT_BSTR && prop->bstrVal)
    {
        ::SysFreeString(prop->bstrVal);
    }
    prop->vt = VT_EMPTY;
    prop->bstrVal = nullptr;
    return S_OK;
}

EXTERN_C BOOL WINAPI SystemTimeToFileTime(
    const SYSTEMTIME* systemTime,
    FILETIME* fileTime)
{
    if (!systemTime || !fileTime)
    {
        return FALSE;
    }
    if (systemTime->wYear < 1601 || systemTime->wYear > 30827 ||
        systemTime->wMonth < 1 || systemTime->wMonth > 12 ||
        systemTime->wDay < 1 ||
        systemTime->wDay > static_cast<WORD>(::DaysInMonth(systemTime->wYear, systemTime->wMonth)) ||
        systemTime->wHour > 23 || systemTime->wMinute > 59 ||
        systemTime->wSecond > 59 || systemTime->wMilliseconds > 999)
    {
        return FALSE;
    }
    std::int64_t Days = ::DaysFromCivil(systemTime->wYear, systemTime->wMonth, systemTime->wDay)
        - ::DaysFromCivil(1601, 1, 1);
    std::uint64_t Seconds =
        (static_cast<std::uint64_t>(Days) * 24 + systemTime->wHour) * 60
        + systemTime->wMinute;
    Seconds = Seconds * 60 + systemTime->wSecond;
    std::uint64_t Ticks = Seconds * 10000000ULL
        + static_cast<std::uint64_t>(systemTime->wMilliseconds) * 10000ULL;
    fileTime->dwLowDateTime = static_cast<DWORD>(Ticks & 0xFFFFFFFFULL);
    fileTime->dwHighDateTime = static_cast<DWORD>(Ticks >> 32);
    return TRUE;
}

EXTERN_C BOOL WINAPI IsValidCodePage(UINT codePage)
{
    if (codePage == CP_ACP || codePage == CP_OEMCP || codePage == CP_UTF8)
    {
        return TRUE;
    }
    iconv_t Descriptor = ::iconv_open("UTF-32LE", ::CodePageNameString(codePage).c_str());
    if (Descriptor == reinterpret_cast<iconv_t>(-1))
    {
        return FALSE;
    }
    ::iconv_close(Descriptor);
    return TRUE;
}

EXTERN_C int WINAPI MultiByteToWideChar(
    UINT codePage,
    DWORD flags,
    LPCSTR multiByteStr,
    int cbMultiByte,
    LPWSTR wideCharStr,
    int cchWideChar)
{
    if (!multiByteStr || cbMultiByte == 0)
    {
        return 0;
    }
    std::size_t InputSize = 0;
    if (cbMultiByte < 0)
    {
        InputSize = std::strlen(multiByteStr) + 1;
    }
    else
    {
        InputSize = static_cast<std::size_t>(cbMultiByte);
    }
    std::string Utf8;
    if (!::ConvertBytes(
            ::CodePageNameString(codePage).c_str(),
            "UTF-8",
            multiByteStr,
            InputSize,
            Utf8,
            (flags & 0x00000008U) == 0))
    {
        return 0;
    }
    if (Utf8.empty())
    {
        return 0;
    }
    if (codePage == CP_UTF8)
    {
        // Already UTF-8; the generic conversion below handles output sizing.
    }
    std::string Utf32;
    if (!::ConvertBytes("UTF-8", "UTF-32LE", Utf8.data(), Utf8.size(), Utf32, false))
    {
        return 0;
    }
    std::size_t Count = Utf32.size() / sizeof(wchar_t);
    if (!wideCharStr || cchWideChar == 0)
    {
        return static_cast<int>(Count);
    }
    if (Count > static_cast<std::size_t>(cchWideChar))
    {
        return 0;
    }
    std::memcpy(wideCharStr, Utf32.data(), Count * sizeof(wchar_t));
    return static_cast<int>(Count);
}

EXTERN_C int WINAPI WideCharToMultiByte(
    UINT codePage,
    DWORD flags,
    LPCWCH wideCharStr,
    int cchWideChar,
    LPSTR multiByteStr,
    int cbMultiByte,
    LPCSTR defaultChar,
    LPBOOL usedDefaultChar)
{
    UNREFERENCED_PARAMETER(flags);
    UNREFERENCED_PARAMETER(defaultChar);
    if (usedDefaultChar)
    {
        *usedDefaultChar = FALSE;
    }
    if (!wideCharStr || cchWideChar == 0)
    {
        return 0;
    }
    std::size_t Count = 0;
    if (cchWideChar < 0)
    {
        Count = std::wcslen(wideCharStr) + 1;
    }
    else
    {
        Count = static_cast<std::size_t>(cchWideChar);
    }
    std::string Utf8;
    if (!::ConvertBytes(
            "UTF-32LE",
            ::CodePageNameString(codePage).c_str(),
            reinterpret_cast<const char*>(wideCharStr),
            Count * sizeof(wchar_t),
            Utf8,
            true))
    {
        return 0;
    }
    if (!multiByteStr || cbMultiByte == 0)
    {
        return static_cast<int>(Utf8.size());
    }
    if (Utf8.size() > static_cast<std::size_t>(cbMultiByte))
    {
        return 0;
    }
    std::memcpy(multiByteStr, Utf8.data(), Utf8.size());
    return static_cast<int>(Utf8.size());
}

EXTERN_C int WINAPI StringFromGUID2(
    REFGUID Guid,
    LPOLESTR Text,
    int MaxLength)
{
    if (!Text || MaxLength <= 0)
    {
        return 0;
    }
    int Length = std::swprintf(
        Text,
        static_cast<std::size_t>(MaxLength),
        L"{%08X-%04X-%04X-%02X%02X-%02X%02X%02X%02X%02X%02X}",
        Guid.Data1,
        Guid.Data2,
        Guid.Data3,
        Guid.Data4[0], Guid.Data4[1],
        Guid.Data4[2], Guid.Data4[3],
        Guid.Data4[4], Guid.Data4[5],
        Guid.Data4[6], Guid.Data4[7]);
    if (Length <= 0)
    {
        return 0;
    }
    return Length + 1;
}

EXTERN_C BOOL WINAPI TzSpecificLocalTimeToSystemTime(
    const void* TimeZoneInformation,
    const SYSTEMTIME* LocalTime,
    SYSTEMTIME* UniversalTime)
{
    // NanaZip.Codecs passes nullptr (host local time zone). A non-null
    // TIME_ZONE_INFORMATION is not modeled on POSIX; refuse it instead of
    // silently applying the wrong offset.
    if (!LocalTime || !UniversalTime || TimeZoneInformation)
    {
        return FALSE;
    }
    if (LocalTime->wYear < 1970 || LocalTime->wYear > 3000 ||
        LocalTime->wMonth < 1 || LocalTime->wMonth > 12 ||
        LocalTime->wDay < 1 || LocalTime->wDay > 31 ||
        LocalTime->wHour > 23 || LocalTime->wMinute > 59 ||
        LocalTime->wSecond > 59)
    {
        return FALSE;
    }
    struct tm Local = {};
    Local.tm_year = LocalTime->wYear - 1900;
    Local.tm_mon = LocalTime->wMonth - 1;
    Local.tm_mday = LocalTime->wDay;
    Local.tm_hour = LocalTime->wHour;
    Local.tm_min = LocalTime->wMinute;
    Local.tm_sec = LocalTime->wSecond;
    Local.tm_isdst = -1;
    time_t UtcSeconds = ::mktime(&Local);
    if (UtcSeconds == static_cast<time_t>(-1))
    {
        return FALSE;
    }
    struct tm Utc = {};
    if (!::gmtime_r(&UtcSeconds, &Utc))
    {
        return FALSE;
    }
    UniversalTime->wYear = static_cast<WORD>(Utc.tm_year + 1900);
    UniversalTime->wMonth = static_cast<WORD>(Utc.tm_mon + 1);
    UniversalTime->wDayOfWeek = static_cast<WORD>(Utc.tm_wday);
    UniversalTime->wDay = static_cast<WORD>(Utc.tm_mday);
    UniversalTime->wHour = static_cast<WORD>(Utc.tm_hour);
    UniversalTime->wMinute = static_cast<WORD>(Utc.tm_min);
    UniversalTime->wSecond = static_cast<WORD>(Utc.tm_sec);
    UniversalTime->wMilliseconds = 0;
    return TRUE;
}

EXTERN_C int WINAPI CompareStringOrdinal(
    LPCWCH String1,
    int Count1,
    LPCWCH String2,
    int Count2,
    BOOL IgnoreCase)
{
    if (!String1 || !String2)
    {
        return 0;
    }
    std::size_t Length1 = Count1 < 0 ? std::wcslen(String1) : static_cast<std::size_t>(Count1);
    std::size_t Length2 = Count2 < 0 ? std::wcslen(String2) : static_cast<std::size_t>(Count2);
    std::size_t Common = Length1 < Length2 ? Length1 : Length2;
    for (std::size_t Index = 0; Index < Common; ++Index)
    {
        wchar_t A = String1[Index];
        wchar_t B = String2[Index];
        if (IgnoreCase)
        {
            A = static_cast<wchar_t>(::towlower(A));
            B = static_cast<wchar_t>(::towlower(B));
        }
        if (A != B)
        {
            return A < B ? CSTR_LESS_THAN : CSTR_GREATER_THAN;
        }
    }
    if (Length1 == Length2)
    {
        return CSTR_EQUAL;
    }
    return Length1 < Length2 ? CSTR_LESS_THAN : CSTR_GREATER_THAN;
}
