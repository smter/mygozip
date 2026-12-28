/*
 * POSIX K7Base hash backend used by NanaZip.Codecs.
 *
 * Windows K7BaseHash uses BCrypt. Here MD2/MD4/MD5 follow the RFC 1319 /
 * RFC 1320 / RFC 1321 reference algorithms (real streaming implementations),
 * and SHA-1/SHA-256/SHA-384/SHA-512 use 7-Zip's public-domain C sources
 * compiled into the same module. HMAC keys are not used by NanaZip.Codecs;
 * passing a secret returns MO_RESULT_ERROR_NOT_IMPLEMENTED rather than
 * silently computing an unkeyed digest.
 */

#include "K7Base.h"

#include <cstddef>
#include <cstdint>
#include <cstdlib>
#include <cstring>
#include <new>

extern "C" {
#include "Sha1.h"
#include "Sha256.h"
#include "Sha512.h"
}

namespace
{
    typedef struct
    {
        std::uint32_t State[4];
        std::uint64_t Count;
        unsigned char Buffer[64];
    } Md4Context;

    typedef struct
    {
        std::uint32_t State[4];
        std::uint64_t Count;
        unsigned char Buffer[64];
    } Md5Context;

    typedef struct
    {
        unsigned char State[16];
        unsigned char Checksum[16];
        unsigned char Buffer[16];
        unsigned int Count;
    } Md2Context;

    static const unsigned char g_Md2Subst[256] = {
        41, 46, 67, 201, 162, 216, 124, 1, 61, 54, 84, 161, 236, 240, 6,
        19, 98, 167, 5, 243, 192, 199, 115, 140, 152, 147, 43, 217, 188,
        76, 130, 202, 30, 155, 87, 60, 253, 212, 224, 22, 103, 66, 111, 24,
        138, 23, 229, 18, 190, 78, 196, 214, 218, 158, 222, 73, 160, 251,
        245, 142, 187, 47, 238, 122, 169, 104, 121, 145, 21, 178, 7, 63,
        148, 194, 16, 137, 11, 34, 95, 33, 128, 127, 93, 154, 90, 144, 50,
        39, 53, 62, 204, 231, 191, 247, 151, 3, 255, 25, 48, 179, 72, 165,
        181, 209, 215, 94, 146, 42, 172, 86, 170, 198, 79, 184, 56, 210,
        150, 164, 125, 182, 118, 252, 107, 226, 156, 116, 4, 241, 69, 157,
        112, 89, 100, 113, 135, 32, 134, 91, 207, 101, 230, 45, 168, 2, 27,
        96, 37, 173, 174, 176, 185, 246, 28, 70, 97, 105, 52, 64, 126, 15,
        85, 71, 163, 35, 221, 81, 175, 58, 195, 92, 249, 206, 186, 197,
        234, 38, 44, 83, 13, 110, 133, 40, 132, 9, 211, 223, 205, 244, 65,
        129, 77, 82, 106, 220, 55, 200, 108, 193, 171, 250, 36, 225, 123,
        8, 12, 189, 177, 74, 120, 136, 149, 139, 227, 99, 232, 109, 233,
        203, 213, 254, 59, 0, 29, 57, 242, 239, 183, 14, 102, 88, 208, 228,
        166, 119, 114, 248, 235, 117, 75, 10, 49, 68, 80, 180, 143, 237,
        31, 26, 219, 153, 141, 51, 159, 17, 131, 20
    };

    inline std::uint32_t RotateLeft(std::uint32_t Value, unsigned Count)
    {
        return (Value << Count) | (Value >> (32 - Count));
    }

    inline std::uint32_t LoadLe32(const unsigned char* Data)
    {
        return static_cast<std::uint32_t>(Data[0])
            | (static_cast<std::uint32_t>(Data[1]) << 8)
            | (static_cast<std::uint32_t>(Data[2]) << 16)
            | (static_cast<std::uint32_t>(Data[3]) << 24);
    }

