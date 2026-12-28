/*
 * Independent RHash 1.4.7 oracle for the hash algorithms NanaZip.Codecs wraps
 * from RHash. Built against a separately downloaded RHash source tarball
 * (not the copy vendored in NanaZip) and linked with its static librhash.a.
 * Tiger2 and EDON-R 224/384 use the library's internal entry points, which
 * the rhash CLI does not expose. Outputs lowercase hex.
 */

#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include "rhash.h"
#include "tiger.h"
#include "edonr.h"

static const char* g_Algo;
static int g_Chunk;

static void print_hex(const unsigned char* data, size_t size)
{
    static const char* digits = "0123456789abcdef";
    for (size_t i = 0; i < size; ++i)
    {
        putchar(digits[data[i] >> 4]);
        putchar(digits[data[i] & 0x0f]);
    }
    putchar('\n');
}

static int is_internal(const char* algo)
{
    return strcmp(algo, "tiger") == 0 || strcmp(algo, "tiger2") == 0 ||
        strncmp(algo, "edonr", 5) == 0;
}

static int run_internal(const char* algo, const unsigned char* data, size_t size)
{
    unsigned char digest[64] = {0};
    size_t digest_size = 0;
    size_t offset = 0;
    if (strcmp(algo, "tiger") == 0 || strcmp(algo, "tiger2") == 0)
    {
        tiger_ctx ctx;
        if (strcmp(algo, "tiger") == 0) rhash_tiger_init(&ctx);
        else rhash_tiger2_init(&ctx);
        while (offset < size)
        {
            size_t n = g_Chunk > 0 && (size_t)g_Chunk < size - offset ? (size_t)g_Chunk : size - offset;
            rhash_tiger_update(&ctx, data + offset, n);
            offset += n;
        }
        rhash_tiger_final(&ctx, digest);
        digest_size = tiger_hash_length;
    }
    else
    {
        edonr_ctx ctx;
        int is512 = strcmp(algo, "edonr384") == 0 || strcmp(algo, "edonr512") == 0;
        if (strcmp(algo, "edonr224") == 0) rhash_edonr224_init(&ctx);
        else if (strcmp(algo, "edonr256") == 0) rhash_edonr256_init(&ctx);
        else if (strcmp(algo, "edonr384") == 0) rhash_edonr384_init(&ctx);
        else rhash_edonr512_init(&ctx);
        while (offset < size)
        {
            size_t n = g_Chunk > 0 && (size_t)g_Chunk < size - offset ? (size_t)g_Chunk : size - offset;
            if (is512) rhash_edonr512_update(&ctx, data + offset, n);
            else rhash_edonr256_update(&ctx, data + offset, n);
            offset += n;
        }
        if (strcmp(algo, "edonr224") == 0) { rhash_edonr256_final(&ctx, digest); digest_size = edonr224_hash_size; }
        else if (strcmp(algo, "edonr256") == 0) { rhash_edonr256_final(&ctx, digest); digest_size = edonr256_hash_size; }
        else if (strcmp(algo, "edonr384") == 0) { rhash_edonr512_final(&ctx, digest); digest_size = edonr384_hash_size; }
        else { rhash_edonr512_final(&ctx, digest); digest_size = edonr512_hash_size; }
    }
    print_hex(digest, digest_size);
    return 0;
}

int main(int argc, char** argv)
{
    if (argc < 3)
    {
        fprintf(stderr, "usage: rhash_oracle <algo> <file> [chunk]\n");
        return 2;
    }
    g_Algo = argv[1];
    g_Chunk = argc > 3 ? atoi(argv[3]) : 0;
    FILE* file = fopen(argv[2], "rb");
    if (!file)
    {
        perror(argv[2]);
        return 1;
    }
    fseek(file, 0, SEEK_END);
    long length = ftell(file);
    fseek(file, 0, SEEK_SET);
    if (length < 0)
    {
        fclose(file);
        return 1;
    }
    unsigned char* data = (unsigned char*)malloc((size_t)length + 1);
    if (!data)
    {
        fclose(file);
        return 1;
    }
    if (length > 0 && fread(data, 1, (size_t)length, file) != (size_t)length)
    {
        fclose(file);
        free(data);
        return 1;
    }
    fclose(file);

    int result = 1;
    if (is_internal(g_Algo))
    {
        result = run_internal(g_Algo, data, (size_t)length);
    }
    else
    {
        struct
        {
            const char* name;
            unsigned id;
        } table[] = {
            {"md4", RHASH_MD4}, {"md5", RHASH_MD5}, {"sha1", RHASH_SHA1},
            {"sha224", RHASH_SHA224}, {"sha256", RHASH_SHA256},
            {"sha384", RHASH_SHA384}, {"sha512", RHASH_SHA512},
            {"tth", RHASH_TTH}, {"aich", RHASH_AICH}, {"ed2k", RHASH_ED2K},
            {"whirlpool", RHASH_WHIRLPOOL}, {"ripemd160", RHASH_RIPEMD160},
            {"gost94", RHASH_GOST94}, {"gost94cryptopro", RHASH_GOST94_CRYPTOPRO},
            {"gost12-256", RHASH_GOST12_256}, {"gost12-512", RHASH_GOST12_512},
            {"has160", RHASH_HAS160}, {"snefru128", RHASH_SNEFRU128},
            {"snefru256", RHASH_SNEFRU256}, {"blake2b", RHASH_BLAKE2B},
            {"blake3", RHASH_BLAKE3},
        };
        unsigned id = 0;
        for (size_t i = 0; i < sizeof(table) / sizeof(table[0]); ++i)
        {
            if (strcmp(table[i].name, g_Algo) == 0)
            {
                id = table[i].id;
            }
        }
        if (!id)
        {
            fprintf(stderr, "unknown algo: %s\n", g_Algo);
            free(data);
            return 2;
        }
        rhash context = rhash_init(id);
        if (!context)
        {
            free(data);
            return 1;
        }
        size_t offset = 0;
        while (offset < (size_t)length)
        {
            size_t n = g_Chunk > 0 && (size_t)g_Chunk < (size_t)length - offset ? (size_t)g_Chunk : (size_t)length - offset;
            rhash_update(context, data + offset, n);
            offset += n;
        }
        unsigned char digest[128] = {0};
        if (rhash_final(context, digest) == 0)
        {
            size_t size = rhash_get_digest_size(id);
            print_hex(digest, size);
            result = 0;
        }
        rhash_free(context);
    }
    free(data);
    return result;
}
