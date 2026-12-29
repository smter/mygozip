#include "Common/Common.h"

#include "Common/MyInitGuid.h"

#include "Common/MyCom.h"
#include "Common/StringConvert.h"
#include "Common/UTFConvert.h"

#include "Windows/ErrorMsg.h"
#include "Windows/FileDir.h"
#include "Windows/FileFind.h"
#include "Windows/FileName.h"
#include "Windows/PropVariant.h"

#include "7zip/IPassword.h"
#include "7zip/PropID.h"
#include "7zip/Archive/IArchive.h"
#include "7zip/UI/Common/ArchiveExtractCallback.h"
#include "7zip/UI/Common/ArchiveOpenCallback.h"
#include "7zip/UI/Common/ExtractMode.h"
#include "7zip/UI/Common/IFileExtractCallback.h"
#include "7zip/UI/Common/LoadCodecs.h"
#include "7zip/UI/Common/OpenArchive.h"
#include "7zip/UI/Common/Update.h"
#include "7zip/UI/Common/DirItem.h"
#include "7zip/UI/Common/EnumDirItems.h"
#include "7zip/UI/Common/SetProperties.h"
#include "7zip/UI/Common/UpdateCallback.h"
#include "7zip/UI/Common/UpdateProduce.h"

#include <algorithm>
#include <chrono>
#include <cmath>
#include <cstdlib>
#include <cstring>
#include <new>
#include <vector>

#include "NanaZipEngine.h"

using namespace NWindows;

// Marks text the app shows to the user, so check-localization.py can find it.
#define NZ_TEXT(s) s

void Set_ModuleDirPrefix_From_ProgArg0(const char *s);

extern const CExternalCodecs *g_ExternalCodecs_Ptr;
const CExternalCodecs *g_ExternalCodecs_Ptr;

namespace {

CCodecs *g_Codecs;
CExternalCodecs g_External;

AString ToUTF8(const UString &s)
{
    AString a;
    ConvertUnicodeToUTF8(s, a);
    return a;
}

UString FromUTF8(const char *s)
{
    UString u;
    if (s)
        ConvertUTF8ToUnicode(AString(s), u);
    return u;
}

char *CopyMessage(const UString &s)
{
    return strdup(ToUTF8(s).Ptr());
}

double ToUnixTime(const FILETIME &ft)
{
    const UInt64 ticks = ((UInt64)ft.dwHighDateTime << 32) | ft.dwLowDateTime;
    return (double)ticks / 1e7 - 11644473600.0;
}

NZStatus StatusFromHRESULT(HRESULT res)
{
    switch (res) {
    case S_OK: return NZStatusOK;
    case E_ABORT: return NZStatusCancelled;
    case S_FALSE: return NZStatusNotAnArchive;
    case E_NOTIMPL: return NZStatusUnsupported;
    case E_OUTOFMEMORY: return NZStatusOutOfMemory;
    default: return NZStatusFailed;
    }
}

// Asks the app for a password once and remembers it for the archive, the way
// the console front end remembers -p.
struct PasswordSource
{
    const NZCallbacks *callbacks = nullptr;
    UString password;
    bool isDefined = false;
    bool wasAsked = false;

    HRESULT Get(BSTR *out)
    {
        wasAsked = true;
        if (!isDefined) {
            if (!callbacks || !callbacks->password)
                return E_ABORT;
            char *given = callbacks->password(callbacks->context);
            if (!given)
                return E_ABORT;
            password = FromUTF8(given);
            free(given);
            isDefined = true;
        }
        return StringToBstr(password, out);
    }

    void Forget()
    {
        password.Wipe_and_Empty();
        isDefined = false;
    }

    void SetPassword(const char *utf8)
    {
        if (!utf8)
            return;
        password = FromUTF8(utf8);
        isDefined = true;
    }

    // Returns false when no password is available (callback cancelled or no
    // callback). Never silently returns an empty password as defined.
    bool Ensure()
    {
        if (!isDefined) {
            if (!callbacks || !callbacks->password)
                return false;
            char *given = callbacks->password(callbacks->context);
            if (!given)
                return false;
            password = FromUTF8(given);
            free(given);
            isDefined = true;
        }
        return true;
    }
};

class ProgressReporter
{
    using Clock = std::chrono::steady_clock;
    const NZCallbacks *_callbacks;
    Clock::time_point _last;
    bool _reported = false;
    bool _cancelled = false;
    UInt64 _total = 0;

public:
    AString CurrentPath;

    explicit ProgressReporter(const NZCallbacks *callbacks): _callbacks(callbacks) {}

    void SetTotal(UInt64 total) { _total = total; }

    // The engine reports progress far more often than a UI can draw, so calls
    // closer than 30 ms apart are dropped unless forced.
    HRESULT Report(UInt64 completed, bool force = false)
    {
        if (_cancelled)
            return E_ABORT;
        if (!_callbacks || !_callbacks->progress)
            return S_OK;
        const auto now = Clock::now();
        if (!force && _reported && now - _last < std::chrono::milliseconds(30))
            return S_OK;
        _last = now;
        _reported = true;
        const char *path = CurrentPath.IsEmpty() ? nullptr : CurrentPath.Ptr();
        _cancelled = !_callbacks->progress(_callbacks->context, completed, _total, path);
        return _cancelled ? E_ABORT : S_OK;
    }
};

struct OpenUI final: IOpenCallbackUI
{
    PasswordSource &Password;
    ProgressReporter Progress;

    OpenUI(PasswordSource &password, const NZCallbacks *callbacks):
        Password(password), Progress(callbacks) {}

