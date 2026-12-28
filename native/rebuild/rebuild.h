// Faithful whole-archive rebuild / copy and raw payload decode backing
// nz_rebuild_to_output and nz_decode_raw_entries_to_output.
//
// Included at the end of NanaZipEngine.cpp after update.h so it can reuse the
// engine's password source, update UI, approved extract callback and approved
// archive output stream without exposing them to other translation units.
// Additive to C ABI version 2; native/update/update.h is not modified.

#ifndef MYGOZIP_REBUILD_H
#define MYGOZIP_REBUILD_H

namespace {

NZStatus NZRebuildOpenOld(const char *sourcePathUtf8, const char *formatUtf8,
                          PasswordSource &sourcePassword, const NZCallbacks *callbacks,
                          int &requestedFormat, CArchiveLink &arcLink, bool &headerEncrypted,
                          AString &message)
{
    headerEncrypted = false;
    message.Empty();
    if (!formatUtf8 || !formatUtf8[0]) { message = "format is required"; return NZStatusFailed; }
    const UString formatName = FromUTF8(formatUtf8);
    if (CompareFileNames(formatName.Ptr(), L"7z") != 0 && CompareFileNames(formatName.Ptr(), L"zip") != 0) {
        message = "Rebuild and raw entry decoding support only 7z and ZIP archives";
        return NZStatusUnsupported;
    }
    requestedFormat = g_Codecs->FindFormatForArchiveType(formatName);
    if (requestedFormat < 0 || !g_Codecs->Formats[(unsigned)requestedFormat].UpdateEnabled) {
        message = "NanaZip can't update archives of this format";
        return NZStatusUnsupported;
    }
    const UString sourcePath = FromUTF8(sourcePathUtf8);
    NFile::NFind::CFileInfo sourceInfo;
    if (!sourceInfo.Find(us2fs(sourcePath))) {
        message = "Can't open the source archive";
        return NZStatusIO;
    }
    if (sourceInfo.IsDir()) {
        message = "The source archive is a folder, not an archive";
        return NZStatusFailed;
    }
#ifndef _WIN32
    if (sourceInfo.IsPosixLink()) {
        message = "The source archive must not be a symbolic link";
        return NZStatusUnsupported;
    }
#else
    if (sourceInfo.HasReparsePoint()) {
        message = "The source archive must not be a reparse point";
        return NZStatusUnsupported;
    }
#endif
    CObjectVector<COpenType> types;
    CIntVector excludedFormats;
    types.AddNew().FormatIndex = requestedFormat;
    COpenOptions openOptions;
    openOptions.props = nullptr;
    openOptions.codecs = g_Codecs;
    openOptions.types = &types;
    openOptions.excludedFormats = &excludedFormats;
    openOptions.stdInMode = false;
    openOptions.stream = nullptr;
    openOptions.filePath = sourcePath;
    OpenUI openUI(sourcePassword, callbacks);
    const HRESULT openRes = arcLink.Open_Strict(openOptions, &openUI);
    if (openRes == E_ABORT) { message = "Cancelled"; return NZStatusCancelled; }
    if (openRes != S_OK) {
        if (openRes == S_FALSE) {
            if (sourcePassword.wasAsked) {
                message = "Can't open the encrypted archive. Wrong password?";
                return NZStatusWrongPassword;
            }
            message = "NanaZip can't open this file as an archive";
            return NZStatusNotAnArchive;
        }
        message = "Can't open the source archive";
        return StatusFromHRESULT(openRes);
    }
    if (arcLink.Arcs.Size() != 1 || arcLink.VolumePaths.Size() > 1) {
        message = "Rebuilding multi-volume or nested archives is not supported";
        return NZStatusUnsupported;
    }
    CArc &arc = arcLink.Arcs.Back();
    if (arc.FormatIndex < 0 || arc.FormatIndex != requestedFormat) {
        message = "The source archive format does not match the requested format";
        return NZStatusUnsupported;
    }
    if (arc.ArcStreamOffset != 0 || arc.GetGlobalOffset() > 0) {
        message = "Rebuilding archives with an embedded prefix or SFX stub is not supported";
        return NZStatusUnsupported;
    }
    if (arc.ErrorInfo.ThereIsTail) {
        message = "Rebuilding archives with trailing data is not supported";
        return NZStatusUnsupported;
    }
    if (!arc.Archive) {
        message = "The archive handler is not available";
        return NZStatusUnsupported;
    }
    headerEncrypted = sourcePassword.wasAsked;
    return NZStatusOK;
}

bool NZRebuildHasProp(const CObjectVector<CProperty> &props, const wchar_t *name)
{
    for (unsigned i = 0; i < props.Size(); i++)
        if (CompareFileNames(props[i].Name.Ptr(), name) == 0)
            return true;
    return false;
}

void NZRebuildAddProp(CObjectVector<CProperty> &props, const wchar_t *name, const wchar_t *value)
{
    CProperty &p = props.AddNew();
    p.Name = name;
    p.Value = value;
}

NZResult NZRebuildFailureResult(const NZCallbacks *callbacks, const char *displayName,
                                NZStatus status, const char *message)
{
    NZResult result = NZResult();
    result.status = status;
    result.failureCount = 1;
    if (callbacks && callbacks->failure)
        callbacks->failure(callbacks->context, displayName, message ? message : "Rebuilding the archive failed");
    return result;
}

bool NZRebuildCallbacksValid(const NZRebuildCallbacks *rebuild)
{
    return rebuild != nullptr
        && rebuild->structSize >= sizeof(NZRebuildCallbacks)
        && rebuild->version == NZ_REBUILD_CALLBACKS_VERSION
        && rebuild->spool_begin_item && rebuild->spool_write_item
        && rebuild->spool_end_item && rebuild->spool_abort_item
        && rebuild->spool_open && rebuild->spool_read && rebuild->spool_close;
}

NZResult NZRebuildStats(const NZCallbacks *callbacks, const char *displayName,
                        NZStatus status, const char *message, UInt64 files, UInt64 folders)
{
    NZResult result = NZRebuildFailureResult(callbacks, displayName, status, message);
    result.fileCount = files;
    result.folderCount = folders;
    return result;
}

class NZRebuildSpoolStream final : public ISequentialInStream, public CMyUnknownImp
{
    Z7_COM_QI_BEGIN2(ISequentialInStream)
    Z7_COM_QI_END
    Z7_COM_ADDREF_RELEASE
    Z7_IFACE_COM7_IMP(ISequentialInStream)
public:
    const NZRebuildCallbacks *_spool;
    uint64_t _handle;
    bool _closed;
    NZRebuildSpoolStream(const NZRebuildCallbacks *spool, uint64_t handle):
        _spool(spool), _handle(handle), _closed(false) {}
    ~NZRebuildSpoolStream() {
        if (!_closed && _spool && _spool->spool_close) {
            _spool->spool_close(_spool->context, _handle);
            _closed = true;
        }
    }
};

Z7_COM7F_IMF(NZRebuildSpoolStream::Read(void *data, UInt32 size, UInt32 *processedSize))
{
    if (processedSize)
        *processedSize = 0;
    if (size == 0)
        return S_OK;
    if (!_spool || !_spool->spool_read)
        return E_NOTIMPL;
    char error[512] = {};
    uint32_t readOut = 0;
    if (_spool->spool_read(_spool->context, _handle, (uint8_t *)data, size, &readOut,
                           error, (uint32_t)sizeof(error)) != 0)
        return E_FAIL;
    if (readOut > size)
        return E_FAIL;
    if (processedSize)
        *processedSize = readOut;
    return S_OK;
}

// The update callback for a whole-archive rebuild. Every output item is
// newData + newProps; properties are forwarded from the old archive item
// identified by sourceIndex except the path, which is the planned new path.
// Streams come from the spool (old archive index); the old archive is only
// read for properties and is never used as packed-data input.
class NZRebuildUpdateCallback final:
    public IArchiveUpdateCallback,
    public ICryptoGetTextPassword2,
    public ICryptoGetTextPassword,
    public CMyUnknownImp
{
    Z7_COM_QI_BEGIN2(IArchiveUpdateCallback)
    Z7_COM_QI_ENTRY(ICryptoGetTextPassword2)
    Z7_COM_QI_ENTRY(ICryptoGetTextPassword)
    Z7_COM_QI_END
    Z7_COM_ADDREF_RELEASE
    Z7_IFACE_COM7_IMP(IProgress)
    Z7_IFACE_COM7_IMP(IArchiveUpdateCallback)
    Z7_IFACE_COM7_IMP(ICryptoGetTextPassword2)
    Z7_IFACE_COM7_IMP(ICryptoGetTextPassword)

    const NZCallbacks *_callbacks;
    ProgressReporter _progress;
    const NZRebuildCallbacks *_spool;
    const NZRebuildItem *_items;
    uint32_t _itemCount;
    CMyComPtr<IInArchive> _oldArchive;
    UString _sourcePassword;
    UString _newPassword;
    bool _hasSourcePassword = false;
    bool _hasNewPassword = false;
    bool _freshOut = false;
    UInt64 _completed = 0;

    void ReportFailure(const char *message)
    {
        if (_callbacks && _callbacks->failure)
            _callbacks->failure(_callbacks->context, nullptr, message ? message : "Rebuilding the archive failed");
    }

public:
    UInt64 FailureCount = 0;
    NZRebuildUpdateCallback(const NZCallbacks *callbacks, const NZRebuildCallbacks *spool,
                            const NZRebuildItem *items, uint32_t itemCount, IInArchive *oldArchive,
                            bool freshOut):
        _callbacks(callbacks), _progress(callbacks), _spool(spool), _items(items),
        _itemCount(itemCount), _oldArchive(oldArchive), _freshOut(freshOut) {}

    void SetPasswords(const UString &sourcePassword, bool hasSource,
                      const UString &newPassword, bool hasNew)
    {
        _sourcePassword = sourcePassword;
        _hasSourcePassword = hasSource;
        _newPassword = newPassword;
        _hasNewPassword = hasNew;
    }

    void Wipe()
    {
        _sourcePassword.Wipe_and_Empty();
        _hasSourcePassword = false;
        _newPassword.Wipe_and_Empty();
        _hasNewPassword = false;
    }

    void Finish() { _progress.Report(_completed, true); }

    // Interface methods are declared by the IMP macros above and defined below.
};

Z7_COM7F_IMF(NZRebuildUpdateCallback::GetUpdateItemInfo(UInt32 index, Int32 *newData, Int32 *newProps, UInt32 *indexInArchive))
{
    if (index >= _itemCount || !_items)
        return E_INVALIDARG;
    if (newData) *newData = 1;
    if (newProps) *newProps = 1;
    if (indexInArchive) *indexInArchive = _freshOut ? (UInt32)(Int32)-1 : _items[index].sourceIndex;
    return S_OK;
}

Z7_COM7F_IMF(NZRebuildUpdateCallback::GetProperty(UInt32 index, PROPID propID, PROPVARIANT *value))
{
    if (index >= _itemCount || !_items || !value)
        return E_INVALIDARG;
    if (propID == kpidPath) {
        NCOM::CPropVariant prop;
        if (_items[index].path && _items[index].path[0])
            prop = FromUTF8(_items[index].path);
        return prop.Detach(value);
    }
    return _oldArchive->GetProperty(_items[index].sourceIndex, propID, value);
}

Z7_COM7F_IMF(NZRebuildUpdateCallback::GetStream(UInt32 index, ISequentialInStream **inStream))
{
    if (!inStream)
        return E_INVALIDARG;
    *inStream = nullptr;
    if (index >= _itemCount || !_items)
        return E_INVALIDARG;
    NCOM::CPropVariant dirProp;
    const HRESULT hr = _oldArchive->GetProperty(_items[index].sourceIndex, kpidIsDir, &dirProp);
    if (hr != S_OK)
        return hr;
    if (dirProp.vt == VT_BOOL && dirProp.boolVal != VARIANT_FALSE)
        return S_OK;
    if (!_spool || !_spool->spool_open)
        return E_NOTIMPL;
    uint64_t handle = 0;
    char error[512] = {};
    if (_spool->spool_open(_spool->context, _items[index].sourceIndex, &handle,
                           error, (uint32_t)sizeof(error)) != 0) {
        FailureCount++;
        ReportFailure(error[0] ? error : "Can't read a decoded old item payload");
        return E_FAIL;
    }
    NZRebuildSpoolStream *stream = new NZRebuildSpoolStream(_spool, handle);
    CMyComPtr<ISequentialInStream> ref(stream);
    *inStream = ref.Detach();
    return S_OK;
}

Z7_COM7F_IMF(NZRebuildUpdateCallback::SetTotal(UInt64 total))
{
    _progress.SetTotal(total);
    return S_OK;
}

Z7_COM7F_IMF(NZRebuildUpdateCallback::SetCompleted(const UInt64 *completeValue))
{
    if (completeValue)
        _completed = *completeValue;
    return _progress.Report(_completed);
}

Z7_COM7F_IMF(NZRebuildUpdateCallback::SetOperationResult(Int32))
{
    return S_OK;
}

Z7_COM7F_IMF(NZRebuildUpdateCallback::CryptoGetTextPassword2(Int32 *passwordIsDefined, BSTR *password))
{
    if (passwordIsDefined)
        *passwordIsDefined = _hasNewPassword ? 1 : 0;
    if (!password) return S_OK;
    if (!_hasNewPassword) { *password = nullptr; return S_OK; }
    return StringToBstr(_newPassword, password);
}

Z7_COM7F_IMF(NZRebuildUpdateCallback::CryptoGetTextPassword(BSTR *password))
{
    if (!_hasSourcePassword && !_hasNewPassword)
        return E_ABORT;
    return StringToBstr(_hasSourcePassword ? _sourcePassword : _newPassword, password);
}

NZResult NZRebuildToOutputImpl(const char *archiveName, const NZRebuildOptions *options,
                               const NZRebuildCallbacks *rebuild,
                               const NZCallbacks *callbacks, const NZOutputCallbacks *output)
{
    NZResult result = NZResult();
    const char *displayName = archiveName && *archiveName ? archiveName : "archive";
    auto fail = [&](NZStatus status, const char *message) {
        return NZRebuildFailureResult(callbacks, displayName, status, message);
    };
    if (!OutputCallbacksHeaderValid(output) || !output->begin_item || !output->write_item
        || !output->end_item || !output->abort_item || !output->seek_item || !output->truncate_item)
        return fail(NZStatusUnsupported, "output callbacks are missing or cannot seek");
    if (!NZRebuildCallbacksValid(rebuild))
        return fail(NZStatusUnsupported, "rebuild spool callbacks are missing");
    if (!options || !options->sourcePath || !options->sourcePath[0])
        return fail(NZStatusFailed, "missing rebuild options or source archive");
    if (options->passwordMode > (uint32_t)NZRebuildPasswordSet)
        return fail(NZStatusFailed, "unknown rebuild password mode");
    if (options->itemCount > 0 && !options->items)
        return fail(NZStatusFailed, "rebuild items are missing");
    if (options->propertyCount > 0 && !options->properties)
        return fail(NZStatusFailed, "rebuild properties are missing");
    if (options->passwordMode == (uint32_t)NZRebuildPasswordSet
        && (!options->newPassword || !options->newPassword[0]))
        return fail(NZStatusFailed, "A new password is required to encrypt the rebuilt archive");
    if (options->passwordMode != (uint32_t)NZRebuildPasswordSet && options->newPassword != nullptr)
        return fail(NZStatusFailed, "A new password is only valid with password mode set");

    PasswordSource sourcePassword;
    sourcePassword.callbacks = callbacks;
    sourcePassword.SetPassword(options->sourcePassword);
    NZUpdatePasswordWiper passwordWiper;
    passwordWiper.source = &sourcePassword;

    CArchiveLink arcLink;
    int requestedFormat = -1;
    bool oldHeaderEncrypted = false;
    AString openMessage;
    const NZStatus openStatus = NZRebuildOpenOld(options->sourcePath, options->format,
            sourcePassword, callbacks, requestedFormat, arcLink, oldHeaderEncrypted, openMessage);
    if (openStatus != NZStatusOK)
        return fail(openStatus, openMessage.IsEmpty() ? "Can't open the source archive" : openMessage.Ptr());

    CArc &arc = arcLink.Arcs.Back();
    CMyComPtr<IInArchive> inArchive = arc.Archive;
    const UString formatName = g_Codecs->Formats[(unsigned)requestedFormat].Name;
    const bool isZip = CompareFileNames(formatName.Ptr(), L"zip") == 0;
    const bool is7z = CompareFileNames(formatName.Ptr(), L"7z") == 0;
    // ZIP keeps the old handler object so the old root archive comment is
    // preserved by ZipHandlerOut (a fresh object has no inArchive and drops
    // it). 7z has no archive comment and must not inherit the old handler's
    // stored password: 7zHandlerOut falls back to _passwordIsDefined when
    // no new password is supplied, which would silently keep header/data
    // encryption for password mode none. A fresh 7z handler with all items
    // newData+newProps (indexInArchive = -1) decodes/encodes independently.
    CMyComPtr<IOutArchive> outArchive;
    bool freshOut = false;
    if (is7z) {
        if (g_Codecs->CreateOutArchive((unsigned)requestedFormat, outArchive) != S_OK || !outArchive)
            return fail(NZStatusUnsupported, "can't create a 7z update handler");
#ifdef Z7_EXTERNAL_CODECS
        {
            CMyComPtr<ISetCompressCodecsInfo> setCodecs;
            outArchive.QueryInterface(IID_ISetCompressCodecsInfo, (void **)&setCodecs);
            if (setCodecs) {
                const HRESULT chr = setCodecs->SetCompressCodecsInfo(g_Codecs);
                if (chr != S_OK)
                    return fail(StatusFromHRESULT(chr), "can't bind the external codecs to the rebuild handler");
            }
        }
#endif
        freshOut = true;
    } else {
        if (inArchive->QueryInterface(IID_IOutArchive, (void **)&outArchive) != S_OK || !outArchive)
            return fail(NZStatusUnsupported, "The archive handler does not support updating");
    }

    UInt32 numItems = 0;
    HRESULT hr = inArchive->GetNumberOfItems(&numItems);
    if (hr != S_OK)
        return fail(StatusFromHRESULT(hr), "Can't read the archive item count");
    if (numItems != options->oldItemCount)
        return fail(NZStatusFailed, "The source archive item count no longer matches the rebuild plan");

    // Classify old encryption/time properties and validate the plan against old items.
    bool anyEncryptedFile = false, anyPlainFile = false, oldZipAnyAES = false;
    bool oldHasCTime = false, oldHasATime = false;
    for (UInt32 i = 0; i < numItems; i++) {
        NCOM::CPropVariant prop;
        if (inArchive->GetProperty(i, kpidIsDir, &prop) == S_OK && prop.vt == VT_BOOL
            && prop.boolVal != VARIANT_FALSE)
            continue;
        prop.Clear();
        if (inArchive->GetProperty(i, kpidEncrypted, &prop) == S_OK && prop.vt == VT_BOOL
            && prop.boolVal != VARIANT_FALSE) {
            anyEncryptedFile = true;
            if (isZip) {
                NCOM::CPropVariant mprop;
                if (inArchive->GetProperty(i, kpidMethod, &mprop) == S_OK && mprop.vt == VT_BSTR
                    && mprop.bstrVal && ::wcsstr(mprop.bstrVal, L"AES") != nullptr)
                    oldZipAnyAES = true;
            }
        } else {
            // 7z does not encrypt zero-length entries (no stream exists), so an
            // empty plain item is an inherent 7z representation, not a mixed
            // per-item encryption bit. ZIP can encrypt empty entries, so it
            // stays strict.
            bool empty7z = false;
            if (is7z) {
                UInt64 itemSize = 0;
                bool sizeDefined = false;
                if (arc.GetItem_Size(i, itemSize, sizeDefined) == S_OK && sizeDefined && itemSize == 0)
                    empty7z = true;
            }
            if (!empty7z)
                anyPlainFile = true;
        }
        prop.Clear();
        if (inArchive->GetProperty(i, kpidCTime, &prop) == S_OK && prop.vt == VT_FILETIME)
            oldHasCTime = true;
        prop.Clear();
        if (inArchive->GetProperty(i, kpidATime, &prop) == S_OK && prop.vt == VT_FILETIME)
            oldHasATime = true;
    }
    if (options->passwordMode == (uint32_t)NZRebuildPasswordKeep && anyEncryptedFile && anyPlainFile)
        return fail(NZStatusUnsupported, "Preserving per-item encryption bits in a rebuilt archive is not supported; use password mode none or set to make encryption uniform");

    const bool oldEncrypted = oldHeaderEncrypted || anyEncryptedFile || NZUpdateArchiveEncrypted(inArchive, numItems);
    UString newPassword;
    bool hasNewPassword = false;
    {
        NZUpdatePasswordWiper wiper;
        wiper.source = &sourcePassword;
        wiper.newPassword = &newPassword;
        switch (options->passwordMode) {
        case NZRebuildPasswordKeep:
            if (oldEncrypted) {
                if (!sourcePassword.Ensure())
                    return fail(NZStatusWrongPassword, "The old archive password is required to keep the archive encrypted");
                newPassword = sourcePassword.password;
                hasNewPassword = true;
            }
            break;
        case NZRebuildPasswordNone:
            if (oldEncrypted && !sourcePassword.Ensure())
                return fail(NZStatusWrongPassword, "The old archive password is required to decrypt the archive");
            break;
        case NZRebuildPasswordSet:
            newPassword = FromUTF8(options->newPassword);
            if (newPassword.IsEmpty())
                return fail(NZStatusFailed, "A new password is required to encrypt the rebuilt archive");
            if (oldEncrypted && !sourcePassword.Ensure())
                return fail(NZStatusWrongPassword, "The old archive password is required to rebuild the encrypted archive");
            hasNewPassword = true;
            break;
        default:
            return fail(NZStatusFailed, "unknown rebuild password mode");
        }

        CObjectVector<CProperty> props;
        for (uint32_t i = 0; i < options->propertyCount; i++) {
            if (!options->properties[i].name || !options->properties[i].name[0])
                return fail(NZStatusFailed, "A rebuild property name is empty");
            CProperty &p = props.AddNew();
            p.Name = FromUTF8(options->properties[i].name);
            p.Value = FromUTF8(options->properties[i].value ? options->properties[i].value : "");
        }
        bool oldSolid = false;
        if (is7z) {
            NCOM::CPropVariant solidProp;
            if (inArchive->GetArchiveProperty(kpidSolid, &solidProp) == S_OK && solidProp.vt == VT_BOOL)
                oldSolid = solidProp.boolVal != VARIANT_FALSE;
        }
        if (hasNewPassword) {
            if (is7z && oldHeaderEncrypted && !NZRebuildHasProp(props, L"he"))
                NZRebuildAddProp(props, L"he", L"on");
            if (isZip && !NZRebuildHasProp(props, L"em")) {
                if (oldZipAnyAES || (!anyEncryptedFile && !oldEncrypted))
                    NZRebuildAddProp(props, L"em", L"AES256");
            }
        }
        // Preserve CTime/ATime presence for both handlers. ZIP defaults to
        // writing only MTime; the fresh 7z handler cannot infer old time
        // definitions from a database, so it also needs explicit flags.
        if (!NZRebuildHasProp(props, L"tc"))
            NZRebuildAddProp(props, L"tc", oldHasCTime ? L"on" : L"off");
        if (!NZRebuildHasProp(props, L"ta"))
            NZRebuildAddProp(props, L"ta", oldHasATime ? L"on" : L"off");
        if (is7z && !oldSolid && !NZRebuildHasProp(props, L"s"))
            NZRebuildAddProp(props, L"s", L"off");

        HRESULT ph = SetProperties(outArchive, props);
        if (ph != S_OK)
            return fail(StatusFromHRESULT(ph), "The rebuild properties were rejected");

        // Validate the planned output items against the opened old archive.
        std::vector<UString> finals;
        finals.reserve(options->itemCount);
        UInt64 files = 0, folders = 0;
        for (uint32_t i = 0; i < options->itemCount; i++) {
            const NZRebuildItem &it = options->items[i];
            if (it.sourceIndex >= numItems)
                return fail(NZStatusFailed, "A rebuild source index is out of range");
            if (!it.path || !it.path[0])
                return fail(NZStatusFailed, "A rebuild item path is empty");
            const UString path = FromUTF8(it.path);
            if (!NZUpdateSafeRelativePath(path))
                return fail(NZStatusUnsupported, "A rebuild item has an unsafe archive path");
            NCOM::CPropVariant dirProp;
            if (inArchive->GetProperty(it.sourceIndex, kpidIsDir, &dirProp) != S_OK || dirProp.vt != VT_BOOL)
                return fail(NZStatusFailed, "Can't read a rebuild source item");
            const bool isDir = dirProp.boolVal != VARIANT_FALSE;
            if (isDir) {
                folders++;
            } else {
                NCOM::CPropVariant antiProp;
                if (inArchive->GetProperty(it.sourceIndex, kpidIsAnti, &antiProp) == S_OK
                    && antiProp.vt == VT_BOOL && antiProp.boolVal != VARIANT_FALSE)
                    return fail(NZStatusUnsupported, "Anti items are not supported by rebuild");
                files++;
            }
            finals.push_back(path);
        }
        std::sort(finals.begin(), finals.end(), [](const UString &a, const UString &b) {
            return CompareFileNames(a.Ptr(), b.Ptr()) < 0;
        });
        for (size_t k = 1; k < finals.size(); k++)
            if (CompareFileNames(finals[k - 1].Ptr(), finals[k].Ptr()) == 0)
                return fail(NZStatusFailed, "The rebuild would create duplicate archive paths");

        // Phase 1: decode every needed old payload into the caller's spool,
        // indexed by old archive index. Only non-directory, non-anti items need
        // a payload. Directories are recreated from properties in phase 2.
        std::vector<UInt32> needed;
        needed.reserve(options->itemCount);
        for (uint32_t i = 0; i < options->itemCount; i++) {
            const NZRebuildItem &it = options->items[i];
            NCOM::CPropVariant dirProp;
            if (inArchive->GetProperty(it.sourceIndex, kpidIsDir, &dirProp) == S_OK
                && dirProp.vt == VT_BOOL && dirProp.boolVal != VARIANT_FALSE)
                continue;
            needed.push_back(it.sourceIndex);
        }
        std::sort(needed.begin(), needed.end());
        needed.erase(std::unique(needed.begin(), needed.end()), needed.end());
        if (!needed.empty()) {
            NZOutputCallbacks spoolOut = {};
            spoolOut.structSize = (uint32_t)sizeof(NZOutputCallbacks);
            spoolOut.version = NZ_OUTPUT_CALLBACKS_VERSION;
            spoolOut.context = rebuild->context;
            spoolOut.begin_item = rebuild->spool_begin_item;
            spoolOut.write_item = rebuild->spool_write_item;
            spoolOut.end_item = rebuild->spool_end_item;
            spoolOut.abort_item = rebuild->spool_abort_item;
            ApprovedExtractCallback *ecs = new ApprovedExtractCallback(arc, callbacks, &spoolOut, sourcePassword);
            CMyComPtr<IArchiveExtractCallback> ecsRef(ecs);
            const HRESULT eres = inArchive->Extract(needed.data(), (UInt32)needed.size(), 0, ecsRef);
            ecs->Finalize(eres);
            if (eres == E_ABORT)
                return fail(NZStatusCancelled, "Cancelled");
            if (ecs->SawWrongPassword)
                return fail(NZStatusWrongPassword, "Can't decode the encrypted archive. Wrong password?");
            if (eres != S_OK || ecs->FailureCount != 0)
                return fail(eres == S_OK ? NZStatusFailed : NZUpdateStatusFromHRESULT(eres),
                            "Can't decode the old archive items");
        }

        // Phase 2: write the complete new archive from old properties and the
        // decoded spool payloads. All output items are newData + newProps.
        NZRebuildUpdateCallback *uc = new NZRebuildUpdateCallback(
            callbacks, rebuild, options->items, options->itemCount, inArchive, freshOut);
        CMyComPtr<IArchiveUpdateCallback> cbRef(uc);
        uc->SetPasswords(sourcePassword.isDefined ? sourcePassword.password : UString(),
                         sourcePassword.isDefined, newPassword, hasNewPassword);
        char error[512] = {};
        if (output->begin_item(output->context, 0, NZItemKindFile, nullptr, error, (uint32_t)sizeof(error)) != 0) {
            uc->Wipe();
            return fail(NZStatusFailed, error[0] ? error : "Can't open the staged archive output");
        }
        ApprovedArchiveStream *stream = new ApprovedArchiveStream(output);
        CMyComPtr<ISequentialOutStream> streamRef(stream);
        const HRESULT updateRes = outArchive->UpdateItems(streamRef, options->itemCount, cbRef);
        uc->Finish();
        const UInt64 ucFailures = uc->FailureCount;
        AString updateError(stream->Error);
        uc->Wipe();
        if (updateRes == E_ABORT) {
            output->abort_item(output->context, 0);
            return NZRebuildStats(callbacks, displayName, NZStatusCancelled, "Cancelled", files, folders);
        }
        if (updateRes != S_OK || ucFailures != 0) {
            output->abort_item(output->context, 0);
            AString message = updateError;
            if (message.IsEmpty())
                message = ucFailures != 0 ? "Some rebuild items failed" : "Rebuilding the archive failed";
            return NZRebuildStats(callbacks, displayName, NZUpdateStatusFromHRESULT(updateRes),
                                  message.Ptr(), files, folders);
        }
        if (output->end_item(output->context, 0, error, (uint32_t)sizeof(error)) != 0) {
            output->abort_item(output->context, 0);
            return NZRebuildStats(callbacks, displayName, NZStatusFailed,
                                  error[0] ? error : "Can't finish the staged archive", files, folders);
        }
        result.status = NZStatusOK;
        result.fileCount = files;
        result.folderCount = folders;
        result.failureCount = 0;
        return result;
    }
}

NZResult NZRawDecodeToOutputImpl(const NZRawDecodeOptions *options,
                                 const NZCallbacks *callbacks, const NZOutputCallbacks *output)
{
    NZResult result = NZResult();
    auto fail = [&](NZStatus status, const char *message) {
        return NZRebuildFailureResult(callbacks, "raw entries", status, message);
    };
    if (!OutputCallbacksHeaderValid(output) || !output->begin_item || !output->write_item
        || !output->end_item || !output->abort_item)
        return fail(NZStatusUnsupported, "output callbacks are missing");
    if (!options || !options->sourcePath || !options->sourcePath[0])
        return fail(NZStatusFailed, "missing raw entry decode options");
    if (options->indexCount > 0 && !options->indices)
        return fail(NZStatusFailed, "raw entry indices are missing");

    PasswordSource sourcePassword;
    sourcePassword.callbacks = callbacks;
    sourcePassword.SetPassword(options->sourcePassword);
    NZUpdatePasswordWiper passwordWiper;
    passwordWiper.source = &sourcePassword;

    CArchiveLink arcLink;
    int requestedFormat = -1;
    bool headerEncrypted = false;
    AString openMessage;
    const NZStatus openStatus = NZRebuildOpenOld(options->sourcePath, options->format,
            sourcePassword, callbacks, requestedFormat, arcLink, headerEncrypted, openMessage);
    if (openStatus != NZStatusOK)
        return fail(openStatus, openMessage.IsEmpty() ? "Can't open the source archive" : openMessage.Ptr());
    CArc &arc = arcLink.Arcs.Back();
    CMyComPtr<IInArchive> inArchive = arc.Archive;
    UInt32 numItems = 0;
    if (inArchive->GetNumberOfItems(&numItems) != S_OK)
        return fail(NZStatusFailed, "Can't read the archive item count");
    std::vector<UInt32> indices;
    indices.reserve(options->indexCount);
    for (uint32_t i = 0; i < options->indexCount; i++) {
        const UInt32 idx = options->indices[i];
        if (idx >= numItems)
            return fail(NZStatusFailed, "A raw entry index is out of range");
        NCOM::CPropVariant dirProp;
        if (inArchive->GetProperty(idx, kpidIsDir, &dirProp) != S_OK || dirProp.vt != VT_BOOL)
            return fail(NZStatusFailed, "Can't read a raw entry item");
        if (dirProp.boolVal != VARIANT_FALSE)
            return fail(NZStatusUnsupported, "Directory items have no raw payload");
        indices.push_back(idx);
    }
    std::sort(indices.begin(), indices.end());
    indices.erase(std::unique(indices.begin(), indices.end()), indices.end());
    if (indices.empty()) {
        result.status = NZStatusOK;
        return result;
    }
    ApprovedExtractCallback *ecs = new ApprovedExtractCallback(arc, callbacks, output, sourcePassword);
    CMyComPtr<IArchiveExtractCallback> ecsRef(ecs);
    const HRESULT eres = inArchive->Extract(indices.data(), (UInt32)indices.size(), 0, ecsRef);
    ecs->Finalize(eres);
    result.fileCount = ecs->FileCount;
    result.folderCount = ecs->FolderCount;
    result.failureCount = ecs->FailureCount;
    if (eres == E_ABORT)
        result.status = NZStatusCancelled;
    else if (eres == S_FALSE)
        result.status = NZStatusFailed;
    else if (eres != S_OK)
        result.status = NZUpdateStatusFromHRESULT(eres);
    else if (ecs->SawWrongPassword)
        result.status = NZStatusWrongPassword;
    else if (ecs->FailureCount)
        result.status = NZStatusFailed;
    else
        result.status = NZStatusOK;
    return result;
}

} // namespace

