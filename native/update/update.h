// Update pipeline backing nz_update_to_output.
//
// Included at the end of NanaZipEngine.cpp so it can reuse the engine's
// internal password source, update UI and approved output stream without
// exposing them to other translation units. Additive to C ABI version 2.

#ifndef MYGOZIP_UPDATE_H
#define MYGOZIP_UPDATE_H

namespace {

struct NZUpdateInputInfo
{
    UString path;
    bool isDir = false;
};

// Splits an archive-relative path into components. Rejects empty paths,
// absolute paths, trailing separators, empty components, '.', '..', and
// backslashes (archive paths always use '/').
bool NZUpdatePathParts(const UString &path, UStringVector &parts)
{
    parts.Clear();
    if (path.IsEmpty() || path[0] == L'/' || path[path.Len() - 1] == L'/')
        return false;
    unsigned start = 0;
    for (unsigned i = 0; i <= path.Len(); i++)
    {
        if (i == path.Len() || path[i] == L'/')
        {
            const unsigned count = i - start;
            if (count == 0)
                return false;
            if (count == 1 && path[start] == L'.')
                return false;
            if (count == 2 && path[start] == L'.' && path[start + 1] == L'.')
                return false;
            for (unsigned k = start; k < i; k++)
                if (path[k] == L'\\')
                    return false;
            parts.Add(path.Mid(start, count));
            start = i + 1;
        }
    }
    return true;
}

bool NZUpdateSafeRelativePath(const UString &path)
{
    UStringVector parts;
    return NZUpdatePathParts(path, parts);
}

bool NZUpdatePathUnder(const UString &path, const UString &prefix)
{
    if (path.Len() <= prefix.Len() + 1 || prefix.IsEmpty())
        return false;
    if (path[prefix.Len()] != L'/')
        return false;
    return CompareFileNames(path.Left(prefix.Len()).Ptr(), prefix.Ptr()) == 0;
}

bool NZUpdatePathMatches(const UString &name, const CObjectVector<NZUpdateInputInfo> &inputs)
{
    for (unsigned i = 0; i < inputs.Size(); i++)
    {
        const NZUpdateInputInfo &in = inputs[i];
        if (CompareFileNames(name.Ptr(), in.path.Ptr()) == 0)
            return true;
        if (in.isDir && NZUpdatePathUnder(name, in.path))
            return true;
    }
    return false;
}

// Passwords are compared exactly (case-sensitive), unlike archive names.
bool NZUpdateSameSecret(const UString &a, const UString &b)
{
    if (a.Len() != b.Len())
        return false;
    for (unsigned i = 0; i < a.Len(); i++)
        if (a[i] != b[i])
            return false;
    return true;
}

// An archive counts as encrypted when opening it asked for a password (for
// example header encryption) or when any item reports kpidEncrypted.
bool NZUpdateArchiveEncrypted(IInArchive *archive, UInt32 itemCount)
{
    {
        NCOM::CPropVariant prop;
        if (archive->GetArchiveProperty(kpidEncrypted, &prop) == S_OK
            && prop.vt == VT_BOOL && prop.boolVal != VARIANT_FALSE)
            return true;
    }
    for (UInt32 i = 0; i < itemCount; i++)
    {
        NCOM::CPropVariant prop;
        if (archive->GetProperty(i, kpidEncrypted, &prop) == S_OK
            && prop.vt == VT_BOOL && prop.boolVal != VARIANT_FALSE)
            return true;
    }
    return false;
}

NZStatus NZUpdateStatusFromHRESULT(HRESULT res)
{
    switch (res)
    {
    case E_ABORT: return NZStatusCancelled;
    case E_NOTIMPL: return NZStatusUnsupported;
    case E_OUTOFMEMORY: return NZStatusOutOfMemory;
    default: return NZStatusFailed;
    }
}

NZResult NZUpdateFailure(const NZCallbacks *callbacks, const char *archiveName,
                         NZStatus status, const char *message)
{
    NZResult result = NZResult();
    result.status = status;
    result.failureCount = 1;
    if (callbacks && callbacks->failure)
        callbacks->failure(callbacks->context,
            archiveName && *archiveName ? archiveName : "archive",
            message && *message ? message : "Updating the archive failed");
    return result;
}

struct NZUpdatePasswordWiper
{
    PasswordSource *source = nullptr;
    UString *newPassword = nullptr;
    ~NZUpdatePasswordWiper()
    {
        if (source)
            source->Forget();
        if (newPassword)
            newPassword->Wipe_and_Empty();
    }
};

struct NZUpdateUIWiper
{
    UpdateUI *ui = nullptr;
    ~NZUpdateUIWiper()
    {
        if (ui)
            ui->Wipe();
    }
};

NZResult NZUpdateToOutputImpl(const char *archiveName, const NZUpdateOptions *options,
                              const NZCallbacks *callbacks, const NZOutputCallbacks *output)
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
    if (!OutputCallbacksHeaderValid(output) || !output->begin_item || !output->write_item
        || !output->end_item || !output->abort_item || !output->seek_item || !output->truncate_item)
        return fail(NZStatusUnsupported, "output callbacks are missing or cannot seek");
    if (!options || !options->sourcePath || !options->sourcePath[0])
        return fail(NZStatusFailed, "missing update options or source archive");
    if (!options->format || !options->format[0])
        return fail(NZStatusFailed, "format is required");
    const bool hasInputs = options->inputCount > 0;
    const bool hasExplicit = options->deleteCount > 0 || options->renameCount > 0 || options->commentCount > 0;
    if (hasInputs && hasExplicit)
        return fail(NZStatusUnsupported, "update cannot mix filesystem inputs with delete, rename or comment operations");
    if (!hasInputs && !hasExplicit)
        return fail(NZStatusFailed, "update requires inputs or at least one delete, rename or comment operation");
    if (hasInputs && !options->inputs)
        return fail(NZStatusFailed, "update inputs are missing");
    if (options->propertyCount > 0 && !options->properties)
        return fail(NZStatusFailed, "update properties are missing");
    if (options->deleteCount > 0 && !options->deleteIndices)
        return fail(NZStatusFailed, "delete indices are missing");
    if (options->renameCount > 0 && !options->renames)
        return fail(NZStatusFailed, "rename operations are missing");
    if (options->commentCount > 0 && !options->comments)
        return fail(NZStatusFailed, "comment operations are missing");
    if (options->updateMode > (uint32_t)NZUpdateModeSynchronize)
        return fail(NZStatusFailed, "unknown update mode");
    if (options->commentCount > 1)
        return fail(NZStatusUnsupported, "one item comment per update is supported");

