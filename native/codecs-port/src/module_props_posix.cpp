/*
 * POSIX module descriptor for NanaZip.Codecs.
 *
 * 7-Zip's POSIX loader defaults plugins to the old p7zip ABI with a virtual
 * destructor in IUnknown. This module uses the current v23-compatible
 * IUnknown layout (no virtual destructor, same as NanaZip.Core and
 * NanaZip.ZS.Codecs), so it exports GetModuleProp to declare that explicitly.
 * NanaZip.Codecs.dll does not need this export on Windows because the loader
 * defaults to the no-destructor ABI there.
 */

#include <Windows.h>

EXTERN_C HRESULT WINAPI GetModuleProp(
    _In_ PROPID PropId,
    _Inout_ LPPROPVARIANT Value)
{
    if (!Value)
    {
        return E_INVALIDARG;
    }
    if (PropId == 0) /* NModulePropID::kInterfaceType */
    {
        ::PropVariantClear(Value);
        Value->vt = VT_UI4;
        Value->ulVal = 0; /* NModuleInterfaceType::k_IUnknown_VirtDestructor_No */
        return S_OK;
    }
    if (PropId == 1) /* NModulePropID::kVersion */
    {
        ::PropVariantClear(Value);
        Value->vt = VT_UI4;
        Value->ulVal = 0x00070000U; /* NanaZip 7.0 */
        return S_OK;
    }
    return S_OK;
}