    inline void StoreLe32(unsigned char* Data, std::uint32_t Value)
    {
        Data[0] = static_cast<unsigned char>(Value);
        Data[1] = static_cast<unsigned char>(Value >> 8);
        Data[2] = static_cast<unsigned char>(Value >> 16);
        Data[3] = static_cast<unsigned char>(Value >> 24);
    }

    void Md2Transform(Md2Context& Context, const unsigned char* Block)
    {
        unsigned char X[48];
        for (unsigned int I = 0; I < 16; ++I)
        {
            X[I] = Context.State[I];
            X[I + 16] = Block[I];
            X[I + 32] = static_cast<unsigned char>(Context.State[I] ^ Block[I]);
        }
        unsigned int T = 0;
        for (unsigned int I = 0; I < 18; ++I)
        {
            for (unsigned int J = 0; J < 48; ++J)
            {
                T = X[J] = static_cast<unsigned char>(X[J] ^ g_Md2Subst[T]);
            }
            T = (T + I) & 0xFF;
        }
        for (unsigned int I = 0; I < 16; ++I)
        {
            Context.State[I] = X[I];
        }
        T = Context.Checksum[15];
        for (unsigned int I = 0; I < 16; ++I)
        {
            T = Context.Checksum[I] = static_cast<unsigned char>(
                Context.Checksum[I] ^ g_Md2Subst[Block[I] ^ T]);
        }
    }

    void Md2Init(Md2Context& Context)
    {
        std::memset(&Context, 0, sizeof(Context));
    }

    void Md2Update(Md2Context& Context, const unsigned char* Data, std::size_t Size)
    {
        unsigned int Index = Context.Count;
        Context.Count = (Index + static_cast<unsigned int>(Size)) & 0xF;
        std::size_t PartLength = 16 - Index;
        if (Size >= PartLength)
        {
            std::memcpy(Context.Buffer + Index, Data, PartLength);
            Md2Transform(Context, Context.Buffer);
            std::size_t I = PartLength;
            for (; I + 15 < Size; I += 16)
            {
                Md2Transform(Context, Data + I);
            }
            Index = 0;
            std::memcpy(Context.Buffer + Index, Data + I, Size - I);
        }
        else
        {
            std::memcpy(Context.Buffer + Index, Data, Size);
        }
    }

    void Md2Final(Md2Context& Context, unsigned char* Digest)
    {
        unsigned int Index = Context.Count;
        unsigned int PadLength = 16 - Index;
        unsigned char Padding[16];
        std::memset(Padding, static_cast<int>(PadLength), sizeof(Padding));
        Md2Update(Context, Padding, PadLength);
        Md2Update(Context, Context.Checksum, 16);
        std::memcpy(Digest, Context.State, 16);
    }

