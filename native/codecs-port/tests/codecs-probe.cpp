/*
 * Test-only probe for the portable NanaZip.Codecs module. It dlopens the
 * built .so and drives the real exported GetHashers/CreateHasher (and
 * GetNumberOfFormats/GetHandlerProperty2) interface, so hasher results are
 * measured through the same COM entry points the engine uses.
 */

#include <Windows.h>

#include <cstdio>
#include <cstdlib>
#include <cstring>
#include <dlfcn.h>
#include <string>
#include <vector>

namespace
{
    typedef HRESULT (*FnGetHashers)(IHashers**);
    typedef HRESULT (*FnGetNumberOfFormats)(UINT32*);
    typedef HRESULT (*FnGetHandlerProperty2)(UINT32, PROPID, LPPROPVARIANT);

    struct Module
    {
        void* Handle = nullptr;
        FnGetHashers GetHashers = nullptr;
        FnGetNumberOfFormats GetNumberOfFormats = nullptr;
        FnGetHandlerProperty2 GetHandlerProperty2 = nullptr;
        HRESULT (*PropVariantClear)(PROPVARIANT*) = nullptr;
        void (*SysFreeString)(BSTR) = nullptr;
    };

    bool LoadModule(const char* Path, Module& Out)
    {
        Out.Handle = ::dlopen(Path, RTLD_NOW | RTLD_LOCAL);
        if (!Out.Handle)
        {
            std::fprintf(stderr, "dlopen failed: %s\n", ::dlerror());
            return false;
        }
        Out.GetHashers = reinterpret_cast<FnGetHashers>(::dlsym(Out.Handle, "GetHashers"));
        Out.GetNumberOfFormats = reinterpret_cast<FnGetNumberOfFormats>(::dlsym(Out.Handle, "GetNumberOfFormats"));
        Out.GetHandlerProperty2 = reinterpret_cast<FnGetHandlerProperty2>(::dlsym(Out.Handle, "GetHandlerProperty2"));
        Out.PropVariantClear = reinterpret_cast<HRESULT (*)(PROPVARIANT*)>(::dlsym(Out.Handle, "PropVariantClear"));
        Out.SysFreeString = reinterpret_cast<void (*)(BSTR)>(::dlsym(Out.Handle, "SysFreeString"));
        if (!Out.GetHashers || !Out.GetNumberOfFormats || !Out.GetHandlerProperty2)
        {
            std::fprintf(stderr, "module is missing required exports\n");
            return false;
        }
        return true;
    }

    void ClearVariant(Module& M, PROPVARIANT& V)
    {
        if (M.PropVariantClear)
        {
            M.PropVariantClear(&V);
        }
        else
        {
            V.vt = VT_EMPTY;
        }
    }

    std::string JsonEscape(const std::string& In)
    {
        std::string Out;
        for (char C : In)
        {
            if (C == '"' || C == '\\')
            {
                Out.push_back('\\');
                Out.push_back(C);
            }
            else if (C == '\n')
            {
                Out += "\\n";
            }
            else
            {
                Out.push_back(C);
            }
        }
        return Out;
    }

    std::string WideToUtf8(const wchar_t* Text)
    {
        std::string Out;
        if (!Text)
        {
            return Out;
        }
        for (const wchar_t* P = Text; *P; ++P)
        {
            std::uint32_t C = static_cast<std::uint32_t>(*P);
            if (C < 0x80)
            {
                Out.push_back(static_cast<char>(C));
            }
            else if (C < 0x800)
            {
                Out.push_back(static_cast<char>(0xC0 | (C >> 6)));
                Out.push_back(static_cast<char>(0x80 | (C & 0x3F)));
            }
            else if (C < 0x10000)
            {
                Out.push_back(static_cast<char>(0xE0 | (C >> 12)));
                Out.push_back(static_cast<char>(0x80 | ((C >> 6) & 0x3F)));
                Out.push_back(static_cast<char>(0x80 | (C & 0x3F)));
            }
            else
            {
                Out.push_back(static_cast<char>(0xF0 | (C >> 18)));
                Out.push_back(static_cast<char>(0x80 | ((C >> 12) & 0x3F)));
                Out.push_back(static_cast<char>(0x80 | ((C >> 6) & 0x3F)));
                Out.push_back(static_cast<char>(0x80 | (C & 0x3F)));
            }
        }
        return Out;
    }