    CUpdateOptions uo;
    uo.ArcNameMode = k_ArcNameMode_Exact;
    uo.PathMode = NWildcard::k_RelatPath;
    for (uint32_t i = 0; i < options->propertyCount; i++)
    {
        if (!options->properties[i].name || !options->properties[i].name[0])
            return fail(NZStatusFailed, "a property name is empty");
        CProperty &property = uo.MethodMode.Properties.AddNew();
        property.Name = FromUTF8(options->properties[i].name);
        property.Value = FromUTF8(options->properties[i].value ? options->properties[i].value : "");
    }

    const UString sourcePath = FromUTF8(options->sourcePath);
    NFile::NFind::CFileInfo sourceInfo;
    if (!sourceInfo.Find(us2fs(sourcePath)))
        return fail(NZStatusIO, NZ_TEXT("Can't open the source archive"));
    if (sourceInfo.IsDir())
        return fail(NZStatusFailed, NZ_TEXT("The source archive is a folder, not an archive"));
#ifndef _WIN32
    if (sourceInfo.IsPosixLink())
        return fail(NZStatusUnsupported, NZ_TEXT("The source archive must not be a symbolic link"));
#else
    if (sourceInfo.HasReparsePoint())
        return fail(NZStatusUnsupported, NZ_TEXT("The source archive must not be a reparse point"));
#endif