    void Md4Transform(Md4Context& Context, const unsigned char* Block)
    {
        std::uint32_t X[16];
        for (unsigned int I = 0; I < 16; ++I)
        {
            X[I] = LoadLe32(Block + I * 4);
        }
        std::uint32_t A = Context.State[0];
        std::uint32_t B = Context.State[1];
        std::uint32_t C = Context.State[2];
        std::uint32_t D = Context.State[3];
#define MD4_F(x, y, z) (((x) & (y)) | (~(x) & (z)))
#define MD4_G(x, y, z) (((x) & (y)) | ((x) & (z)) | ((y) & (z)))
#define MD4_H(x, y, z) ((x) ^ (y) ^ (z))
#define MD4_FF(a, b, c, d, k, s) \
        (a) = ::RotateLeft((a) + MD4_F((b), (c), (d)) + X[k], (s))
#define MD4_GG(a, b, c, d, k, s) \
        (a) = ::RotateLeft((a) + MD4_G((b), (c), (d)) + X[k] + 0x5A827999U, (s))
#define MD4_HH(a, b, c, d, k, s) \
        (a) = ::RotateLeft((a) + MD4_H((b), (c), (d)) + X[k] + 0x6ED9EBA1U, (s))
        MD4_FF(A, B, C, D, 0, 3); MD4_FF(D, A, B, C, 1, 7); MD4_FF(C, D, A, B, 2, 11); MD4_FF(B, C, D, A, 3, 19);
        MD4_FF(A, B, C, D, 4, 3); MD4_FF(D, A, B, C, 5, 7); MD4_FF(C, D, A, B, 6, 11); MD4_FF(B, C, D, A, 7, 19);
        MD4_FF(A, B, C, D, 8, 3); MD4_FF(D, A, B, C, 9, 7); MD4_FF(C, D, A, B, 10, 11); MD4_FF(B, C, D, A, 11, 19);
        MD4_FF(A, B, C, D, 12, 3); MD4_FF(D, A, B, C, 13, 7); MD4_FF(C, D, A, B, 14, 11); MD4_FF(B, C, D, A, 15, 19);
        MD4_GG(A, B, C, D, 0, 3); MD4_GG(D, A, B, C, 4, 5); MD4_GG(C, D, A, B, 8, 9); MD4_GG(B, C, D, A, 12, 13);
        MD4_GG(A, B, C, D, 1, 3); MD4_GG(D, A, B, C, 5, 5); MD4_GG(C, D, A, B, 9, 9); MD4_GG(B, C, D, A, 13, 13);
        MD4_GG(A, B, C, D, 2, 3); MD4_GG(D, A, B, C, 6, 5); MD4_GG(C, D, A, B, 10, 9); MD4_GG(B, C, D, A, 14, 13);
        MD4_GG(A, B, C, D, 3, 3); MD4_GG(D, A, B, C, 7, 5); MD4_GG(C, D, A, B, 11, 9); MD4_GG(B, C, D, A, 15, 13);
        MD4_HH(A, B, C, D, 0, 3); MD4_HH(D, A, B, C, 8, 9); MD4_HH(C, D, A, B, 4, 11); MD4_HH(B, C, D, A, 12, 15);
        MD4_HH(A, B, C, D, 2, 3); MD4_HH(D, A, B, C, 10, 9); MD4_HH(C, D, A, B, 6, 11); MD4_HH(B, C, D, A, 14, 15);
        MD4_HH(A, B, C, D, 1, 3); MD4_HH(D, A, B, C, 9, 9); MD4_HH(C, D, A, B, 5, 11); MD4_HH(B, C, D, A, 13, 15);
        MD4_HH(A, B, C, D, 3, 3); MD4_HH(D, A, B, C, 11, 9); MD4_HH(C, D, A, B, 7, 11); MD4_HH(B, C, D, A, 15, 15);
#undef MD4_FF
#undef MD4_GG
#undef MD4_HH
#undef MD4_F
#undef MD4_G
#undef MD4_H
        Context.State[0] += A;
        Context.State[1] += B;
        Context.State[2] += C;
        Context.State[3] += D;
    }

    void Md4Init(Md4Context& Context)
    {
        Context.State[0] = 0x67452301U;
        Context.State[1] = 0xEFCDAB89U;
        Context.State[2] = 0x98BADCFEU;
        Context.State[3] = 0x10325476U;
        Context.Count = 0;
    }

    void Md4Update(Md4Context& Context, const unsigned char* Data, std::size_t Size)
    {
        std::size_t Index = static_cast<std::size_t>(Context.Count & 63);
        Context.Count += Size;
        if (Index)
        {
            std::size_t Left = 64 - Index;
            if (Size < Left)
            {
                std::memcpy(Context.Buffer + Index, Data, Size);
                return;
            }
            std::memcpy(Context.Buffer + Index, Data, Left);
            Md4Transform(Context, Context.Buffer);
            Data += Left;
            Size -= Left;
        }
        while (Size >= 64)
        {
            Md4Transform(Context, Data);
            Data += 64;
            Size -= 64;
        }
        if (Size)
        {
            std::memcpy(Context.Buffer, Data, Size);
        }
    }