    std::string Hex(const unsigned char* Data, std::size_t Size)
    {
        static const char* Digits = "0123456789abcdef";
        std::string Out;
        Out.reserve(Size * 2);
        for (std::size_t I = 0; I < Size; ++I)
        {
            Out.push_back(Digits[Data[I] >> 4]);
            Out.push_back(Digits[Data[I] & 0x0F]);
        }
        return Out;
    }

    bool ReadFile(const char* Path, std::vector<unsigned char>& Data)
    {
        std::FILE* File = std::fopen(Path, "rb");
        if (!File)
        {
            std::fprintf(stderr, "cannot read %s\n", Path);
            return false;
        }
        std::fseek(File, 0, SEEK_END);
        long Size = std::ftell(File);
        std::fseek(File, 0, SEEK_SET);
        if (Size < 0)
        {
            std::fclose(File);
            return false;
        }
        Data.resize(static_cast<std::size_t>(Size));
        if (Size > 0 && std::fread(Data.data(), 1, Data.size(), File) != Data.size())
        {
            std::fclose(File);
            return false;
        }
        std::fclose(File);
        return true;
    }

    int ModeCaps(Module& M)
    {
        IHashers* Hashers = nullptr;
        if (M.GetHashers(&Hashers) != S_OK || !Hashers)
        {
            return 1;
        }
        std::printf("{\"hashers\":[");
        UINT32 Count = Hashers->GetNumHashers();
        for (UINT32 I = 0; I < Count; ++I)
        {
            PROPVARIANT Name = {};
            PROPVARIANT Size = {};
            Hashers->GetHasherProp(I, SevenZipHasherName, &Name);
            Hashers->GetHasherProp(I, SevenZipHasherDigestSize, &Size);
            std::string N = Name.vt == VT_BSTR ? WideToUtf8(Name.bstrVal) : std::string();
            std::printf("%s{\"name\":\"%s\",\"digestSize\":%u}", I ? "," : "", JsonEscape(N).c_str(), Size.ulVal);
            ClearVariant(M, Name);
            ClearVariant(M, Size);
        }
        Hashers->Release();
        std::printf("],\"formats\":[");
        UINT32 Formats = 0;
        M.GetNumberOfFormats(&Formats);
        for (UINT32 I = 0; I < Formats; ++I)
        {
            PROPVARIANT Name = {};
            PROPVARIANT Ext = {};
            PROPVARIANT Update = {};
            M.GetHandlerProperty2(I, SevenZipHandlerName, &Name);
            M.GetHandlerProperty2(I, SevenZipHandlerExtension, &Ext);
            M.GetHandlerProperty2(I, SevenZipHandlerUpdate, &Update);
            std::string N = Name.vt == VT_BSTR ? WideToUtf8(Name.bstrVal) : std::string();
            std::string E = Ext.vt == VT_BSTR ? WideToUtf8(Ext.bstrVal) : std::string();
            std::printf("%s{\"name\":\"%s\",\"extensions\":\"%s\",\"update\":%s}", I ? "," : "", JsonEscape(N).c_str(), JsonEscape(E).c_str(), Update.vt == VT_BOOL && Update.boolVal ? "true" : "false");
            ClearVariant(M, Name);
            ClearVariant(M, Ext);
            ClearVariant(M, Update);
        }
        std::printf("]}\n");
        return 0;
    }