    Z7_IFACE_IMP(IOpenCallbackUI)
};

HRESULT OpenUI::Open_CheckBreak() { return S_OK; }

HRESULT OpenUI::Open_SetTotal(const UInt64 *, const UInt64 *bytes)
{
    if (bytes)
        Progress.SetTotal(*bytes);
    return S_OK;
}

HRESULT OpenUI::Open_SetCompleted(const UInt64 *, const UInt64 *bytes)
{
    return bytes ? Progress.Report(*bytes) : S_OK;
}

HRESULT OpenUI::Open_Finished() { return S_OK; }

HRESULT OpenUI::Open_CryptoGetTextPassword(BSTR *password) { return Password.Get(password); }

const char *OperationResultMessage(Int32 opRes, bool encrypted)
{
    using namespace NArchive::NExtract::NOperationResult;
    switch (opRes) {
    case kUnsupportedMethod: return NZ_TEXT("Unsupported compression method");
    case kDataError: return encrypted ? NZ_TEXT("Data error. Wrong password?") : NZ_TEXT("Data error");
    case kCRCError: return encrypted ? NZ_TEXT("CRC failed. Wrong password?") : NZ_TEXT("CRC failed");
    case kUnavailable: return NZ_TEXT("Data is unavailable");
    case kUnexpectedEnd: return NZ_TEXT("Unexpected end of data");
    case kDataAfterEnd: return NZ_TEXT("There is data after the end of the payload");
    case kIsNotArc: return NZ_TEXT("Is not an archive");
    case kHeadersError: return NZ_TEXT("Headers error");
    case kWrongPassword: return NZ_TEXT("Wrong password");
    default: return NZ_TEXT("Unknown error");
    }
}

class ExtractUI final:
    public IFolderArchiveExtractCallback,
    public IFolderArchiveExtractCallback2,
    public ICryptoGetTextPassword,
    public CMyUnknownImp
{
    Z7_COM_QI_BEGIN2(IFolderArchiveExtractCallback)
    Z7_COM_QI_ENTRY(IFolderArchiveExtractCallback2)
    Z7_COM_QI_ENTRY(ICryptoGetTextPassword)
    Z7_COM_QI_END
    Z7_COM_ADDREF_RELEASE

    Z7_IFACE_COM7_IMP(IProgress)
    Z7_IFACE_COM7_IMP(IFolderArchiveExtractCallback)
    Z7_IFACE_COM7_IMP(IFolderArchiveExtractCallback2)
    Z7_IFACE_COM7_IMP(ICryptoGetTextPassword)

    const NZCallbacks *_callbacks;
    PasswordSource &_password;
    ProgressReporter _progress;
    UInt64 _completed = 0;
    bool _currentIsFolder = false;
    // A solid block is decoded from its start, so the engine also reports
    // items it only reads past. Those are not part of the result.
    bool _currentIsWanted = false;

    void Fail(const char *path, const char *message)
    {
        FailureCount++;
        if (_callbacks && _callbacks->failure)
            _callbacks->failure(_callbacks->context, path, message);
    }

public:
    UInt64 FileCount = 0;
    UInt64 FolderCount = 0;
    UInt64 FailureCount = 0;
    bool SawWrongPassword = false;

    ExtractUI(const NZCallbacks *callbacks, PasswordSource &password):
        _callbacks(callbacks), _password(password), _progress(callbacks) {}

    void Finish() { _progress.Report(_completed, true); }
};

Z7_COM7F_IMF(ExtractUI::SetTotal(UInt64 total))
{
    _progress.SetTotal(total);
    return S_OK;
}

Z7_COM7F_IMF(ExtractUI::SetCompleted(const UInt64 *completed))
{
    if (completed)
        _completed = *completed;
    return _progress.Report(_completed);
}

Z7_COM7F_IMF(ExtractUI::AskOverwrite(
    const wchar_t *existName, const FILETIME *existTime, const UInt64 *existSize,
    const wchar_t *newName, const FILETIME *newTime, const UInt64 *newSize,
    Int32 *answer))
{
    if (!_callbacks || !_callbacks->overwrite) {
        *answer = NOverwriteAnswer::kYesToAll;
        return S_OK;
    }
    const NZFileStamp existing = { existSize ? *existSize : 0, existTime ? ToUnixTime(*existTime) : NAN };
    const NZFileStamp incoming = { newSize ? *newSize : 0, newTime ? ToUnixTime(*newTime) : NAN };
    const NZOverwriteAnswer given = _callbacks->overwrite(
        _callbacks->context,
        ToUTF8(UString(existName)).Ptr(), existing,
        ToUTF8(UString(newName)).Ptr(), incoming);
    switch (given) {
    case NZOverwriteYes: *answer = NOverwriteAnswer::kYes; break;
    case NZOverwriteYesToAll: *answer = NOverwriteAnswer::kYesToAll; break;
    case NZOverwriteNo: *answer = NOverwriteAnswer::kNo; break;
    case NZOverwriteNoToAll: *answer = NOverwriteAnswer::kNoToAll; break;
    case NZOverwriteAutoRename: *answer = NOverwriteAnswer::kAutoRename; break;
    case NZOverwriteCancel: return E_ABORT;
    }
    return S_OK;
}

Z7_COM7F_IMF(ExtractUI::PrepareOperation(const wchar_t *name, Int32 isFolder, Int32 askExtractMode, const UInt64 *))
{
    _currentIsFolder = isFolder != 0;
    _currentIsWanted = askExtractMode != NArchive::NExtract::NAskMode::kSkip;
    _progress.CurrentPath = ToUTF8(UString(name ? name : L""));
    return _progress.Report(_completed);
}

Z7_COM7F_IMF(ExtractUI::MessageError(const wchar_t *message))
{
    Fail(nullptr, ToUTF8(UString(message)).Ptr());
    return S_OK;
}

Z7_COM7F_IMF(ExtractUI::SetOperationResult(Int32 opRes, Int32 encrypted))
{
    const bool wanted = _currentIsWanted;
    _currentIsWanted = false;
    if (opRes == NArchive::NExtract::NOperationResult::kOK) {
        if (wanted)
            (_currentIsFolder ? FolderCount : FileCount)++;
        return S_OK;
    }
    if (encrypted)
        SawWrongPassword = true;
    Fail(_progress.CurrentPath.IsEmpty() ? nullptr : _progress.CurrentPath.Ptr(),
         OperationResultMessage(opRes, encrypted != 0));
    return S_OK;
}

Z7_COM7F_IMF(ExtractUI::ReportExtractResult(Int32 opRes, Int32 encrypted, const wchar_t *name))
{
    if (name)
        _progress.CurrentPath = ToUTF8(UString(name));
    return SetOperationResult(opRes, encrypted);
}

Z7_COM7F_IMF(ExtractUI::CryptoGetTextPassword(BSTR *password))
{
    return _password.Get(password);
}


bool OutputCallbacksHeaderValid(const NZOutputCallbacks *output)
{
    return output != nullptr
        && output->version == NZ_OUTPUT_CALLBACKS_VERSION
        && output->structSize >= sizeof(NZOutputCallbacks);
}

class ApprovedExtractCallback;

class ApprovedOutputStream final : public ISequentialOutStream, public CMyUnknownImp
{
    Z7_COM_QI_BEGIN2(ISequentialOutStream)
    Z7_COM_QI_END
    Z7_COM_ADDREF_RELEASE
    Z7_IFACE_COM7_IMP(ISequentialOutStream)
public:
    ApprovedExtractCallback *_callback;
    explicit ApprovedOutputStream(ApprovedExtractCallback *callback): _callback(callback) {}
};

// Approved extraction callback: item bytes go to the output callbacks instead
// of CArchiveExtractCallback's path-based filesystem writes. Directories and
// symlinks are created by the caller in end_item when the item result is OK.
class ApprovedExtractCallback final:
    public IArchiveExtractCallback,
    public ICryptoGetTextPassword,
    public CMyUnknownImp
{
    Z7_COM_QI_BEGIN2(IArchiveExtractCallback)
    Z7_COM_QI_ENTRY(ICryptoGetTextPassword)
    Z7_COM_QI_END
    Z7_COM_ADDREF_RELEASE
    Z7_IFACE_COM7_IMP(IProgress)
    Z7_IFACE_COM7_IMP(IArchiveExtractCallback)
    Z7_IFACE_COM7_IMP(ICryptoGetTextPassword)

    const NZCallbacks *_callbacks;
    const NZOutputCallbacks *_output;
    const CArc &_arc;
    IInArchive *_in;
    PasswordSource &_password;
    ProgressReporter _progress;
    UInt64 _completed = 0;
    UInt32 _currentIndex = 0;
    AString _currentPath;
    unsigned _currentKind = 0; // 0 none, 1 file, 2 dir, 3 symlink
    bool _begun = false;
    bool _itemFailed = false;
    bool _writeFailed = false;
    bool _currentEncrypted = false;
    AString _writeError;

    void ClearCurrent()
    {
        _currentIndex = 0;
        _currentKind = 0;
        _begun = false;
        _itemFailed = false;
        _writeFailed = false;
        _currentEncrypted = false;
        _writeError.Empty();
        _currentPath.Empty();
    }

    void Fail(const char *message)
    {
        FailureCount++;
        if (_callbacks && _callbacks->failure) {
            const char *path = _currentPath.IsEmpty() ? nullptr : _currentPath.Ptr();
            _callbacks->failure(_callbacks->context, path, message);
        }
    }

    HRESULT ReadItemProps(UInt32 index, bool &isDir, bool &isSymlink, bool &isHardLink, AString &linkTarget)
    {
        isDir = false;
        isSymlink = false;
        isHardLink = false;
        linkTarget.Empty();
        _currentPath.Empty();
        UString path;
        if (_arc.GetItem_Path(index, path) == S_OK)
            _currentPath = ToUTF8(path);
        if (Archive_IsItem_Dir(_in, index, isDir) != S_OK)
            return E_FAIL;
        Archive_GetItemBoolProp(_in, index, kpidEncrypted, _currentEncrypted);
        NCOM::CPropVariant prop;
        if (_in->GetProperty(index, kpidSymLink, &prop) == S_OK
            && prop.vt == VT_BSTR && prop.bstrVal && ::SysStringLen(prop.bstrVal) > 0) {
            isSymlink = true;
            linkTarget = ToUTF8(UString(prop.bstrVal));
        }
        prop.Clear();
        if (_in->GetProperty(index, kpidHardLink, &prop) == S_OK
            && prop.vt == VT_BSTR && prop.bstrVal && ::SysStringLen(prop.bstrVal) > 0)
            isHardLink = true;
        return S_OK;
    }

public:
    UInt64 FileCount = 0;
    UInt64 FolderCount = 0;
    UInt64 FailureCount = 0;
    bool SawWrongPassword = false;

    ApprovedExtractCallback(const CArc &arc, const NZCallbacks *callbacks,
                            const NZOutputCallbacks *output, PasswordSource &password):
        _callbacks(callbacks), _output(output), _arc(arc), _in(arc.Archive),
        _password(password), _progress(callbacks) {}

    int WriteBytes(const Byte *data, size_t size)
    {
        if (!_output || !_output->write_item)
            return 1;
        char error[512] = {};
        if (_output->write_item(_output->context, data, (uint64_t)size,
                                error, (uint32_t)sizeof(error)) != 0) {
            _writeFailed = true;
            _writeError = error[0] ? error : "Can't write the staged file";
            return 1;
        }
        return 0;
    }

    // Called after IInArchive::Extract returns. Aborts an item that the engine
    // could not finish and turns an engine-level failure into one failure
    // event/count if the callback path did not already report it.
    void Finalize(HRESULT res)
    {
        if (_begun) {
            if (_output && _output->abort_item)
                _output->abort_item(_output->context, _currentIndex);
            if (!_itemFailed) {
                if (_writeFailed)
                    Fail(_writeError.IsEmpty() ? "Can't write the staged file" : _writeError.Ptr());
                else if (res != E_ABORT)
                    Fail("Extraction of the item was interrupted");
            }
        } else if (!_itemFailed && res != S_OK && res != E_ABORT
                   && !SawWrongPassword && FailureCount == 0) {
            AString message = ToUTF8(NError::MyFormatMessage(res));
            Fail(message.IsEmpty() ? "Extraction failed" : message.Ptr());
        }
        ClearCurrent();
    }
};

Z7_COM7F_IMF(ApprovedExtractCallback::SetTotal(UInt64 total))
{
    _progress.SetTotal(total);
    return S_OK;
}

Z7_COM7F_IMF(ApprovedExtractCallback::SetCompleted(const UInt64 *completed))
{
    if (completed)
        _completed = *completed;
    return _progress.Report(_completed);
}

Z7_COM7F_IMF(ApprovedExtractCallback::GetStream(UInt32 index, ISequentialOutStream **outStream, Int32 askExtractMode))
{
    *outStream = nullptr;
    ClearCurrent();
    _currentIndex = index;
    if (askExtractMode != NArchive::NExtract::NAskMode::kExtract) {
        UString path;
        if (_arc.GetItem_Path(index, path) == S_OK)
            _currentPath = ToUTF8(path);
        Archive_GetItemBoolProp(_in, index, kpidEncrypted, _currentEncrypted);
        return S_OK;
    }
    bool isDir = false, isSymlink = false, isHardLink = false;
    AString target;
    if (ReadItemProps(index, isDir, isSymlink, isHardLink, target) != S_OK) {
        Fail("Can't read item metadata");
        _itemFailed = true;
        return S_OK;
    }
    if (isHardLink) {
        Fail("Hard links are not supported by the staged output adapter");
        _itemFailed = true;
        return S_OK;
    }
    uint32_t kind = NZItemKindFile;
    unsigned stateKind = 1;
    const char *targetPtr = nullptr;
    if (isDir) {
        kind = NZItemKindDirectory;
        stateKind = 2;
    } else if (isSymlink) {
        kind = NZItemKindSymlink;
        stateKind = 3;
        targetPtr = target.Ptr();
    }
    if (!_output || !_output->begin_item) {
        Fail("Output callbacks are missing");
        _itemFailed = true;
        return S_OK;
    }
    char error[512] = {};
    if (_output->begin_item(_output->context, index, kind, targetPtr,
                            error, (uint32_t)sizeof(error)) != 0) {
        Fail(error[0] ? error : "Can't prepare the staged output item");
        _itemFailed = true;
        return S_OK;
    }
    _currentKind = stateKind;
    _begun = true;
    if (kind == NZItemKindFile) {
        ApprovedOutputStream *stream = new ApprovedOutputStream(this);
        CMyComPtr<ISequentialOutStream> ref(stream);
        *outStream = ref.Detach();
    } else if (kind == NZItemKindSymlink) {
        // Formats such as tar handle symlinks entirely inside GetStream: with
        // no output stream they neither call PrepareOperation nor
        // SetOperationResult. Finish the staged link here, otherwise Finalize
        // would report a completed item as interrupted.
        char endError[512] = {};
        const int rc = _output->end_item
            ? _output->end_item(_output->context, index, endError, (uint32_t)sizeof(endError))
            : 1;
        if (rc != 0) {
            if (_output->abort_item)
                _output->abort_item(_output->context, index);
            Fail(endError[0] ? endError : "Can't create the staged link");
            _itemFailed = true;
        } else {
            FileCount++;
            _begun = false;
            _currentKind = 0;
        }
    }
    if (!_currentPath.IsEmpty())
        _progress.CurrentPath = _currentPath;
    return S_OK;
}

Z7_COM7F_IMF(ApprovedExtractCallback::PrepareOperation(Int32 askExtractMode))
{
    (void)askExtractMode;
    if (!_currentPath.IsEmpty())
        _progress.CurrentPath = _currentPath;
    return _progress.Report(_completed);
}

Z7_COM7F_IMF(ApprovedExtractCallback::SetOperationResult(Int32 opRes))
{
    if (_itemFailed) {
        ClearCurrent();
        return S_OK;
    }
    if (!_begun) {
        if (opRes != NArchive::NExtract::NOperationResult::kOK) {
            if (_currentEncrypted)
                SawWrongPassword = true;
            Fail(OperationResultMessage(opRes, _currentEncrypted));
        }
        ClearCurrent();
        return S_OK;
    }
    char error[512] = {};
    const bool ok = (opRes == NArchive::NExtract::NOperationResult::kOK) && !_writeFailed;
    if (_currentKind == 1) {
        if (!ok) {
            if (_output && _output->abort_item)
                _output->abort_item(_output->context, _currentIndex);
            if (_currentEncrypted)
                SawWrongPassword = true;
            if (_writeFailed)
                Fail(_writeError.IsEmpty() ? "Can't write the staged file" : _writeError.Ptr());
            else
                Fail(OperationResultMessage(opRes, _currentEncrypted));
        } else {
            int rc = (_output && _output->end_item)
                ? _output->end_item(_output->context, _currentIndex, error, (uint32_t)sizeof(error))
                : 1;
            if (rc != 0) {
                if (_output && _output->abort_item)
                    _output->abort_item(_output->context, _currentIndex);
                Fail(error[0] ? error : "Can't finish the staged file");
            } else {
                FileCount++;
            }
        }
    } else if (_currentKind == 2 || _currentKind == 3) {
        if (!ok) {
            if (_output && _output->abort_item)
                _output->abort_item(_output->context, _currentIndex);
            if (_currentEncrypted)
                SawWrongPassword = true;
            Fail(OperationResultMessage(opRes, _currentEncrypted));
        } else {
            int rc = (_output && _output->end_item)
                ? _output->end_item(_output->context, _currentIndex, error, (uint32_t)sizeof(error))
                : 1;
            if (rc != 0) {
                if (_output && _output->abort_item)
                    _output->abort_item(_output->context, _currentIndex);
                Fail(error[0] ? error : "Can't create the staged entry");
            } else if (_currentKind == 2) {
                FolderCount++;
            } else {
                FileCount++;
            }
        }
    }
    ClearCurrent();
    return S_OK;
}

Z7_COM7F_IMF(ApprovedExtractCallback::CryptoGetTextPassword(BSTR *password))
{
    return _password.Get(password);
}

Z7_COM7F_IMF(ApprovedOutputStream::Write(const void *data, UInt32 size, UInt32 *processedSize))
{
    if (processedSize)
        *processedSize = 0;
    if (size == 0)
        return S_OK;
    if (!_callback || _callback->WriteBytes((const Byte *)data, size) != 0)
        return E_FAIL;
    if (processedSize)
        *processedSize = size;
    return S_OK;
}

UInt64 UInt64Prop(const NCOM::CPropVariant &prop, bool &defined)
{
    defined = true;
    switch (prop.vt) {
    case VT_UI8: return prop.uhVal.QuadPart;
    case VT_UI4: return prop.ulVal;
    case VT_UI2: return prop.uiVal;
    case VT_UI1: return prop.bVal;
    default: defined = false; return 0;
    }
}

enum class MetadataTextResult { Ok, Invalid, TooLarge };

// Encodes a UString as strict UTF-8, preserving embedded NUL code points.
// Lone surrogates and code points above U+10FFFF are invalid; text larger than
// the public metadata text bound is too large. Neither is replaced or
// truncated.
MetadataTextResult MetadataToUTF8(const UString &src, std::vector<char> &out)
{
    out.clear();
    const unsigned len = src.Len();
    const wchar_t *p = src.Ptr();
    for (unsigned i = 0; i < len; i++) {
        UInt32 cp = (UInt32)p[i];
        // UString stores non-BMP text as UTF-16 surrogate pairs on this
        // fork even when wchar_t is 32-bit, so always combine them here.
        if (cp >= 0xd800 && cp <= 0xdbff) {
            if (i + 1 >= len)
                return MetadataTextResult::Invalid;
            const UInt32 low = (UInt32)p[++i];
            if (low < 0xdc00 || low > 0xdfff)
                return MetadataTextResult::Invalid;
            cp = 0x10000 + ((cp - 0xd800) << 10) + (low - 0xdc00);
        } else if (cp >= 0xd800 && cp <= 0xdfff) {
            return MetadataTextResult::Invalid;
        }
        if (cp > 0x10ffff)
            return MetadataTextResult::Invalid;
        if (cp < 0x80) {
            out.push_back((char)cp);
        } else if (cp < 0x800) {
            out.push_back((char)(0xc0 | (cp >> 6)));
            out.push_back((char)(0x80 | (cp & 0x3f)));
        } else if (cp < 0x10000) {
            out.push_back((char)(0xe0 | (cp >> 12)));
            out.push_back((char)(0x80 | ((cp >> 6) & 0x3f)));
            out.push_back((char)(0x80 | (cp & 0x3f)));
        } else {
            out.push_back((char)(0xf0 | (cp >> 18)));
            out.push_back((char)(0x80 | ((cp >> 12) & 0x3f)));
            out.push_back((char)(0x80 | ((cp >> 6) & 0x3f)));
            out.push_back((char)(0x80 | (cp & 0x3f)));
        }
        if (out.size() > (size_t)NZ_METADATA_MAX_TEXT_BYTES)
            return MetadataTextResult::TooLarge;
    }
    return MetadataTextResult::Ok;
}

// Property-table declaration is three-valued. A failed count/info call leaves
// the support unknown; callers must not turn that into "advertised". The
// metadata getters fail closed (commentState unsupported) for unknown support.
enum class PropDeclaration { Unknown, Absent, Present };

PropDeclaration QueryCommentDeclaration(IInArchive *in, bool archiveLevel)
{
    UInt32 count = 0;
    const HRESULT countHr = archiveLevel
        ? in->GetNumberOfArchiveProperties(&count)
        : in->GetNumberOfProperties(&count);
    if (countHr != S_OK)
        return PropDeclaration::Unknown;
    for (UInt32 i = 0; i < count; i++) {
        BSTR name = nullptr;
        PROPID id = 0;
        VARTYPE vt = VT_EMPTY;
        const HRESULT hr = archiveLevel
            ? in->GetArchivePropertyInfo(i, &name, &id, &vt)
            : in->GetPropertyInfo(i, &name, &id, &vt);
        if (name)
            ::SysFreeString(name);
        if (hr == S_OK && id == kpidComment)
            return PropDeclaration::Present;
        if (hr != S_OK)
            return PropDeclaration::Unknown;
    }
    return PropDeclaration::Absent;
}

UInt32 CopyMetadataText(const std::vector<char> &utf8, AString &dest, const char **ptr)
{
    if (utf8.empty()) {
        dest.Empty();
        *ptr = nullptr;
        return 0;
    }
    dest.SetFrom(utf8.data(), (unsigned)utf8.size());
    *ptr = dest.Ptr();
    return (UInt32)dest.Len();
}

}