    void Md4Final(Md4Context& Context, unsigned char* Digest)
    {
        std::uint64_t Bits = Context.Count << 3;
        unsigned char Padding[72];
        std::memset(Padding, 0, sizeof(Padding));
        Padding[0] = 0x80;
        std::size_t PadBytes = (Context.Count % 64 < 56) ? (56 - Context.Count % 64) : (120 - Context.Count % 64);
        Md4Update(Context, Padding, PadBytes);
        unsigned char Length[8];
        for (unsigned int I = 0; I < 8; ++I)
        {
            Length[I] = static_cast<unsigned char>(Bits >> (I * 8));
        }
        Md4Update(Context, Length, 8);
        for (unsigned int I = 0; I < 4; ++I)
        {
            StoreLe32(Digest + I * 4, Context.State[I]);
        }
    }

    void Md5Transform(Md5Context& Context, const unsigned char* Block)
    {
        static const std::uint32_t K[64] = {
            0xd76aa478U, 0xe8c7b756U, 0x242070dbU, 0xc1bdceeeU,
            0xf57c0fafU, 0x4787c62aU, 0xa8304613U, 0xfd469501U,
            0x698098d8U, 0x8b44f7afU, 0xffff5bb1U, 0x895cd7beU,
            0x6b901122U, 0xfd987193U, 0xa679438eU, 0x49b40821U,
            0xf61e2562U, 0xc040b340U, 0x265e5a51U, 0xe9b6c7aaU,
            0xd62f105dU, 0x02441453U, 0xd8a1e681U, 0xe7d3fbc8U,
            0x21e1cde6U, 0xc33707d6U, 0xf4d50d87U, 0x455a14edU,
            0xa9e3e905U, 0xfcefa3f8U, 0x676f02d9U, 0x8d2a4c8aU,
            0xfffa3942U, 0x8771f681U, 0x6d9d6122U, 0xfde5380cU,
            0xa4beea44U, 0x4bdecfa9U, 0xf6bb4b60U, 0xbebfbc70U,
            0x289b7ec6U, 0xeaa127faU, 0xd4ef3085U, 0x04881d05U,
            0xd9d4d039U, 0xe6db99e5U, 0x1fa27cf8U, 0xc4ac5665U,
            0xf4292244U, 0x432aff97U, 0xab9423a7U, 0xfc93a039U,
            0x655b59c3U, 0x8f0ccc92U, 0xffeff47dU, 0x85845dd1U,
            0x6fa87e4fU, 0xfe2ce6e0U, 0xa3014314U, 0x4e0811a1U,
            0xf7537e82U, 0xbd3af235U, 0x2ad7d2bbU, 0xeb86d391U
        };
        static const unsigned int S[64] = {
            7, 12, 17, 22, 7, 12, 17, 22, 7, 12, 17, 22, 7, 12, 17, 22,
            5, 9, 14, 20, 5, 9, 14, 20, 5, 9, 14, 20, 5, 9, 14, 20,
            4, 11, 16, 23, 4, 11, 16, 23, 4, 11, 16, 23, 4, 11, 16, 23,
            6, 10, 15, 21, 6, 10, 15, 21, 6, 10, 15, 21, 6, 10, 15, 21
        };
        std::uint32_t M[16];
        for (unsigned int I = 0; I < 16; ++I)
        {
            M[I] = LoadLe32(Block + I * 4);
        }
        std::uint32_t A = Context.State[0];
        std::uint32_t B = Context.State[1];
        std::uint32_t C = Context.State[2];
        std::uint32_t D = Context.State[3];
        for (unsigned int I = 0; I < 64; ++I)
        {
            std::uint32_t F;
            unsigned int G;
            if (I < 16)
            {
                F = (B & C) | (~B & D);
                G = I;
            }
            else if (I < 32)
            {
                F = (D & B) | (~D & C);
                G = (5 * I + 1) & 15;
            }
            else if (I < 48)
            {
                F = B ^ C ^ D;
                G = (3 * I + 5) & 15;
            }
            else
            {
                F = C ^ (B | ~D);
                G = (7 * I) & 15;
            }
            F = F + A + K[I] + M[G];
            A = D;
            D = C;
            C = B;
            B = B + ::RotateLeft(F, S[I]);
        }
        Context.State[0] += A;
        Context.State[1] += B;
        Context.State[2] += C;
        Context.State[3] += D;
    }

