// Contract probe for comment declaration/support and value precedence.
// It compiles the real native/engine/NanaZipEngine.cpp and drives the actual
// nz_get_item_metadata / nz_get_archive_metadata getters with a fake
// IInArchive input handler (declaration tables, property results, type errors,
// empty/NUL/over-limit BSTR values). It does not replace or reimplement the
// getters. Build example (from a private repo tree):
//   xcrun clang++ -std=c++20 -I native/engine -I native/shim \
//     -I tmp/native-engine-worker/deps/Mile.Mobility/Mile.Mobility \
//     -I tmp/native-engine-worker/build/darwin-arm64/gen \
//     -I tmp/native-engine-worker/src/NanaZip.Universal/SevenZip/CPP \
//     -I tmp/native-engine-worker/src/NanaZip.Codecs/Zstandard \
//     -I tmp/native-engine-worker/src/NanaZip.Codecs/LZ4 \
//     -I tmp/native-engine-worker/src/NanaZip.Codecs/xxHash \
//     -DZ7_EXTERNAL_CODECS -DNSIS_SCRIPT -DZSTD_MULTITHREAD \
//     -DZSTD_LEGACY_SUPPORT native/metadata/comment_contract_probe.cpp \
//     tmp/native-engine-worker/build/darwin-arm64/lib/libNanaZipEngine.a \
//     -lc++ -lpthread -ldl -o comment_contract_probe
#include "NanaZipEngine.cpp"

#include <cstdio>
#include <cstring>
#include <string>
#include <vector>

static int g_checks = 0;
static int g_failures = 0;
#define CK(cond, name) do { g_checks++; if (!(cond)) { g_failures++; fprintf(stderr, "FAIL %s (line %d)\n", name, __LINE__); } } while (0)

enum class CommentValue {
    Present,
    EmptyBSTR,
    InnerNulBSTR,
    AbsentVTEmpty,
    TypeUI4,
    GetPropertyFail,
    LoneSurrogate,
    OverLimit,
};

enum class SupportMode {
    Advertise,
    NoAdvertise,
    ListOtherProp,
    NumberOfPropertiesFail,
    PropertyInfoFail,
    MixedOtherThenFail,
    MixedCommentThenFail,
};

class FakeArchive Z7_final : public IInArchive, public IOutArchive, public CMyUnknownImp
{
    Z7_COM_QI_BEGIN2(IInArchive)
    Z7_COM_QI_ENTRY(IOutArchive)
    Z7_COM_QI_END
    Z7_COM_ADDREF_RELEASE
public:
    CommentValue itemValue = CommentValue::Present;
    CommentValue archiveValue = CommentValue::Present;
    SupportMode itemSupport = SupportMode::Advertise;
    SupportMode archiveSupport = SupportMode::Advertise;