struct NZArchive
{
    CArchiveLink Link;
    PasswordSource Password;
    UInt64 PackSize = 0;
    AString Format;
    AString Method;
    AString ItemPath;
    AString ItemMethod;
    AString ItemSymlink;
    AString ItemComment;
    AString ArchiveComment;
    // -1 not queried, 0 unknown (not cached), 1 absent, 2 present.
    int ItemCommentDeclaration = -1;
    int ArchiveCommentDeclaration = -1;

    const CArc &Arc() const { return Link.Arcs.Back(); }
};

NZStatus nz_initialize(const char *moduleDirectory, char **message)
{
    if (g_Codecs)
        return NZStatusOK;
    AString arg0(moduleDirectory);
    arg0 += "/NanaZip";
    Set_ModuleDirPrefix_From_ProgArg0(arg0.Ptr());

    CCodecs *codecs = new CCodecs;
    CMyComPtr<ICompressCodecsInfo> owner(codecs);
    const HRESULT res = codecs->Load();
    if (res != S_OK || codecs->Formats.Size() == 0) {
        if (message) {
            UString s(NZ_TEXT("Can't load the NanaZip codec module"));
            if (!codecs->MainDll_ErrorPath.IsEmpty()) {
                s += ": ";
                s += fs2us(codecs->MainDll_ErrorPath);
            }
            *message = CopyMessage(s);
        }
        return NZStatusFailed;
    }
    g_External.GetCodecs = codecs;
    g_External.GetHashers = codecs;
    g_ExternalCodecs_Ptr = &g_External;
    g_Codecs = codecs;
    return NZStatusOK;
}