    void Md5Init(Md5Context& Context)
    {
        Context.State[0] = 0x67452301U;
        Context.State[1] = 0xEFCDAB89U;
        Context.State[2] = 0x98BADCFEU;
        Context.State[3] = 0x10325476U;
        Context.Count = 0;
    }

    void Md5Update(Md5Context& Context, const unsigned char* Data, std::size_t Size)
    {
        std::size_t Index = static_cast<std::size_t>(Context.Count & 63);
        Context.Count += Size;
        if (Index)
        {
            std::size_t Left = 64 - Index;
            if (Size < Left)
            {
                std::memcpy(Context.Buffer + Index, Data, Size);
                return;
            }
            std::memcpy(Context.Buffer + Index, Data, Left);
            Md5Transform(Context, Context.Buffer);
            Data += Left;
            Size -= Left;
        }
        while (Size >= 64)
        {
            Md5Transform(Context, Data);
            Data += 64;
            Size -= 64;
        }
        if (Size)
        {
            std::memcpy(Context.Buffer, Data, Size);
        }
    }

    void Md5Final(Md5Context& Context, unsigned char* Digest)
    {
        std::uint64_t Bits = Context.Count << 3;
        unsigned char Padding[72];
        std::memset(Padding, 0, sizeof(Padding));
        Padding[0] = 0x80;
        std::size_t PadBytes = (Context.Count % 64 < 56) ? (56 - Context.Count % 64) : (120 - Context.Count % 64);
        Md5Update(Context, Padding, PadBytes);
        unsigned char Length[8];
        for (unsigned int I = 0; I < 8; ++I)
        {
            Length[I] = static_cast<unsigned char>(Bits >> (I * 8));
        }
        Md5Update(Context, Length, 8);
        for (unsigned int I = 0; I < 4; ++I)
        {
            StoreLe32(Digest + I * 4, Context.State[I]);
        }
    }
}

struct K7BaseHashContext
{
    std::uint32_t Algorithm;
    std::uint32_t DigestSize;
    bool Finalized;
    unsigned char FinalDigest[64];
    union
    {
        Md2Context Md2;
        Md4Context Md4;
        Md5Context Md5;
        CSha1 Sha1;
        CSha256 Sha256;
        CSha512 Sha512;
    } State;
};

namespace
{
    std::uint32_t GetDigestSize(std::uint32_t Algorithm)
    {
        switch (Algorithm)
        {
        case K7_BASE_HASH_ALGORITHM_MD2:
        case K7_BASE_HASH_ALGORITHM_MD4:
        case K7_BASE_HASH_ALGORITHM_MD5:
            return 16;
        case K7_BASE_HASH_ALGORITHM_SHA1:
            return 20;
        case K7_BASE_HASH_ALGORITHM_SHA256:
            return 32;
        case K7_BASE_HASH_ALGORITHM_SHA384:
            return 48;
        case K7_BASE_HASH_ALGORITHM_SHA512:
            return 64;
        default:
            return 0;
        }
    }

    K7BaseHashContext* FromHandle(K7_BASE_HASH_HANDLE Handle)
    {
        return reinterpret_cast<K7BaseHashContext*>(Handle);
    }
}