    Z7_COM7F_IMF(Open(IInStream *, const UInt64 *, IArchiveOpenCallback *)) { return S_OK; }
    Z7_COM7F_IMF(Close()) { return S_OK; }
    Z7_COM7F_IMF(GetNumberOfItems(UInt32 *numItems)) { *numItems = 1; return S_OK; }
    Z7_COM7F_IMF(GetArchiveProperty(PROPID propID, PROPVARIANT *value)) {
        NCOM::CPropVariant prop;
        if (propID == kpidComment)
            return FillComment(archiveValue, prop, value);
        return prop.Detach(value);
    }
    Z7_COM7F_IMF(GetProperty(UInt32 index, PROPID propID, PROPVARIANT *value)) {
        NCOM::CPropVariant prop;
        if (index != 0)
            return E_INVALIDARG;
        if (propID == kpidPath) {
            prop = UString(L"file.txt");
            return prop.Detach(value);
        }
        if (propID == kpidMTime) {
            FILETIME ft;
            ft.dwLowDateTime = 0;
            ft.dwHighDateTime = 0;
            prop = ft;
            prop.wReserved1 = 23;
            return prop.Detach(value);
        }
        if (propID == kpidComment)
            return FillComment(itemValue, prop, value);
        return prop.Detach(value);
    }
    Z7_COM7F_IMF(Extract(const UInt32 *, UInt32, Int32, IArchiveExtractCallback *)) { return E_NOTIMPL; }
    Z7_COM7F_IMF(GetNumberOfProperties(UInt32 *numProps)) {
        switch (itemSupport) {
        case SupportMode::NumberOfPropertiesFail: return E_FAIL;
        case SupportMode::NoAdvertise: *numProps = 0; return S_OK;
        case SupportMode::MixedOtherThenFail:
        case SupportMode::MixedCommentThenFail: *numProps = 2; return S_OK;
        default: *numProps = 1; return S_OK;
        }
    }
    Z7_COM7F_IMF(GetPropertyInfo(UInt32 index, BSTR *name, PROPID *propID, VARTYPE *varType)) {
        *name = NULL;
        *varType = VT_EMPTY;
        switch (itemSupport) {
        case SupportMode::NoAdvertise: return E_INVALIDARG;
        case SupportMode::PropertyInfoFail: return E_FAIL;
        case SupportMode::ListOtherProp:
            if (index == 0) { *propID = kpidSize; *varType = VT_UI8; return S_OK; }
            return E_INVALIDARG;
        case SupportMode::MixedOtherThenFail:
            if (index == 0) { *propID = kpidSize; *varType = VT_UI8; return S_OK; }
            if (index == 1) return E_FAIL;
            return E_INVALIDARG;
        case SupportMode::MixedCommentThenFail:
            if (index == 0) { *propID = kpidComment; *varType = VT_BSTR; return S_OK; }
            if (index == 1) return E_FAIL;
            return E_INVALIDARG;
        default:
            if (index == 0) { *propID = kpidComment; *varType = VT_BSTR; return S_OK; }
            return E_INVALIDARG;
        }
    }
    Z7_COM7F_IMF(GetNumberOfArchiveProperties(UInt32 *numProps)) {
        switch (archiveSupport) {
        case SupportMode::NumberOfPropertiesFail: return E_FAIL;
        case SupportMode::NoAdvertise: *numProps = 0; return S_OK;
        case SupportMode::MixedOtherThenFail:
        case SupportMode::MixedCommentThenFail: *numProps = 2; return S_OK;
        default: *numProps = 1; return S_OK;
        }
    }
    Z7_COM7F_IMF(GetArchivePropertyInfo(UInt32 index, BSTR *name, PROPID *propID, VARTYPE *varType)) {
        *name = NULL;
        *varType = VT_EMPTY;
        switch (archiveSupport) {
        case SupportMode::NoAdvertise: return E_INVALIDARG;
        case SupportMode::PropertyInfoFail: return E_FAIL;
        case SupportMode::ListOtherProp:
            if (index == 0) { *propID = kpidMethod; *varType = VT_BSTR; return S_OK; }
            return E_INVALIDARG;
        case SupportMode::MixedOtherThenFail:
            if (index == 0) { *propID = kpidMethod; *varType = VT_BSTR; return S_OK; }
            if (index == 1) return E_FAIL;
            return E_INVALIDARG;
        case SupportMode::MixedCommentThenFail:
            if (index == 0) { *propID = kpidComment; *varType = VT_BSTR; return S_OK; }
            if (index == 1) return E_FAIL;
            return E_INVALIDARG;
        default:
            if (index == 0) { *propID = kpidComment; *varType = VT_BSTR; return S_OK; }
            return E_INVALIDARG;
        }
    }
    Z7_COM7F_IMF(UpdateItems(ISequentialOutStream *, UInt32, IArchiveUpdateCallback *)) { return E_NOTIMPL; }
    Z7_COM7F_IMF(GetFileTimeType(UInt32 *type)) { *type = 0; return S_OK; }

private:
    HRESULT FillComment(CommentValue value, NCOM::CPropVariant &prop, PROPVARIANT *out) {
        switch (value) {
        case CommentValue::Present: prop = UString(L"hello-comment"); break;
        case CommentValue::EmptyBSTR: { UString s; prop = s; break; }
        case CommentValue::InnerNulBSTR: {
            wchar_t b[] = { 'a', 0, 'b' };
            UString s;
            s.SetFrom(b, 3);
            prop = s;
            break;
        }
        case CommentValue::AbsentVTEmpty: break;
        case CommentValue::TypeUI4: prop = (UInt32)7; break;
        case CommentValue::GetPropertyFail: return E_FAIL;
        case CommentValue::LoneSurrogate: {
            wchar_t b[] = { (wchar_t)0xD800 };
            UString s;
            s.SetFrom(b, 1);
            prop = s;
            break;
        }
        case CommentValue::OverLimit: {
            std::vector<wchar_t> big(1048577, L'a');
            UString s;
            s.SetFrom(big.data(), 1048577);
            prop = s;
            break;
        }
        }
        return prop.Detach(out);
    }
};

struct ItemResult {
    bool ok;
    NZItemMetadata meta;
    std::string comment;
    bool commentNull;
};

struct ArchiveResult {
    bool ok;
    NZArchiveMetadata meta;
    std::string comment;
    bool commentNull;
};

static ItemResult ReadItem(FakeArchive *fake) {
    CMyComPtr<IInArchive> holder(fake);
    NZArchive archive;
    CArc &arc = archive.Link.Arcs.AddNew();
    arc.Archive = holder;
    ItemResult result;
    memset(&result.meta, 0xA5, sizeof(result.meta));
    result.ok = nz_get_item_metadata(&archive, 0, &result.meta);
    if (result.ok) {
        result.commentNull = result.meta.comment == NULL;
        if (result.meta.comment && result.meta.commentLen)
            result.comment.assign(result.meta.comment, result.meta.commentLen);
    }
    return result;
}