NZArchive *nz_open(const char *path, const NZCallbacks *callbacks, NZStatus *status, char **message)
{
    NZStatus ignoredStatus;
    if (!status)
        status = &ignoredStatus;
    auto fail = [&](NZStatus s, const UString &text) -> NZArchive * {
        *status = s;
        if (message)
            *message = CopyMessage(text);
        return nullptr;
    };

    const UString upath = FromUTF8(path);
    NFile::NFind::CFileInfo fi;
    if (!fi.Find_FollowLink(us2fs(upath)))
        return fail(NZStatusIO, NError::MyFormatMessage(GetLastError_noZero_HRESULT()));
    if (fi.IsDir())
        return fail(NZStatusNotAnArchive, UString(NZ_TEXT("This is a folder, not an archive")));

    NZArchive *archive = new NZArchive;
    archive->PackSize = fi.Size;
    archive->Password.callbacks = callbacks;
    OpenUI ui(archive->Password, callbacks);

    CObjectVector<COpenType> types;
    CIntVector excludedFormats;
    COpenOptions options;
    options.props = nullptr;
    options.codecs = g_Codecs;
    options.types = &types;
    options.excludedFormats = &excludedFormats;
    options.filePath = upath;

    const HRESULT res = archive->Link.Open_Strict(options, &ui);
    archive->Password.callbacks = nullptr;
    if (res != S_OK) {
        const bool asked = archive->Password.wasAsked;
        delete archive;
        if (res == E_ABORT)
            return fail(NZStatusCancelled, UString(NZ_TEXT("Cancelled")));
        if (res == S_FALSE)
            return asked
                ? fail(NZStatusWrongPassword, UString(NZ_TEXT("Can't open the encrypted archive. Wrong password?")))
                : fail(NZStatusNotAnArchive, UString(NZ_TEXT("NanaZip can't open this file as an archive")));
        return fail(StatusFromHRESULT(res), NError::MyFormatMessage(res));
    }

    const CArc &arc = archive->Arc();
    if (arc.FormatIndex >= 0)
        archive->Format = ToUTF8(g_Codecs->Formats[(unsigned)arc.FormatIndex].Name);
    NCOM::CPropVariant prop;
    if (arc.Archive->GetArchiveProperty(kpidMethod, &prop) == S_OK && prop.vt == VT_BSTR)
        archive->Method = ToUTF8(UString(prop.bstrVal));
    *status = NZStatusOK;
    return archive;
}

void nz_close(NZArchive *archive)
{
    if (!archive)
        return;
    archive->Link.Close();
    delete archive;
}

void nz_archive_info(NZArchive *archive, NZArchiveInfo *info)
{
    *info = NZArchiveInfo();
    IInArchive *in = archive->Arc().Archive;
    info->format = archive->Format.Ptr();
    info->method = archive->Method.Ptr();
    in->GetNumberOfItems(&info->itemCount);
    info->physicalSize = archive->PackSize;

    bool defined;
    NCOM::CPropVariant prop;
    if (in->GetArchiveProperty(kpidPhySize, &prop) == S_OK) {
        const UInt64 v = UInt64Prop(prop, defined);
        if (defined)
            info->physicalSize = v;
    }
    prop.Clear();
    if (in->GetArchiveProperty(kpidHeadersSize, &prop) == S_OK)
        info->headersSize = UInt64Prop(prop, defined);
    prop.Clear();
    if (in->GetArchiveProperty(kpidNumBlocks, &prop) == S_OK)
        info->blockCount = UInt64Prop(prop, defined);
    prop.Clear();
    if (in->GetArchiveProperty(kpidSolid, &prop) == S_OK && prop.vt == VT_BOOL)
        info->isSolid = prop.boolVal != VARIANT_FALSE;
}

bool nz_get_item(NZArchive *archive, uint32_t index, NZItem *item)
{
    *item = NZItem();
    const CArc &arc = archive->Arc();
    IInArchive *in = arc.Archive;

    UString path;
    if (arc.GetItem_Path(index, path) != S_OK)
        return false;
    archive->ItemPath = ToUTF8(path);
    item->path = archive->ItemPath.Ptr();

    Archive_IsItem_Dir(in, index, item->isDirectory);
    Archive_GetItemBoolProp(in, index, kpidEncrypted, item->isEncrypted);

    NCOM::CPropVariant prop;
    if (in->GetProperty(index, kpidSize, &prop) == S_OK)
        item->size = UInt64Prop(prop, item->hasSize);
    prop.Clear();
    if (in->GetProperty(index, kpidPackSize, &prop) == S_OK)
        item->packedSize = UInt64Prop(prop, item->hasPackedSize);
    prop.Clear();
    if (in->GetProperty(index, kpidMTime, &prop) == S_OK && prop.vt == VT_FILETIME) {
        item->modified = ToUnixTime(prop.filetime);
        item->hasModified = true;
    }
    prop.Clear();
    if (in->GetProperty(index, kpidCRC, &prop) == S_OK && prop.vt == VT_UI4) {
        item->crc = prop.ulVal;
        item->hasCRC = true;
    }
    prop.Clear();
    if (in->GetProperty(index, kpidPosixAttrib, &prop) == S_OK && prop.vt == VT_UI4)
        item->posixMode = prop.ulVal;
    prop.Clear();
    archive->ItemMethod.Empty();
    if (in->GetProperty(index, kpidMethod, &prop) == S_OK && prop.vt == VT_BSTR)
        archive->ItemMethod = ToUTF8(UString(prop.bstrVal));
    item->method = archive->ItemMethod.Ptr();
    prop.Clear();
    archive->ItemSymlink.Empty();
    if (in->GetProperty(index, kpidSymLink, &prop) == S_OK && prop.vt == VT_BSTR)
        archive->ItemSymlink = ToUTF8(UString(prop.bstrVal));
    item->symlinkTarget = archive->ItemSymlink.IsEmpty() ? nullptr : archive->ItemSymlink.Ptr();
    return true;
}

bool nz_get_item_metadata(NZArchive *archive, uint32_t index, NZItemMetadata *item)
{
    if (!item)
        return false;
    *item = NZItemMetadata();
    if (!archive)
        return false;
    const CArc &arc = archive->Arc();
    IInArchive *in = arc.Archive;
    UInt32 numItems = 0;
    if (in->GetNumberOfItems(&numItems) != S_OK || index >= numItems)
        return false;

    UString path;
    if (arc.GetItem_Path(index, path) != S_OK)
        return false;
    std::vector<char> pathUtf8;
    if (MetadataToUTF8(path, pathUtf8) != MetadataTextResult::Ok)
        return false;
    item->index = index;
    item->pathLen = CopyMetadataText(pathUtf8, archive->ItemPath, &item->path);

    NCOM::CPropVariant prop;
    if (in->GetProperty(index, kpidMTime, &prop) == S_OK && prop.vt == VT_FILETIME) {
        item->mtimeFiletime = ((UInt64)prop.filetime.dwHighDateTime << 32) | prop.filetime.dwLowDateTime;
        item->hasMTime = true;
        const unsigned precTemp = prop.wReserved1;
        if (precTemp != 0 && precTemp <= k_PropVar_TimePrec_1ns && prop.wReserved3 == 0) {
            const unsigned nsTemp = prop.wReserved2;
            if (nsTemp < 100) {
                item->mtimePrec = precTemp;
                item->mtimeNs100 = nsTemp;
            }
        }
    }
    prop.Clear();
    if (in->GetProperty(index, kpidTimeType, &prop) == S_OK && prop.vt == VT_UI4) {
        item->timeType = prop.ulVal;
        item->hasTimeType = true;
    }
    prop.Clear();
    if (in->GetProperty(index, kpidPosixAttrib, &prop) == S_OK && prop.vt == VT_UI4) {
        item->posixMode = prop.ulVal;
        item->hasPosixMode = true;
    }
    prop.Clear();

    uint32_t commentState = NZ_METADATA_TEXT_UNSUPPORTED;
    std::vector<char> commentUtf8;
    if (archive->ItemCommentDeclaration < 0) {
        switch (QueryCommentDeclaration(in, false)) {
        case PropDeclaration::Present: archive->ItemCommentDeclaration = 2; break;
        case PropDeclaration::Absent: archive->ItemCommentDeclaration = 1; break;
        default: break;  // Unknown: fail closed below, retry on next call.
        }
    }
    if (archive->ItemCommentDeclaration != 2) {
        // Declaration wins: an unadvertised or unknown comment property is
        // unsupported even if GetProperty would return a BSTR value.
        commentState = NZ_METADATA_TEXT_UNSUPPORTED;
    } else {
        const HRESULT commentHr = in->GetProperty(index, kpidComment, &prop);
        if (commentHr != S_OK)
            commentState = NZ_METADATA_TEXT_INVALID;
        else if (prop.vt == VT_EMPTY)
            commentState = NZ_METADATA_TEXT_ABSENT;
        else if (prop.vt == VT_BSTR && prop.bstrVal) {
            UString text;
            text.SetFromBstr(prop.bstrVal);
            switch (MetadataToUTF8(text, commentUtf8)) {
            case MetadataTextResult::Ok: commentState = NZ_METADATA_TEXT_PRESENT; break;
            case MetadataTextResult::TooLarge: commentState = NZ_METADATA_TEXT_UNSUPPORTED; break;
            default: commentState = NZ_METADATA_TEXT_INVALID; break;
            }
        } else
            commentState = NZ_METADATA_TEXT_INVALID;
    }
    item->commentState = commentState;
    if (commentState == NZ_METADATA_TEXT_PRESENT) {
        item->commentLen = CopyMetadataText(commentUtf8, archive->ItemComment, &item->comment);
    } else {
        archive->ItemComment.Empty();
        item->comment = nullptr;
        item->commentLen = 0;
    }
    return true;
}

bool nz_get_item_attrib(NZArchive *archive, uint32_t index, NZItemAttrib *item)
{
    if (!item)
        return false;
    *item = NZItemAttrib();
    if (!archive || archive->Link.Arcs.IsEmpty())
        return false;
    const CArc &arc = archive->Arc();
    IInArchive *in = arc.Archive;
    if (!in)
        return false;
    UInt32 numItems = 0;
    if (in->GetNumberOfItems(&numItems) != S_OK || index >= numItems)
        return false;
    item->index = index;
    NCOM::CPropVariant prop;
    const HRESULT hr = in->GetProperty(index, kpidAttrib, &prop);
    if (hr != S_OK) {
        // A failed read is a query failure, not an absent attribute.
        *item = NZItemAttrib();
        return false;
    }
    if (prop.vt == VT_UI4) {
        item->attrib = prop.ulVal;
        item->hasAttrib = true;
        return true;
    }
    if (prop.vt == VT_EMPTY)
        return true;  // Known absence: hasAttrib stays false, attrib stays 0.
    // Any other PROPVARIANT type (including VT_NULL) violates the handler
    // contract and must not be reported as a known absence.
    *item = NZItemAttrib();
    return false;
}