EXTERN_C MO_RESULT MOAPI K7BaseHashCreate(
    _Inout_ PK7_BASE_HASH_HANDLE HashHandle,
    _In_ K7_BASE_HASH_ALGORITHM_TYPE Algorithm,
    _In_opt_ MO_POINTER SecretBuffer,
    _In_ MO_UINT32 SecretSize)
{
    if (!HashHandle || Algorithm < K7_BASE_HASH_ALGORITHM_MD2 || Algorithm >= K7_BASE_HASH_ALGORITHM_MAXIMUM)
    {
        return MO_RESULT_ERROR_INVALID_PARAMETER;
    }
    *HashHandle = nullptr;
    if (SecretBuffer || SecretSize)
    {
        // No NanaZip.Codecs caller requests HMAC; refuse rather than produce
        // an unkeyed digest for a keyed request.
        return MO_RESULT_ERROR_NOT_IMPLEMENTED;
    }
    K7BaseHashContext* Context = new (std::nothrow) K7BaseHashContext();
    if (!Context)
    {
        return MO_RESULT_ERROR_OUT_OF_MEMORY;
    }
    Context->Algorithm = static_cast<std::uint32_t>(Algorithm);
    Context->DigestSize = ::GetDigestSize(Context->Algorithm);
    Context->Finalized = false;
    std::memset(Context->FinalDigest, 0, sizeof(Context->FinalDigest));
    switch (Algorithm)
    {
    case K7_BASE_HASH_ALGORITHM_MD2:
        ::Md2Init(Context->State.Md2);
        break;
    case K7_BASE_HASH_ALGORITHM_MD4:
        ::Md4Init(Context->State.Md4);
        break;
    case K7_BASE_HASH_ALGORITHM_MD5:
        ::Md5Init(Context->State.Md5);
        break;
    case K7_BASE_HASH_ALGORITHM_SHA1:
        ::Sha1_Init(&Context->State.Sha1);
        break;
    case K7_BASE_HASH_ALGORITHM_SHA256:
        ::Sha256_Init(&Context->State.Sha256);
        break;
    case K7_BASE_HASH_ALGORITHM_SHA384:
        ::Sha512_Init(&Context->State.Sha512, SHA512_384_DIGEST_SIZE);
        break;
    case K7_BASE_HASH_ALGORITHM_SHA512:
        ::Sha512_Init(&Context->State.Sha512, SHA512_DIGEST_SIZE);
        break;
    default:
        delete Context;
        return MO_RESULT_ERROR_INVALID_PARAMETER;
    }
    *HashHandle = reinterpret_cast<K7_BASE_HASH_HANDLE>(Context);
    return MO_RESULT_SUCCESS_OK;
}

EXTERN_C MO_RESULT MOAPI K7BaseHashDestroy(
    _Inout_opt_ K7_BASE_HASH_HANDLE HashHandle)
{
    delete ::FromHandle(HashHandle);
    return MO_RESULT_SUCCESS_OK;
}

EXTERN_C MO_RESULT MOAPI K7BaseHashUpdate(
    _Inout_ K7_BASE_HASH_HANDLE HashHandle,
    _In_ MO_POINTER InputBuffer,
    _In_ MO_UINT32 InputSize)
{
    K7BaseHashContext* Context = ::FromHandle(HashHandle);
    if (!Context)
    {
        return MO_RESULT_ERROR_INVALID_HANDLE;
    }
    if (Context->Finalized)
    {
        return MO_RESULT_ERROR_ILLEGAL_STATE_CHANGE;
    }
    if (!InputBuffer && InputSize)
    {
        return MO_RESULT_ERROR_INVALID_PARAMETER;
    }
    const unsigned char* Data = static_cast<const unsigned char*>(InputBuffer);
    switch (Context->Algorithm)
    {
    case K7_BASE_HASH_ALGORITHM_MD2:
        ::Md2Update(Context->State.Md2, Data, InputSize);
        break;
    case K7_BASE_HASH_ALGORITHM_MD4:
        ::Md4Update(Context->State.Md4, Data, InputSize);
        break;
    case K7_BASE_HASH_ALGORITHM_MD5:
        ::Md5Update(Context->State.Md5, Data, InputSize);
        break;
    case K7_BASE_HASH_ALGORITHM_SHA1:
        ::Sha1_Update(&Context->State.Sha1, Data, InputSize);
        break;
    case K7_BASE_HASH_ALGORITHM_SHA256:
        ::Sha256_Update(&Context->State.Sha256, Data, InputSize);
        break;
    case K7_BASE_HASH_ALGORITHM_SHA384:
        ::Sha512_Update(&Context->State.Sha512, Data, InputSize);
        break;
    case K7_BASE_HASH_ALGORITHM_SHA512:
        ::Sha512_Update(&Context->State.Sha512, Data, InputSize);
        break;
    default:
        return MO_RESULT_ERROR_INVALID_PARAMETER;
    }
    return MO_RESULT_SUCCESS_OK;
}