static ArchiveResult ReadArchive(FakeArchive *fake) {
    CMyComPtr<IInArchive> holder(fake);
    NZArchive archive;
    CArc &arc = archive.Link.Arcs.AddNew();
    arc.Archive = holder;
    ArchiveResult result;
    memset(&result.meta, 0xA5, sizeof(result.meta));
    result.ok = nz_get_archive_metadata(&archive, &result.meta);
    if (result.ok) {
        result.commentNull = result.meta.comment == NULL;
        if (result.meta.comment && result.meta.commentLen)
            result.comment.assign(result.meta.comment, result.meta.commentLen);
    }
    return result;
}

static void CheckState(const char *name, uint32_t got, uint32_t want, const std::string &bytes, bool null, uint32_t len, const char *wantBytes, size_t wantLen) {
    CK(got == want, name);
    if (got == NZ_METADATA_TEXT_PRESENT) {
        CK(len == wantLen, name);
        CK(wantLen == 0 ? null : (bytes.size() == wantLen && memcmp(bytes.data(), wantBytes, wantLen) == 0), name);
    } else {
        CK(null && len == 0 && bytes.empty(), name);
    }
}

static void CheckItem(const char *name, CommentValue value, SupportMode support, uint32_t wantState, const char *wantBytes, size_t wantLen) {
    FakeArchive *fake = new FakeArchive();
    fake->itemValue = value;
    fake->itemSupport = support;
    ItemResult r = ReadItem(fake);
    CK(r.ok, name);
    CheckState(name, r.meta.commentState, wantState, r.comment, r.commentNull, r.meta.commentLen, wantBytes, wantLen);
}

static void CheckArchive(const char *name, CommentValue value, SupportMode support, uint32_t wantState, const char *wantBytes, size_t wantLen) {
    FakeArchive *fake = new FakeArchive();
    fake->archiveValue = value;
    fake->archiveSupport = support;
    ArchiveResult r = ReadArchive(fake);
    CK(r.ok, name);
    CheckState(name, r.meta.commentState, wantState, r.comment, r.commentNull, r.meta.commentLen, wantBytes, wantLen);
}