bool nz_get_archive_metadata(NZArchive *archive, NZArchiveMetadata *meta)
{
    if (!meta)
        return false;
    *meta = NZArchiveMetadata();
    if (!archive)
        return false;
    const CArc &arc = archive->Arc();
    IInArchive *in = arc.Archive;
    NCOM::CPropVariant prop;
    uint32_t state = NZ_METADATA_TEXT_UNSUPPORTED;
    std::vector<char> utf8;
    if (archive->ArchiveCommentDeclaration < 0) {
        switch (QueryCommentDeclaration(in, true)) {
        case PropDeclaration::Present: archive->ArchiveCommentDeclaration = 2; break;
        case PropDeclaration::Absent: archive->ArchiveCommentDeclaration = 1; break;
        default: break;  // Unknown: fail closed below, retry on next call.
        }
    }
    if (archive->ArchiveCommentDeclaration != 2) {
        // Declaration wins: unknown or absent support never reports a value.
        state = NZ_METADATA_TEXT_UNSUPPORTED;
    } else {
        const HRESULT commentHr = in->GetArchiveProperty(kpidComment, &prop);
        if (commentHr != S_OK)
            state = NZ_METADATA_TEXT_INVALID;
        else if (prop.vt == VT_EMPTY)
            state = NZ_METADATA_TEXT_ABSENT;
        else if (prop.vt == VT_BSTR && prop.bstrVal) {
            UString text;
            text.SetFromBstr(prop.bstrVal);
            switch (MetadataToUTF8(text, utf8)) {
            case MetadataTextResult::Ok: state = NZ_METADATA_TEXT_PRESENT; break;
            case MetadataTextResult::TooLarge: state = NZ_METADATA_TEXT_UNSUPPORTED; break;
            default: state = NZ_METADATA_TEXT_INVALID; break;
            }
        } else
            state = NZ_METADATA_TEXT_INVALID;
    }
    meta->commentState = state;
    if (state == NZ_METADATA_TEXT_PRESENT) {
        meta->commentLen = CopyMetadataText(utf8, archive->ArchiveComment, &meta->comment);
    } else {
        archive->ArchiveComment.Empty();
        meta->comment = nullptr;
        meta->commentLen = 0;
    }
    CMyComPtr<IOutArchive> outArchive;
    UInt32 fileTimeType = 0;
    if (in->QueryInterface(IID_IOutArchive, (void **)&outArchive) == S_OK
        && outArchive && outArchive->GetFileTimeType(&fileTimeType) == S_OK) {
        meta->fileTimeType = fileTimeType;
        meta->hasFileTimeType = true;
    }
    return true;
}
NZResult nz_extract(NZArchive *archive, const uint32_t *indices, uint32_t count,
                    const char *destination, const char *stripPrefix, uint32_t flags,
                    const NZCallbacks *callbacks)
{
    NZResult result = NZResult();
    const CArc &arc = archive->Arc();
    IInArchive *in = arc.Archive;
    const bool testMode = (flags & NZExtractTest) != 0;

    CRecordVector<UInt32> realIndices;
    if (indices) {
        std::vector<UInt32> sorted(indices, indices + count);
        std::sort(sorted.begin(), sorted.end());
        sorted.erase(std::unique(sorted.begin(), sorted.end()), sorted.end());
        for (UInt32 i: sorted)
            realIndices.Add(i);
    } else {
        UInt32 numItems = 0;
        in->GetNumberOfItems(&numItems);
        for (UInt32 i = 0; i < numItems; i++)
            realIndices.Add(i);
    }

    FString outDir;
    if (!testMode) {
        outDir = us2fs(FromUTF8(destination));
        NFile::NName::NormalizeDirPathPrefix(outDir);
        if (!NFile::NDir::CreateComplexDir(outDir)) {
            result.status = NZStatusIO;
            if (callbacks && callbacks->failure)
                callbacks->failure(callbacks->context, destination, NZ_TEXT("Can't create the destination folder"));
            result.failureCount = 1;
            return result;
        }
    }

    UStringVector removePathParts;
    if (stripPrefix && *stripPrefix)
        SplitPathToParts(FromUTF8(stripPrefix), removePathParts);

    NExtract::NOverwriteMode::EEnum overwriteMode = NExtract::NOverwriteMode::kAsk;
    if (flags & NZExtractOverwriteAll)
        overwriteMode = NExtract::NOverwriteMode::kOverwrite;
    else if (flags & NZExtractSkipExisting)
        overwriteMode = NExtract::NOverwriteMode::kSkip;
    else if (flags & NZExtractRenameIncoming)
        overwriteMode = NExtract::NOverwriteMode::kRename;

    archive->Password.callbacks = callbacks;
    ExtractUI *ui = new ExtractUI(callbacks, archive->Password);
    CMyComPtr<IFolderArchiveExtractCallback> uiRef(ui);

    CArchiveExtractCallback *ecs = new CArchiveExtractCallback;
    CMyComPtr<IArchiveExtractCallback> ecsRef(ecs);
    ecs->InitForMulti(false,
        (flags & NZExtractFlatten) ? NExtract::NPathMode::kNoPaths : NExtract::NPathMode::kFullPaths,
        overwriteMode, NExtract::NZoneIdMode::kNone, false);
    ecs->OutDir = outDir;

    const CExtractNtOptions ntOptions;
    ecs->Init(ntOptions, nullptr, &arc, ui, false, testMode, outDir, removePathParts, false, archive->PackSize);

    HRESULT res = S_OK;
    if (!testMode && ntOptions.HardLinks.Val)
        res = ecs->PrepareHardLinks(&realIndices);
    if (res == S_OK) {
        CArchiveExtractCallback_Closer closer(ecs);
        const UInt64 zero = 0;
        res = ecsRef->SetCompleted(&zero);
        if (res == S_OK)
            res = in->Extract(realIndices.ConstData(), realIndices.Size(), testMode ? 1 : 0, ecsRef);
        const HRESULT closeRes = closer.Close();
        if (res == S_OK)
            res = closeRes;
    }
    ui->Finish();
    archive->Password.callbacks = nullptr;
    if (ui->SawWrongPassword)
        archive->Password.Forget();

    result.fileCount = ui->FileCount;
    result.folderCount = ui->FolderCount;
    result.failureCount = ui->FailureCount;
    if (res != S_OK)
        result.status = StatusFromHRESULT(res) == NZStatusNotAnArchive ? NZStatusFailed : StatusFromHRESULT(res);
    else if (ui->SawWrongPassword)
        result.status = NZStatusWrongPassword;
    else if (ui->FailureCount)
        result.status = NZStatusFailed;
    return result;
}

namespace {

class UpdateUI final: public IUpdateCallbackUI2
{
    const NZCallbacks *_callbacks;
    ProgressReporter _progress;
    UString _password;
    bool _hasPassword;
    // The old archive password is used only when the update callback asks to
    // decode old data (for example an encrypted solid block that is repacked).
    // It stays distinct from the new archive password in _password.
    UString _sourcePassword;
    bool _hasSourcePassword;
    UInt64 _completed = 0;

    void Fail(const FString &path, const char *what, DWORD systemError)
    {
        FailureCount++;
        if (!_callbacks || !_callbacks->failure)
            return;
        UString message(what);
        message += ": ";
        message += NError::MyFormatMessage(systemError);
        _callbacks->failure(_callbacks->context, ToUTF8(fs2us(path)).Ptr(), ToUTF8(message).Ptr());
    }

public:
    UInt64 FileCount = 0;
    UInt64 FolderCount = 0;
    UInt64 FailureCount = 0;

    UpdateUI(const NZCallbacks *callbacks, const char *password, const char *sourcePassword = nullptr):
        _callbacks(callbacks), _progress(callbacks), _password(FromUTF8(password)), _hasPassword(password != nullptr),
        _sourcePassword(FromUTF8(sourcePassword)), _hasSourcePassword(sourcePassword != nullptr) {}

    void Finish() { _progress.Report(_completed, true); }

    void Wipe()
    {
        _password.Wipe_and_Empty();
        _hasPassword = false;
        _sourcePassword.Wipe_and_Empty();
        _hasSourcePassword = false;
    }

    Z7_IFACE_IMP(IUpdateCallbackUI)
    Z7_IFACE_IMP(IDirItemsCallback)
    Z7_IFACE_IMP(IUpdateCallbackUI2)
};

HRESULT UpdateUI::WriteSfx(const wchar_t *, UInt64) { return S_OK; }

HRESULT UpdateUI::SetTotal(UInt64 size)
{
    _progress.SetTotal(size);
    return S_OK;
}

HRESULT UpdateUI::SetCompleted(const UInt64 *completeValue)
{
    if (completeValue)
        _completed = *completeValue;
    return _progress.Report(_completed);
}

HRESULT UpdateUI::SetRatioInfo(const UInt64 *, const UInt64 *) { return _progress.Report(_completed); }
HRESULT UpdateUI::CheckBreak() { return _progress.Report(_completed); }
HRESULT UpdateUI::SetNumItems(const CArcToDoStat &) { return S_OK; }

HRESULT UpdateUI::GetStream(const wchar_t *name, bool, bool, UInt32)
{
    _progress.CurrentPath = ToUTF8(UString(name ? name : L""));
    return _progress.Report(_completed);
}

// S_FALSE tells the engine to leave the file out and carry on.
HRESULT UpdateUI::OpenFileError(const FString &path, DWORD systemError)
{
    Fail(path, NZ_TEXT("Can't open the file"), systemError);
    return S_FALSE;
}

HRESULT UpdateUI::ReadingFileError(const FString &path, DWORD systemError)
{
    Fail(path, NZ_TEXT("Can't read the file"), systemError);
    return HRESULT_FROM_WIN32(systemError);
}

HRESULT UpdateUI::SetOperationResult(Int32) { return S_OK; }
HRESULT UpdateUI::ReportExtractResult(Int32, Int32, const wchar_t *) { return S_OK; }
HRESULT UpdateUI::ReportUpdateOperation(UInt32, const wchar_t *, bool) { return S_OK; }

HRESULT UpdateUI::CryptoGetTextPassword2(Int32 *passwordIsDefined, BSTR *password)
{
    *passwordIsDefined = BoolToInt(_hasPassword);
    return StringToBstr(_password, password);
}

HRESULT UpdateUI::CryptoGetTextPassword(BSTR *password)
{
    if (_hasSourcePassword)
        return StringToBstr(_sourcePassword, password);
    if (!_hasPassword)
        return E_ABORT;
    return StringToBstr(_password, password);
}

HRESULT UpdateUI::ShowDeleteFile(const wchar_t *, bool) { return S_OK; }

HRESULT UpdateUI::ScanError(const FString &path, DWORD systemError)
{
    Fail(path, NZ_TEXT("Can't read the folder"), systemError);
    return S_OK;
}

HRESULT UpdateUI::ScanProgress(const CDirItemsStat &, const FString &path, bool)
{
    _progress.CurrentPath = ToUTF8(fs2us(path));
    return _progress.Report(0);
}

HRESULT UpdateUI::OpenResult(const CCodecs *, const CArchiveLink &, const wchar_t *, HRESULT) { return S_OK; }
HRESULT UpdateUI::StartScanning() { return S_OK; }

HRESULT UpdateUI::FinishScanning(const CDirItemsStat &st)
{
    FileCount = st.NumFiles;
    FolderCount = st.NumDirs;
    return S_OK;
}

HRESULT UpdateUI::StartOpenArchive(const wchar_t *) { return S_OK; }
HRESULT UpdateUI::StartArchive(const wchar_t *, bool) { return S_OK; }
HRESULT UpdateUI::FinishArchive(const CFinishArchiveStat &) { return S_OK; }
HRESULT UpdateUI::DeletingAfterArchiving(const FString &, bool) { return S_OK; }
HRESULT UpdateUI::FinishDeletingAfterArchiving() { return S_OK; }
HRESULT UpdateUI::MoveArc_Start(const wchar_t *, const wchar_t *, UInt64, Int32) { return S_OK; }
HRESULT UpdateUI::MoveArc_Progress(UInt64, UInt64) { return S_OK; }
HRESULT UpdateUI::MoveArc_Finish() { return S_OK; }

}

