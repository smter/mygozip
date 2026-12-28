/*
 * POSIX implementations of the Mile.Helpers subset used by NanaZip.Codecs.
 * Format wording matches MSVC wprintf (%s is a wide string) and the code
 * page conversions are real iconv conversions (CP_UTF8, CP_ACP/CP_OEMCP ->
 * Windows-1252, otherwise CP<number>).
 */

#include "Mile.Helpers.CppBase.h"

#include <cstdarg>
#include <cstdio>
#include <cstdlib>
#include <vector>

namespace
{
    std::string WideFormatToPosix(wchar_t const* Format)
    {
        std::string Out;
        if (!Format)
        {
            return Out;
        }
        for (std::size_t Index = 0; Format[Index]; ++Index)
        {
            wchar_t Ch = Format[Index];
            if (Ch != L'%')
            {
                Out.push_back(static_cast<char>(Ch));
                continue;
            }
            Out.push_back('%');
            ++Index;
            if (!Format[Index])
            {
                break;
            }
            if (Format[Index] == L'%')
            {
                Out.push_back('%');
                continue;
            }
            bool Narrow = false;
            bool HasLength = false;
            for (; Format[Index]; ++Index)
            {
                Ch = Format[Index];
                if (Ch == L'h')
                {
                    Narrow = true;
                    continue;
                }
                if (Ch == L'l' || Ch == L'L' || Ch == L'j' || Ch == L'z' || Ch == L't')
                {
                    HasLength = true;
                    Out.push_back('l');
                    continue;
                }
                if (Ch == L'#' || Ch == L'0' || Ch == L'-' || Ch == L'+' || Ch == L' ' ||
                    Ch == L'.' || (Ch >= L'1' && Ch <= L'9'))
                {
                    Out.push_back(static_cast<char>(Ch));
                    continue;
                }
                break;
            }
            if (Ch == L's' || Ch == L'S')
            {
                if (Narrow || Ch == L'S')
                {
                    Out.push_back('s');
                }
                else
                {
                    if (!HasLength)
                    {
                        Out.push_back('l');
                    }
                    Out.push_back('s');
                }
            }
            else
            {
                Out.push_back(static_cast<char>(Ch));
            }
        }
        return Out;
    }
}

std::wstring Mile::VFormatWideString(
    _In_ wchar_t const* const Format,
    _In_ va_list ArgList)
{
    if (!Format)
    {
        return std::wstring();
    }
    std::string PosixFormat = ::WideFormatToPosix(Format);
    std::wstring WideFormat(PosixFormat.begin(), PosixFormat.end());
    std::size_t Capacity = 128;
    for (int Attempt = 0; Attempt < 24; ++Attempt)
    {
        std::vector<wchar_t> Buffer(Capacity);
        va_list Current;
        va_copy(Current, ArgList);
        int Length = ::vswprintf(
            Buffer.data(),
            Capacity,
            WideFormat.c_str(),
            Current);
        va_end(Current);
        if (Length >= 0 && static_cast<std::size_t>(Length) < Capacity)
        {
            return std::wstring(Buffer.data(), static_cast<std::size_t>(Length));
        }
        Capacity *= 2;
    }
    return std::wstring();
}

std::wstring Mile::FormatWideString(
    _In_ wchar_t const* const Format,
    ...)
{
    va_list ArgList;
    va_start(ArgList, Format);
    std::wstring Result = Mile::VFormatWideString(Format, ArgList);
    va_end(ArgList);
    return Result;
}

std::string Mile::VFormatString(
    _In_ char const* const Format,
    _In_ va_list ArgList)
{
    if (!Format)
    {
        return std::string();
    }
    std::size_t Capacity = 128;
    for (int Attempt = 0; Attempt < 24; ++Attempt)
    {
        std::vector<char> Buffer(Capacity);
        va_list Current;
        va_copy(Current, ArgList);
        int Length = ::vsnprintf(Buffer.data(), Capacity, Format, Current);
        va_end(Current);
        if (Length >= 0 && static_cast<std::size_t>(Length) < Capacity)
        {
            return std::string(Buffer.data(), static_cast<std::size_t>(Length));
        }
        Capacity *= 2;
    }
    return std::string();
}

std::string Mile::FormatString(
    _In_ char const* const Format,
    ...)
{
    va_list ArgList;
    va_start(ArgList, Format);
    std::string Result = Mile::VFormatString(Format, ArgList);
    va_end(ArgList);
    return Result;
}

std::wstring Mile::ToWideString(
    std::uint32_t CodePage,
    std::string_view const& InputString)
{
    if (InputString.empty() || InputString.size() > 0x7FFFFFFFU)
    {
        return std::wstring();
    }
    int Length = ::MultiByteToWideChar(
        CodePage,
        0,
        InputString.data(),
        static_cast<int>(InputString.size()),
        nullptr,
        0);
    if (Length <= 0)
    {
        return std::wstring();
    }
    std::wstring OutputString(static_cast<std::size_t>(Length), L'\0');
    int Actual = ::MultiByteToWideChar(
        CodePage,
        0,
        InputString.data(),
        static_cast<int>(InputString.size()),
        OutputString.data(),
        Length);
    OutputString.resize(Actual > 0 ? static_cast<std::size_t>(Actual) : 0);
    return OutputString;
}

std::string Mile::ToString(
    std::uint32_t CodePage,
    std::wstring_view const& InputString)
{
    if (InputString.empty() || InputString.size() > 0x7FFFFFFFU)
    {
        return std::string();
    }
    int Length = ::WideCharToMultiByte(
        CodePage,
        0,
        InputString.data(),
        static_cast<int>(InputString.size()),
        nullptr,
        0,
        nullptr,
        nullptr);
    if (Length <= 0)
    {
        return std::string();
    }
    std::string OutputString(static_cast<std::size_t>(Length), '\0');
    int Actual = ::WideCharToMultiByte(
        CodePage,
        0,
        InputString.data(),
        static_cast<int>(InputString.size()),
        OutputString.data(),
        Length,
        nullptr,
        nullptr);
    OutputString.resize(Actual > 0 ? static_cast<std::size_t>(Actual) : 0);
    return OutputString;
}

std::int32_t Mile::ToInt32(
    std::string const& Source,
    std::uint8_t const& Radix)
{
    return static_cast<std::int32_t>(
        std::strtol(Source.c_str(), nullptr, Radix));
}

std::int64_t Mile::ToInt64(
    std::string const& Source,
    std::uint8_t const& Radix)
{
    return std::strtoll(Source.c_str(), nullptr, Radix);
}

std::uint32_t Mile::ToUInt32(
    std::string const& Source,
    std::uint8_t const& Radix)
{
    return static_cast<std::uint32_t>(
        std::strtoul(Source.c_str(), nullptr, Radix));
}

std::uint64_t Mile::ToUInt64(
    std::string const& Source,
    std::uint8_t const& Radix)
{
    return std::strtoull(Source.c_str(), nullptr, Radix);
}
