package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"mygozip/internal/archive"
)

func full82RuntimeFixture() archive.RuntimeSnapshot {
	return archive.RuntimeSnapshot{
		Formats: []archive.RuntimeFormat{
			{Name: ".Electron Archive (asar)", Extensions: []string{"asar"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: ".NET Single File Application", Extensions: []string{"coreclrapphost"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "7z", Extensions: []string{"7z"}, CanExtract: true, CanUpdate: true, IsHashHandler: false, External: true},
			{Name: "APFS", Extensions: []string{"apfs", "img"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "APM", Extensions: []string{"apm"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "AVB", Extensions: []string{"avb", "img"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Ar", Extensions: []string{"ar", "a", "deb", "udeb", "lib"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Arj", Extensions: []string{"arj"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Base64", Extensions: []string{"b64"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "COFF", Extensions: []string{"obj"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Cab", Extensions: []string{"cab"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Chm", Extensions: []string{"chm", "chi", "chq", "chw"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Compound", Extensions: []string{"msi", "msp", "msm", "doc", "xls", "ppt", "aaf"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Cpio", Extensions: []string{"cpio"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "CramFS", Extensions: []string{"cramfs"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Dmg", Extensions: []string{"dmg"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "ELF", Extensions: []string{"elf"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Ext", Extensions: []string{"ext", "ext2", "ext3", "ext4", "img"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "FAT", Extensions: []string{"fat", "img"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "FLV", Extensions: []string{"flv"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "GGUF", Extensions: []string{"gguf"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "GPT", Extensions: []string{"gpt", "mbr"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "HFS", Extensions: []string{"hfs", "hfsx"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Hxs", Extensions: []string{"hxs", "hxi", "hxr", "hxq", "hxw", "lit"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "IHex", Extensions: []string{"ihex"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Iso", Extensions: []string{"iso", "img"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "LP", Extensions: []string{"lpimg", "img"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "LVM", Extensions: []string{"lvm"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Linear Executable (LE)", Extensions: []string{"le", "vxd", "386", "exe", "dll", "w3", "w4"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Lzh", Extensions: []string{"lzh", "lha"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "MBR", Extensions: []string{"mbr"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "MachO", Extensions: []string{"macho"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "MsLZ", Extensions: []string{"mslz"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Mub", Extensions: []string{"mub"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "NTFS", Extensions: []string{"ntfs", "img"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "New Executable (NE)", Extensions: []string{"ne", "exe", "dll", "drv", "fon", "cpl", "scr"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Nsis", Extensions: []string{"nsis"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "PE", Extensions: []string{"exe", "dll", "sys"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Package Resource Index (PRI)", Extensions: []string{"pri"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Ppmd", Extensions: []string{"pmd"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "QCOW", Extensions: []string{"qcow", "qcow2", "qcow2c"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "ROMFS", Extensions: []string{"romfs"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Rar", Extensions: []string{"rar", "r00"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Rar5", Extensions: []string{"rar", "r00"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Rpm", Extensions: []string{"rpm"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "SWF", Extensions: []string{"swf"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "SWFc", Extensions: []string{"swf", "~.swf"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "SafeTensors", Extensions: []string{"safetensors"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Sparse", Extensions: []string{"simg", "img"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Split", Extensions: []string{"001"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "SquashFS", Extensions: []string{"sfs", "squashfs"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "TE", Extensions: []string{"te"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "UEFIc", Extensions: []string{"scap"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "UEFIf", Extensions: []string{"uefif"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "UFS", Extensions: []string{"ufs", "ufs2", "img"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Udf", Extensions: []string{"udf", "iso", "img"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "VDI", Extensions: []string{"vdi"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "VHD", Extensions: []string{"vhd"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "VHDX", Extensions: []string{"vhdx", "avhdx"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "VMDK", Extensions: []string{"vmdk"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "WebAssembly (WASM)", Extensions: []string{"wasm"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Windows Registry Hive", Extensions: []string{"hiv", "hve", "hive", "dat"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Xar", Extensions: []string{"xar", "pkg", "xip"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Z", Extensions: []string{"z", "taz", ".tar"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "ZFS", Extensions: []string{"zfs", "img"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "ZealFS", Extensions: []string{"zealfs"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "brotli", Extensions: []string{"br", "brotli", "tbr"}, CanExtract: true, CanUpdate: true, IsHashHandler: false, External: true},
			{Name: "bzip2", Extensions: []string{"bz2", "bzip2", "tbz2", ".tar", "tbz", ".tar"}, CanExtract: true, CanUpdate: true, IsHashHandler: false, External: true},
			{Name: "exFAT", Extensions: []string{"exfat", "img"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "gzip", Extensions: []string{"gz", "gzip", "tgz", ".tar", "tpz", ".tar", "apk", ".tar"}, CanExtract: true, CanUpdate: true, IsHashHandler: false, External: true},
			{Name: "littlefs", Extensions: []string{"littlefs"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "lizard", Extensions: []string{"liz", "tliz", ".tar"}, CanExtract: true, CanUpdate: true, IsHashHandler: false, External: true},
			{Name: "lz4", Extensions: []string{"lz4", "tlz4", ".tar"}, CanExtract: true, CanUpdate: true, IsHashHandler: false, External: true},
			{Name: "lz5", Extensions: []string{"lz5", "tlz5", ".tar"}, CanExtract: true, CanUpdate: true, IsHashHandler: false, External: true},
			{Name: "lzip", Extensions: []string{"lz", "tlz", ".tar"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "lzma", Extensions: []string{"lzma"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "lzma86", Extensions: []string{"lzma86"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "tar", Extensions: []string{"tar", "ova"}, CanExtract: true, CanUpdate: true, IsHashHandler: false, External: true},
			{Name: "wim", Extensions: []string{"wim", "swm", "esd", "ppkg"}, CanExtract: true, CanUpdate: true, IsHashHandler: false, External: true},
			{Name: "xz", Extensions: []string{"xz", "txz", ".tar"}, CanExtract: true, CanUpdate: true, IsHashHandler: false, External: true},
			{Name: "zip", Extensions: []string{"zip", "z01", "zipx", "jar", "xpi", "odt", "ods", "docx", "xlsx", "epub", "ipa", "apk", "appx"}, CanExtract: true, CanUpdate: true, IsHashHandler: false, External: true},
			{Name: "zstd", Extensions: []string{"zst", "zstd", "tzst", ".tar", "tzstd", ".tar"}, CanExtract: true, CanUpdate: true, IsHashHandler: false, External: true},
		},
		Codecs: []archive.RuntimeCodec{
			{Name: "BROTLI", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: false},
			{Name: "KANZI", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: false},
			{Name: "LIZARD", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: false},
			{Name: "LZ4", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: false},
			{Name: "LZ5", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: false},
			{Name: "AES+XChaCha20-Poly1305", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: true},
			{Name: "AES+XChaCha20+Ascon", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: true},
			{Name: "XChaCha20+AES+AEGIS", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: true},
			{Name: "XChaCha20-Poly1305", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: true},
			{Name: "XChaCha20", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: true},
			{Name: "ZSTD", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: false},
			{Name: "BCJ2", NumStreams: 4, CanEncode: true, CanDecode: true, IsFilter: false},
			{Name: "BCJ", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: true},
			{Name: "PPC", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: true},
			{Name: "IA64", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: true},
			{Name: "ARM", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: true},
			{Name: "ARMT", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: true},
			{Name: "SPARC", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: true},
			{Name: "ARM64", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: true},
			{Name: "RISCV", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: true},
			{Name: "Swap2", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: true},
			{Name: "Swap4", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: true},
			{Name: "BZip2", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: false},
			{Name: "Copy", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: false},
			{Name: "Deflate64", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: false},
			{Name: "Deflate", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: false},
			{Name: "Delta", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: true},
			{Name: "LZMA2", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: false},
			{Name: "LZMA", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: false},
			{Name: "PPMD", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: false},
			{Name: "Rar1", NumStreams: 1, CanEncode: false, CanDecode: true, IsFilter: false},
			{Name: "Rar2", NumStreams: 1, CanEncode: false, CanDecode: true, IsFilter: false},
			{Name: "Rar3", NumStreams: 1, CanEncode: false, CanDecode: true, IsFilter: false},
			{Name: "Rar5", NumStreams: 1, CanEncode: false, CanDecode: true, IsFilter: false},
			{Name: "7zAES", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: true},
			{Name: "AES256CBC", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: true},
		},
		Hashers: []archive.RuntimeHasher{
			{Name: "MD2", DigestSize: 16},
			{Name: "MD4", DigestSize: 16},
			{Name: "MD5", DigestSize: 16},
			{Name: "BLAKE3", DigestSize: 32},
			{Name: "SM3", DigestSize: 32},
			{Name: "AICH", DigestSize: 20},
			{Name: "BLAKE2b", DigestSize: 64},
			{Name: "ED2K", DigestSize: 16},
			{Name: "EDON-R-224", DigestSize: 28},
			{Name: "EDON-R-256", DigestSize: 32},
			{Name: "EDON-R-384", DigestSize: 48},
			{Name: "EDON-R-512", DigestSize: 64},
			{Name: "GOST94", DigestSize: 32},
			{Name: "GOST94CryptoPro", DigestSize: 32},
			{Name: "GOST12-256", DigestSize: 32},
			{Name: "GOST12-512", DigestSize: 64},
			{Name: "HAS-160", DigestSize: 20},
			{Name: "RIPEMD-160", DigestSize: 20},
			{Name: "SHA224", DigestSize: 28},
			{Name: "SNEFRU-128", DigestSize: 16},
			{Name: "SNEFRU-256", DigestSize: 32},
			{Name: "TIGER", DigestSize: 24},
			{Name: "TIGER2", DigestSize: 24},
			{Name: "BTIH", DigestSize: 20},
			{Name: "TTH", DigestSize: 24},
			{Name: "WHIRLPOOL", DigestSize: 64},
			{Name: "XXH32", DigestSize: 4},
			{Name: "XXH64", DigestSize: 8},
			{Name: "XXH3_64bits", DigestSize: 8},
			{Name: "XXH3_128bits", DigestSize: 16},
			{Name: "BLAKE2sp", DigestSize: 32},
			{Name: "CRC32", DigestSize: 4},
			{Name: "SHA1", DigestSize: 20},
			{Name: "SHA256", DigestSize: 32},
			{Name: "SHA3-224", DigestSize: 28},
			{Name: "SHA3-256", DigestSize: 32},
			{Name: "SHA3-384", DigestSize: 48},
			{Name: "SHA3-512", DigestSize: 64},
			{Name: "SHAKE128", DigestSize: 16},
			{Name: "SHAKE256", DigestSize: 32},
			{Name: "SHAKE128-256", DigestSize: 32},
			{Name: "SHAKE256-512", DigestSize: 64},
			{Name: "SHA512-224", DigestSize: 28},
			{Name: "SHA512-256", DigestSize: 32},
			{Name: "SHA384", DigestSize: 48},
			{Name: "SHA512", DigestSize: 64},
			{Name: "CRC64", DigestSize: 8},
		},
	}
}

func base63RuntimeFixture() archive.RuntimeSnapshot {
	return archive.RuntimeSnapshot{
		Formats: []archive.RuntimeFormat{
			{Name: "7z", Extensions: []string{"7z"}, CanExtract: true, CanUpdate: true, IsHashHandler: false, External: true},
			{Name: "APFS", Extensions: []string{"apfs", "img"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "APM", Extensions: []string{"apm"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "AVB", Extensions: []string{"avb", "img"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Ar", Extensions: []string{"ar", "a", "deb", "udeb", "lib"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Arj", Extensions: []string{"arj"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Base64", Extensions: []string{"b64"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "COFF", Extensions: []string{"obj"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Cab", Extensions: []string{"cab"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Chm", Extensions: []string{"chm", "chi", "chq", "chw"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Compound", Extensions: []string{"msi", "msp", "msm", "doc", "xls", "ppt", "aaf"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Cpio", Extensions: []string{"cpio"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "CramFS", Extensions: []string{"cramfs"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Dmg", Extensions: []string{"dmg"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "ELF", Extensions: []string{"elf"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Ext", Extensions: []string{"ext", "ext2", "ext3", "ext4", "img"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "FAT", Extensions: []string{"fat", "img"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "FLV", Extensions: []string{"flv"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "GPT", Extensions: []string{"gpt", "mbr"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "HFS", Extensions: []string{"hfs", "hfsx"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Hxs", Extensions: []string{"hxs", "hxi", "hxr", "hxq", "hxw", "lit"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "IHex", Extensions: []string{"ihex"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Iso", Extensions: []string{"iso", "img"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "LP", Extensions: []string{"lpimg", "img"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "LVM", Extensions: []string{"lvm"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Lzh", Extensions: []string{"lzh", "lha"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "MBR", Extensions: []string{"mbr"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "MachO", Extensions: []string{"macho"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "MsLZ", Extensions: []string{"mslz"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Mub", Extensions: []string{"mub"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "NTFS", Extensions: []string{"ntfs", "img"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Nsis", Extensions: []string{"nsis"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "PE", Extensions: []string{"exe", "dll", "sys"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Ppmd", Extensions: []string{"pmd"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "QCOW", Extensions: []string{"qcow", "qcow2", "qcow2c"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Rar", Extensions: []string{"rar", "r00"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Rar5", Extensions: []string{"rar", "r00"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Rpm", Extensions: []string{"rpm"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "SWF", Extensions: []string{"swf"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "SWFc", Extensions: []string{"swf", "~.swf"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Sparse", Extensions: []string{"simg", "img"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Split", Extensions: []string{"001"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "SquashFS", Extensions: []string{"sfs", "squashfs"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "TE", Extensions: []string{"te"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "UEFIc", Extensions: []string{"scap"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "UEFIf", Extensions: []string{"uefif"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Udf", Extensions: []string{"udf", "iso", "img"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "VDI", Extensions: []string{"vdi"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "VHD", Extensions: []string{"vhd"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "VHDX", Extensions: []string{"vhdx", "avhdx"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "VMDK", Extensions: []string{"vmdk"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Xar", Extensions: []string{"xar", "pkg", "xip"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "Z", Extensions: []string{"z", "taz", ".tar"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "bzip2", Extensions: []string{"bz2", "bzip2", "tbz2", ".tar", "tbz", ".tar"}, CanExtract: true, CanUpdate: true, IsHashHandler: false, External: true},
			{Name: "gzip", Extensions: []string{"gz", "gzip", "tgz", ".tar", "tpz", ".tar", "apk", ".tar"}, CanExtract: true, CanUpdate: true, IsHashHandler: false, External: true},
			{Name: "lzip", Extensions: []string{"lz", "tlz", ".tar"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "lzma", Extensions: []string{"lzma"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "lzma86", Extensions: []string{"lzma86"}, CanExtract: true, CanUpdate: false, IsHashHandler: false, External: true},
			{Name: "tar", Extensions: []string{"tar", "ova"}, CanExtract: true, CanUpdate: true, IsHashHandler: false, External: true},
			{Name: "wim", Extensions: []string{"wim", "swm", "esd", "ppkg"}, CanExtract: true, CanUpdate: true, IsHashHandler: false, External: true},
			{Name: "xz", Extensions: []string{"xz", "txz", ".tar"}, CanExtract: true, CanUpdate: true, IsHashHandler: false, External: true},
			{Name: "zip", Extensions: []string{"zip", "z01", "zipx", "jar", "xpi", "odt", "ods", "docx", "xlsx", "epub", "ipa", "apk", "appx"}, CanExtract: true, CanUpdate: true, IsHashHandler: false, External: true},
			{Name: "zstd", Extensions: []string{"zst", "zstd", "tzst", ".tar", "tzstd", ".tar"}, CanExtract: true, CanUpdate: true, IsHashHandler: false, External: true},
		},
		Codecs: []archive.RuntimeCodec{
			{Name: "ZSTD", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: false},
			{Name: "BCJ2", NumStreams: 4, CanEncode: true, CanDecode: true, IsFilter: false},
			{Name: "BCJ", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: true},
			{Name: "PPC", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: true},
			{Name: "IA64", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: true},
			{Name: "ARM", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: true},
			{Name: "ARMT", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: true},
			{Name: "SPARC", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: true},
			{Name: "ARM64", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: true},
			{Name: "RISCV", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: true},
			{Name: "Swap2", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: true},
			{Name: "Swap4", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: true},
			{Name: "BZip2", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: false},
			{Name: "Copy", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: false},
			{Name: "Deflate64", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: false},
			{Name: "Deflate", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: false},
			{Name: "Delta", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: true},
			{Name: "LZMA2", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: false},
			{Name: "LZMA", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: false},
			{Name: "PPMD", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: false},
			{Name: "Rar1", NumStreams: 1, CanEncode: false, CanDecode: true, IsFilter: false},
			{Name: "Rar2", NumStreams: 1, CanEncode: false, CanDecode: true, IsFilter: false},
			{Name: "Rar3", NumStreams: 1, CanEncode: false, CanDecode: true, IsFilter: false},
			{Name: "Rar5", NumStreams: 1, CanEncode: false, CanDecode: true, IsFilter: false},
			{Name: "7zAES", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: true},
			{Name: "AES256CBC", NumStreams: 1, CanEncode: true, CanDecode: true, IsFilter: true},
		},
		Hashers: []archive.RuntimeHasher{
			{Name: "BLAKE2sp", DigestSize: 32},
			{Name: "CRC32", DigestSize: 4},
			{Name: "SHA1", DigestSize: 20},
			{Name: "SHA256", DigestSize: 32},
			{Name: "SHA3-224", DigestSize: 28},
			{Name: "SHA3-256", DigestSize: 32},
			{Name: "SHA3-384", DigestSize: 48},
			{Name: "SHA3-512", DigestSize: 64},
			{Name: "SHAKE128", DigestSize: 16},
			{Name: "SHAKE256", DigestSize: 32},
			{Name: "SHAKE128-256", DigestSize: 32},
			{Name: "SHAKE256-512", DigestSize: 64},
			{Name: "SHA512-224", DigestSize: 28},
			{Name: "SHA512-256", DigestSize: 32},
			{Name: "SHA384", DigestSize: 48},
			{Name: "SHA512", DigestSize: 64},
			{Name: "CRC64", DigestSize: 8},
		},
	}
}
func readTestFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}

func writeTestFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func sha256HexTest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestFull82TypedFixtureMatchesCommittedSnapshot(t *testing.T) {
	root := testRoot(t)
	capData := readTestFile(t, filepath.Join(root, filepath.FromSlash(runtimeCapabilitiesRel)))
	snapshot, err := decodeRuntimeSnapshot(capData)
	if err != nil {
		t.Fatalf("decode committed snapshot: %v", err)
	}
	if !reflect.DeepEqual(snapshot, full82RuntimeFixture()) {
		t.Fatal("typed full82 fixture drifted from committed native/shell/runtime/capabilities.json")
	}
	if len(snapshot.Formats) != 82 || len(snapshot.Codecs) != 36 || len(snapshot.Hashers) != 47 {
		t.Fatalf("committed snapshot counts=%d/%d/%d want 82/36/47", len(snapshot.Formats), len(snapshot.Codecs), len(snapshot.Hashers))
	}
	provData := readTestFile(t, filepath.Join(root, filepath.FromSlash(runtimeProvenanceRel)))
	prov, err := decodeRuntimeProvenance(provData)
	if err != nil {
		t.Fatalf("decode provenance: %v", err)
	}
	if prov.Snapshot.SHA256 != sha256HexTest(capData) {
		t.Fatalf("provenance snapshot sha256 does not match capabilities.json")
	}
	if prov.Snapshot.Formats != len(snapshot.Formats) || prov.Snapshot.Codecs != len(snapshot.Codecs) || prov.Snapshot.Hashers != len(snapshot.Hashers) {
		t.Fatalf("provenance counts disagree with snapshot content: %+v", prov.Snapshot)
	}
	if !prov.Snapshot.Production || prov.Snapshot.Experimental {
		t.Fatalf("production snapshot flags must be production=true experimental=false: %+v", prov.Snapshot)
	}
}

func TestRuntimeCatalogCoverageForTypedFixtures(t *testing.T) {
	full, err := archive.BuildRuntimeExtensionCatalog(full82RuntimeFixture())
	if err != nil {
		t.Fatalf("full82 catalog: %v", err)
	}
	wantFull := archive.RuntimeExtensionSummary{
		TotalFormats: 82, MappedFormats: 82, ReadableFormats: 82, ExcludedFormats: 0,
		AssociationFormats: 81, DocumentTypeFormats: 77, SharedDocumentTypes: 1,
		IsolatedExtensions: 151, SharedExtensions: 7, EligibleExtensions: 158, RejectedExtensions: 10,
	}
	if full.Summary != wantFull {
		t.Fatalf("full82 summary=%+v want=%+v", full.Summary, wantFull)
	}
	if len(full.Formats) != 82 || len(full.Groups) != 81 || len(full.Shared) != 7 {
		t.Fatalf("full82 shapes formats=%d groups=%d shared=%d", len(full.Formats), len(full.Groups), len(full.Shared))
	}
	shared := map[string]archive.RuntimeExtensionCandidate{}
	for _, candidate := range full.Shared {
		shared[candidate.Extension] = candidate
	}
	wantShared := map[string][]archive.Format{
		"apk": {"zip", "gzip"},
		"img": {"apfs", "avb", "ext", "fat", "iso", "lp", "ntfs", "sparse", "ufs", "udf", "zfs", "exfat"},
		"mbr": {"gpt", "mbr"},
		"iso": {"iso", "udf"},
		"exe": {"le", "ne", "pe"},
		"dll": {"le", "ne", "pe"},
		"swf": {"swf", "swfc"},
	}
	if len(shared) != len(wantShared) {
		t.Fatalf("shared tokens=%v want %v", shared, wantShared)
	}
	for ext, want := range wantShared {
		candidate, ok := shared[ext]
		if !ok || !reflect.DeepEqual(candidate.CandidateFormats, want) || candidate.StaticOwner != "" {
			t.Errorf("shared token %q=%+v want candidates=%v", ext, candidate, want)
		}
	}
	foundInvalid := map[string]bool{}
	for _, entry := range full.Formats {
		if entry.Format == "" || !entry.Readable || entry.RegistrationExcluded {
			t.Errorf("full82 entry %q not mapped/readable: %+v", entry.RuntimeName, entry)
		}
		for _, rejection := range entry.Rejected {
			foundInvalid[rejection.Extension] = true
			if rejection.Reason != archive.RuntimeExtensionReasonInvalidSimpleToken {
				t.Errorf("full82 %q rejected %q for non-invalid reason %q", entry.RuntimeName, rejection.Extension, rejection.Reason)
			}
		}
	}
	if !reflect.DeepEqual(foundInvalid, map[string]bool{".tar": true, "~.swf": true}) {
		t.Errorf("full82 invalid tokens=%v want .tar and ~.swf", foundInvalid)
	}
	var staticCount int
	for _, group := range archive.ReadableFormatExtensions() {
		staticCount += len(group.Extensions)
		found := false
		for _, got := range full.Groups {
			if got.Format != group.Format {
				continue
			}
			found = true
			if len(got.Extensions) < len(group.Extensions) || !reflect.DeepEqual(got.Extensions[:len(group.Extensions)], group.Extensions) {
				t.Errorf("static format %q aliases not preserved: %v want prefix %v", group.Format, got.Extensions, group.Extensions)
			}
		}
		if !found {
			t.Errorf("static format %q missing group", group.Format)
		}
	}
	if staticCount != 20 {
		t.Errorf("static aliases=%d want 20", staticCount)
	}
	// RAR and RAR5 share one bucket; neither is a shared extension with the other.
	for _, name := range []string{"Rar", "Rar5"} {
		entryOK := false
		for _, entry := range full.Formats {
			if entry.RuntimeName != name {
				continue
			}
			entryOK = true
			if entry.Format != archive.FormatRar && entry.Format != archive.FormatRar5 || entry.AssociationFormat != archive.FormatRar {
				t.Errorf("%s format/association=%q/%q", name, entry.Format, entry.AssociationFormat)
			}
			if !reflect.DeepEqual(entry.Extensions, []string{"rar", "r00"}) || len(entry.SharedExtensions) != 0 {
				t.Errorf("%s extensions/shared=%v/%v", name, entry.Extensions, entry.SharedExtensions)
			}
		}
		if !entryOK {
			t.Errorf("runtime entry %q missing", name)
		}
	}
	for _, entry := range full.Formats {
		if entry.RuntimeName == "Iso" {
			if len(entry.Extensions) != 0 || !reflect.DeepEqual(entry.SharedExtensions, []string{"iso", "img"}) {
				t.Errorf("Iso entry must keep shared candidates without a format hint: %+v", entry)
			}
		}
	}
	base, err := archive.BuildRuntimeExtensionCatalog(base63RuntimeFixture())
	if err != nil {
		t.Fatalf("base63 catalog: %v", err)
	}
	wantBase := archive.RuntimeExtensionSummary{
		TotalFormats: 63, MappedFormats: 63, ReadableFormats: 63, ExcludedFormats: 0,
		AssociationFormats: 66, DocumentTypeFormats: 62, SharedDocumentTypes: 1,
		IsolatedExtensions: 123, SharedExtensions: 5, EligibleExtensions: 128, RejectedExtensions: 7,
	}
	if base.Summary != wantBase {
		t.Fatalf("base63 summary=%+v want=%+v", base.Summary, wantBase)
	}
	var baseShared []string
	for _, candidate := range base.Shared {
		baseShared = append(baseShared, candidate.Extension)
	}
	if !reflect.DeepEqual(baseShared, []string{"apk", "img", "mbr", "iso", "swf"}) {
		t.Errorf("base63 shared tokens=%v", baseShared)
	}
}

func TestGeneratedRuntimeMetadataCoversFixtureDynamically(t *testing.T) {
	root := testRoot(t)
	files, err := generate(root)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	data := generatedMap(files)
	var wrapper struct {
		Payload payload `json:"payload"`
	}
	if err := json.Unmarshal(data[generatedDir+"/shell-menu.json"], &wrapper); err != nil {
		t.Fatalf("parse shell-menu.json: %v", err)
	}
	input, err := loadRuntimeInput(root)
	if err != nil {
		t.Fatalf("load runtime input: %v", err)
	}
	p := wrapper.Payload
	if !reflect.DeepEqual(p.Runtime.Provenance, input.provenance) {
		t.Error("runtime provenance payload drifted from pinned input")
	}
	if len(p.Runtime.Formats) != len(input.catalog.Formats) {
		t.Errorf("runtime report formats=%d catalog=%d", len(p.Runtime.Formats), len(input.catalog.Formats))
	}
	for i, entry := range input.catalog.Formats {
		report := p.Runtime.Formats[i]
		if report.Name != entry.RuntimeName || report.Format != string(entry.Format) || report.AssociationFormat != string(entry.AssociationFormat) {
			t.Errorf("runtime report[%d]=%+v catalog=%+v", i, report, entry)
		}
	}
	allDocs := len(p.Associations.DocumentTypes) + len(p.Associations.RuntimeDocumentTypes) + len(p.Associations.SharedDocumentTypes)
	if allDocs != input.catalog.Summary.DocumentTypeFormats+input.catalog.Summary.SharedDocumentTypes {
		t.Errorf("association documents=%d summary format=%d shared=%d", allDocs, input.catalog.Summary.DocumentTypeFormats, input.catalog.Summary.SharedDocumentTypes)
	}
	if len(p.Associations.ReadableExtensions) != input.catalog.Summary.EligibleExtensions {
		t.Errorf("readable extensions=%d summary=%d", len(p.Associations.ReadableExtensions), input.catalog.Summary.EligibleExtensions)
	}
	var fragment macDocumentTypesFragment
	if err := json.Unmarshal(data[generatedDir+"/macos-document-types.json"], &fragment); err != nil {
		t.Fatalf("parse macos-document-types.json: %v", err)
	}
	if len(fragment.CFBundleDocumentTypes) != allDocs {
		t.Errorf("mac document types=%d associations=%d", len(fragment.CFBundleDocumentTypes), allDocs)
	}
	if len(p.Runtime.Shared) != input.catalog.Summary.SharedExtensions {
		t.Errorf("shared payload=%d summary=%d", len(p.Runtime.Shared), input.catalog.Summary.SharedExtensions)
	}
}

type workerBuildPins struct {
	Upstream *struct {
		Repository *string `json:"repository"`
		Tag        *string `json:"tag"`
		TagObject  *string `json:"tagObject"`
		Commit     *string `json:"commit"`
	} `json:"upstream"`
	Source *struct {
		PreparedTreeCommit *string `json:"preparedTreeCommit"`
		MileMobilityCommit *string `json:"mileMobilityCommit"`
	} `json:"source"`
	Patches *[]struct {
		File   *string `json:"file"`
		SHA256 *string `json:"sha256"`
	} `json:"patches"`
	Flags *struct {
		Codecs *struct {
			Registration *string `json:"registration"`
			Experimental *bool   `json:"experimental"`
		} `json:"codecs"`
	} `json:"flags"`
	Artifacts *map[string]struct {
		SHA256 *string `json:"sha256"`
		Bytes  *int64  `json:"bytes"`
	} `json:"artifacts"`
	Capabilities *archive.RuntimeSnapshot `json:"capabilities"`
}

func loadWorkerBuild(t *testing.T, dir string) workerBuildPins {
	t.Helper()
	for _, candidate := range []string{filepath.Join(dir, "engine-build.json"), filepath.Join(dir, "bin", "engine-build.json")} {
		data, err := os.ReadFile(candidate)
		if err != nil {
			continue
		}
		var build workerBuildPins
		if err := json.Unmarshal(data, &build); err != nil {
			t.Fatalf("parse %s: %v", candidate, err)
		}
		return build
	}
	t.Fatalf("engine-build.json not found under private worker dir %s", dir)
	return workerBuildPins{}
}

func runPrivateWorkerDump(t *testing.T, dir string) []byte {
	t.Helper()
	absDir, err := filepath.Abs(dir)
	if err != nil {
		t.Fatalf("resolve private worker dir: %v", err)
	}
	dir = absDir
	bin := filepath.Join(dir, "bin", "engine-worker")
	if _, err := os.Stat(bin); err != nil {
		t.Fatalf("private worker binary missing: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "--dump-capabilities", "--module-dir", filepath.Join(dir, "bin"))
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("private worker --dump-capabilities: %v: %s", err, stderr.String())
	}
	return stdout.Bytes()
}

func verifyWorkerBuildPins(t *testing.T, dir string, build workerBuildPins, prov runtimeProvenanceSpec, snapshot archive.RuntimeSnapshot, requireProduction bool) {
	t.Helper()
	if build.Upstream == nil || build.Upstream.Repository == nil || build.Upstream.Tag == nil || build.Upstream.TagObject == nil || build.Upstream.Commit == nil {
		t.Fatal("worker build manifest upstream pins missing")
	}
	if *build.Upstream.Repository != prov.Source.UpstreamRepository || *build.Upstream.Tag != prov.Source.UpstreamTag ||
		*build.Upstream.TagObject != prov.Source.UpstreamTagObject || *build.Upstream.Commit != prov.Source.UpstreamCommit {
		t.Fatal("worker build manifest upstream pins disagree with committed provenance")
	}
	if build.Source == nil || build.Source.PreparedTreeCommit == nil || build.Source.MileMobilityCommit == nil {
		t.Fatal("worker build manifest source pins missing")
	}
	if *build.Source.PreparedTreeCommit != prov.Source.UpstreamCommit || *build.Source.MileMobilityCommit != prov.Source.DependencyCommit {
		t.Fatal("worker build manifest source pins disagree with committed provenance")
	}
	if build.Patches == nil || len(*build.Patches) != len(prov.Source.Patches) {
		t.Fatal("worker build manifest patch pins missing or mismatched")
	}
	for i, patch := range *build.Patches {
		if patch.File == nil || patch.SHA256 == nil || *patch.File != prov.Source.Patches[i].File || *patch.SHA256 != prov.Source.Patches[i].SHA256 {
			t.Fatalf("worker build manifest patch[%d] disagrees with committed provenance", i)
		}
	}
	if build.Artifacts == nil {
		t.Fatal("worker build manifest artifacts missing")
	}
	for _, artifact := range prov.Worker.Artifacts {
		built, ok := (*build.Artifacts)[artifact.Path]
		if !ok || built.SHA256 == nil || built.Bytes == nil || *built.SHA256 != artifact.SHA256 || *built.Bytes != artifact.Bytes {
			t.Errorf("worker build manifest artifact %q disagrees with provenance", artifact.Path)
		}
		fileData, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(artifact.Path)))
		if err != nil {
			t.Errorf("read private artifact %q: %v", artifact.Path, err)
			continue
		}
		if sha256HexTest(fileData) != artifact.SHA256 || int64(len(fileData)) != artifact.Bytes {
			t.Errorf("private artifact %q does not match pinned sha256/bytes", artifact.Path)
		}
	}
	if requireProduction {
		if build.Flags == nil || build.Flags.Codecs == nil || build.Flags.Codecs.Registration == nil || build.Flags.Codecs.Experimental == nil {
			t.Fatal("worker build manifest codecs registration flags missing")
		}
		if *build.Flags.Codecs.Registration != "production" || *build.Flags.Codecs.Experimental {
			t.Fatalf("worker build is not production/non-experimental: registration=%q experimental=%v", *build.Flags.Codecs.Registration, *build.Flags.Codecs.Experimental)
		}
	}
	if build.Capabilities == nil || !reflect.DeepEqual(*build.Capabilities, snapshot) {
		t.Fatal("worker build manifest embedded capabilities disagree with the pinned snapshot")
	}
}

func TestPinnedRuntimeWorkerDumpAndBuildPins(t *testing.T) {
	// MYGOZIP_RUNTIME_WORKER_DIR points at the private, previously verified
	// 82-format production worker whose artifact hashes are pinned in
	// provenance.json. It is an old private baseline source (built before the
	// current tree's stage-limits change), intentionally not committed; the
	// test only compares its dump bytes, pins and artifact hashes.
	dir := strings.TrimSpace(os.Getenv("MYGOZIP_RUNTIME_WORKER_DIR"))
	if dir == "" {
		t.Skip("private verified full82 worker not configured; set MYGOZIP_RUNTIME_WORKER_DIR for the real-worker re-verification")
	}
	root := testRoot(t)
	capData := readTestFile(t, filepath.Join(root, filepath.FromSlash(runtimeCapabilitiesRel)))
	dump := runPrivateWorkerDump(t, dir)
	if !bytes.Equal(dump, capData) {
		t.Fatalf("private worker --dump-capabilities differs from committed snapshot: worker sha256=%s committed sha256=%s", sha256HexTest(dump), sha256HexTest(capData))
	}
	snapshot, err := decodeRuntimeSnapshot(capData)
	if err != nil {
		t.Fatalf("decode committed snapshot: %v", err)
	}
	provData := readTestFile(t, filepath.Join(root, filepath.FromSlash(runtimeProvenanceRel)))
	prov, err := decodeRuntimeProvenance(provData)
	if err != nil {
		t.Fatalf("decode provenance: %v", err)
	}
	build := loadWorkerBuild(t, dir)
	verifyWorkerBuildPins(t, dir, build, prov, snapshot, true)
}

// TestRebuiltRuntimeWorkerMatchesPinnedSnapshot re-tests the committed
// snapshot against a fresh private rebuild of the same pinned source. A
// rebuild can produce distinct worker/Core artifact hashes, but its
// capabilities bytes, source/registration pins and embedded capabilities must
// still match the committed provenance.
func TestRebuiltRuntimeWorkerMatchesPinnedSnapshot(t *testing.T) {
	// MYGOZIP_RUNTIME_REBUILD_WORKER_DIR points at a private fresh rebuild of
	// the pinned source from the current tree; its worker/Core artifact hashes
	// may differ from the source-snapshot pins while capabilities and source
	// pins must stay identical.
	dir := strings.TrimSpace(os.Getenv("MYGOZIP_RUNTIME_REBUILD_WORKER_DIR"))
	if dir == "" {
		t.Skip("private rebuilt full82 worker not configured; set MYGOZIP_RUNTIME_REBUILD_WORKER_DIR for the rebuild re-verification")
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		t.Fatalf("resolve rebuilt worker dir: %v", err)
	}
	dir = absDir
	root := testRoot(t)
	capData := readTestFile(t, filepath.Join(root, filepath.FromSlash(runtimeCapabilitiesRel)))
	dump := runPrivateWorkerDump(t, dir)
	if !bytes.Equal(dump, capData) {
		t.Fatalf("rebuilt worker --dump-capabilities differs from committed snapshot: rebuilt sha256=%s committed sha256=%s", sha256HexTest(dump), sha256HexTest(capData))
	}
	snapshot, err := decodeRuntimeSnapshot(capData)
	if err != nil {
		t.Fatalf("decode committed snapshot: %v", err)
	}
	provData := readTestFile(t, filepath.Join(root, filepath.FromSlash(runtimeProvenanceRel)))
	prov, err := decodeRuntimeProvenance(provData)
	if err != nil {
		t.Fatalf("decode provenance: %v", err)
	}
	build := loadWorkerBuild(t, dir)
	if build.Upstream == nil || build.Upstream.Repository == nil || build.Upstream.Tag == nil || build.Upstream.TagObject == nil || build.Upstream.Commit == nil {
		t.Fatal("rebuilt build manifest upstream pins missing")
	}
	if *build.Upstream.Repository != prov.Source.UpstreamRepository || *build.Upstream.Tag != prov.Source.UpstreamTag ||
		*build.Upstream.TagObject != prov.Source.UpstreamTagObject || *build.Upstream.Commit != prov.Source.UpstreamCommit {
		t.Fatal("rebuilt build manifest upstream pins disagree with committed provenance")
	}
	if build.Source == nil || build.Source.PreparedTreeCommit == nil || build.Source.MileMobilityCommit == nil ||
		*build.Source.PreparedTreeCommit != prov.Source.UpstreamCommit || *build.Source.MileMobilityCommit != prov.Source.DependencyCommit {
		t.Fatal("rebuilt build manifest source pins disagree with committed provenance")
	}
	if build.Patches == nil || len(*build.Patches) != len(prov.Source.Patches) {
		t.Fatal("rebuilt build manifest patch pins missing or mismatched")
	}
	for i, patch := range *build.Patches {
		if patch.File == nil || patch.SHA256 == nil || *patch.File != prov.Source.Patches[i].File || *patch.SHA256 != prov.Source.Patches[i].SHA256 {
			t.Fatalf("rebuilt build manifest patch[%d] disagrees with committed provenance", i)
		}
	}
	if build.Flags == nil || build.Flags.Codecs == nil || build.Flags.Codecs.Registration == nil || build.Flags.Codecs.Experimental == nil ||
		*build.Flags.Codecs.Registration != "production" || *build.Flags.Codecs.Experimental {
		t.Fatal("rebuilt build is not production/non-experimental")
	}
	if build.Artifacts == nil {
		t.Fatal("rebuilt build manifest artifacts missing")
	}
	for _, artifact := range prov.Worker.Artifacts {
		built, ok := (*build.Artifacts)[artifact.Path]
		if !ok || built.SHA256 == nil || built.Bytes == nil {
			t.Errorf("rebuilt build manifest lacks artifact %q", artifact.Path)
			continue
		}
		fileData, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(artifact.Path)))
		if err != nil {
			t.Errorf("read rebuilt artifact %q: %v", artifact.Path, err)
			continue
		}
		if sha256HexTest(fileData) != *built.SHA256 || int64(len(fileData)) != *built.Bytes {
			t.Errorf("rebuilt artifact %q does not match its own build manifest", artifact.Path)
		}
		if *built.SHA256 != artifact.SHA256 {
			t.Logf("rebuilt artifact %q has a distinct hash from the pinned source snapshot (allowed for rebuilds; capabilities and pins match)", artifact.Path)
		}
	}
	if build.Capabilities == nil || !reflect.DeepEqual(*build.Capabilities, snapshot) {
		t.Fatal("rebuilt build manifest embedded capabilities disagree with the pinned snapshot")
	}
}

func TestBaselineBase63FixtureMatchesPrivateWorker(t *testing.T) {
	dir := strings.TrimSpace(os.Getenv("MYGOZIP_RUNTIME_BASE63_WORKER_DIR"))
	if dir == "" {
		t.Skip("private baseline base63 worker not configured; set MYGOZIP_RUNTIME_BASE63_WORKER_DIR for the baseline re-verification")
	}
	// MYGOZIP_RUNTIME_BASE63_WORKER_DIR points at the older Core-only baseline
	// (63 formats / 26 codecs / 17 hashers, before the Codecs module; old
	// private source, not committed). It shares the pinned upstream source but
	// is not the production snapshot committed under native/shell/runtime.
	dump := runPrivateWorkerDump(t, dir)
	snapshot, err := decodeRuntimeSnapshot(dump)
	if err != nil {
		t.Fatalf("decode baseline dump: %v", err)
	}
	if !reflect.DeepEqual(snapshot, base63RuntimeFixture()) {
		t.Fatal("baseline base63 dump drifted from the typed base63 fixture")
	}
	root := testRoot(t)
	provData := readTestFile(t, filepath.Join(root, filepath.FromSlash(runtimeProvenanceRel)))
	prov, err := decodeRuntimeProvenance(provData)
	if err != nil {
		t.Fatalf("decode provenance: %v", err)
	}
	build := loadWorkerBuild(t, dir)
	// The baseline predates the Codecs module, so it has only worker/Core
	// artifacts and no codecs registration flags. Verify its existing
	// artifacts against its build manifest and its upstream/patch pins against
	// the committed provenance.
	if build.Upstream == nil || build.Upstream.Commit == nil || *build.Upstream.Commit != prov.Source.UpstreamCommit {
		t.Fatal("baseline build upstream pins disagree with committed provenance")
	}
	if build.Source == nil || build.Source.MileMobilityCommit == nil || *build.Source.MileMobilityCommit != prov.Source.DependencyCommit {
		t.Fatal("baseline build source pins disagree with committed provenance")
	}
	if build.Patches == nil || len(*build.Patches) != len(prov.Source.Patches) {
		t.Fatal("baseline build patch pins missing")
	}
	for i, patch := range *build.Patches {
		if patch.SHA256 == nil || *patch.SHA256 != prov.Source.Patches[i].SHA256 {
			t.Fatalf("baseline patch[%d] disagrees with committed provenance", i)
		}
	}
	for _, artifactPath := range []string{"bin/engine-worker", "bin/NanaZip.Core.so"} {
		built, ok := (*build.Artifacts)[artifactPath]
		if !ok || built.SHA256 == nil || built.Bytes == nil {
			t.Fatalf("baseline build artifact %q missing", artifactPath)
		}
		fileData, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(artifactPath)))
		if err != nil {
			t.Fatalf("read baseline artifact %q: %v", artifactPath, err)
		}
		if sha256HexTest(fileData) != *built.SHA256 || int64(len(fileData)) != *built.Bytes {
			t.Errorf("baseline artifact %q does not match its build manifest", artifactPath)
		}
	}
	if build.Capabilities == nil || !reflect.DeepEqual(*build.Capabilities, snapshot) {
		t.Fatal("baseline build manifest embedded capabilities disagree with the baseline dump")
	}
}

func prepareRuntimeTempRoot(t *testing.T, root string) string {
	t.Helper()
	temp := preparePinnedTempRoot(t, root)
	copyTestFile(t, filepath.Join(root, identityRelPath), filepath.Join(temp, identityRelPath))
	return temp
}

func loadRuntimeJSONMap(t *testing.T, path string) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(readTestFile(t, path), &out); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	return out
}

func writeRuntimeJSONMap(t *testing.T, path string, value map[string]any) {
	t.Helper()
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatalf("encode %s: %v", path, err)
	}
	writeTestFile(t, path, append(data, '\n'))
}

func mutateProvenance(t *testing.T, root string, mutate func(map[string]any)) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(runtimeProvenanceRel))
	prov := loadRuntimeJSONMap(t, path)
	mutate(prov)
	writeRuntimeJSONMap(t, path, prov)
}

// rewriteSnapshotAndProvenance rewrites capabilities.json from a parsed map
// and refreshes the provenance snapshot sha256/counts so tests can exercise
// structural failures after hash binding.
func rewriteSnapshotAndProvenance(t *testing.T, root string, snapshot map[string]any) {
	t.Helper()
	capPath := filepath.Join(root, filepath.FromSlash(runtimeCapabilitiesRel))
	data, err := json.MarshalIndent(snapshot, "", "  ")
	if err != nil {
		t.Fatalf("encode snapshot: %v", err)
	}
	data = append(data, '\n')
	writeTestFile(t, capPath, data)
	formats := snapshot["formats"].([]any)
	codecs := snapshot["codecs"].([]any)
	hashers := snapshot["hashers"].([]any)
	mutateProvenance(t, root, func(prov map[string]any) {
		pin := prov["snapshot"].(map[string]any)
		pin["sha256"] = sha256HexTest(data)
		pin["formats"] = float64(len(formats))
		pin["codecs"] = float64(len(codecs))
		pin["hashers"] = float64(len(hashers))
	})
}

func runtimeSnapshotMap(t *testing.T, root string) map[string]any {
	t.Helper()
	return loadRuntimeJSONMap(t, filepath.Join(root, filepath.FromSlash(runtimeCapabilitiesRel)))
}

func TestRuntimeInputRejectionsFailWithoutWrites(t *testing.T) {
	root := testRoot(t)
	capRel := runtimeCapabilitiesRel
	provRel := runtimeProvenanceRel
	manifestRel := runtimeSourceManifestRel
	cases := []struct {
		name   string
		mutate func(t *testing.T, temp string)
	}{
		{"missing capabilities", func(t *testing.T, temp string) {
			if err := os.Remove(filepath.Join(temp, filepath.FromSlash(capRel))); err != nil {
				t.Fatal(err)
			}
		}},
		{"missing provenance", func(t *testing.T, temp string) {
			if err := os.Remove(filepath.Join(temp, filepath.FromSlash(provRel))); err != nil {
				t.Fatal(err)
			}
		}},
		{"missing source manifest", func(t *testing.T, temp string) {
			if err := os.Remove(filepath.Join(temp, filepath.FromSlash(manifestRel))); err != nil {
				t.Fatal(err)
			}
		}},
		{"malformed capabilities", func(t *testing.T, temp string) {
			writeTestFile(t, filepath.Join(temp, filepath.FromSlash(capRel)), []byte("{"))
		}},
		{"oversized capabilities", func(t *testing.T, temp string) {
			writeTestFile(t, filepath.Join(temp, filepath.FromSlash(capRel)), bytes.Repeat([]byte(" "), maxRuntimeCapabilitiesBytes+1))
		}},
		{"duplicate key in capabilities", func(t *testing.T, temp string) {
			path := filepath.Join(temp, filepath.FromSlash(capRel))
			data := readTestFile(t, path)
			mutated := bytes.Replace(data, []byte(`"formats": [`), []byte(`"formats": [], "formats": [`), 1)
			if bytes.Equal(mutated, data) {
				t.Fatal("capabilities duplicate-key fixture did not apply")
			}
			writeTestFile(t, path, mutated)
		}},
		{"unknown field in capabilities", func(t *testing.T, temp string) {
			path := filepath.Join(temp, filepath.FromSlash(capRel))
			data := readTestFile(t, path)
			mutated := bytes.Replace(data, []byte(`"name":`), []byte(`"unknown": true, "name":`), 1)
			if bytes.Equal(mutated, data) {
				t.Fatal("capabilities unknown-field fixture did not apply")
			}
			writeTestFile(t, path, mutated)
		}},
		{"tampered snapshot bytes", func(t *testing.T, temp string) {
			path := filepath.Join(temp, filepath.FromSlash(capRel))
			writeTestFile(t, path, append(readTestFile(t, path), ' '))
		}},
		{"duplicate key in provenance", func(t *testing.T, temp string) {
			path := filepath.Join(temp, filepath.FromSlash(provRel))
			data := readTestFile(t, path)
			mutated := bytes.Replace(data, []byte(`"schema":`), []byte(`"schema": "duplicate", "schema":`), 1)
			if bytes.Equal(mutated, data) {
				t.Fatal("provenance duplicate-key fixture did not apply")
			}
			writeTestFile(t, path, mutated)
		}},
		{"unknown field in provenance", func(t *testing.T, temp string) {
			path := filepath.Join(temp, filepath.FromSlash(provRel))
			data := readTestFile(t, path)
			mutated := bytes.Replace(data, []byte("{\n"), []byte("{\n  \"unknown\": true,\n"), 1)
			if bytes.Equal(mutated, data) {
				t.Fatal("provenance unknown-field fixture did not apply")
			}
			writeTestFile(t, path, mutated)
		}},
		{"experimental snapshot", func(t *testing.T, temp string) {
			mutateProvenance(t, temp, func(prov map[string]any) { prov["snapshot"].(map[string]any)["experimental"] = true })
		}},
		{"not production snapshot", func(t *testing.T, temp string) {
			mutateProvenance(t, temp, func(prov map[string]any) { prov["snapshot"].(map[string]any)["production"] = false })
		}},
		{"snapshot path traversal", func(t *testing.T, temp string) {
			mutateProvenance(t, temp, func(prov map[string]any) {
				prov["snapshot"].(map[string]any)["path"] = "native/shell/runtime/../runtime/capabilities.json"
			})
		}},
		{"manifest path absolute", func(t *testing.T, temp string) {
			mutateProvenance(t, temp, func(prov map[string]any) { prov["source"].(map[string]any)["manifestPath"] = "/etc/passwd" })
		}},
		{"upstream pin drift", func(t *testing.T, temp string) {
			mutateProvenance(t, temp, func(prov map[string]any) {
				prov["source"].(map[string]any)["upstreamCommit"] = "0000000000000000000000000000000000000000"
			})
		}},
		{"snapshot sha drift", func(t *testing.T, temp string) {
			mutateProvenance(t, temp, func(prov map[string]any) { prov["snapshot"].(map[string]any)["sha256"] = strings.Repeat("0", 64) })
		}},
		{"tampered source manifest", func(t *testing.T, temp string) {
			path := filepath.Join(temp, filepath.FromSlash(manifestRel))
			writeTestFile(t, path, append(readTestFile(t, path), ' '))
		}},
		{"tampered pinned patch", func(t *testing.T, temp string) {
			patches, err := filepath.Glob(filepath.Join(temp, "native", "patches", "*.patch"))
			if err != nil || len(patches) == 0 {
				t.Fatalf("no pinned patches: %v", err)
			}
			writeTestFile(t, patches[0], append(readTestFile(t, patches[0]), ' '))
		}},
		{"unmapped descriptive format", func(t *testing.T, temp string) {
			snapshot := runtimeSnapshotMap(t, temp)
			snapshot["formats"] = append(snapshot["formats"].([]any), map[string]any{
				"name": "Mystery Archive (XYZ)", "extensions": []any{"mystery"},
				"canExtract": true, "canUpdate": false, "isHashHandler": false, "external": true,
			})
			rewriteSnapshotAndProvenance(t, temp, snapshot)
		}},
		{"duplicate runtime format name", func(t *testing.T, temp string) {
			snapshot := runtimeSnapshotMap(t, temp)
			formats := snapshot["formats"].([]any)
			snapshot["formats"] = append(formats, formats[0])
			rewriteSnapshotAndProvenance(t, temp, snapshot)
		}},
		{"registration-excluded handler present", func(t *testing.T, temp string) {
			snapshot := runtimeSnapshotMap(t, temp)
			snapshot["formats"] = append(snapshot["formats"].([]any), map[string]any{
				"name": "Windows Overlay Filter", "extensions": []any{"wof"},
				"canExtract": true, "canUpdate": false, "isHashHandler": false, "external": true,
			})
			rewriteSnapshotAndProvenance(t, temp, snapshot)
		}},
		{"registered handler missing", func(t *testing.T, temp string) {
			snapshot := runtimeSnapshotMap(t, temp)
			formats := snapshot["formats"].([]any)
			filtered := make([]any, 0, len(formats)-1)
			for _, raw := range formats {
				format := raw.(map[string]any)
				if format["name"] == "ZealFS" {
					continue
				}
				filtered = append(filtered, raw)
			}
			if len(filtered) == len(formats) {
				t.Fatal("ZealFS fixture format was not found")
			}
			snapshot["formats"] = filtered
			rewriteSnapshotAndProvenance(t, temp, snapshot)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			temp := prepareRuntimeTempRoot(t, root)
			tc.mutate(t, temp)
			code := run([]string{"-root", temp})
			if code == 0 {
				t.Fatalf("case %q was accepted", tc.name)
			}
			if _, err := os.Stat(filepath.Join(temp, filepath.FromSlash(generatedDir))); !os.IsNotExist(err) {
				t.Fatalf("case %q wrote generated output: %v", tc.name, err)
			}
		})
	}
}

func TestRunWritesAndCheckMode(t *testing.T) {
	root := testRoot(t)
	temp := prepareRuntimeTempRoot(t, root)
	if code := run([]string{"-root", temp}); code != 0 {
		t.Fatalf("generate exit=%d", code)
	}
	if code := run([]string{"-root", temp, "-check"}); code != 0 {
		t.Fatalf("fresh check exit=%d", code)
	}
	files, err := generate(temp)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	if len(files) != 5 {
		t.Fatalf("generated files=%d want 5", len(files))
	}
	for _, file := range files {
		got := readTestFile(t, filepath.Join(temp, filepath.FromSlash(file.Path)))
		if !bytes.Equal(got, file.Data) {
			t.Errorf("%s was not written byte-identically", file.Path)
		}
	}
	stalePath := filepath.Join(temp, filepath.FromSlash(files[0].Path))
	stale := append(append([]byte(nil), files[0].Data...), ' ')
	writeTestFile(t, stalePath, stale)
	if code := run([]string{"-root", temp, "-check"}); code == 0 {
		t.Fatal("check accepted stale generated output")
	}
	if got := readTestFile(t, stalePath); !bytes.Equal(got, stale) {
		t.Error("check mode modified the stale file")
	}
	if code := run([]string{"-root", temp}); code != 0 {
		t.Fatalf("regenerate exit=%d", code)
	}
	if code := run([]string{"-root", temp, "-check"}); code != 0 {
		t.Fatalf("check after regenerate exit=%d", code)
	}
	if code := run([]string{"-root", temp, "extra"}); code == 0 {
		t.Fatal("unexpected positional argument was accepted")
	}
}

func TestRuntimeInputIsPortablePublicMetadata(t *testing.T) {
	root := testRoot(t)
	datePattern := regexp.MustCompile(`20[0-9]{2}-[0-9]{2}-[0-9]{2}`)
	for _, rel := range []string{runtimeCapabilitiesRel, runtimeProvenanceRel, runtimeInputDir + "/README.md"} {
		text := string(readTestFile(t, filepath.Join(root, filepath.FromSlash(rel))))
		if strings.Contains(text, root) || strings.Contains(text, "/Users/") {
			t.Errorf("%s contains a host absolute path", rel)
		}
		if datePattern.MatchString(text) {
			t.Errorf("%s contains a date/timestamp", rel)
		}
		if strings.Contains(text, "builtAt") {
			t.Errorf("%s depends on a build timestamp", rel)
		}
	}
	prov := readTestFile(t, filepath.Join(root, filepath.FromSlash(runtimeProvenanceRel)))
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(prov, &keys); err != nil {
		t.Fatalf("parse provenance: %v", err)
	}
	wantKeys := []string{"schema", "schemaVersion", "snapshot", "source", "worker"}
	if len(keys) != len(wantKeys) {
		t.Errorf("provenance keys=%v want exactly %v", keys, wantKeys)
	}
	for _, key := range wantKeys {
		if _, ok := keys[key]; !ok {
			t.Errorf("provenance key %q missing", key)
		}
	}
}