namespace {

// ApprovedArchiveStream turns the archive bytes of a create operation into
// write_item calls. The caller owns the output destination (the worker opens a
// file inside its inherited safefs stage); this stream never opens a path.
class ApprovedArchiveStream final : public IOutStream, public CMyUnknownImp
{
    Z7_COM_QI_BEGIN2(IOutStream)
    Z7_COM_QI_END
    Z7_COM_ADDREF_RELEASE
    Z7_IFACE_COM7_IMP(ISequentialOutStream)
    Z7_IFACE_COM7_IMP(IOutStream)
public:
    const NZOutputCallbacks *_output;
    UInt64 Written = 0;
    AString Error;
    explicit ApprovedArchiveStream(const NZOutputCallbacks *output): _output(output) {}
};

Z7_COM7F_IMF(ApprovedArchiveStream::Write(const void *data, UInt32 size, UInt32 *processedSize))
{
    if (processedSize)
        *processedSize = 0;
    if (size == 0)
        return S_OK;
    if (!_output || !_output->write_item) {
        Error = "output callbacks are missing";
        return E_FAIL;
    }
    char error[512] = {};
    if (_output->write_item(_output->context, (const uint8_t *)data, (uint64_t)size,
                            error, (uint32_t)sizeof(error)) != 0) {
        Error = error[0] ? error : "Can't write the staged archive";
        return E_FAIL;
    }
    Written += size;
    if (processedSize)
        *processedSize = size;
    return S_OK;
}

Z7_COM7F_IMF(ApprovedArchiveStream::Seek(Int64 offset, UInt32 seekOrigin, UInt64 *newPosition))
{
    if (seekOrigin >= 3)
        return STG_E_INVALIDFUNCTION;
    if (!_output || !_output->seek_item) {
        Error = "output callbacks cannot seek";
        return E_NOTIMPL;
    }
    char error[512] = {};
    uint64_t position = 0;
    if (_output->seek_item(_output->context, (int64_t)offset, seekOrigin, &position,
                           error, (uint32_t)sizeof(error)) != 0) {
        Error = error[0] ? error : "Can't seek the staged archive";
        return E_FAIL;
    }
    if (newPosition)
        *newPosition = position;
    return S_OK;
}

Z7_COM7F_IMF(ApprovedArchiveStream::SetSize(UInt64 newSize))
{
    if (!_output || !_output->truncate_item) {
        Error = "output callbacks cannot resize the archive";
        return E_NOTIMPL;
    }
    char error[512] = {};
    if (_output->truncate_item(_output->context, newSize, error, (uint32_t)sizeof(error)) != 0) {
        Error = error[0] ? error : "Can't resize the staged archive";
        return E_FAIL;
    }
    return S_OK;
}

// UpdateArchiveToOutput is the create-new-only counterpart of UpdateArchive.
// It performs the same scan/pair/update pipeline as UpdateArchive::Compress
// for an archive that does not exist yet, but writes to outStream instead of
// opening an archive path. Updating an existing archive, volumes, SFX and
// post-compression deletion are intentionally not part of this entry point.
HRESULT UpdateArchiveToOutput(
    CCodecs *codecs,
    int formatIndex,
    const UString &archiveName,
    NWildcard::CCensor &censor,
    CUpdateOptions &options,
    CUpdateErrorInfo &errorInfo,
    IUpdateCallbackUI2 *callback,
    ApprovedArchiveStream *outStream)
{
    censor.AddPathsToCensor(options.PathMode);
    #ifdef _WIN32
    ConvertToLongNames(censor);
    #endif
    censor.ExtendExclude();

    CMyComPtr<IOutArchive> outArchive;
    RINOK(codecs->CreateOutArchive((unsigned)formatIndex, outArchive))
    #ifdef Z7_EXTERNAL_CODECS
    {
        CMyComPtr<ISetCompressCodecsInfo> setCompressCodecsInfo;
        outArchive.QueryInterface(IID_ISetCompressCodecsInfo, (void **)&setCompressCodecsInfo);
        if (setCompressCodecsInfo)
            RINOK(setCompressCodecsInfo->SetCompressCodecsInfo(codecs))
    }
    #endif
    if (!outArchive)
        return E_NOTIMPL;

    RINOK(SetProperties(outArchive, options.MethodMode.Properties))

    NFileTimeType::EEnum fileTimeType;
    {
        UInt32 value;
        RINOK(outArchive->GetFileTimeType(&value))
        fileTimeType = (NFileTimeType::EEnum)value;
    }
    {
        const CArcInfoEx &arcInfo = codecs->Formats[(unsigned)formatIndex];
        if (arcInfo.Is_Xz() || arcInfo.Is_BZip2())
            fileTimeType = NFileTimeType::kNotDefined;
        if (options.AltStreams.Val && !arcInfo.Flags_AltStreams())
            return E_NOTIMPL;
        if (options.NtSecurity.Val && !arcInfo.Flags_NtSecurity())
            return E_NOTIMPL;
    }

    CDirItems dirItems;
    dirItems.Callback = callback;
    CDirItem parentDirItem;
    CDirItem *parentDirItem_Ptr = NULL;

    RINOK(callback->StartScanning())
    dirItems.SymLinks = options.SymLinks.Val;
    #if defined(_WIN32) && !defined(UNDER_CE)
    dirItems.ReadSecure = options.NtSecurity.Val;
    #endif
    dirItems.ScanAltStreams = options.AltStreams.Val;
    dirItems.ExcludeDirItems = censor.ExcludeDirItems;
    dirItems.ExcludeFileItems = censor.ExcludeFileItems;
    dirItems.ShareForWrite = options.OpenShareForWrite;
    #ifndef _WIN32
    dirItems.StoreOwnerName = options.StoreOwnerName.Val;
    #endif
    {
        const HRESULT res = EnumerateItems(censor, options.PathMode, UString(), dirItems);
        if (res != S_OK) {
            if (res != E_ABORT)
                errorInfo.Message = "Scanning error";
            return res;
        }
    }
    RINOK(callback->FinishScanning(dirItems.Stat))
    if (options.PathMode != NWildcard::k_AbsPath)
    if (censor.Pairs.Size() == 1)
    {
        NWindows::NFile::NFind::CFileInfo fi;
        FString prefix = us2fs(censor.Pairs[0].Prefix);
        prefix.Add_Dot();
        if (fi.Find(prefix))
            if (fi.IsDir()) {
                parentDirItem.Copy_From_FileInfoBase(fi);
                parentDirItem_Ptr = &parentDirItem;
                int secureIndex = -1;
                #if defined(_WIN32) && !defined(UNDER_CE)
                if (options.NtSecurity.Val)
                    dirItems.AddSecurityItem(prefix, secureIndex);
                #endif
                parentDirItem.SecureIndex = secureIndex;
            }
    }

    CObjectVector<CArcItem> arcItems;
    CRecordVector<CUpdatePair> updatePairs;
    GetUpdatePairInfoList(dirItems, arcItems, fileTimeType, updatePairs);
    CRecordVector<CUpdatePair2> updatePairs2;
    UpdateProduce(updatePairs, options.Commands[0].ActionSet, updatePairs2, NULL);

    CArchiveUpdateCallback *updateCallbackSpec = new CArchiveUpdateCallback;
    CMyComPtr<IArchiveUpdateCallback> updateCallback(updateCallbackSpec);
    updateCallbackSpec->PreserveATime = options.PreserveATime;
    updateCallbackSpec->ShareForWrite = options.OpenShareForWrite;
    updateCallbackSpec->StopAfterOpenError = options.StopAfterOpenError;
    updateCallbackSpec->StdInMode = options.StdInMode;
    updateCallbackSpec->Callback = callback;
    updateCallbackSpec->DirItems = &dirItems;
    updateCallbackSpec->ParentDirItem = parentDirItem_Ptr;
    updateCallbackSpec->StoreNtSecurity = options.NtSecurity.Val;
    updateCallbackSpec->StoreHardLinks = options.HardLinks.Val;
    updateCallbackSpec->StoreSymLinks = options.SymLinks.Val;
    updateCallbackSpec->StoreOwnerName = options.StoreOwnerName.Val;
    updateCallbackSpec->StoreOwnerId = options.StoreOwnerId.Val;
    updateCallbackSpec->Arc = NULL;
    updateCallbackSpec->ArcItems = &arcItems;
    updateCallbackSpec->UpdatePairs = &updatePairs2;
    updateCallbackSpec->ProcessedItemsStatuses = NULL;
    updateCallbackSpec->ArcFileName = archiveName;
    if (options.SetArcMTime)
        updateCallbackSpec->Need_LatestMTime = true;

    const HRESULT result = outArchive->UpdateItems(outStream, updatePairs2.Size(), updateCallback);
    if (!updateCallbackSpec->AreAllFilesClosed()) {
        errorInfo.Message = "There are unclosed input files:";
        errorInfo.FileNames = updateCallbackSpec->_openFiles_Paths;
        return E_FAIL;
    }
    return result;
}

}

