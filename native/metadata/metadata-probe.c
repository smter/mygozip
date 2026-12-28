// Lists archive item metadata through the additive C ABI getters. Used by
// independent verification to check exact lengths/bytes without trusting the
// Go/JSON wire layer or the update receipt.
//
// usage: metadata-probe <module dir> <archive>
// NZ_PASSWORD supplies a password through the callback when a prompt is needed.
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#include "NanaZipEngine.h"

static char *password(void *context)
{
    const char *given = getenv("NZ_PASSWORD");
    return given ? strdup(given) : NULL;
}

static bool progress(void *context, uint64_t completed, uint64_t total, const char *path)
{
    return true;
}

static void failure(void *context, const char *path, const char *message)
{
    fprintf(stderr, "failure: %s: %s\n", path ? path : "(archive)", message);
}

static void printHex(const char *label, const char *data, uint32_t len)
{
    printf(" %sHex=", label);
    for (uint32_t i = 0; i < len; i++)
        printf("%02x", (unsigned)(unsigned char)data[i]);
}

static const char *commentStateName(uint32_t state)
{
    switch (state) {
    case NZ_METADATA_TEXT_ABSENT: return "absent";
    case NZ_METADATA_TEXT_PRESENT: return "present";
    case NZ_METADATA_TEXT_UNSUPPORTED: return "unsupported";
    case NZ_METADATA_TEXT_INVALID: return "invalid";
    default: return "invalid";
    }
}

int main(int argc, char **argv)
{
    if (argc != 3) {
        fprintf(stderr, "usage: %s <module dir> <archive>\n", argv[0]);
        return 2;
    }
    char *message = NULL;
    if (nz_initialize(argv[1], &message) != NZStatusOK) {
        fprintf(stderr, "initialize failed: %s\n", message ? message : "?");
        return 1;
    }
    NZCallbacks callbacks = { NULL, password, progress, NULL, failure };
    NZStatus status = NZStatusFailed;
    NZArchive *archive = nz_open(argv[2], &callbacks, &status, &message);
    if (!archive) {
        fprintf(stderr, "open failed: status=%d %s\n", (int)status, message ? message : "?");
        return 2;
    }
    NZArchiveInfo info;
    nz_archive_info(archive, &info);
    NZArchiveMetadata archiveMeta;
    if (!nz_get_archive_metadata(archive, &archiveMeta)) {
        fprintf(stderr, "nz_get_archive_metadata failed\n");
        nz_close(archive);
        return 3;
    }
    printf("archive format=%s items=%u commentState=%s commentLen=%u",
           info.format, (unsigned)info.itemCount, commentStateName(archiveMeta.commentState),
           (unsigned)archiveMeta.commentLen);
    printHex("comment", archiveMeta.comment, archiveMeta.commentLen);
    printf(" hasFileTimeType=%d fileTimeType=%u",
           archiveMeta.hasFileTimeType ? 1 : 0, (unsigned)archiveMeta.fileTimeType);
    printf("\n");
    for (uint32_t i = 0; i < info.itemCount; i++) {
        NZItemMetadata item;
        if (!nz_get_item_metadata(archive, i, &item)) {
            fprintf(stderr, "nz_get_item_metadata(%u) failed\n", (unsigned)i);
            nz_close(archive);
            return 3;
        }
        if (item.index != i) {
            fprintf(stderr, "item index mismatch: got %u want %u\n", (unsigned)item.index, (unsigned)i);
            nz_close(archive);
            return 4;
        }
        printf("item index=%u pathLen=%u", (unsigned)item.index, (unsigned)item.pathLen);
        printHex("path", item.path, item.pathLen);
        printf(" hasMtime=%d mtimeFiletime=%llu mtimePrec=%u mtimeNs100=%u hasTimeType=%d timeType=%u hasPosix=%d posixMode=%u commentState=%s commentLen=%u",
               item.hasMTime ? 1 : 0, (unsigned long long)item.mtimeFiletime,
               (unsigned)item.mtimePrec, (unsigned)item.mtimeNs100,
               item.hasTimeType ? 1 : 0, (unsigned)item.timeType,
               item.hasPosixMode ? 1 : 0, (unsigned)item.posixMode,
               commentStateName(item.commentState), (unsigned)item.commentLen);
        printHex("comment", item.comment, item.commentLen);
        printf("\n");
    }
    nz_close(archive);
    return 0;
}