int main() {
    // Declared kpidComment: classify the actual property result.
    CheckItem("item declared present", CommentValue::Present, SupportMode::Advertise, NZ_METADATA_TEXT_PRESENT, "hello-comment", 13);
    CheckItem("item declared empty BSTR present", CommentValue::EmptyBSTR, SupportMode::Advertise, NZ_METADATA_TEXT_PRESENT, "", 0);
    CheckItem("item declared NUL BSTR length preserved", CommentValue::InnerNulBSTR, SupportMode::Advertise, NZ_METADATA_TEXT_PRESENT, "a\0b", 3);
    CheckItem("item declared VT_EMPTY absent", CommentValue::AbsentVTEmpty, SupportMode::Advertise, NZ_METADATA_TEXT_ABSENT, NULL, 0);
    CheckItem("item declared non-BSTR invalid", CommentValue::TypeUI4, SupportMode::Advertise, NZ_METADATA_TEXT_INVALID, NULL, 0);
    CheckItem("item declared GetProperty fail invalid", CommentValue::GetPropertyFail, SupportMode::Advertise, NZ_METADATA_TEXT_INVALID, NULL, 0);
    CheckItem("item declared lone surrogate invalid", CommentValue::LoneSurrogate, SupportMode::Advertise, NZ_METADATA_TEXT_INVALID, NULL, 0);
    CheckItem("item declared over limit unsupported", CommentValue::OverLimit, SupportMode::Advertise, NZ_METADATA_TEXT_UNSUPPORTED, NULL, 0);

    // Not declared: declaration wins even when a BSTR value or an error exists.
    CheckItem("item unadvertised BSTR value is unsupported", CommentValue::Present, SupportMode::NoAdvertise, NZ_METADATA_TEXT_UNSUPPORTED, NULL, 0);
    CheckItem("item unadvertised empty BSTR is unsupported", CommentValue::EmptyBSTR, SupportMode::NoAdvertise, NZ_METADATA_TEXT_UNSUPPORTED, NULL, 0);
    CheckItem("item unadvertised error is unsupported", CommentValue::GetPropertyFail, SupportMode::NoAdvertise, NZ_METADATA_TEXT_UNSUPPORTED, NULL, 0);
    CheckItem("item table lists other prop only unsupported", CommentValue::Present, SupportMode::ListOtherProp, NZ_METADATA_TEXT_UNSUPPORTED, NULL, 0);

    // Support descriptor unreadable: support unknown, fail closed unsupported.
    CheckItem("item GetNumberOfProperties fail unknown unsupported", CommentValue::Present, SupportMode::NumberOfPropertiesFail, NZ_METADATA_TEXT_UNSUPPORTED, NULL, 0);
    CheckItem("item GetPropertyInfo fail unknown unsupported", CommentValue::Present, SupportMode::PropertyInfoFail, NZ_METADATA_TEXT_UNSUPPORTED, NULL, 0);
    CheckItem("item mixed other then info fail unknown unsupported", CommentValue::Present, SupportMode::MixedOtherThenFail, NZ_METADATA_TEXT_UNSUPPORTED, NULL, 0);
    CheckItem("item comment found before info fail is supported", CommentValue::Present, SupportMode::MixedCommentThenFail, NZ_METADATA_TEXT_PRESENT, "hello-comment", 13);
    CheckItem("item comment found before info fail still VT_EMPTY absent", CommentValue::AbsentVTEmpty, SupportMode::MixedCommentThenFail, NZ_METADATA_TEXT_ABSENT, NULL, 0);

    // Archive comment follows the same declaration-first contract.
    CheckArchive("archive declared present", CommentValue::Present, SupportMode::Advertise, NZ_METADATA_TEXT_PRESENT, "hello-comment", 13);
    CheckArchive("archive declared empty BSTR present", CommentValue::EmptyBSTR, SupportMode::Advertise, NZ_METADATA_TEXT_PRESENT, "", 0);
    CheckArchive("archive declared NUL BSTR length preserved", CommentValue::InnerNulBSTR, SupportMode::Advertise, NZ_METADATA_TEXT_PRESENT, "a\0b", 3);
    CheckArchive("archive declared VT_EMPTY absent", CommentValue::AbsentVTEmpty, SupportMode::Advertise, NZ_METADATA_TEXT_ABSENT, NULL, 0);
    CheckArchive("archive declared non-BSTR invalid", CommentValue::TypeUI4, SupportMode::Advertise, NZ_METADATA_TEXT_INVALID, NULL, 0);
    CheckArchive("archive declared GetProperty fail invalid", CommentValue::GetPropertyFail, SupportMode::Advertise, NZ_METADATA_TEXT_INVALID, NULL, 0);
    CheckArchive("archive declared lone surrogate invalid", CommentValue::LoneSurrogate, SupportMode::Advertise, NZ_METADATA_TEXT_INVALID, NULL, 0);
    CheckArchive("archive declared over limit unsupported", CommentValue::OverLimit, SupportMode::Advertise, NZ_METADATA_TEXT_UNSUPPORTED, NULL, 0);
    CheckArchive("archive unadvertised BSTR value is unsupported", CommentValue::Present, SupportMode::NoAdvertise, NZ_METADATA_TEXT_UNSUPPORTED, NULL, 0);
    CheckArchive("archive unadvertised error is unsupported", CommentValue::GetPropertyFail, SupportMode::NoAdvertise, NZ_METADATA_TEXT_UNSUPPORTED, NULL, 0);
    CheckArchive("archive table lists other prop only unsupported", CommentValue::Present, SupportMode::ListOtherProp, NZ_METADATA_TEXT_UNSUPPORTED, NULL, 0);
    CheckArchive("archive GetNumberOfProperties fail unknown unsupported", CommentValue::Present, SupportMode::NumberOfPropertiesFail, NZ_METADATA_TEXT_UNSUPPORTED, NULL, 0);
    CheckArchive("archive GetPropertyInfo fail unknown unsupported", CommentValue::Present, SupportMode::PropertyInfoFail, NZ_METADATA_TEXT_UNSUPPORTED, NULL, 0);
    CheckArchive("archive mixed other then info fail unknown unsupported", CommentValue::Present, SupportMode::MixedOtherThenFail, NZ_METADATA_TEXT_UNSUPPORTED, NULL, 0);
    CheckArchive("archive comment found before info fail is supported", CommentValue::Present, SupportMode::MixedCommentThenFail, NZ_METADATA_TEXT_PRESENT, "hello-comment", 13);

    // Legacy getter and ABI layout stay untouched (smoke).
    {
        FakeArchive *fake = new FakeArchive();
        CMyComPtr<IInArchive> holder(fake);
        NZArchive archive;
        CArc &arc = archive.Link.Arcs.AddNew();
        arc.Archive = holder;
        NZItem item;
        CK(nz_get_item(&archive, 0, &item), "legacy nz_get_item still works");
        CK(item.path != NULL && strcmp(item.path, "file.txt") == 0, "legacy path unchanged");
        CK(sizeof(NZItem) == 64, "legacy NZItem layout size unchanged");
    }

    printf("COMMENT_CONTRACT_CHECKS=%d FAILURES=%d\n", g_checks, g_failures);
    return g_failures ? 1 : 0;
}
