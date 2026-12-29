// C interface to the NanaZip engine for the macOS app.
//
// All strings are UTF-8. Archive paths use '/' separators. One NZArchive must
// not be used from two threads at once; different archives are independent.
// Callbacks run on the thread that called into the engine.

#ifndef NANAZIP_ENGINE_H
#define NANAZIP_ENGINE_H

#include <stdbool.h>
#include <stdint.h>

#define NZ_ABI_VERSION 2

#ifdef __cplusplus
extern "C" {
#endif

typedef struct NZArchive NZArchive;

typedef enum {
    NZStatusOK = 0,
    NZStatusCancelled,
    NZStatusNotAnArchive,
    NZStatusWrongPassword,
    NZStatusUnsupported,
    NZStatusOutOfMemory,
    NZStatusIO,
    NZStatusFailed,
} NZStatus;

typedef enum {
    NZOverwriteYes = 0,
    NZOverwriteYesToAll,
    NZOverwriteNo,
    NZOverwriteNoToAll,
    NZOverwriteAutoRename,
    NZOverwriteCancel,
} NZOverwriteAnswer;

typedef struct {
    uint64_t size;
    double modified;
} NZFileStamp;

typedef struct {
    void *context;
    // Returns a malloc'd password the engine frees, or NULL to cancel.
    char *(*password)(void *context);
    // Returns true to keep going, false to cancel. path may be NULL.
    bool (*progress)(void *context, uint64_t completed, uint64_t total, const char *path);
    NZOverwriteAnswer (*overwrite)(void *context, const char *existingPath, NZFileStamp existing,
                                   const char *archivePath, NZFileStamp incoming);
    // One call per item that could not be processed. path may be NULL.
    void (*failure)(void *context, const char *path, const char *message);
} NZCallbacks;

typedef struct {
    const char *path;
    const char *method;
    const char *symlinkTarget;
    uint64_t size;
    uint64_t packedSize;
    double modified;
    uint32_t crc;
    uint32_t posixMode;
    bool isDirectory;
    bool isEncrypted;
    bool hasSize;
    bool hasPackedSize;
    bool hasModified;
    bool hasCRC;
} NZItem;

// Per-item metadata read through IInArchive::GetProperty without changing the
// legacy NZItem layout. Text fields are length-delimited UTF-8 and may contain
// NUL bytes; they are never treated as NUL-terminated strings. The pointers
// stay valid for the same archive until the next metadata call.
#define NZ_METADATA_MAX_TEXT_BYTES (1u << 20)

// Values of commentState in NZItemMetadata / NZArchiveMetadata.
//   ABSENT      the handler advertises the comment property but this item has
//               no comment value.
//   PRESENT     the handler returned a comment value (possibly empty or with
//               embedded NULs); comment/commentLen carry its UTF-8 bytes.
//   UNSUPPORTED the handler does not advertise the property, or the text
//               value exceeds NZ_METADATA_MAX_TEXT_BYTES. An unsupported
//               value is never reported as an empty comment.
#define NZ_METADATA_TEXT_ABSENT 0u
#define NZ_METADATA_TEXT_PRESENT 1u
#define NZ_METADATA_TEXT_UNSUPPORTED 2u
//   INVALID     the handler advertises the property but GetProperty failed,
//               returned an unexpected PROPVARIANT type, or returned
//               Unicode that cannot be represented as valid UTF-8.
#define NZ_METADATA_TEXT_INVALID 3u

typedef struct {
    uint32_t index;
    const char *path;
    uint32_t pathLen;
    // Raw kpidMTime FILETIME ticks (100 ns since 1601-01-01 UTC).
    uint64_t mtimeFiletime;
    bool hasMTime;
    // Raw kpidMTime PROPVARIANT precision fields as validated by the SDK's
    // CArcTime::Set_From_Prop: mtimePrec is wReserved1 (0 when unset/invalid)
    // and mtimeNs100 is wReserved2 (0..99 when mtimePrec is valid).
    uint32_t mtimePrec;
    uint32_t mtimeNs100;
    // Raw kpidTimeType (NFileTimeType enum) when the handler returns VT_UI4.
    uint32_t timeType;
    bool hasTimeType;
    uint32_t posixMode;
    bool hasPosixMode;
    const char *comment;
    uint32_t commentLen;
    uint32_t commentState;
} NZItemMetadata;

typedef struct {
    const char *comment;
    uint32_t commentLen;
    uint32_t commentState;
    // IOutArchive::GetFileTimeType on the read-only handler (raw
    // NFileTimeType enum), used by the SDK when an item has no precision.
    uint32_t fileTimeType;
    bool hasFileTimeType;
} NZArchiveMetadata;

typedef enum {
    NZItemKindFile = 0,
    NZItemKindDirectory = 1,
    NZItemKindSymlink = 2,
} NZItemKind;

// Approved output callbacks. Extraction streams item bytes through
// begin_item/write_item/end_item/abort_item. Creation streams one archive file
// item (index 0, kind NZItemKindFile) through the same callbacks and also
// requires seek_item/truncate_item because 7z uses a seekable IOutStream. The
// engine never resolves or opens an output path for either entry point; the
// caller (the worker) maps the archive index or archive path to its approved
// relative path and writes through its handle-relative staging layer. kind is
// one of NZItemKind; linkTarget is non-NULL only for symlinks. Each callback
// returns 0 on success; on failure it writes a NUL-terminated message into
// error and returns nonzero.
#define NZ_OUTPUT_CALLBACKS_VERSION 1u

typedef struct {
    // Size and version of this structure. The engine rejects a callbacks
    // struct whose layout it does not know before any output item starts.
    // structSize must be at least sizeof(NZOutputCallbacks); a future layout
    // bump must also bump the version.
    uint32_t structSize;
    uint32_t version;
    void *context;
    int (*begin_item)(void *context, uint32_t index, uint32_t kind,
                      const char *linkTarget, char *error, uint32_t errorSize);
    int (*write_item)(void *context, const uint8_t *data, uint64_t size,
                      char *error, uint32_t errorSize);
    int (*end_item)(void *context, uint32_t index, char *error, uint32_t errorSize);
    // Drops the partially written current item (file); idempotent.
    void (*abort_item)(void *context, uint32_t index);
    // Optional for extraction, required for archive creation (7z needs a
    // seekable output stream). origin is 0=SET, 1=CURRENT, 2=END; seek reports
    // the new absolute position. Return 0 on success and nonzero with a
    // message on failure.
    int (*seek_item)(void *context, int64_t offset, uint32_t origin,
                     uint64_t *newPosition, char *error, uint32_t errorSize);
    int (*truncate_item)(void *context, uint64_t size,
                         char *error, uint32_t errorSize);
} NZOutputCallbacks;

typedef struct {
    const char *format;
    const char *method;
    uint64_t physicalSize;
    uint64_t headersSize;
    uint64_t blockCount;
    uint32_t itemCount;
    bool isSolid;
} NZArchiveInfo;

// Capability snapshot reported by the compiled codec module. Names and flag
// bits come from the loaded Core module; the worker turns them into JSON.
// Query after nz_initialize. Pointers stay valid for the life of the process.
typedef enum {
    NZFormatFlagCanExtract = 1u << 0,
    NZFormatFlagCanUpdate = 1u << 1,
    NZFormatFlagIsHashHandler = 1u << 2,
    NZFormatFlagExternal = 1u << 3,
} NZFormatFlags;

typedef struct {
    const char *name;
    // Space-separated extensions; may be empty.
    const char *extensions;
    uint32_t flags;
} NZFormatInfo;

typedef enum {
    NZCodecFlagCanEncode = 1u << 0,
    NZCodecFlagCanDecode = 1u << 1,
    NZCodecFlagIsFilter = 1u << 2,
} NZCodecFlags;

typedef struct {
    const char *name;
    uint32_t numStreams;
    uint32_t flags;
} NZCodecInfo;

typedef struct {
    const char *name;
    uint32_t digestSize;
} NZHasherInfo;

typedef struct {
    const NZFormatInfo *formats;
    uint32_t formatCount;
    const NZCodecInfo *codecs;
    uint32_t codecCount;
    const NZHasherInfo *hashers;
    uint32_t hasherCount;
} NZCapabilities;

// fileCount and folderCount are the requested items that were processed
// without error.
typedef struct {
    NZStatus status;
    uint64_t fileCount;
    uint64_t folderCount;
    uint64_t failureCount;
} NZResult;

typedef enum {
    NZExtractDefault = 0,
    // Check the data without writing files.
    NZExtractTest = 1 << 0,
    // Drop directory names and write every file straight into the destination.
    NZExtractFlatten = 1 << 1,
    NZExtractOverwriteAll = 1 << 2,
    NZExtractSkipExisting = 1 << 3,
    NZExtractRenameIncoming = 1 << 4,
} NZExtractFlags;

// Loads the codec modules from moduleDirectory. Call once before anything
// else. On failure *message is a malloc'd description the caller frees.
NZStatus nz_initialize(const char *moduleDirectory, char **message);

// Returns NULL before a successful nz_initialize.
const NZCapabilities *nz_capabilities(void);

// Streaming hasher over the hashers reported by nz_capabilities(). The
// algorithm is a runtime hasher name (for example "CRC32" or "SHA256"); it is
// resolved against the loaded modules' IHashers, never a built-in list. The
// digest is raw IHasher output; text formatting follows NanaZip's HashHexToString.
typedef struct NZHasher NZHasher;

// On failure *hasher is NULL and *message is a malloc'd description the caller
// frees. Unknown algorithms return NZStatusUnsupported; no default is chosen.
NZStatus nz_hash_create(const char *algorithm, NZHasher **hasher, char **message);
// Updates the running hash. size may span several UInt32-sized chunks.
NZStatus nz_hash_update(NZHasher *hasher, const uint8_t *data, uint64_t size, char **message);
// Finalizes once. Sets *digestSize to the required size; if digestCapacity is
// too small the call fails with NZStatusFailed and *digestSize reports the need.
NZStatus nz_hash_final(NZHasher *hasher, uint8_t *digest, uint32_t digestCapacity,
                       uint32_t *digestSize, char **message);
// Releases a hasher. NULL is ignored. After final the hasher may be destroyed.
void nz_hash_destroy(NZHasher *hasher);

// On failure returns NULL, sets *status, and sets *message to a malloc'd
// description the caller frees.
NZArchive *nz_open(const char *path, const NZCallbacks *callbacks, NZStatus *status, char **message);
void nz_close(NZArchive *archive);

void nz_archive_info(NZArchive *archive, NZArchiveInfo *info);

// The strings in *item stay valid until the next call on the same archive.
bool nz_get_item(NZArchive *archive, uint32_t index, NZItem *item);

// Reads one item's raw metadata through GetProperty. Returns false for a NULL
// archive, an out-of-range index, or a path that cannot be read/converted as
// valid UTF-8 within NZ_METADATA_MAX_TEXT_BYTES. On failure *item is
// zero-initialized; callers must check the return value before reading it.
// Comment values that cannot be represented are reported with a non-present
// commentState instead of an empty comment.
bool nz_get_item_metadata(NZArchive *archive, uint32_t index, NZItemMetadata *item);

// Raw kpidAttrib of one item read through IInArchive::GetProperty without
// changing the legacy NZItem/NZItemMetadata layouts. The value is the
// handler's raw attribute word: this layer never interprets the 0x8000 Unix
// extension flag or the high 16 mode bits. Callers derive any POSIX or
// Windows meaning themselves.
typedef struct {
    uint32_t index;
    uint32_t attrib;
    bool hasAttrib;
} NZItemAttrib;

// Reads one item's raw kpidAttrib. Returns false for a NULL archive, a NULL
// item, an unreadable item count, an out-of-range index, a failed
// GetProperty, or a PROPVARIANT type other than VT_UI4/VT_EMPTY; on every
// false return *item is zero-initialized and the caller must treat the query
// as failed, never as an absent attribute. Returns true for a valid index:
// VT_UI4 sets hasAttrib=true with the raw value (0 is a present attribute);
// VT_EMPTY sets hasAttrib=false with attrib=0 (known absence).
bool nz_get_item_attrib(NZArchive *archive, uint32_t index, NZItemAttrib *item);

// Reads archive-level metadata (archive comment and IOutArchive file time
// type). Returns false only for a NULL archive. On failure *meta is
// zero-initialized; callers must check the return value before reading it.
// The comment pointer stays valid until the next metadata call on the same
// archive.
bool nz_get_archive_metadata(NZArchive *archive, NZArchiveMetadata *meta);

// indices NULL means every item. stripPrefix names leading path components to
// remove from each extracted path, or NULL.
NZResult nz_extract(NZArchive *archive, const uint32_t *indices, uint32_t count,
                    const char *destination, const char *stripPrefix, uint32_t flags,
                    const NZCallbacks *callbacks);

// Extracts exactly the given indices (indices NULL or count 0 does nothing)
// into the caller's output callbacks. flags must be 0 in this version.
NZResult nz_extract_to_output(NZArchive *archive, const uint32_t *indices, uint32_t count,
                              uint32_t flags, const NZCallbacks *callbacks,
                              const NZOutputCallbacks *output);

typedef struct {
    const char *name;
    const char *value;
} NZProperty;

typedef struct {
    // The engine's format name such as "7z", "zip" or "tar".
    const char *format;
    // The engine's own method properties, the pairs "-m<name>=<value>" passes
    // on the command line: {"0", "zstd"}, {"x", "5"}, {"he", "on"}.
    const NZProperty *properties;
    uint32_t propertyCount;
    // NULL writes an unencrypted archive.
    const char *password;
} NZCreateOptions;

// Writes a new archive holding the files and folders at inputs, each stored
// under its last path component. Fails when archivePath already exists.
// callbacks->progress and callbacks->failure are used; total is 0 while the
// inputs are still being scanned.
NZResult nz_create(const char *archivePath, const char *const *inputs, uint32_t inputCount,
                   const NZCreateOptions *options, const NZCallbacks *callbacks);

// Creates a new archive and streams its bytes through output callbacks. Only
// format, inputs, properties and password are used; no archive path is opened.
// The callbacks see one item: index 0, kind NZItemKindFile. archiveName is a
// display name only (used for messages).
NZResult nz_create_to_output(const char *archiveName, const char *format,
                             const char *const *inputs, uint32_t inputCount,
                             const NZCreateOptions *options, const NZCallbacks *callbacks,
                             const NZOutputCallbacks *output);

// Updating an existing archive writes a complete new archive through the output
// callbacks (one file item, index 0). The existing archive at sourcePath is
// opened read-only and is never modified. The request either adds/updates
// filesystem inputs with one of the four NanaZip update modes, or applies
// explicit delete/rename/comment operations to old archive item indices;
// inputs and explicit operations cannot be mixed in one call. Renames of a
// directory also rename its archived children, and deletes of a directory
// also delete its archived children. Comments are stored only by handlers that
// support item comments (ZIP); other handlers return NZStatusUnsupported. All
// structures below are additive to C ABI version 2.
typedef enum {
    NZUpdateModeAddAndReplace = 0,
    NZUpdateModeUpdateAndAdd = 1,
    NZUpdateModeFreshen = 2,
    NZUpdateModeSynchronize = 3,
} NZUpdateMode;

typedef struct {
    // Absolute filesystem path of the file or directory to read.
    const char *source;
    // Safe relative archive path; its last component must equal the source's
    // basename.
    const char *path;
} NZUpdateInput;

typedef struct {
    // Index in the old archive listing.
    uint32_t index;
    // Safe relative archive path the item is renamed to.
    const char *path;
} NZUpdateRename;

typedef struct {
    uint32_t index;
    const char *comment;
} NZUpdateComment;

typedef struct {
    // Absolute path of the existing archive, opened read-only.
    const char *sourcePath;
    // Engine format name ("7z", "zip", ...); must match the opened archive.
    const char *format;
    const NZUpdateInput *inputs;
    uint32_t inputCount;
    // NZUpdateMode; only used when inputs are present.
    uint32_t updateMode;
    const uint32_t *deleteIndices;
    uint32_t deleteCount;
    const NZUpdateRename *renames;
    uint32_t renameCount;
    const NZUpdateComment *comments;
    uint32_t commentCount;
    const NZProperty *properties;
    uint32_t propertyCount;
    // Password roles for this one call. sourcePassword decrypts the old
    // archive (NULL asks callbacks->password when needed). newPassword
    // encrypts the new archive; when NULL, an encrypted old archive keeps its
    // encryption using the source password and a plain old archive stays
    // plain. Missing or wrong old passwords make the call fail instead of
    // silently writing a plain archive. Both stay in memory for this call only.
    const char *sourcePassword;
    const char *newPassword;
} NZUpdateOptions;

// Updates the existing archive at sourcePath and streams the complete new
// archive bytes through output callbacks. No final destination path is opened;
// the caller owns the staged output. On failure or cancel output->abort_item is
// called and the source archive is never modified.
NZResult nz_update_to_output(const char *archiveName, const NZUpdateOptions *options,
                             const NZCallbacks *callbacks, const NZOutputCallbacks *output);

// Faithful whole-archive rebuild and in-archive copy for 7z/ZIP, plus raw old
// item payload decoding into approved staged outputs. All structures below are
// additive to C ABI version 2; the update entries above are unchanged.
//
// Rebuild decodes every needed old item payload into a numeric-index spool
// through the approved spool callbacks, then writes a complete new archive
// through the output callbacks (item index 0, regular file) using the old
// handler's IOutArchive and old item properties. The old archive is opened
// read-only and never modified. Item paths and the output item list are
// validated by the worker; the engine validates the old item count.
typedef enum {
    // Keep the old encryption state and password: encrypted old archives keep
    // their source password, plain old archives stay plain.
    NZRebuildPasswordKeep = 0,
    // Remove encryption: output is plain; an encrypted old archive still needs
    // its source password for decoding.
    NZRebuildPasswordNone = 1,
    // Encrypt the whole output archive with newPassword (non-empty). An
    // encrypted old archive also needs its source password for decoding.
    NZRebuildPasswordSet = 2,
} NZRebuildPasswordMode;

typedef struct {
    // Old archive item index whose payload and properties are reused. The
    // item's archive path is replaced by path. A directory keeps no payload;
    // copying a directory emits one item per copied directory/child.
    uint32_t sourceIndex;
    // Safe relative archive path in the new archive.
    const char *path;
} NZRebuildItem;

typedef struct {
    // Absolute path of the existing archive, opened read-only.
    const char *sourcePath;
    // Engine format name; must be "7z" or "zip" and match the opened archive.
    const char *format;
    // NZRebuildPasswordMode.
    uint32_t passwordMode;
    // Old-archive password for this call; NULL asks callbacks->password when
    // old data must be decoded.
    const char *sourcePassword;
    // New-archive password; required only when passwordMode is Set, otherwise
    // NULL. Stays in memory for this call only.
    const char *newPassword;
    // Output items in archive order (kept/renamed/copied old items).
    const NZRebuildItem *items;
    uint32_t itemCount;
    // Strict old item count check against the opened archive.
    uint32_t oldItemCount;
    // Engine method properties (-m equivalents). The rebuild adds only
    // conservative defaults (header encryption and solid preservation, plus
    // time/encryption fidelity choices owned by the worker/platform layer).
    const NZProperty *properties;
    uint32_t propertyCount;
} NZRebuildOptions;

#define NZ_REBUILD_CALLBACKS_VERSION 1u

// Spool callbacks used by rebuild. Spool entries are regular staged files
// named by old archive index (never by an untrusted old archive path and
// never OS links); spool_open/read/close let the update callback pull the
// decoded payload back during re-encoding. Each callback returns 0 on success;
// on failure it writes a NUL-terminated message into error and returns nonzero.
typedef struct {
    uint32_t structSize;
    uint32_t version;
    void *context;
    int (*spool_begin_item)(void *context, uint32_t index, uint32_t kind,
                            const char *linkTarget, char *error, uint32_t errorSize);
    int (*spool_write_item)(void *context, const uint8_t *data, uint64_t size,
                            char *error, uint32_t errorSize);
    int (*spool_end_item)(void *context, uint32_t index, char *error, uint32_t errorSize);
    void (*spool_abort_item)(void *context, uint32_t index);
    int (*spool_open)(void *context, uint32_t index, uint64_t *handle,
                      char *error, uint32_t errorSize);
    int (*spool_read)(void *context, uint64_t handle, uint8_t *buffer, uint32_t capacity,
                      uint32_t *readOut, char *error, uint32_t errorSize);
    void (*spool_close)(void *context, uint64_t handle);
} NZRebuildCallbacks;

// Rebuilds the archive at sourcePath into a complete new archive streamed
// through output callbacks. No final destination path is opened. On failure or
// cancel output->abort_item is called, any in-flight spool item is aborted, and
// the source archive is never modified.
NZResult nz_rebuild_to_output(const char *archiveName, const NZRebuildOptions *options,
                              const NZRebuildCallbacks *rebuild,
                              const NZCallbacks *callbacks, const NZOutputCallbacks *output);

typedef struct {
    const char *sourcePath;
    const char *format;
    const char *sourcePassword;
    const uint32_t *indices;
    uint32_t indexCount;
} NZRawDecodeOptions;

// Decodes selected old item payloads into approved output callbacks. Each
// output item index is the old archive index and its kind is a regular file;
// symbolic links in 7z/ZIP are thereby emitted as their regular payload bytes
// (the link target) without creating OS links. Directory indices are rejected.
// The archive is opened strictly read-only; the output remains staged.
NZResult nz_decode_raw_entries_to_output(const NZRawDecodeOptions *options,
                                         const NZCallbacks *callbacks,
                                         const NZOutputCallbacks *output);

// ---------------------------------------------------------------------------
// Codec benchmark (additive to C ABI version 2).
//
// Runs the pinned NanaZip/7-Zip benchmark dialog algorithm through the upstream
// Bench() entry point with an IBenchCallback (the non-total GUI path), using
// the real codecs loaded by nz_initialize, generated data (no user input), and
// the upstream CRC validation. Ratings use CBenchInfo::GetRating_LzmaEnc/Dec
// and MIPS rounding exactly as BenchmarkDialog does. Call nz_initialize first.

#define NZ_BENCH_ABI_VERSION 1u

typedef enum {
    NZBenchOK = 0,
    NZBenchCancelled,
    NZBenchInvalidArgument,
    NZBenchUnsupported,
    NZBenchOutOfMemory,
    NZBenchFailed,
} NZBenchStatus;

typedef enum {
    NZBenchPhaseWarmupEncode = 0,
    NZBenchPhaseWarmupDecode = 1,
    NZBenchPhaseEncode = 2,
    NZBenchPhaseDecode = 3,
} NZBenchPhase;

typedef struct {
    uint32_t structSize;
    uint32_t version;
    void *context;
    // Reports progress of the callback thread in uncompressed bytes. total is
    // 0 when the upstream callback does not expose a total for this phase.
    // Returns true to continue, false to cancel.
    bool (*progress)(void *context, uint32_t phase, uint32_t sample,
                     uint64_t done, uint64_t total);
    // Polled on progress points and between phases. Returns true to cancel.
    bool (*cancelled)(void *context);
} NZBenchCallbacks;

typedef struct {
    uint32_t structSize;
    uint32_t version;
    // NULL or empty selects the upstream benchmark default "LZMA".
    const char *method;
    // -1 omits x (method default); otherwise an explicit level.
    int32_t level;
    // 0 selects the method/level dictionary default; otherwise an explicit
    // dictionary size in bytes (power of two).
    uint64_t dictionaryBytes;
    // 0 selects the upstream automatic benchmark thread count; otherwise
    // 1..4096 benchmark encoder threads (passed as mt).
    uint32_t threads;
    // Target encode iterations (>=1). Maps to the upstream tic command budget;
    // actual encode and decode iteration counts are reported per sample.
    uint32_t iterations;
    // Warmup samples excluded from results. External performance reports need
    // warmup >= 1 and samples >= 3; samples = 1 is a functional unit probe.
    uint32_t warmupSamples;
    // Measured samples; each yields one encode and one decode sample.
    uint32_t samples;
    // 0 selects Auto = 80% of physical RAM (overflow safe); otherwise the
    // explicit cap. The estimate plus a 1 MiB margin must fit.
    uint64_t memoryCapBytes;
    // Extra 7z method properties. Names m, 0, x, d, mt, mts, af, freq, time,
    // timems, tic, file, ds, df, p and password are rejected (typed fields or
    // credentials); pass is a valid method property.
    const char *const *propertyNames;
    const char *const *propertyValues;
    uint32_t propertyCount;
    uint32_t flags; // must be 0
} NZBenchRequest;

typedef struct {
    uint32_t phase; // NZBenchPhaseEncode or NZBenchPhaseDecode
    uint32_t sample;
    uint64_t iterations; // upstream CBenchInfo.NumIterations
    uint64_t unpackBytes;
    uint64_t packedBytes;
    uint64_t wallTicks; // CBenchInfo.GlobalTime (raw clock ticks)
    uint64_t wallFreq;  // CBenchInfo.GlobalFreq
    uint64_t cpuTicks;  // CBenchInfo.UserTime (process user+system ticks)
    uint64_t cpuFreq;   // CBenchInfo.UserFreq
    uint64_t usage16;   // CBenchInfo.GetUsage() (65536 = 100%)
    uint64_t speedBytesPerSec; // CBenchInfo.GetUnpackSizeSpeed()
    uint64_t rating;    // SDK GUI LZMA-normalized reference rating (GetRating_LzmaEnc/Dec)
    uint64_t ratingPerUsage; // CBenchInfo.GetRatingPerUsage(rating)
    uint64_t mips;      // (rating + 500000) / 1000000; display unit, not hardware MIPS
    uint32_t valid;     // 0 when clock/iteration/size inputs are zero
    uint32_t cpuValid;  // 0 when cpuTicks or cpuFreq is zero
} NZBenchSample;

typedef struct {
    uint64_t dictionaryBytes;
    uint64_t inputBytes; // per thread: dictionaryBytes + 65536
    uint64_t packedBytes;
    uint64_t memoryEstimateBytes; // GetBenchMemoryUsage(...)
    uint64_t memoryCapBytes;      // effective cap used
    uint64_t ramBytes;            // 0 when unknown
    uint32_t threads;             // effective benchmark thread count
    uint32_t encoderThreads;      // derived from the final encode sample
    uint32_t warmupSamples;
    uint32_t samples;
    uint32_t verified; // 1 only when S_OK and every encode/decode final arrived
    uint32_t largePagesAvailable; // 0: this build does not define Z7_LARGE_PAGES
    uint64_t cpuFreqHz; // 0: CPU MHz is not measured here
    // Requested encode iteration target and the upstream tic/complex command
    // mapping actually sent. Per-sample iterations are the raw SDK values and
    // are not claimed to equal requestedIterations.
    uint32_t requestedIterations;
    uint32_t ticExponent;
    uint64_t complexInCommands;
    // 1 when the request supplied dictionaryBytes explicitly.
    uint32_t dictionaryExplicit;
} NZBenchInfo;

typedef struct {
    NZBenchStatus status;
    NZBenchInfo info;
    uint32_t sampleCount;
    char message[256];
} NZBenchResult;

// Runs one benchmark request against the loaded codecs. samples must hold at
// least 2*samples entries. Cancellation or failure reports no partial success
// (sampleCount stays 0). The input is generated internally with the upstream
// fixed per-thread salt; no user data is read.
NZBenchStatus nz_bench_run(const NZBenchRequest *request, const NZBenchCallbacks *callbacks,
                           NZBenchResult *result, NZBenchSample *samples,
                           uint32_t sampleCapacity);

// Upstream GetBenchMemoryUsage for the same threads/level/dictionary inputs.
uint64_t nz_bench_memory_estimate(uint32_t threads, int32_t level,
                                  uint64_t dictionaryBytes, uint32_t totalBench);

// True only when the build supports large pages and the platform exposes them;
// this build does not define Z7_LARGE_PAGES, so it reports false.
bool nz_bench_large_pages_available(void);

// Raw clock source used by the upstream benchmark implementation.
const char *nz_bench_clock_source(void);

// "lzma-normalized-reference": the upstream BenchmarkDialog rating formula is
// LZMA-normalized even for other methods; it is not hardware MIPS or a general
// instruction count.
const char *nz_bench_rating_model(void);

#ifdef __cplusplus
}
#endif

#endif