NZResult nz_create_to_output(const char *archiveName, const char *format,
                             const char *const *inputs, uint32_t inputCount,
                             const NZCreateOptions *options, const NZCallbacks *callbacks,
                             const NZOutputCallbacks *output)
{
    NZResult result = NZResult();
    const char *displayName = archiveName && *archiveName ? archiveName : "archive";
    auto fail = [&](NZStatus status, const char *message) {
        result.status = status;
        result.failureCount = 1;
        if (callbacks && callbacks->failure)
            callbacks->failure(callbacks->context, displayName, message);
        return result;
    };
    if (!OutputCallbacksHeaderValid(output) || !output->begin_item
        || !output->write_item || !output->end_item || !output->abort_item
        || !output->seek_item || !output->truncate_item)
        return fail(NZStatusUnsupported, "output callbacks are missing or cannot seek");
    if (!options || !format || !inputs || inputCount == 0)
        return fail(NZStatusFailed, "missing create options or inputs");

    const int formatIndex = g_Codecs->FindFormatForArchiveType(FromUTF8(format));
    if (formatIndex < 0 || !g_Codecs->Formats[(unsigned)formatIndex].UpdateEnabled)
        return fail(NZStatusUnsupported, NZ_TEXT("NanaZip can't create archives of this format"));

    NWildcard::CCensor censor;
    NWildcard::CCensorPathProps props;
    props.WildcardMatching = false;
    for (uint32_t i = 0; i < inputCount; i++)
        censor.AddPreItem(true, FromUTF8(inputs[i]), props);

    CUpdateOptions uo;
    uo.SetActionCommand_Add();
    uo.ArcNameMode = k_ArcNameMode_Exact;
    uo.PathMode = NWildcard::k_RelatPath;
    for (uint32_t i = 0; i < options->propertyCount; i++) {
        CProperty &property = uo.MethodMode.Properties.AddNew();
        property.Name = FromUTF8(options->properties[i].name);
        property.Value = FromUTF8(options->properties[i].value);
    }

    char error[512] = {};
    if (output->begin_item(output->context, 0, NZItemKindFile, nullptr,
                           error, (uint32_t)sizeof(error)) != 0)
        return fail(NZStatusFailed, error[0] ? error : "Can't open the staged archive output");

    ApprovedArchiveStream *stream = new ApprovedArchiveStream(output);
    CMyComPtr<ISequentialOutStream> streamRef(stream);
    PasswordSource noPassword;
    OpenUI openUI(noPassword, nullptr);
    UpdateUI ui(callbacks, options->password);
    CUpdateErrorInfo errorInfo;
    const HRESULT res = UpdateArchiveToOutput(g_Codecs, formatIndex, FromUTF8(displayName),
                                              censor, uo, errorInfo, &ui, stream);
    ui.Finish();

    result.fileCount = ui.FileCount;
    result.folderCount = ui.FolderCount;
    result.failureCount = ui.FailureCount;
    if (res == E_ABORT) {
        output->abort_item(output->context, 0);
        result.status = NZStatusCancelled;
        return result;
    }
    if (res != S_OK || errorInfo.ThereIsError()) {
        output->abort_item(output->context, 0);
        AString message(stream->Error);
        if (message.IsEmpty())
            message = errorInfo.Message;
        if (message.IsEmpty())
            message = ToUTF8(NError::MyFormatMessage(res != S_OK ? res : errorInfo.Get_HRESULT_Error()));
        if (callbacks && callbacks->failure)
            callbacks->failure(callbacks->context, displayName, message.Ptr());
        result.failureCount++;
        result.status = StatusFromHRESULT(res) == NZStatusOK || res == S_FALSE
            ? NZStatusFailed : StatusFromHRESULT(res);
        return result;
    }
    if (ui.FailureCount) {
        output->abort_item(output->context, 0);
        result.status = NZStatusFailed;
        return result;
    }
    if (output->end_item(output->context, 0, error, (uint32_t)sizeof(error)) != 0) {
        output->abort_item(output->context, 0);
        return fail(NZStatusFailed, error[0] ? error : "Can't finish the staged archive");
    }
    result.status = NZStatusOK;
    return result;
}

NZResult nz_create(const char *archivePath, const char *const *inputs, uint32_t inputCount,
                   const NZCreateOptions *options, const NZCallbacks *callbacks)
{
    NZResult result = NZResult();
    auto fail = [&](NZStatus status, const char *message) {
        result.status = status;
        result.failureCount = 1;
        if (callbacks && callbacks->failure)
            callbacks->failure(callbacks->context, archivePath, message);
        return result;
    };

    const UString arcPath = FromUTF8(archivePath);
    NFile::NFind::CFileInfo existing;
    if (existing.Find(us2fs(arcPath)))
        return fail(NZStatusIO, NZ_TEXT("A file with this name already exists"));

    CObjectVector<COpenType> types;
    const int formatIndex = g_Codecs->FindFormatForArchiveType(FromUTF8(options->format));
    if (formatIndex < 0 || !g_Codecs->Formats[(unsigned)formatIndex].UpdateEnabled)
        return fail(NZStatusUnsupported, NZ_TEXT("NanaZip can't create archives of this format"));
    types.AddNew().FormatIndex = formatIndex;

    NWildcard::CCensor censor;
    NWildcard::CCensorPathProps props;
    props.WildcardMatching = false;
    for (uint32_t i = 0; i < inputCount; i++)
        censor.AddPreItem(true, FromUTF8(inputs[i]), props);
    censor.AddPathsToCensor(NWildcard::k_RelatPath);
    censor.ExtendExclude();

    CUpdateOptions uo;
    uo.SetActionCommand_Add();
    uo.ArcNameMode = k_ArcNameMode_Exact;
    uo.PathMode = NWildcard::k_RelatPath;
    for (uint32_t i = 0; i < options->propertyCount; i++) {
        CProperty &property = uo.MethodMode.Properties.AddNew();
        property.Name = FromUTF8(options->properties[i].name);
        property.Value = FromUTF8(options->properties[i].value);
    }

    PasswordSource noPassword;
    OpenUI openUI(noPassword, nullptr);
    UpdateUI ui(callbacks, options->password);
    CUpdateErrorInfo errorInfo;
    const HRESULT res = UpdateArchive(g_Codecs, types, arcPath, censor, uo, errorInfo, &openUI, &ui, true);
    ui.Finish();

    result.fileCount = ui.FileCount;
    result.folderCount = ui.FolderCount;
    result.failureCount = ui.FailureCount;
    if (res == E_ABORT)
        result.status = NZStatusCancelled;
    else if (res != S_OK || errorInfo.ThereIsError()) {
        AString message(errorInfo.Message);
        if (message.IsEmpty())
            message = ToUTF8(NError::MyFormatMessage(res != S_OK ? res : errorInfo.Get_HRESULT_Error()));
        if (callbacks && callbacks->failure)
            callbacks->failure(callbacks->context,
                errorInfo.FileNames.IsEmpty() ? archivePath : ToUTF8(fs2us(errorInfo.FileNames[0])).Ptr(),
                message.Ptr());
        result.failureCount++;
        result.status = StatusFromHRESULT(res) == NZStatusOK || res == S_FALSE ? NZStatusFailed : StatusFromHRESULT(res);
    } else if (ui.FailureCount)
        result.status = NZStatusFailed;
    return result;
}

namespace {

struct CapabilitiesCache
{
    bool built = false;
    std::vector<AString> formatNames;
    std::vector<AString> formatExtensions;
    std::vector<AString> codecNames;
    std::vector<AString> hasherNames;
    std::vector<NZFormatInfo> formats;
    std::vector<NZCodecInfo> codecs;
    std::vector<NZHasherInfo> hashers;
    NZCapabilities caps = {};
};

CapabilitiesCache g_Capabilities;

void BuildCapabilities()
{
    if (g_Capabilities.built || !g_Codecs)
        return;
    g_Capabilities.built = true;

    // Formats: what the loaded Core module registers, not a hand-written list.
    FOR_VECTOR (i, g_Codecs->Formats)
    {
        const CArcInfoEx &arc = g_Codecs->Formats[i];
        g_Capabilities.formatNames.push_back(ToUTF8(arc.Name));
        AString exts;
        FOR_VECTOR (j, arc.Exts)
        {
            const CArcExtInfo &ext = arc.Exts[j];
            if (!exts.IsEmpty())
                exts.Add_Space();
            exts += ToUTF8(ext.Ext);
            if (!ext.AddExt.IsEmpty())
            {
                exts.Add_Space();
                exts += ToUTF8(ext.AddExt);
            }
        }
        g_Capabilities.formatExtensions.push_back(exts);
    }
    g_Capabilities.formats.reserve(g_Capabilities.formatNames.size());
    for (size_t i = 0; i < g_Capabilities.formatNames.size(); i++)
    {
        const CArcInfoEx &arc = g_Codecs->Formats[(unsigned)i];
        NZFormatInfo info = {};
        info.name = g_Capabilities.formatNames[i].Ptr();
        info.extensions = g_Capabilities.formatExtensions[i].Ptr();
        if (arc.CreateInArchive)
            info.flags |= NZFormatFlagCanExtract;
        if (arc.UpdateEnabled)
            info.flags |= NZFormatFlagCanUpdate;
        if (arc.Flags_HashHandler())
            info.flags |= NZFormatFlagIsHashHandler;
#ifdef Z7_EXTERNAL_CODECS
        if (arc.LibIndex >= 0)
        {
            info.flags |= NZFormatFlagExternal;
            // Handlers loaded from the Core module are created through its
            // CreateObject export and do not fill CreateInArchive here; every
            // registered 7-Zip handler implements the in-archive interface.
            info.flags |= NZFormatFlagCanExtract;
        }
#endif
        g_Capabilities.formats.push_back(info);
    }

    // Codecs/methods: built-in codecs plus those exported by loaded modules.
    CObjectVector<CCodecInfoUser> codecs;
    g_Codecs->Get_CodecsInfoUser_Vector(codecs);
    g_Capabilities.codecNames.reserve(codecs.Size());
    for (unsigned i = 0; i < codecs.Size(); i++)
        g_Capabilities.codecNames.push_back(codecs[i].Name);
    g_Capabilities.codecs.reserve(codecs.Size());
    for (unsigned i = 0; i < codecs.Size(); i++)
    {
        const CCodecInfoUser &codec = codecs[i];
        NZCodecInfo info = {};
        info.name = g_Capabilities.codecNames[i].Ptr();
        info.numStreams = codec.NumStreams;
        if (codec.EncoderIsAssigned)
            info.flags |= NZCodecFlagCanEncode;
        if (codec.DecoderIsAssigned)
            info.flags |= NZCodecFlagCanDecode;
        if (codec.IsFilter)
            info.flags |= NZCodecFlagIsFilter;
        g_Capabilities.codecs.push_back(info);
    }

    // Hashers: count and names through the loaded module's IHashers.
    if (IHashers *hashers = g_Codecs)
    {
        const UInt32 count = hashers->GetNumHashers();
        g_Capabilities.hasherNames.reserve(count);
        for (UInt32 i = 0; i < count; i++)
            g_Capabilities.hasherNames.push_back(g_Codecs->GetHasherName(i));
        g_Capabilities.hashers.reserve(count);
        for (UInt32 i = 0; i < count; i++)
        {
            NZHasherInfo info = {};
            info.name = g_Capabilities.hasherNames[i].Ptr();
            info.digestSize = g_Codecs->GetHasherDigestSize(i);
            g_Capabilities.hashers.push_back(info);
        }
    }

    g_Capabilities.caps.formats = g_Capabilities.formats.data();
    g_Capabilities.caps.formatCount = (uint32_t)g_Capabilities.formats.size();
    g_Capabilities.caps.codecs = g_Capabilities.codecs.data();
    g_Capabilities.caps.codecCount = (uint32_t)g_Capabilities.codecs.size();
    g_Capabilities.caps.hashers = g_Capabilities.hashers.data();
    g_Capabilities.caps.hasherCount = (uint32_t)g_Capabilities.hashers.size();
}

}