EXTERN_C MO_RESULT MOAPI K7BaseHashFinal(
    _Inout_ K7_BASE_HASH_HANDLE HashHandle,
    _Out_ MO_POINTER OutputBuffer,
    _In_ MO_UINT32 OutputSize)
{
    K7BaseHashContext* Context = ::FromHandle(HashHandle);
    if (!Context || !OutputBuffer)
    {
        return MO_RESULT_ERROR_INVALID_PARAMETER;
    }
    if (OutputSize < Context->DigestSize)
    {
        return MO_RESULT_ERROR_INVALID_PARAMETER;
    }
    if (!Context->Finalized)
    {
        switch (Context->Algorithm)
        {
        case K7_BASE_HASH_ALGORITHM_MD2:
            ::Md2Final(Context->State.Md2, Context->FinalDigest);
            break;
        case K7_BASE_HASH_ALGORITHM_MD4:
            ::Md4Final(Context->State.Md4, Context->FinalDigest);
            break;
        case K7_BASE_HASH_ALGORITHM_MD5:
            ::Md5Final(Context->State.Md5, Context->FinalDigest);
            break;
        case K7_BASE_HASH_ALGORITHM_SHA1:
            ::Sha1_Final(&Context->State.Sha1, Context->FinalDigest);
            break;
        case K7_BASE_HASH_ALGORITHM_SHA256:
            ::Sha256_Final(&Context->State.Sha256, Context->FinalDigest);
            break;
        case K7_BASE_HASH_ALGORITHM_SHA384:
            ::Sha512_Final(&Context->State.Sha512, Context->FinalDigest, SHA512_384_DIGEST_SIZE);
            break;
        case K7_BASE_HASH_ALGORITHM_SHA512:
            ::Sha512_Final(&Context->State.Sha512, Context->FinalDigest, SHA512_DIGEST_SIZE);
            break;
        default:
            return MO_RESULT_ERROR_INVALID_PARAMETER;
        }
        Context->Finalized = true;
    }
    std::memcpy(OutputBuffer, Context->FinalDigest, Context->DigestSize);
    return MO_RESULT_SUCCESS_OK;
}

EXTERN_C MO_RESULT MOAPI K7BaseHashGetSize(
    _In_ K7_BASE_HASH_HANDLE HashHandle,
    _Out_ PMO_UINT32 HashSize)
{
    K7BaseHashContext* Context = ::FromHandle(HashHandle);
    if (!Context || !HashSize)
    {
        return MO_RESULT_ERROR_INVALID_PARAMETER;
    }
    *HashSize = Context->DigestSize;
    return MO_RESULT_SUCCESS_OK;
}

EXTERN_C MO_RESULT MOAPI K7BaseHashDuplicate(
    _In_ K7_BASE_HASH_HANDLE SourceHashHandle,
    _Out_ PK7_BASE_HASH_HANDLE DestinationHashHandle)
{
    K7BaseHashContext* Source = ::FromHandle(SourceHashHandle);
    if (!Source || !DestinationHashHandle)
    {
        return MO_RESULT_ERROR_INVALID_PARAMETER;
    }
    *DestinationHashHandle = nullptr;
    K7BaseHashContext* Copy = new (std::nothrow) K7BaseHashContext(*Source);
    if (!Copy)
    {
        return MO_RESULT_ERROR_OUT_OF_MEMORY;
    }
    *DestinationHashHandle = reinterpret_cast<K7_BASE_HASH_HANDLE>(Copy);
    return MO_RESULT_SUCCESS_OK;
}
