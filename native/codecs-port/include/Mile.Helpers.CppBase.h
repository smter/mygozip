/*
 * Portable subset of Mile.Helpers.CppBase (Mile.Windows.Helpers 1.0.1485,
 * MIT, Kenji Mouri / M2-Team) for the POSIX NanaZip.Codecs build.
 *
 * Only the helpers NanaZip.Codecs calls are provided. ComObject keeps the
 * upstream interface chaining and reference counting; IID lookup uses
 * NzUuid<T>() instead of the MSVC __uuidof extension.
 */

#ifndef MILE_PORTABLE_HELPERS_CPPBASE
#define MILE_PORTABLE_HELPERS_CPPBASE

#include <NanaZip.Codecs.PosixCompat.h>

#include <atomic>
#include <cstdarg>
#include <cstdint>
#include <cstdlib>
#include <string>
#include <string_view>
#include <type_traits>
#include <vector>

namespace Mile
{
    std::wstring VFormatWideString(
        _In_ wchar_t const* const Format,
        _In_ va_list ArgList);

    std::wstring FormatWideString(
        _In_ wchar_t const* const Format,
        ...);

    std::string VFormatString(
        _In_ char const* const Format,
        _In_ va_list ArgList);

    std::string FormatString(
        _In_ char const* const Format,
        ...);

    std::wstring ToWideString(
        std::uint32_t CodePage,
        std::string_view const& InputString);

    std::string ToString(
        std::uint32_t CodePage,
        std::wstring_view const& InputString);

    class DisableCopyConstruction
    {
    protected:
        DisableCopyConstruction() = default;
        ~DisableCopyConstruction() = default;

    private:
        DisableCopyConstruction(const DisableCopyConstruction&) = delete;
        DisableCopyConstruction& operator=(const DisableCopyConstruction&) = delete;
    };

    class DisableMoveConstruction
    {
    protected:
        DisableMoveConstruction() = default;
        ~DisableMoveConstruction() = default;

    private:
        DisableMoveConstruction(const DisableMoveConstruction&&) = delete;
        DisableMoveConstruction& operator=(const DisableMoveConstruction&&) = delete;
    };

    std::int32_t ToInt32(
        std::string const& Source,
        std::uint8_t const& Radix = 10);
    std::int64_t ToInt64(
        std::string const& Source,
        std::uint8_t const& Radix = 10);
    std::uint32_t ToUInt32(
        std::string const& Source,
        std::uint8_t const& Radix = 10);
    std::uint64_t ToUInt64(
        std::string const& Source,
        std::uint8_t const& Radix = 10);

    template <typename I0, typename I1, typename ...Interfaces>
    struct ComObjectChainHelper
    {
        static_assert(std::is_base_of<I1, I0>::value, "Interface has to derive from I0");

        static bool Includes(_In_ REFIID riid)
        {
            return riid == NzUuid<I1>()
                || ComObjectChainHelper<I0, Interfaces...>::Includes(riid);
        }
    };

    template <typename I0, typename I1>
    struct ComObjectChainHelper<I0, I1>
    {
        static_assert(std::is_base_of<I1, I0>::value, "Interface has to derive from I0");

        static bool Includes(_In_ REFIID riid)
        {
            return riid == NzUuid<I0>() || riid == NzUuid<I1>();
        }
    };

    template <typename ...Interfaces>
    struct ComObjectQueryHelper;

    template <typename I0, typename ...Interfaces>
    struct ComObjectQueryHelper<I0, Interfaces...> :
        I0,
        ComObjectQueryHelper<Interfaces...>
    {
        bool Matches(_In_ REFIID riid, _Out_ LPVOID* ppvObject)
        {
            if (riid == NzUuid<I0>())
            {
                *ppvObject = static_cast<I0*>(this);
                return true;
            }
            return ComObjectQueryHelper<Interfaces...>::Matches(riid, ppvObject);
        }
    };

    template <typename I0, typename ...Chain, typename ...Interfaces>
    struct ComObjectQueryHelper<ComObjectChainHelper<I0, Chain...>, Interfaces...> :
        ComObjectQueryHelper<I0, Interfaces...>
    {
        bool Matches(_In_ REFIID riid, _Out_ LPVOID* ppvObject)
        {
            if (ComObjectChainHelper<I0, Chain...>::Includes(riid))
            {
                *ppvObject = reinterpret_cast<I0*>(this);
                return true;
            }
            return ComObjectQueryHelper<I0, Interfaces...>::Matches(riid, ppvObject);
        }
    };

    template <>
    struct ComObjectQueryHelper<>
    {
        bool Matches(_In_ REFIID riid, _Out_ LPVOID* ppvObject)
        {
            UNREFERENCED_PARAMETER(riid);
            *ppvObject = nullptr;
            return false;
        }
    };

    template <class Derived, typename... Interfaces>
    class ComObject : public ComObjectQueryHelper<Interfaces...>
    {
    private:
        std::atomic<LONG> m_ReferenceCount{ 1 };

    public:
        ComObject() = default;
        virtual ~ComObject() = default;

        virtual HRESULT STDMETHODCALLTYPE QueryInterface(
            _In_ REFIID riid,
            _Out_ LPVOID* ppvObject) noexcept override
        {
            if (!ppvObject)
            {
                return E_POINTER;
            }
            *ppvObject = nullptr;

            if (ComObjectQueryHelper<Interfaces...>::Matches(riid, ppvObject))
            {
                this->AddRef();
                return S_OK;
            }

            if (riid == NzUuid<IUnknown>())
            {
                *ppvObject = reinterpret_cast<LPVOID>(
                    reinterpret_cast<IUnknown*>(this));
                this->AddRef();
                return S_OK;
            }

            return E_NOINTERFACE;
        }

        virtual ULONG STDMETHODCALLTYPE AddRef() noexcept override
        {
            return static_cast<ULONG>(++this->m_ReferenceCount);
        }

        virtual ULONG STDMETHODCALLTYPE Release() noexcept override
        {
            LONG CurrentReferenceCount =
                static_cast<LONG>(--this->m_ReferenceCount);
            if (CurrentReferenceCount == 0)
            {
                delete this;
            }
            return static_cast<ULONG>(CurrentReferenceCount);
        }
    };
}

#endif /* !MILE_PORTABLE_HELPERS_CPPBASE */