const NZCapabilities *nz_capabilities(void)
{
    if (!g_Codecs)
        return nullptr;
    BuildCapabilities();
    return &g_Capabilities.caps;
}

NZResult nz_extract_to_output(NZArchive *archive, const uint32_t *indices, uint32_t count,
                              uint32_t flags, const NZCallbacks *callbacks,
                              const NZOutputCallbacks *output)
{
    NZResult result = NZResult();
    if (!archive || !OutputCallbacksHeaderValid(output) || !output->begin_item
        || !output->write_item || !output->end_item || !output->abort_item) {
        result.status = NZStatusUnsupported;
        result.failureCount = 1;
        return result;
    }
    if (flags != 0) {
        result.status = NZStatusUnsupported;
        result.failureCount = 1;
        return result;
    }
    const CArc &arc = archive->Arc();
    IInArchive *in = arc.Archive;

    if (count > 0 && !indices) {
        result.status = NZStatusFailed;
        result.failureCount = 1;
        if (callbacks && callbacks->failure)
            callbacks->failure(callbacks->context, nullptr, "archive item indices are missing");
        return result;
    }
    CRecordVector<UInt32> realIndices;
    if (indices && count > 0) {
        std::vector<UInt32> sorted(indices, indices + count);
        std::sort(sorted.begin(), sorted.end());
        sorted.erase(std::unique(sorted.begin(), sorted.end()), sorted.end());
        UInt32 numItems = 0;
        if (in == nullptr || in->GetNumberOfItems(&numItems) != S_OK) {
            result.status = NZStatusFailed;
            result.failureCount = 1;
            if (callbacks && callbacks->failure)
                callbacks->failure(callbacks->context, nullptr, "Can't read the archive item count");
            return result;
        }
        for (UInt32 i : sorted) {
            if (i >= numItems) {
                result.status = NZStatusFailed;
                result.failureCount = 1;
                if (callbacks && callbacks->failure)
                    callbacks->failure(callbacks->context, nullptr, "approved archive item index is out of range");
                return result;
            }
            realIndices.Add(i);
        }
    }
    if (realIndices.Size() == 0) {
        result.status = NZStatusOK;
        return result;
    }

    archive->Password.callbacks = callbacks;
    ApprovedExtractCallback *cb = new ApprovedExtractCallback(arc, callbacks, output, archive->Password);
    CMyComPtr<IArchiveExtractCallback> cbRef(cb);
    const HRESULT res = in->Extract(realIndices.ConstData(), realIndices.Size(), 0, cbRef);
    cb->Finalize(res);
    archive->Password.callbacks = nullptr;
    if (cb->SawWrongPassword)
        archive->Password.Forget();

    result.fileCount = cb->FileCount;
    result.folderCount = cb->FolderCount;
    result.failureCount = cb->FailureCount;
    if (res == E_ABORT)
        result.status = NZStatusCancelled;
    else if (res == S_FALSE)
        result.status = NZStatusFailed;
    else if (res != S_OK) {
        const NZStatus mapped = StatusFromHRESULT(res);
        result.status = (mapped == NZStatusNotAnArchive || mapped == NZStatusOK) ? NZStatusFailed : mapped;
    } else if (cb->SawWrongPassword)
        result.status = NZStatusWrongPassword;
    else if (cb->FailureCount)
        result.status = NZStatusFailed;
    return result;
}

namespace {

bool HashAlgorithmEquals(const char *a, const char *b)
{
    if (!a || !b)
        return false;
    for (;; a++, b++)
    {
        unsigned char ca = (unsigned char)*a;
        unsigned char cb = (unsigned char)*b;
        if (ca >= 'A' && ca <= 'Z')
            ca = (unsigned char)(ca - 'A' + 'a');
        if (cb >= 'A' && cb <= 'Z')
            cb = (unsigned char)(cb - 'A' + 'a');
        if (ca != cb)
            return false;
        if (ca == 0)
            return true;
    }
}

void SetHashMessage(char **message, const char *text)
{
    if (message)
        *message = text ? strdup(text) : nullptr;
}

}

struct NZHasher
{
    IHasher *Hasher = nullptr;
};

NZStatus nz_hash_create(const char *algorithm, NZHasher **outHasher, char **message)
{
    if (message)
        *message = nullptr;
    if (!outHasher)
    {
        SetHashMessage(message, "hasher output is required");
        return NZStatusFailed;
    }
    *outHasher = nullptr;
    if (!algorithm || algorithm[0] == 0)
    {
        SetHashMessage(message, "hash algorithm is required");
        return NZStatusFailed;
    }
    if (!g_Codecs)
    {
        SetHashMessage(message, "engine is not initialized");
        return NZStatusUnsupported;
    }
    IHashers *hashers = g_Codecs;
    const UInt32 count = hashers->GetNumHashers();
    for (UInt32 i = 0; i < count; i++)
    {
        AString name = g_Codecs->GetHasherName(i);
        if (!HashAlgorithmEquals(name.Ptr(), algorithm))
            continue;
        IHasher *hasher = nullptr;
        const HRESULT hr = hashers->CreateHasher(i, &hasher);
        if (hr != S_OK || !hasher)
        {
            if (hasher)
                hasher->Release();
            SetHashMessage(message, "can't create the hasher from the loaded modules");
            return NZStatusFailed;
        }
        hasher->Init();
        NZHasher *wrapper = new (std::nothrow) NZHasher();
        if (!wrapper)
        {
            hasher->Release();
            SetHashMessage(message, "out of memory");
            return NZStatusOutOfMemory;
        }
        wrapper->Hasher = hasher;
        *outHasher = wrapper;
        return NZStatusOK;
    }
    SetHashMessage(message, "hash algorithm is not available in the loaded modules");
    return NZStatusUnsupported;
}

NZStatus nz_hash_update(NZHasher *hasher, const uint8_t *data, uint64_t size, char **message)
{
    if (message)
        *message = nullptr;
    if (!hasher || !hasher->Hasher)
    {
        SetHashMessage(message, "hash algorithm is not created");
        return NZStatusFailed;
    }
    if (size > 0 && !data)
    {
        SetHashMessage(message, "hash data is missing");
        return NZStatusFailed;
    }
    // IHasher::Update takes UInt32; split large updates without buffering.
    const uint64_t kChunk = (uint64_t)1 << 30;
    uint64_t offset = 0;
    while (offset < size)
    {
        const uint64_t remaining = size - offset;
        const uint32_t chunk = remaining < kChunk ? (uint32_t)remaining : (uint32_t)kChunk;
        hasher->Hasher->Update(data + offset, chunk);
        offset += chunk;
    }
    return NZStatusOK;
}

NZStatus nz_hash_final(NZHasher *hasher, uint8_t *digest, uint32_t digestCapacity,
                       uint32_t *digestSize, char **message)
{
    if (message)
        *message = nullptr;
    if (digestSize)
        *digestSize = 0;
    if (!hasher || !hasher->Hasher)
    {
        SetHashMessage(message, "hash algorithm is not created");
        return NZStatusFailed;
    }
    if (!digestSize)
    {
        SetHashMessage(message, "digest size output is required");
        return NZStatusFailed;
    }
    const UInt32 needed = hasher->Hasher->GetDigestSize();
    *digestSize = (uint32_t)needed;
    if (digestCapacity < needed)
    {
        SetHashMessage(message, "digest buffer is too small");
        return NZStatusFailed;
    }
    if (needed > 0 && !digest)
    {
        SetHashMessage(message, "digest buffer is missing");
        return NZStatusFailed;
    }
    hasher->Hasher->Final(digest);
    return NZStatusOK;
}

void nz_hash_destroy(NZHasher *hasher)
{
    if (!hasher)
        return;
    if (hasher->Hasher)
        hasher->Hasher->Release();
    delete hasher;
}

// The update pipeline is kept in its own file and included here so it can use
// the internal password, update-UI and approved-output stream helpers without
// exposing them outside this translation unit.
#include "../update/update.h"
#include "../rebuild/rebuild.h"