extern "C" NZResult nz_rebuild_to_output(const char *archiveName, const NZRebuildOptions *options,
                                          const NZRebuildCallbacks *rebuild,
                                          const NZCallbacks *callbacks, const NZOutputCallbacks *output)
{
    try {
        return NZRebuildToOutputImpl(archiveName, options, rebuild, callbacks, output);
    } catch (const UString &s) {
        AString text;
        ConvertUnicodeToUTF8(s, text);
        return NZRebuildFailureResult(callbacks, archiveName, NZStatusFailed, text.Ptr());
    } catch (const AString &s) {
        return NZRebuildFailureResult(callbacks, archiveName, NZStatusFailed, s.Ptr());
    } catch (const char *s) {
        return NZRebuildFailureResult(callbacks, archiveName, NZStatusFailed, s ? s : "Rebuilding the archive failed");
    } catch (...) {
        return NZRebuildFailureResult(callbacks, archiveName, NZStatusFailed, "Rebuilding the archive failed");
    }
}

extern "C" NZResult nz_decode_raw_entries_to_output(const NZRawDecodeOptions *options,
                                                 const NZCallbacks *callbacks,
                                                 const NZOutputCallbacks *output)
{
    try {
        return NZRawDecodeToOutputImpl(options, callbacks, output);
    } catch (const UString &s) {
        AString text;
        ConvertUnicodeToUTF8(s, text);
        return NZRebuildFailureResult(callbacks, "raw entries", NZStatusFailed, text.Ptr());
    } catch (const AString &s) {
        return NZRebuildFailureResult(callbacks, "raw entries", NZStatusFailed, s.Ptr());
    } catch (const char *s) {
        return NZRebuildFailureResult(callbacks, "raw entries", NZStatusFailed, s ? s : "Decoding raw entries failed");
    } catch (...) {
        return NZRebuildFailureResult(callbacks, "raw entries", NZStatusFailed, "Decoding raw entries failed");
    }
}

#endif