    int ModeHash(Module& M, const std::vector<std::string>& Names, const char* InputPath, std::size_t Chunk)
    {
        std::vector<unsigned char> Data;
        if (!ReadFile(InputPath, Data))
        {
            return 1;
        }
        IHashers* Hashers = nullptr;
        if (M.GetHashers(&Hashers) != S_OK || !Hashers)
        {
            return 1;
        }
        std::printf("[");
        bool First = true;
        UINT32 Count = Hashers->GetNumHashers();
        for (UINT32 I = 0; I < Count; ++I)
        {
            PROPVARIANT NameV = {};
            Hashers->GetHasherProp(I, SevenZipHasherName, &NameV);
            std::string Name = NameV.vt == VT_BSTR ? WideToUtf8(NameV.bstrVal) : std::string();
            ClearVariant(M, NameV);
            bool Wanted = Names.empty();
            for (const std::string& WantedName : Names)
            {
                if (WantedName == Name)
                {
                    Wanted = true;
                }
            }
            if (!Wanted)
            {
                continue;
            }
            IHasher* Hasher = nullptr;
            if (Hashers->CreateHasher(I, &Hasher) != S_OK || !Hasher)
            {
                std::fprintf(stderr, "CreateHasher(%s) failed\n", Name.c_str());
                continue;
            }
            Hasher->Init();
            std::size_t Offset = 0;
            if (Data.empty())
            {
                // No Update call for the empty message.
            }
            else if (Chunk == 0 || Chunk >= Data.size())
            {
                Hasher->Update(Data.data(), static_cast<UINT32>(Data.size()));
            }
            else
            {
                while (Offset < Data.size())
                {
                    std::size_t Size = Data.size() - Offset;
                    if (Size > Chunk)
                    {
                        Size = Chunk;
                    }
                    Hasher->Update(Data.data() + Offset, static_cast<UINT32>(Size));
                    Offset += Size;
                }
            }
            unsigned char Digest[256] = {};
            UINT32 DigestSize = Hasher->GetDigestSize();
            Hasher->Final(Digest);
            Hasher->Release();
            std::printf("%s{\"name\":\"%s\",\"digestSize\":%u,\"hex\":\"%s\",\"chunk\":%zu}", First ? "" : ",", JsonEscape(Name).c_str(), DigestSize, Hex(Digest, DigestSize).c_str(), Chunk);
            First = false;
        }
        Hashers->Release();
        std::printf("]\n");
        return 0;
    }
}

int main(int argc, char** argv)
{
    std::string Mode;
    std::string ModulePath;
    std::string Input;
    std::size_t Chunk = 0;
    std::vector<std::string> Names;
    for (int I = 1; I < argc; ++I)
    {
        std::string Arg = argv[I];
        if (Arg == "--module" && I + 1 < argc)
        {
            ModulePath = argv[++I];
        }
        else if (Arg == "--input" && I + 1 < argc)
        {
            Input = argv[++I];
        }
        else if (Arg == "--chunk" && I + 1 < argc)
        {
            Chunk = static_cast<std::size_t>(std::strtoull(argv[++I], nullptr, 10));
        }
        else if (Arg == "--name" && I + 1 < argc)
        {
            Names.push_back(argv[++I]);
        }
        else if (Mode.empty())
        {
            Mode = Arg;
        }
    }
    if (ModulePath.empty())
    {
        std::fprintf(stderr, "usage: codecs-probe <caps|hash> --module <so> [--input <file>] [--chunk N] [--name H]\n");
        return 2;
    }
    Module M;
    if (!LoadModule(ModulePath.c_str(), M))
    {
        return 1;
    }
    int Result = 2;
    if (Mode == "caps")
    {
        Result = ModeCaps(M);
    }
    else if (Mode == "hash")
    {
        if (Input.empty())
        {
            std::fprintf(stderr, "--input is required for hash\n");
        }
        else
        {
            Result = ModeHash(M, Names, Input.c_str(), Chunk);
        }
    }
    return Result;
}
