package sfxformat

import (
	"bytes"
	"encoding/binary"
	"fmt"
)

// Footer is the fixed 112-byte trailer. Version must be FooterVersion and
// Flags must be zero. PayloadOffset + PayloadSize must equal ManifestOffset,
// without overflowing. Hashes are SHA-256 of the exact payload and manifest
// bytes; they provide integrity checks only, not authentication.
type Footer struct {
	Version        uint32
	Flags          uint32
	PayloadOffset  uint64
	PayloadSize    uint64
	ManifestOffset uint64
	ManifestSize   uint64
	PayloadSHA256  [32]byte
	ManifestSHA256 [32]byte
}

// EncodeFooter validates f and returns its 112-byte little-endian encoding.
func EncodeFooter(f Footer) ([FooterSize]byte, error) {
	var out [FooterSize]byte
	if err := validateFooter(f); err != nil {
		return out, err
	}
	copy(out[0:8], FooterMagic)
	binary.LittleEndian.PutUint32(out[8:12], f.Version)
	binary.LittleEndian.PutUint32(out[12:16], f.Flags)
	binary.LittleEndian.PutUint64(out[16:24], f.PayloadOffset)
	binary.LittleEndian.PutUint64(out[24:32], f.PayloadSize)
	binary.LittleEndian.PutUint64(out[32:40], f.ManifestOffset)
	binary.LittleEndian.PutUint64(out[40:48], f.ManifestSize)
	copy(out[48:80], f.PayloadSHA256[:])
	copy(out[80:112], f.ManifestSHA256[:])
	return out, nil
}

// ParseFooter validates and decodes exactly one 112-byte footer. A footer
// alone cannot prove that it sits at a valid position in a file; callers must
// use OpenContainer for layout, PE and hash verification.
func ParseFooter(data []byte) (Footer, error) {
	var f Footer
	if len(data) != FooterSize {
		return f, fmt.Errorf("%w: footer must be %d bytes", ErrBounds, FooterSize)
	}
	if !bytes.Equal(data[0:8], []byte(FooterMagic)) {
		return f, fmt.Errorf("%w: footer magic", ErrMalformed)
	}
	f.Version = binary.LittleEndian.Uint32(data[8:12])
	f.Flags = binary.LittleEndian.Uint32(data[12:16])
	f.PayloadOffset = binary.LittleEndian.Uint64(data[16:24])
	f.PayloadSize = binary.LittleEndian.Uint64(data[24:32])
	f.ManifestOffset = binary.LittleEndian.Uint64(data[32:40])
	f.ManifestSize = binary.LittleEndian.Uint64(data[40:48])
	copy(f.PayloadSHA256[:], data[48:80])
	copy(f.ManifestSHA256[:], data[80:112])
	if err := validateFooter(f); err != nil {
		return Footer{}, err
	}
	return f, nil
}

func validateFooter(f Footer) error {
	if f.Version != FooterVersion {
		return fmt.Errorf("%w: footer version must be %d", ErrLayout, FooterVersion)
	}
	if f.Flags != 0 {
		return fmt.Errorf("%w: footer flags must be zero", ErrLayout)
	}
	if f.PayloadOffset == 0 {
		return fmt.Errorf("%w: payload offset must be non-zero", ErrLayout)
	}
	if f.PayloadSize == 0 {
		return fmt.Errorf("%w: payload size must be non-zero", ErrLayout)
	}
	if f.PayloadOffset > maxFileBytes || f.PayloadSize > maxFileBytes {
		return fmt.Errorf("%w: payload range is too large", ErrBounds)
	}
	payloadEnd, ok := addU64(f.PayloadOffset, f.PayloadSize)
	if !ok || payloadEnd > maxFileBytes {
		return fmt.Errorf("%w: payload range overflows", ErrBounds)
	}
	if f.ManifestOffset != payloadEnd {
		return fmt.Errorf("%w: manifest does not immediately follow payload", ErrLayout)
	}
	if f.ManifestSize == 0 {
		return fmt.Errorf("%w: manifest size must be non-zero", ErrLayout)
	}
	if f.ManifestSize > MaxManifestBytes {
		return fmt.Errorf("%w: manifest exceeds %d bytes", ErrLimit, MaxManifestBytes)
	}
	manifestEnd, ok := addU64(f.ManifestOffset, f.ManifestSize)
	if !ok || manifestEnd > maxFileBytes {
		return fmt.Errorf("%w: manifest range overflows", ErrBounds)
	}
	if _, ok := addU64(manifestEnd, FooterSize); !ok {
		return fmt.Errorf("%w: footer range overflows", ErrBounds)
	}
	if isZeroDigest(f.PayloadSHA256) {
		return fmt.Errorf("%w: payload digest must be non-zero", ErrLayout)
	}
	if isZeroDigest(f.ManifestSHA256) {
		return fmt.Errorf("%w: manifest digest must be non-zero", ErrLayout)
	}
	return nil
}

func addU64(a, b uint64) (uint64, bool) {
	if a > ^uint64(0)-b {
		return 0, false
	}
	return a + b, true
}

func isZeroDigest(d [32]byte) bool {
	var zero [32]byte
	return d == zero
}