    const int requestedFormat = g_Codecs->FindFormatForArchiveType(FromUTF8(options->format));
    if (requestedFormat < 0 || !g_Codecs->Formats[(unsigned)requestedFormat].UpdateEnabled)
        return fail(NZStatusUnsupported, NZ_TEXT("NanaZip can't update archives of this format"));

    PasswordSource sourcePassword;
    sourcePassword.callbacks = callbacks;
    sourcePassword.SetPassword(options->sourcePassword);
    {
        // Keep the old archive's password in memory for this call only.
        NZUpdatePasswordWiper wiper;
        wiper.source = &sourcePassword;

        OpenUI openUI(sourcePassword, callbacks);
        CArchiveLink arcLink;
        CObjectVector<COpenType> types;
        CIntVector excludedFormats;
        types.AddNew().FormatIndex = requestedFormat;
        COpenOptions openOptions;
        openOptions.props = &uo.MethodMode.Properties;
        openOptions.codecs = g_Codecs;
        openOptions.types = &types;
        openOptions.excludedFormats = &excludedFormats;
        openOptions.stdInMode = false;
        openOptions.stream = nullptr;
        openOptions.filePath = sourcePath;
        HRESULT openRes = arcLink.Open_Strict(openOptions, &openUI);
        if (openRes == E_ABORT)
            return fail(NZStatusCancelled, NZ_TEXT("Cancelled"));
        if (openRes != S_OK)
        {
            if (openRes == S_FALSE)
            {
                if (sourcePassword.wasAsked)
                    return fail(NZStatusWrongPassword, NZ_TEXT("Can't open the encrypted archive. Wrong password?"));
                return fail(NZStatusNotAnArchive, NZ_TEXT("NanaZip can't open this file as an archive"));
            }
            return fail(StatusFromHRESULT(openRes), NZ_TEXT("Can't open the source archive"));
        }
        if (arcLink.Arcs.Size() != 1 || arcLink.VolumePaths.Size() > 1)
            return fail(NZStatusUnsupported, NZ_TEXT("Updating multi-volume or nested archives is not supported"));
        CArc &arc = arcLink.Arcs.Back();
        if (arc.FormatIndex < 0 || arc.FormatIndex != requestedFormat)
            return fail(NZStatusUnsupported, NZ_TEXT("The source archive format does not match the requested format"));
        if (arc.ArcStreamOffset != 0 || arc.GetGlobalOffset() > 0)
            return fail(NZStatusUnsupported, NZ_TEXT("Updating archives with an embedded prefix or SFX stub is not supported"));
        if (arc.ErrorInfo.ThereIsTail)
            return fail(NZStatusUnsupported, NZ_TEXT("Updating archives with trailing data is not supported"));
        CMyComPtr<IInArchive> inArchive = arc.Archive;
        if (!inArchive)
            return fail(NZStatusUnsupported, NZ_TEXT("The archive handler is not available"));
        CMyComPtr<IOutArchive> outArchive;
        if (inArchive->QueryInterface(IID_IOutArchive, (void **)&outArchive) != S_OK || !outArchive)
            return fail(NZStatusUnsupported, NZ_TEXT("The archive handler does not support updating"));
        {
            const UString formatName = g_Codecs->Formats[(unsigned)requestedFormat].Name;
            if (options->commentCount > 0 && CompareFileNames(formatName.Ptr(), L"zip") != 0)
                return fail(NZStatusUnsupported, NZ_TEXT("This archive format does not store item comments"));
        }
        HRESULT hr = SetProperties(outArchive, uo.MethodMode.Properties);
        if (hr != S_OK)
            return fail(StatusFromHRESULT(hr), NZ_TEXT("The update properties were rejected"));
        UInt32 timeValue = 0;
        hr = outArchive->GetFileTimeType(&timeValue);
        if (hr != S_OK)
            return fail(StatusFromHRESULT(hr), NZ_TEXT("The archive handler has no file time type"));
        NFileTimeType::EEnum fileTimeType = (NFileTimeType::EEnum)timeValue;
        {
            const CArcInfoEx &arcInfo = g_Codecs->Formats[(unsigned)requestedFormat];
            if (arcInfo.Is_Xz() || arcInfo.Is_BZip2())
                fileTimeType = NFileTimeType::kNotDefined;
        }
        UInt32 numItems = 0;
        hr = inArchive->GetNumberOfItems(&numItems);
        if (hr != S_OK)
            return fail(StatusFromHRESULT(hr), NZ_TEXT("Can't read the archive item count"));

        // Explicit password roles: the source password decrypts the old
        // archive; the new password encrypts the replacement archive. When the
        // caller gives no new password and the old archive is encrypted, the
        // new archive keeps encryption with the source password; a missing
        // source password never silently degrades to a plain archive.
        const bool oldEncrypted = sourcePassword.wasAsked || NZUpdateArchiveEncrypted(inArchive, numItems);
        UString newPassword;
        bool hasNewPassword = false;
        {
            NZUpdatePasswordWiper wiper;
            wiper.source = &sourcePassword;
            wiper.newPassword = &newPassword;
            if (options->newPassword != nullptr)
            {
                newPassword = FromUTF8(options->newPassword);
                if (oldEncrypted)
                {
                    // The handlers copy unchanged encrypted items verbatim, so
                    // a different new password would silently mix old and new
                    // encryption and produce an archive no single password
                    // opens. Refuse instead.
                    if (!sourcePassword.Ensure())
                        return fail(NZStatusWrongPassword, NZ_TEXT("The old archive password is required to verify the new password"));
                    if (!NZUpdateSameSecret(newPassword, sourcePassword.password))
                        return fail(NZStatusUnsupported, NZ_TEXT("Changing the password of an encrypted archive is not supported; keep the old password"));
                }
                hasNewPassword = true;
            }
            else if (oldEncrypted)
            {
                if (!sourcePassword.Ensure())
                    return fail(NZStatusWrongPassword, NZ_TEXT("The old archive password is required to keep the archive encrypted"));
                newPassword = sourcePassword.password;
                hasNewPassword = true;
            }

            UpdateUI ui(callbacks,
                hasNewPassword ? ToUTF8(newPassword).Ptr() : nullptr,
                sourcePassword.isDefined ? ToUTF8(sourcePassword.password).Ptr() : nullptr);
            NZUpdateUIWiper uiWiper;
            uiWiper.ui = &ui;

            CDirItems dirItems;
            CObjectVector<NZUpdateInputInfo> inputInfos;
            if (hasInputs)
            {
                dirItems.SymLinks = true; // never follow links; reject them below
                dirItems.Callback = &ui;
                hr = ui.StartScanning();
                if (hr != S_OK)
                    return fail(StatusFromHRESULT(hr), NZ_TEXT("Can't start scanning the update inputs"));
                for (uint32_t i = 0; i < options->inputCount; i++)
                {
                    const NZUpdateInput &in = options->inputs[i];
                    if (!in.source || !in.source[0] || !in.path || !in.path[0])
                        return fail(NZStatusFailed, NZ_TEXT("An update input is missing its source or archive path"));
                    const UString inputSource = FromUTF8(in.source);
                    const UString archivePath = FromUTF8(in.path);
                    UStringVector archiveParts;
                    if (!NZUpdatePathParts(archivePath, archiveParts))
                        return fail(NZStatusUnsupported, NZ_TEXT("An update input has an unsafe archive path"));
                    const FString phyFull = us2fs(inputSource);
                    const int sep = phyFull.ReverseFind_PathSepar();
                    if (sep < 0)
                        return fail(NZStatusFailed, NZ_TEXT("An update input must be an absolute path"));
                    FString phyPrefix;
                    phyPrefix.SetFrom(phyFull.Ptr(), (unsigned)sep + 1);
                    FString phyName;
                    phyName.SetFrom(phyFull.Ptr((unsigned)sep + 1), (unsigned)(phyFull.Len() - (unsigned)sep - 1));
                    const UString phyNameU = fs2us(phyName);
                    if (phyNameU.IsEmpty() || CompareFileNames(phyNameU.Ptr(), archiveParts.Back().Ptr()) != 0)
                        return fail(NZStatusUnsupported, NZ_TEXT("An update input's archive name does not match its source basename"));
                    NFile::NFind::CFileInfo inputInfo;
                    if (!inputInfo.Find(phyFull))
                        return fail(NZStatusIO, NZ_TEXT("Can't read an update input"));
#ifndef _WIN32
                    if (inputInfo.IsPosixLink() || (!inputInfo.IsDir() && !S_ISREG(inputInfo.mode)))
                        return fail(NZStatusUnsupported, NZ_TEXT("Update inputs must be regular files or folders, not links or special files"));
#else
                    if (inputInfo.HasReparsePoint())
                        return fail(NZStatusUnsupported, NZ_TEXT("Update inputs must not be reparse points"));
#endif
                    NZUpdateInputInfo info;
                    info.path = archivePath;
                    info.isDir = inputInfo.IsDir();
                    inputInfos.Add(info);
                    UString logPrefix;
                    for (unsigned k = 0; k + 1 < archiveParts.Size(); k++)
                    {
                        logPrefix += archiveParts[k];
                        logPrefix += L'/';
                    }
                    FStringVector names;
                    names.Add(phyName);
                    const HRESULT er = dirItems.EnumerateItems2(phyPrefix, logPrefix, names, nullptr);
                    if (er != S_OK)
                        return fail(StatusFromHRESULT(er), NZ_TEXT("Can't scan the update inputs"));
                }
                hr = ui.FinishScanning(dirItems.Stat);
                if (hr != S_OK)
                    return fail(StatusFromHRESULT(hr), NZ_TEXT("Can't finish scanning the update inputs"));
                if (dirItems.Stat.NumErrors != 0)
                    return fail(NZStatusIO, NZ_TEXT("Can't read all update inputs"));
                for (unsigned i = 0; i < dirItems.Items.Size(); i++)
                {
                    const CDirItem &di = dirItems.Items[i];
                    if (di.AreReparseData())
                        return fail(NZStatusUnsupported, NZ_TEXT("Update inputs must not contain symbolic links"));
#ifndef _WIN32
                    if (!di.IsDir() && !S_ISREG(di.mode))
                        return fail(NZStatusUnsupported, NZ_TEXT("Update inputs must not contain special files"));
#endif
                    if (!NZUpdateSafeRelativePath(dirItems.GetLogPath(i)))
                        return fail(NZStatusUnsupported, NZ_TEXT("An update input maps to an unsafe archive path"));
                }
                if (dirItems.Items.Size() == 0)
                    return fail(NZStatusFailed, NZ_TEXT("The update inputs contain no items"));
            }

            CObjectVector<CArcItem> arcItems;
            arcItems.ClearAndReserve(numItems);
            UStringVector oldPaths;
            oldPaths.ClearAndReserve(numItems);
            for (UInt32 i = 0; i < numItems; i++)
            {
                CReadArcItem item;
                hr = arc.GetItem(i, item);
                if (hr != S_OK)
                    return fail(StatusFromHRESULT(hr), NZ_TEXT("Can't read the archive item listing"));
                CArcItem ai;
                ai.Name = item.Path;
                ai.IsDir = item.IsDir;
#ifdef SUPPORT_ALT_STREAMS
                ai.IsAltStream = item.IsAltStream;
#else
                ai.IsAltStream = false;
#endif
                if (hasInputs)
                    ai.Censored = (options->updateMode == (uint32_t)NZUpdateModeSynchronize)
                        ? NZUpdatePathMatches(ai.Name, inputInfos) : true;
                else
                    ai.Censored = false;
                hr = arc.GetItem_MTime(i, ai.MTime);
                if (hr != S_OK)
                    return fail(StatusFromHRESULT(hr), NZ_TEXT("Can't read the archive item time"));
                hr = arc.GetItem_Size(i, ai.Size, ai.Size_Defined);
                if (hr != S_OK)
                    return fail(StatusFromHRESULT(hr), NZ_TEXT("Can't read the archive item size"));
                ai.IndexInServer = i;
                arcItems.Add(ai);
                oldPaths.Add(item.Path);
            }

            CRecordVector<CUpdatePair2> updatePairs2;
            UStringVector newNames;
            bool hasRenames = false;
            std::vector<char> deletedFlags(numItems, 0);
            UString commentText;
            int commentIndex = -1;
            if (hasInputs)
            {
                CRecordVector<CUpdatePair> updatePairs;
                GetUpdatePairInfoList(dirItems, arcItems, fileTimeType, updatePairs);
                NUpdateArchive::CActionSet actionSet;
                switch (options->updateMode)
                {
                case NZUpdateModeAddAndReplace: actionSet = NUpdateArchive::k_ActionSet_Add; break;
                case NZUpdateModeUpdateAndAdd: actionSet = NUpdateArchive::k_ActionSet_Update; break;
                case NZUpdateModeFreshen: actionSet = NUpdateArchive::k_ActionSet_Fresh; break;
                default: actionSet = NUpdateArchive::k_ActionSet_Sync; break;
                }
                UpdateProduce(updatePairs, actionSet, updatePairs2, nullptr);
            }
            else
            {
                std::vector<char> hasTarget(numItems, 0);
                std::vector<char> mainRename(numItems, 0);
                std::vector<UString> targetNames(numItems);
                for (uint32_t d = 0; d < options->deleteCount; d++)
                {
                    const uint32_t idx = options->deleteIndices[d];
                    if (idx >= numItems)
                        return fail(NZStatusFailed, NZ_TEXT("A delete index is out of range"));
                    if (deletedFlags[idx])
                        return fail(NZStatusFailed, NZ_TEXT("A delete index is duplicated"));
                    deletedFlags[idx] = 1;
                }
                // Deleting a folder also deletes its archived children.
                for (UInt32 i = 0; i < numItems; i++)
                {
                    if (!deletedFlags[i] || !arcItems[i].IsDir)
                        continue;
                    for (UInt32 j = 0; j < numItems; j++)
                    {
                        if (j == i || deletedFlags[j])
                            continue;
                        if (NZUpdatePathUnder(oldPaths[j], oldPaths[i]))
                            deletedFlags[j] = 1;
                    }
                }
                for (uint32_t r = 0; r < options->renameCount; r++)
                {
                    const NZUpdateRename &rn = options->renames[r];
                    if (!rn.path || !rn.path[0])
                        return fail(NZStatusFailed, NZ_TEXT("A rename target is empty"));
                    if (rn.index >= numItems)
                        return fail(NZStatusFailed, NZ_TEXT("A rename index is out of range"));
                    if (deletedFlags[rn.index])
                        return fail(NZStatusFailed, NZ_TEXT("A deleted archive item cannot be renamed"));
                    if (hasTarget[rn.index])
                        return fail(NZStatusFailed, NZ_TEXT("A rename index is duplicated"));
                    const UString target = FromUTF8(rn.path);
                    if (!NZUpdateSafeRelativePath(target))
                        return fail(NZStatusUnsupported, NZ_TEXT("A rename target has an unsafe archive path"));
                    targetNames[rn.index] = target;
                    hasTarget[rn.index] = 1;
                    mainRename[rn.index] = 1;
                    hasRenames = true;
                }
                // Renaming a folder also renames its archived children.
                for (UInt32 i = 0; i < numItems; i++)
                {
                    if (!mainRename[i] || !arcItems[i].IsDir)
                        continue;
                    for (UInt32 j = 0; j < numItems; j++)
                    {
                        if (j == i || deletedFlags[j])
                            continue;
                        if (!NZUpdatePathUnder(oldPaths[j], oldPaths[i]))
                            continue;
                        if (hasTarget[j])
                            return fail(NZStatusFailed, NZ_TEXT("Renaming a folder and one of its children together is ambiguous"));
                        if (oldPaths[i].Len() > oldPaths[j].Len())
                            return fail(NZStatusFailed, NZ_TEXT("A rename target has an unsafe archive path"));
                        UString expanded = targetNames[i];
                        expanded += oldPaths[j].Ptr(oldPaths[i].Len());
                        if (!NZUpdateSafeRelativePath(expanded))
                            return fail(NZStatusUnsupported, NZ_TEXT("An expanded rename target has an unsafe archive path"));
                        targetNames[j] = expanded;
                        hasTarget[j] = 1;
                    }
                }
                UInt32 deleteCheck = 0;
                for (UInt32 i = 0; i < numItems; i++)
                    if (deletedFlags[i])
                        deleteCheck++;
                (void)deleteCheck;
                if (options->commentCount == 1)
                {
                    const NZUpdateComment &cm = options->comments[0];
                    if (cm.index >= numItems)
                        return fail(NZStatusFailed, NZ_TEXT("A comment index is out of range"));
                    if (deletedFlags[cm.index])
                        return fail(NZStatusFailed, NZ_TEXT("A deleted archive item cannot be commented"));
                    if (!cm.comment)
                        return fail(NZStatusFailed, NZ_TEXT("The item comment is missing"));
                    const UString text = FromUTF8(cm.comment);
                    if (text.Len() > 65535)
                        return fail(NZStatusUnsupported, NZ_TEXT("The item comment is too long"));
                    commentText = text;
                    commentIndex = (int)cm.index;
                }
                std::vector<UString> finals;
                finals.reserve(numItems);
                for (UInt32 i = 0; i < numItems; i++)
                {
                    if (deletedFlags[i])
                        continue;
                    finals.push_back(hasTarget[i] ? targetNames[i] : oldPaths[i]);
                }
                std::sort(finals.begin(), finals.end(), [](const UString &a, const UString &b) {
                    return CompareFileNames(a.Ptr(), b.Ptr()) < 0;
                });
                for (size_t k = 1; k < finals.size(); k++)
                    if (CompareFileNames(finals[k - 1].Ptr(), finals[k].Ptr()) == 0)
                        return fail(NZStatusFailed, NZ_TEXT("The update would create duplicate archive paths"));
                std::vector<int> pairIndex(numItems, -1);
                for (UInt32 i = 0; i < numItems; i++)
                {
                    if (deletedFlags[i])
                        continue;
                    CUpdatePair2 up2;
                    up2.SetAs_NoChangeArcItem(i);
                    bool newProps = false;
                    if (hasTarget[i])
                    {
                        up2.NewNameIndex = (int)newNames.Add(targetNames[i]);
                        up2.IsMainRenameItem = mainRename[i] != 0;
                        newProps = true;
                    }
                    if (commentIndex >= 0 && (UInt32)commentIndex == i)
                        newProps = true;
                    up2.NewProps = newProps;
                    if (newProps)
                    {
                        bool anti = false;
                        if (arc.IsItem_Anti(i, anti) == S_OK)
                            up2.IsAnti = anti;
                    }
                    pairIndex[i] = (int)updatePairs2.Size();
                    updatePairs2.Add(up2);
                }
                if (commentIndex >= 0)
                {
                    if (commentIndex < 0 || pairIndex[(size_t)commentIndex] < 0)
                        return fail(NZStatusFailed, NZ_TEXT("A deleted archive item cannot be commented"));
                    commentIndex = pairIndex[(size_t)commentIndex];
                }
            }

            CArchiveUpdateCallback *updateCallbackSpec = new CArchiveUpdateCallback;
            CMyComPtr<IArchiveUpdateCallback> updateCallback(updateCallbackSpec);
            updateCallbackSpec->Callback = &ui;
            updateCallbackSpec->DirItems = &dirItems;
            updateCallbackSpec->ParentDirItem = nullptr;
            updateCallbackSpec->Arc = &arc;
            updateCallbackSpec->Archive = arc.Archive;
            updateCallbackSpec->ArcItems = &arcItems;
            updateCallbackSpec->UpdatePairs = &updatePairs2;
            updateCallbackSpec->ArcFileName = ExtractFileNameFromPath(sourcePath);
            if (hasRenames)
                updateCallbackSpec->NewNames = &newNames;
            if (commentIndex >= 0)
            {
                updateCallbackSpec->Comment = &commentText;
                updateCallbackSpec->CommentIndex = commentIndex;
            }

            char error[512] = {};
            if (output->begin_item(output->context, 0, NZItemKindFile, nullptr, error, (uint32_t)sizeof(error)) != 0)
                return fail(NZStatusFailed, error[0] ? error : "Can't open the staged archive output");
            ApprovedArchiveStream *stream = new ApprovedArchiveStream(output);
            CMyComPtr<ISequentialOutStream> streamRef(stream);
            const HRESULT updateRes = outArchive->UpdateItems(streamRef, updatePairs2.Size(), updateCallback);
            const bool filesClosed = updateCallbackSpec->AreAllFilesClosed();
            ui.Finish();
            AString updateError(stream->Error);
            if (updateRes == E_ABORT)
            {
                output->abort_item(output->context, 0);
                return fail(NZStatusCancelled, NZ_TEXT("Cancelled"));
            }
            if (updateRes != S_OK || !filesClosed || ui.FailureCount != 0)
            {
                output->abort_item(output->context, 0);
                NZStatus status = NZUpdateStatusFromHRESULT(updateRes);
                AString message = updateError;
                if (message.IsEmpty())
                    message = !filesClosed ? "There are unclosed input files"
                        : (ui.FailureCount != 0 ? "Some update items failed" : "Updating the archive failed");
                return fail(status, message.Ptr());
            }
            if (output->end_item(output->context, 0, error, (uint32_t)sizeof(error)) != 0)
            {
                output->abort_item(output->context, 0);
                return fail(NZStatusFailed, error[0] ? error : "Can't finish the staged archive");
            }
            result.fileCount = ui.FileCount;
            result.folderCount = ui.FolderCount;
            result.failureCount = ui.FailureCount;
            if (!hasInputs)
            {
                UInt64 files = 0, folders = 0;
                for (UInt32 i = 0; i < numItems; i++)
                {
                    if (deletedFlags[i])
                        continue;
                    if (arcItems[i].IsDir)
                        folders++;
                    else
                        files++;
                }
                result.fileCount = files;
                result.folderCount = folders;
            }
            result.status = NZStatusOK;
            return result;
        }
    }
}

} // namespace

extern "C" NZResult nz_update_to_output(const char *archiveName, const NZUpdateOptions *options,
                                        const NZCallbacks *callbacks, const NZOutputCallbacks *output)
{
    try
    {
        return NZUpdateToOutputImpl(archiveName, options, callbacks, output);
    }
    catch (const UString &s)
    {
        AString text;
        ConvertUnicodeToUTF8(s, text);
        return NZUpdateFailure(callbacks, archiveName, NZStatusFailed, text.Ptr());
    }
    catch (const AString &s)
    {
        return NZUpdateFailure(callbacks, archiveName, NZStatusFailed, s.Ptr());
    }
    catch (const char *s)
    {
        return NZUpdateFailure(callbacks, archiveName, NZStatusFailed, s ? s : "Updating the archive failed");
    }
    catch (...)
    {
        return NZUpdateFailure(callbacks, archiveName, NZStatusFailed, "Updating the archive failed");
    }
}

#endif
